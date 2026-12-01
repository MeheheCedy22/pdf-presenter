package main

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// plainPDF builds a minimal PDF with n page objects stored uncompressed.
func plainPDF(n int) string {
	var b strings.Builder
	b.WriteString("%PDF-1.4\n1 0 obj\n<</Type /Pages /Count " + fmt.Sprint(n) + ">>\nendobj\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "%d 0 obj\n<</Type /Page /Parent 1 0 R>>\nendobj\n", i+2)
	}
	return b.String()
}

// objStmPDF builds a PDF whose n page objects (numbers 10..) live inside a compressed object stream.
func objStmPDF(n, level int) string {
	var hdr, body strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&hdr, "%d %d ", 10+i, body.Len())
		body.WriteString("<</Type/Page/Parent 1 0 R>>\n")
	}
	var z bytes.Buffer
	zw, _ := zlib.NewWriterLevel(&z, level)
	zw.Write([]byte(hdr.String() + body.String()))
	zw.Close()
	return "%PDF-1.7\n1 0 obj\n<</Type/Pages/Count 2>>\nendobj\n" +
		fmt.Sprintf("5 0 obj\n<</Type/ObjStm/N %d/First %d/Filter/FlateDecode/Length %d>>\nstream\r\n", n, hdr.Len(), z.Len()) +
		z.String() + "\nendstream\nendobj\n"
}

func TestPDFPageCount(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name, content string
		want          int
		wantErr       bool
	}{
		{"plain.pdf", plainPDF(7), 7, false},
		{"objstm.pdf", objStmPDF(3, zlib.BestCompression), 3, false},
		// Stored (uncompressed) deflate blocks expose the page dicts in the raw bytes; they must not count twice.
		{"objstm-stored.pdf", objStmPDF(3, zlib.NoCompression), 3, false},
		// Incremental update appends a new version of page object 2: still 2 pages.
		{"incremental.pdf", plainPDF(2) + "%%EOF\n2 0 obj\n<</Type /Page /Parent 1 0 R /Rotate 90>>\nendobj\n", 2, false},
		{"empty.pdf", "%PDF-1.4\n", 0, true},
		{"notpdf.pdf", "hello /Type /Page", 0, true},
	}
	for _, c := range cases {
		got, err := pdfPageCount(writeFile(t, dir, c.name, c.content))
		if (err != nil) != c.wantErr || got != c.want {
			t.Errorf("%s: got (%d, %v), want (%d, err=%v)", c.name, got, err, c.want, c.wantErr)
		}
	}
}

func TestLoadNotes(t *testing.T) {
	dir := t.TempDir()
	notes, err := loadNotes(writeFile(t, dir, "ok.json", `{"1":"a","3":"c"}`))
	if err != nil || notes[1] != "a" || notes[3] != "c" || len(notes) != 2 {
		t.Fatalf("got %v, %v", notes, err)
	}
	for name, body := range map[string]string{
		"zero.json":   `{"0":"x"}`,
		"word.json":   `{"one":"x"}`,
		"array.json":  `["x"]`,
		"number.json": `{"1": 5}`,
	} {
		if _, err := loadNotes(writeFile(t, dir, name, body)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestLoadDeck(t *testing.T) {
	dir := t.TempDir()
	pdf := writeFile(t, dir, "deck.pdf", plainPDF(5))
	notes := writeFile(t, dir, "notes.json", `{"2":"two"}`)

	deck, err := LoadDeck(pdf, notes, "", "")
	if err != nil {
		t.Fatal(err)
	}
	// Slide count comes from the PDF, not from the highest note number.
	if deck.Mode != "pdf" || deck.SlideCount != 5 || deck.Notes[2] != "two" {
		t.Fatalf("unexpected deck: %+v", deck)
	}

	imgDir := filepath.Join(dir, "imgs")
	os.Mkdir(imgDir, 0o755)
	for _, n := range []string{"slide10.png", "slide2.png", "slide1.png", "readme.txt"} {
		writeFile(t, imgDir, n, "x")
	}
	deck, err = LoadDeck("", "", imgDir, "") // mode inferred from -images
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range deck.ImageFiles {
		got = append(got, filepath.Base(f))
	}
	if deck.Mode != "images" || deck.SlideCount != 3 || strings.Join(got, ",") != "slide1.png,slide2.png,slide10.png" {
		t.Fatalf("unexpected deck: mode=%s count=%d files=%v", deck.Mode, deck.SlideCount, got)
	}

	for _, c := range []struct{ pdf, imgs, mode string }{
		{filepath.Join(dir, "missing.pdf"), "", ""},
		{pdf, "", "slides"},
		{"", "", "images"},
		{"", imgDir, "pdf"},
		{writeFile(t, dir, "bad.pdf", "not a pdf"), "", ""},
	} {
		if _, err := LoadDeck(c.pdf, "", c.imgs, c.mode); err == nil {
			t.Errorf("LoadDeck(%q, %q, %q): expected error", c.pdf, c.imgs, c.mode)
		}
	}
}

func newTestServer(t *testing.T, slides int) (*httptest.Server, *ServerState) {
	t.Helper()
	state := &ServerState{
		Deck:    &Deck{Mode: "pdf", SlideCount: slides, Notes: map[int]string{1: "hello"}},
		Token:   "secret",
		clients: map[chan Event]struct{}{},
	}
	mux := http.NewServeMux()
	registerRoutes(mux, state)
	srv := httptest.NewServer(localOnly(mux))
	t.Cleanup(srv.Close)
	return srv, state
}

func post(t *testing.T, url, body string) *http.Response {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

func TestHTTPAuthAndHost(t *testing.T) {
	srv, _ := newTestServer(t, 3)

	for path, want := range map[string]int{
		"/config":                 http.StatusForbidden,
		"/config?token=wrong":     http.StatusForbidden,
		"/config?token=secret":    http.StatusOK,
		"/app.js":                 http.StatusOK,
		"/presenter?token=secret": http.StatusOK,
	} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("GET %s: status %d, want %d", path, resp.StatusCode, want)
		}
	}

	// A DNS-rebinding page reaches us with a foreign Host and must not get the token via the "/" redirect.
	req, _ := http.NewRequest("GET", srv.URL+"/", nil)
	req.Host = "evil.example:6767"
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || strings.Contains(resp.Header.Get("Location"), "secret") {
		t.Errorf("foreign host: status %d, location %q", resp.StatusCode, resp.Header.Get("Location"))
	}

	if resp := post(t, srv.URL+"/api/timer?token=secret", `{"action":"explode"}`); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("unknown timer action: status %d", resp.StatusCode)
	}
	resp, _ = http.Get(srv.URL + "/api/goto?token=secret")
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET goto: status %d", resp.StatusCode)
	}
}

