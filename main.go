package main

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed presenter.html
var presenterHTML string

//go:embed audience.html
var audienceHTML string

//go:embed app.js
var appJS string

// Bundled so slides render identically in every browser, without the built-in PDF viewer's toolbar.
//
//go:embed pdfjs
var pdfjsFS embed.FS

type Deck struct {
	PDFPath     string
	PDFFileName string
	ImageDir    string
	ImageFiles  []string
	Notes       map[int]string
	SlideCount  int
	Mode        string
}

type UIOptions struct {
	OpenPresenter      bool    `json:"openPresenter"`
	OpenAudience       bool    `json:"openAudience"`
	AudienceFullscreen bool    `json:"audienceFullscreen"`
	PresenterCurrentFr float64 `json:"presenterCurrentFr"`
	PresenterNextFr    float64 `json:"presenterNextFr"`
	TimerFontPx        int     `json:"timerFontPx"`
	NotesFontPx        int     `json:"notesFontPx"`
	HideAudienceHint   bool    `json:"hideAudienceHint"`
	Browser            string  `json:"browser"`
	AudienceWidth      int     `json:"audienceWidth"`
	AudienceHeight     int     `json:"audienceHeight"`
	PresenterWidth     int     `json:"presenterWidth"`
	PresenterHeight    int     `json:"presenterHeight"`
}

type TimerState struct {
	Running     bool
	StartedAt   time.Time
	Accumulated time.Duration
}

type ServerState struct {
	Deck    *Deck
	Options UIOptions
	Token   string
	Index   int
	Timer   TimerState
	mu      sync.RWMutex
	clients map[chan Event]struct{}
}

type Event struct {
	Type      string `json:"type"`
	Index     int    `json:"index"`
	Slide     int    `json:"slide"`
	Slides    int    `json:"slides"`
	ElapsedMS int64  `json:"elapsedMs"`
	TimerRun  bool   `json:"timerRun"`
}

type Config struct {
	PDFFileName string         `json:"pdfFileName"`
	Mode        string         `json:"mode"`
	SlideCount  int            `json:"slideCount"`
	Notes       map[int]string `json:"notes"`
	Options     UIOptions      `json:"options"`
}

func main() {
	pdfPath := flag.String("pdf", "", "Path to PDF slide deck")
	notesPath := flag.String("notes", "", "Path to JSON notes file")
	imageDir := flag.String("images", "", "Optional directory of pre-rendered slide images")
	mode := flag.String("mode", "", "Display mode: pdf or images (default: pdf if -pdf is given, else images)")
	port := flag.Int("port", 6767, "Local port")

	openPresenter := flag.Bool("open-presenter", true, "Open presenter window automatically")
	openAudience := flag.Bool("open-audience", true, "Open audience window automatically")
	audienceFullscreen := flag.Bool("audience-fullscreen", true, "Try to open audience window fullscreen")
	hideAudienceHint := flag.Bool("hide-audience-hint", true, "Hide audience keyboard hint overlay")
	browser := flag.String("browser", "auto", "Browser launcher")

	audienceWidth := flag.Int("audience-width", 1280, "Audience popup width when not fullscreen")
	audienceHeight := flag.Int("audience-height", 720, "Audience popup height when not fullscreen")
	presenterWidth := flag.Int("presenter-width", 1400, "Presenter popup width")
	presenterHeight := flag.Int("presenter-height", 900, "Presenter popup height")

	currentFr := flag.Float64("presenter-current-fr", 1.65, "Presenter current-slide width fraction")
	nextFr := flag.Float64("presenter-next-fr", 0.85, "Presenter next-slide width fraction")
	timerFontPx := flag.Int("timer-font", 22, "Presenter timer font size in px")
	notesFontPx := flag.Int("notes-font", 19, "Presenter notes font size in px")

	flag.Parse()

	if *pdfPath == "" && *imageDir == "" {
		log.Fatal("Error: You must provide a valid source using -pdf <file> or -images <dir>")
	}

	deck, err := LoadDeck(*pdfPath, *notesPath, *imageDir, *mode)
	if err != nil {
		log.Fatalf("Initialization Error: %v", err)
	}

	token, err := randomToken(16)
	if err != nil {
		log.Fatalf("Security Error: Failed to generate session token: %v", err)
	}

	options := UIOptions{
		OpenPresenter:      *openPresenter,
		OpenAudience:       *openAudience,
		AudienceFullscreen: *audienceFullscreen,
		PresenterCurrentFr: *currentFr,
		PresenterNextFr:    *nextFr,
		TimerFontPx:        *timerFontPx,
		NotesFontPx:        *notesFontPx,
		HideAudienceHint:   *hideAudienceHint,
		Browser:            *browser,
		AudienceWidth:      *audienceWidth,
		AudienceHeight:     *audienceHeight,
		PresenterWidth:     *presenterWidth,
		PresenterHeight:    *presenterHeight,
	}

	state := &ServerState{
		Deck:    deck,
		Options: options,
		Token:   token,
		Index:   0,
		Timer:   TimerState{Running: false, Accumulated: 0},
		clients: map[chan Event]struct{}{},
	}

	mux := http.NewServeMux()
	registerRoutes(mux, state)

	// Fallback port binding logic
	var listener net.Listener
	var bindErr error
	targetPort := *port

	for i := 0; i < 10; i++ {
		listener, bindErr = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", targetPort))
		if bindErr == nil {
			break
		}
		log.Printf("Port %d occupied, trying %d...", targetPort, targetPort+1)
		targetPort++
	}

	if bindErr != nil {
		log.Fatalf("Network Error: Could not bind to any local port: %v", bindErr)
	}

	baseURL := "http://" + listener.Addr().String()
	presenterURL := fmt.Sprintf("%s/presenter?token=%s", baseURL, token)
	audienceURL := fmt.Sprintf("%s/audience?token=%s", baseURL, token)

	fmt.Println("======================================")
	fmt.Println(" Typst PDF Presenter")
	fmt.Println("======================================")
	fmt.Println(" Presenter Console:", presenterURL)
	fmt.Println(" Audience Window:  ", audienceURL)
	fmt.Println("--------------------------------------")
	fmt.Println("Press Ctrl+C to shut down cleanly.")

	// Cancelled on Ctrl+C; request contexts derive from it so open event streams end and Shutdown doesn't hang.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	server := &http.Server{
		Handler:      localOnly(mux),
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 10 * time.Second, // the event stream lifts this per request
		IdleTimeout:  120 * time.Second,
		BaseContext:  func(net.Listener) context.Context { return ctx },
	}

	go func() {
		if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Fatal HTTP Server Error: %v", err)
		}
	}()

	if options.OpenPresenter {
		if err := openBrowserWindow(presenterURL, options.Browser, false, options.PresenterWidth, options.PresenterHeight); err != nil {
			log.Printf("Could not open presenter window: %v", err)
		}
	}

	if options.OpenAudience {
		time.Sleep(500 * time.Millisecond)
		if err := openBrowserWindow(audienceURL, options.Browser, options.AudienceFullscreen, options.AudienceWidth, options.AudienceHeight); err != nil {
			log.Printf("Could not open audience window: %v", err)
		}
	}

	<-ctx.Done()

	fmt.Println("\nShutting down presenter server gracefully...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Printf("Server forced to shutdown: %v", err)
	}
	fmt.Println("Shutdown complete.")
}