// Browsers refuse ES modules and streaming wasm compilation served with the wrong MIME type.
func TestPDFJSAssets(t *testing.T) {
	srv, _ := newTestServer(t, 1)
	for path, wantType := range map[string]string{
		"/pdfjs/pdf.min.mjs":                               "text/javascript",
		"/pdfjs/pdf.worker.min.mjs":                        "text/javascript",
		"/pdfjs/wasm/openjpeg.wasm":                        "application/wasm",
		"/pdfjs/standard_fonts/LiberationSans-Regular.ttf": "",
	} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), wantType) {
			t.Errorf("GET %s: status %d, type %q", path, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	}
}

func TestConfigIncludesNotes(t *testing.T) {
	srv, _ := newTestServer(t, 3)
	resp, err := http.Get(srv.URL + "/config?token=secret")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var cfg struct {
		SlideCount int               `json:"slideCount"`
		Notes      map[string]string `json:"notes"`
		Token      string            `json:"token"`
	}
	json.NewDecoder(resp.Body).Decode(&cfg)
	if cfg.SlideCount != 3 || cfg.Notes["1"] != "hello" || cfg.Token != "" {
		t.Errorf("unexpected config: %+v", cfg)
	}
}

func TestGotoClampsAndTimer(t *testing.T) {
	srv, state := newTestServer(t, 3)
	api := srv.URL + "/api/"
	for body, want := range map[string]int{`{"index":99}`: 2, `{"index":-4}`: 0, `{"index":1}`: 1} {
		post(t, api+"goto?token=secret", body)
		if state.Index != want {
			t.Errorf("goto %s: index %d, want %d", body, state.Index, want)
		}
	}
	if resp := post(t, api+"goto?token=secret", `nope`); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad json: status %d", resp.StatusCode)
	}

	post(t, api+"timer?token=secret", `{"action":"start"}`)
	time.Sleep(20 * time.Millisecond)
	post(t, api+"timer?token=secret", `{"action":"pause"}`)
	ev := state.event("state")
	if ev.TimerRun || ev.ElapsedMS < 20 {
		t.Errorf("after start+pause: %+v", ev)
	}
	post(t, api+"timer?token=secret", `{"action":"reset"}`)
	if ev := state.event("state"); ev.TimerRun || ev.ElapsedMS != 0 {
		t.Errorf("after reset: %+v", ev)
	}

	post(t, api+"reset-view?token=secret", `{}`)
	if state.Index != 0 {
		t.Errorf("reset-view: index %d", state.Index)
	}
}

func TestEventStream(t *testing.T) {
	srv, _ := newTestServer(t, 3)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/events?token=secret", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)

	nextEvent := func() Event {
		t.Helper()
		for sc.Scan() {
			if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				var ev Event
				if err := json.Unmarshal([]byte(data), &ev); err != nil {
					t.Fatal(err)
				}
				return ev
			}
		}
		t.Fatalf("stream ended: %v", sc.Err())
		return Event{}
	}

	if ev := nextEvent(); ev.Type != "state" || ev.Index != 0 || ev.Slides != 3 {
		t.Fatalf("initial event: %+v", ev)
	}
	post(t, srv.URL+"/api/goto?token=secret", `{"index":2}`)
	if ev := nextEvent(); ev.Index != 2 || ev.Slide != 3 {
		t.Fatalf("after goto: %+v", ev)
	}
}

func TestBrowserArgs(t *testing.T) {
	args := strings.Join(browserArgs("chrome", "http://x", true, 800, 600), " ")
	if !strings.Contains(args, "--app=http://x") || !strings.Contains(args, "--start-fullscreen") || !strings.Contains(args, "--window-size=800,600") {
		t.Errorf("chrome args: %s", args)
	}
	if got := strings.Join(browserArgs("firefox", "http://x", false, 800, 600), " "); got != "-width 800 -height 600 -new-window http://x" {
		t.Errorf("firefox args: %s", got)
	}
}