func LoadDeck(pdfPath, notesPath, imageDir, mode string) (*Deck, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "pdf"
		if pdfPath == "" && imageDir != "" {
			mode = "images"
		}
	}

	if mode != "pdf" && mode != "images" {
		return nil, fmt.Errorf("invalid display mode '%s'. Use 'pdf' or 'images'", mode)
	}

	deck := &Deck{
		Notes: map[int]string{},
		Mode:  mode,
	}

	if pdfPath != "" {
		absPDF, err := filepath.Abs(pdfPath)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve PDF path: %w", err)
		}
		if _, err := os.Stat(absPDF); err != nil {
			return nil, fmt.Errorf("cannot access PDF document: %w", err)
		}
		deck.PDFPath = absPDF
		deck.PDFFileName = filepath.Base(absPDF)
	}

	if imageDir != "" {
		absDir, err := filepath.Abs(imageDir)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve image directory: %w", err)
		}
		if _, err := os.Stat(absDir); err != nil {
			return nil, fmt.Errorf("cannot access image directory: %w", err)
		}
		imgs, err := existingImages(absDir)
		if err != nil {
			return nil, fmt.Errorf("error reading image directory: %w", err)
		}
		if len(imgs) == 0 {
			return nil, fmt.Errorf("no supported slide images found in %s", absDir)
		}
		deck.ImageDir = absDir
		deck.ImageFiles = imgs
	}

	if notesPath != "" {
		if _, err := os.Stat(notesPath); err != nil {
			return nil, fmt.Errorf("cannot access notes file: %w", err)
		}
		notes, err := loadNotes(notesPath)
		if err != nil {
			return nil, fmt.Errorf("failed to parse notes file: %w", err)
		}
		deck.Notes = notes
	}

	switch mode {
	case "images":
		if len(deck.ImageFiles) == 0 {
			return nil, errors.New("-mode images requires a valid -images directory")
		}
		deck.SlideCount = len(deck.ImageFiles)
	case "pdf":
		if deck.PDFPath == "" {
			return nil, errors.New("-mode pdf requires a valid -pdf file")
		}
		n, err := pdfPageCount(deck.PDFPath)
		if err != nil {
			return nil, fmt.Errorf("cannot determine page count of %s: %w", deck.PDFFileName, err)
		}
		deck.SlideCount = n
	}

	for n := range deck.Notes {
		if n > deck.SlideCount {
			log.Printf("Warning: notes exist for slide %d but the deck only has %d slides", n, deck.SlideCount)
		}
	}

	return deck, nil
}

var (
	pdfPageRe   = regexp.MustCompile(`/Type\s*/Page\b`) // \b skips /Pages
	pdfObjStmRe = regexp.MustCompile(`/Type\s*/ObjStm\b`)
	pdfObjRe    = regexp.MustCompile(`(\d+)\s+\d+\s+obj\b`)
	pdfFirstRe  = regexp.MustCompile(`/First\s+(\d+)`)
)

// pdfPageCount counts distinct page objects, including those packed into compressed object streams (PDF 1.5+).
// Pages are keyed by object number, so a page rewritten by an incremental update counts once.
// shortcut: pages *deleted* by an incremental update still count; switch to a real xref parser if that bites.
func pdfPageCount(path string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	if !bytes.HasPrefix(b, []byte("%PDF-")) {
		return 0, errors.New("not a PDF file")
	}
	pages := map[int]bool{}
	var compressed [][2]int // object-stream payloads: their raw bytes aren't real objects

	for _, loc := range pdfObjStmRe.FindAllIndex(b, -1) {
		i := bytes.Index(b[loc[1]:], []byte("stream"))
		if i < 0 {
			break
		}
		dict := b[max(0, bytes.LastIndex(b[:loc[0]], []byte("obj"))) : loc[1]+i]
		start := loc[1] + i + len("stream")
		for start < len(b) && (b[start] == '\r' || b[start] == '\n') {
			start++
		}
		end := len(b)
		if e := bytes.Index(b[start:], []byte("endstream")); e >= 0 {
			end = start + e
		}
		compressed = append(compressed, [2]int{start, end})

		zr, err := zlib.NewReader(bytes.NewReader(b[start:end]))
		if err != nil {
			continue
		}
		data, _ := io.ReadAll(io.LimitReader(zr, 64<<20))
		m := pdfFirstRe.FindSubmatch(dict)
		if m == nil {
			continue
		}
		first, _ := strconv.Atoi(string(m[1]))
		if first > len(data) {
			continue
		}
		// The header is "objnum offset" pairs; offsets are relative to /First and ascending.
		fields := strings.Fields(string(data[:first]))
		for _, pm := range pdfPageRe.FindAllIndex(data[first:], -1) {
			obj := -1
			for k := 0; k+1 < len(fields); k += 2 {
				off, _ := strconv.Atoi(fields[k+1])
				if off > pm[0] {
					break
				}
				obj, _ = strconv.Atoi(fields[k])
			}
			pages[obj] = true
		}
	}

	headers := pdfObjRe.FindAllSubmatchIndex(b, -1)
	for _, pm := range pdfPageRe.FindAllIndex(b, -1) {
		if slices.ContainsFunc(compressed, func(r [2]int) bool { return pm[0] >= r[0] && pm[0] < r[1] }) {
			continue
		}
		h := sort.Search(len(headers), func(k int) bool { return headers[k][0] > pm[0] }) - 1
		if h < 0 {
			pages[-1-pm[0]] = true // no object header (malformed file): count it on its own
			continue
		}
		obj, _ := strconv.Atoi(string(b[headers[h][2]:headers[h][3]]))
		pages[obj] = true
	}

	if len(pages) == 0 {
		return 0, errors.New("no pages found")
	}
	return len(pages), nil
}

func existingImages(dir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".webp" || ext == ".gif" {
			out = append(out, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		return naturalLess(filepath.Base(out[i]), filepath.Base(out[j]))
	})
	return out, nil
}

func loadNotes(path string) (map[int]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw map[string]string
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, errors.New("notes file must be a standard JSON object mapping string-keys to string-values")
	}
	out := map[int]string{}
	for k, v := range raw {
		n, err := strconv.Atoi(k)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("invalid slide index key '%s': must be a positive integer", k)
		}
		out[n] = v
	}
	return out, nil
}

func registerRoutes(mux *http.ServeMux, state *ServerState) {
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/presenter?token="+state.Token, http.StatusFound)
	})
	mux.HandleFunc("GET /app.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		io.WriteString(w, appJS)
	})
	mux.Handle("GET /pdfjs/", http.FileServerFS(pdfjsFS))
	mux.HandleFunc("GET /presenter", requireToken(state, htmlHandler(presenterHTML)))
	mux.HandleFunc("GET /audience", requireToken(state, htmlHandler(audienceHTML)))
	mux.HandleFunc("GET /config", requireToken(state, configHandler(state)))
	mux.HandleFunc("GET /state", requireToken(state, stateHandler(state)))
	mux.HandleFunc("GET /events", requireToken(state, eventsHandler(state)))
	mux.HandleFunc("POST /api/goto", requireToken(state, gotoHandler(state)))
	mux.HandleFunc("POST /api/timer", requireToken(state, timerHandler(state)))
	mux.HandleFunc("POST /api/reset-view", requireToken(state, resetViewHandler(state)))
	mux.HandleFunc("GET /deck.pdf", requireToken(state, pdfHandler(state)))
	mux.HandleFunc("GET /slide/{n}", requireToken(state, slideImageHandler(state)))
}

// localOnly rejects requests whose Host isn't loopback, which blocks DNS-rebinding pages from reading the token via "/".
func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		if host != "127.0.0.1" && host != "localhost" {
			http.Error(w, "Forbidden: Invalid host", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func requireToken(state *ServerState, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("token")), []byte(state.Token)) != 1 {
			http.Error(w, "Forbidden: Invalid or missing session token", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

func htmlHandler(page string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, page)
	}
}

func configHandler(state *ServerState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		state.mu.RLock()
		cfg := Config{
			PDFFileName: state.Deck.PDFFileName,
			Mode:        state.Deck.Mode,
			SlideCount:  state.Deck.SlideCount,
			Notes:       state.Deck.Notes,
			Options:     state.Options,
		}
		state.mu.RUnlock()
		writeJSON(w, cfg)
	}
}

func stateHandler(state *ServerState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, state.event("state"))
	}
}

func gotoHandler(state *ServerState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Index int `json:"index"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "Bad Request: Invalid JSON payload", http.StatusBadRequest)
			return
		}
		state.GoTo(body.Index)
		writeJSON(w, state.event("state"))
	}
}

func resetViewHandler(state *ServerState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		state.GoTo(0)
		writeJSON(w, map[string]string{"status": "ok"})
	}
}

func timerHandler(state *ServerState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Action string `json:"action"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "Bad Request: Invalid JSON payload", http.StatusBadRequest)
			return
		}

		state.mu.Lock()
		now := time.Now()
		switch body.Action {
		case "start", "unpause":
			if !state.Timer.Running {
				state.Timer.Running = true
				state.Timer.StartedAt = now
			}
		case "pause":
			if state.Timer.Running {
				state.Timer.Running = false
				state.Timer.Accumulated += now.Sub(state.Timer.StartedAt)
			}
		case "reset":
			state.Timer.Running = false
			state.Timer.Accumulated = 0
		default:
			state.mu.Unlock()
			http.Error(w, "Bad Request: Unknown timer action", http.StatusBadRequest)
			return
		}
		state.mu.Unlock()

		state.Broadcast("timer")
		writeJSON(w, map[string]string{"status": "ok"})
	}
}

func eventsHandler(state *ServerState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		// The stream lives for the whole talk; the server-wide WriteTimeout would cut it every 10s.
		if err := rc.SetWriteDeadline(time.Time{}); err != nil {
			http.Error(w, "Internal Server Error: Streaming unsupported", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")

		ch := make(chan Event, 8)
		state.addClient(ch)
		defer state.removeClient(ch)

		writeSSE(w, state.event("state"))
		rc.Flush()

		for {
			select {
			case <-r.Context().Done():
				return
			case ev := <-ch:
				writeSSE(w, ev)
				if rc.Flush() != nil {
					return
				}
			}
		}
	}
}

func pdfHandler(state *ServerState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		state.mu.RLock()
		pdfPath := state.Deck.PDFPath
		state.mu.RUnlock()

		if pdfPath == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/pdf")
		http.ServeFile(w, r, pdfPath)
	}
}

func slideImageHandler(state *ServerState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		n, err := strconv.Atoi(r.PathValue("n"))

		state.mu.RLock()
		images := state.Deck.ImageFiles
		state.mu.RUnlock()

		if err != nil || n < 0 || n >= len(images) {
			http.NotFound(w, r)
			return
		}
		path := images[n]

		ext := strings.ToLower(filepath.Ext(path))
		if ct := mime.TypeByExtension(ext); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		http.ServeFile(w, r, path)
	}
}

func (s *ServerState) GoTo(index int) {
	s.mu.Lock()
	if index < 0 {
		index = 0
	}
	if index >= s.Deck.SlideCount {
		index = s.Deck.SlideCount - 1
	}
	s.Index = index
	s.mu.Unlock()
	s.Broadcast("state")
}

func (s *ServerState) event(t string) Event {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var elapsed time.Duration
	if s.Timer.Running {
		elapsed = s.Timer.Accumulated + time.Since(s.Timer.StartedAt)
	} else {
		elapsed = s.Timer.Accumulated
	}

	return Event{
		Type:      t,
		Index:     s.Index,
		Slide:     s.Index + 1,
		Slides:    s.Deck.SlideCount,
		ElapsedMS: elapsed.Milliseconds(),
		TimerRun:  s.Timer.Running,
	}
}

func (s *ServerState) addClient(ch chan Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clients[ch] = struct{}{}
}

func (s *ServerState) removeClient(ch chan Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.clients, ch)
	close(ch)
}

func (s *ServerState) Broadcast(t string) {
	ev := s.event(t)
	s.mu.RLock()
	defer s.mu.RUnlock()
	for ch := range s.clients {
		select {
		case ch <- ev:
		default:
		}
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("Error writing JSON response: %v", err)
	}
}

func writeSSE(w http.ResponseWriter, ev Event) {
	b, _ := json.Marshal(ev)
	fmt.Fprintf(w, "event: %s\n", ev.Type)
	fmt.Fprintf(w, "data: %s\n\n", b)
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func openBrowserWindow(url, browser string, fullscreen bool, width, height int) error {
	browser = strings.ToLower(strings.TrimSpace(browser))
	if browser == "" {
		browser = "auto"
	}
	if browser != "default" {
		for _, c := range browserCandidates(browser) {
			if argv, ok := findBrowser(c); ok {
				return startDetached(argv[0], append(argv[1:], browserArgs(c, url, fullscreen, width, height)...)...)
			}
		}
		if browser != "auto" {
			log.Printf("Browser %q not found, falling back to the system default", browser)
		}
	}
	return openDefaultBrowser(url)
}

func browserCandidates(browser string) []string {
	switch browser {
	case "chromium", "ungoogled-chromium":
		return []string{"chromium", "ungoogled-chromium"}
	case "chrome":
		return []string{"chrome"}
	case "edge", "msedge":
		return []string{"msedge"}
	case "brave":
		return []string{"brave"}
	case "firefox":
		return []string{"firefox"}
	case "auto":
		return []string{"chromium", "ungoogled-chromium", "chrome", "msedge", "brave", "firefox"}
	default:
		return []string{browser}
	}
}

// winPath joins a Windows install location, or returns "" when the env var is unset (i.e. not on Windows).
func winPath(env string, parts ...string) string {
	base := os.Getenv(env)
	if base == "" {
		return ""
	}
	return filepath.Join(append([]string{base}, parts...)...)
}

// flatpakIDs maps browser names to their Flathub app IDs (common on Fedora/Silverblue and Steam Deck).
var flatpakIDs = map[string][]string{
	"chromium":           {"org.chromium.Chromium", "io.github.ungoogled_software.ungoogled_chromium"},
	"ungoogled-chromium": {"io.github.ungoogled_software.ungoogled_chromium", "org.chromium.Chromium"},
	"chrome":             {"com.google.Chrome"},
	"msedge":             {"com.microsoft.Edge"},
	"brave":              {"com.brave.Browser"},
	"firefox":            {"org.mozilla.firefox"},
}

// findBrowser returns the command line prefix that launches a browser: a native executable, else a Flatpak app.
func findBrowser(name string) ([]string, bool) {
	if path, ok := findExecutable(name); ok {
		return []string{path}, true
	}
	if runtime.GOOS != "linux" {
		return nil, false
	}
	flatpak, err := exec.LookPath("flatpak")
	if err != nil {
		return nil, false
	}
	for _, id := range flatpakIDs[name] {
		if exec.Command(flatpak, "info", id).Run() == nil {
			return []string{flatpak, "run", id}, true
		}
	}
	return nil, false
}

func findExecutable(name string) (string, bool) {
	names := map[string][]string{
		"chromium": {
			"chromium", "chromium-browser", "ungoogled-chromium",
			winPath("ProgramFiles", "Chromium", "Application", "chrome.exe"),
			winPath("ProgramFiles", "Chromium", "chrome.exe"),
			winPath("LOCALAPPDATA", "Chromium", "Application", "chrome.exe"),
			winPath("LOCALAPPDATA", "Chromium", "chrome.exe"),
			winPath("ProgramFiles", "ungoogled-chromium", "chrome.exe"),
			winPath("LOCALAPPDATA", "ungoogled-chromium", "chrome.exe"),
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
		},
		"ungoogled-chromium": {
			"ungoogled-chromium", "chromium", "chromium-browser",
			winPath("ProgramFiles", "ungoogled-chromium", "chrome.exe"),
			winPath("LOCALAPPDATA", "ungoogled-chromium", "chrome.exe"),
			winPath("ProgramFiles", "Chromium", "Application", "chrome.exe"),
			winPath("LOCALAPPDATA", "Chromium", "Application", "chrome.exe"),
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
		},
		"chrome": {
			"google-chrome", "google-chrome-stable", "chrome",
			winPath("ProgramFiles", "Google", "Chrome", "Application", "chrome.exe"),
			winPath("ProgramFiles(x86)", "Google", "Chrome", "Application", "chrome.exe"),
			winPath("LOCALAPPDATA", "Google", "Chrome", "Application", "chrome.exe"),
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		},
		"msedge": {
			"microsoft-edge", "microsoft-edge-stable", "msedge",
			winPath("ProgramFiles(x86)", "Microsoft", "Edge", "Application", "msedge.exe"),
			winPath("ProgramFiles", "Microsoft", "Edge", "Application", "msedge.exe"),
			winPath("LOCALAPPDATA", "Microsoft", "Edge", "Application", "msedge.exe"),
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		},
		"brave": {
			"brave-browser", "brave",
			winPath("ProgramFiles", "BraveSoftware", "Brave-Browser", "Application", "brave.exe"),
			winPath("ProgramFiles(x86)", "BraveSoftware", "Brave-Browser", "Application", "brave.exe"),
			winPath("LOCALAPPDATA", "BraveSoftware", "Brave-Browser", "Application", "brave.exe"),
			"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser",
		},
		"firefox": {
			"firefox",
			winPath("ProgramFiles", "Mozilla Firefox", "firefox.exe"),
			winPath("ProgramFiles(x86)", "Mozilla Firefox", "firefox.exe"),
			"/Applications/Firefox.app/Contents/MacOS/firefox",
		},
	}
	list := names[name]
	if len(list) == 0 {
		list = []string{name}
	}
	for _, candidate := range list {
		if candidate == "" {
			continue
		}
		if filepath.IsAbs(candidate) {
			if _, err := os.Stat(candidate); err == nil {
				return candidate, true
			}
			continue
		}
		// LookPath adds .exe on Windows via PATHEXT.
		if path, err := exec.LookPath(candidate); err == nil {
			return path, true
		}
	}
	return "", false
}

func browserArgs(browser, url string, fullscreen bool, width, height int) []string {
	switch browser {
	case "chromium", "ungoogled-chromium", "chrome", "msedge", "brave":
		args := []string{
			"--new-window",
			"--app=" + url,
			"--disable-features=Translate",
			fmt.Sprintf("--window-size=%d,%d", width, height),
		}
		if fullscreen {
			args = append(args, "--start-fullscreen")
		}
		return args
	case "firefox":
		var args []string
		if width > 0 && height > 0 {
			args = append(args, "-width", strconv.Itoa(width), "-height", strconv.Itoa(height))
		}
		return append(args, "-new-window", url)
	default:
		return []string{url}
	}
}

func openDefaultBrowser(url string) error {
	switch runtime.GOOS {
	case "windows":
		return startDetached("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		return startDetached("open", url)
	default:
		return startDetached("xdg-open", url)
	}
}

// startDetached launches a process in its own session (see detach) and reaps it so it doesn't linger as a zombie.
func startDetached(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

func naturalLess(a, b string) bool {
	ai := extractLastNumber(a)
	bi := extractLastNumber(b)
	if ai != bi {
		return ai < bi
	}
	return a < b
}

func extractLastNumber(s string) int {
	last := -1
	cur := ""
	for _, r := range s {
		if r >= '0' && r <= '9' {
			cur += string(r)
		} else if cur != "" {
			v, _ := strconv.Atoi(cur)
			last = v
			cur = ""
		}
	}
	if cur != "" {
		v, _ := strconv.Atoi(cur)
		last = v
	}
	return last
}
