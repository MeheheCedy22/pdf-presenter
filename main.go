// main.go
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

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

type ServerState struct {
	Deck      *Deck
	Options   UIOptions
	Token     string
	Index     int
	StartedAt time.Time
	mu        sync.RWMutex
	clients   map[chan Event]struct{}
}

type Event struct {
	Type      string `json:"type"`
	Index     int    `json:"index"`
	Slide     int    `json:"slide"`
	Slides    int    `json:"slides"`
	ElapsedMS int64  `json:"elapsedMs"`
}

type Config struct {
	PDFPath     string    `json:"pdfPath"`
	PDFFileName string    `json:"pdfFileName"`
	Mode        string    `json:"mode"`
	SlideCount  int       `json:"slideCount"`
	Token       string    `json:"token"`
	Options     UIOptions `json:"options"`
}

func main() {
	pdfPath := flag.String("pdf", "", "Path to PDF slide deck")
	notesPath := flag.String("notes", "", "Path to JSON notes file")
	imageDir := flag.String("images", "", "Optional directory of pre-rendered slide images")
	mode := flag.String("mode", "pdf", "Display mode: pdf or images")
	port := flag.Int("port", 6767, "Local port")

	openPresenter := flag.Bool("open-presenter", true, "Open presenter window automatically")
	openAudience := flag.Bool("open-audience", true, "Open audience window automatically")
	audienceFullscreen := flag.Bool("audience-fullscreen", true, "Try to open audience window fullscreen")
	hideAudienceHint := flag.Bool("hide-audience-hint", true, "Hide audience keyboard hint overlay")
	browser := flag.String("browser", "auto", "Browser launcher: auto, chromium, ungoogled-chromium, chrome, edge, brave, firefox, default")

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
		log.Fatal("missing -pdf deck.pdf or -images directory")
	}

	deck, err := LoadDeck(*pdfPath, *notesPath, *imageDir, *mode)
	if err != nil {
		log.Fatal(err)
	}

	token, err := randomToken(16)
	if err != nil {
		log.Fatal(err)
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
		Deck:      deck,
		Options:   options,
		Token:     token,
		Index:     0,
		StartedAt: time.Now(),
		clients:   map[chan Event]struct{}{},
	}

	mux := http.NewServeMux()
	registerRoutes(mux, state)

	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *port))
	if err != nil {
		log.Fatal(err)
	}

	baseURL := "http://" + listener.Addr().String()
	presenterURL := fmt.Sprintf("%s/presenter?token=%s", baseURL, token)
	audienceURL := fmt.Sprintf("%s/audience?token=%s", baseURL, token)

	fmt.Println("Typst PDF Presenter running")
	fmt.Println("Presenter:", presenterURL)
	fmt.Println("Audience: ", audienceURL)
	fmt.Println("Press Ctrl+C to stop.")

	if options.OpenPresenter {
		_ = openBrowserWindow(presenterURL, options.Browser, false, options.PresenterWidth, options.PresenterHeight)
	}

	if options.OpenAudience {
		time.Sleep(500 * time.Millisecond)
		_ = openBrowserWindow(audienceURL, options.Browser, options.AudienceFullscreen, options.AudienceWidth, options.AudienceHeight)
	}

	server := &http.Server{Handler: mux}
	log.Fatal(server.Serve(listener))
}

func LoadDeck(pdfPath, notesPath, imageDir, mode string) (*Deck, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "pdf"
	}

	if mode != "pdf" && mode != "images" {
		return nil, fmt.Errorf("invalid -mode %q; use pdf or images", mode)
	}

	deck := &Deck{
		Notes: map[int]string{},
		Mode:  mode,
	}

	if pdfPath != "" {
		absPDF, err := filepath.Abs(pdfPath)
		if err != nil {
			return nil, err
		}

		if _, err := os.Stat(absPDF); err != nil {
			return nil, fmt.Errorf("cannot access PDF: %w", err)
		}

		deck.PDFPath = absPDF
		deck.PDFFileName = filepath.Base(absPDF)
	}

	if imageDir != "" {
		absDir, err := filepath.Abs(imageDir)
		if err != nil {
			return nil, err
		}

		imgs, err := existingImages(absDir)
		if err != nil {
			return nil, err
		}

		if len(imgs) == 0 {
			return nil, fmt.Errorf("no slide images found in %s", absDir)
		}

		deck.ImageDir = absDir
		deck.ImageFiles = imgs
	}

	if notesPath != "" {
		notes, err := loadNotes(notesPath)
		if err != nil {
			return nil, err
		}
		deck.Notes = notes
	}

	switch mode {
	case "images":
		if len(deck.ImageFiles) == 0 {
			return nil, errors.New("-mode images requires -images directory")
		}
		deck.SlideCount = len(deck.ImageFiles)
	case "pdf":
		if deck.PDFPath == "" {
			return nil, errors.New("-mode pdf requires -pdf file")
		}
		deck.SlideCount = inferSlideCount(deck.Notes, len(deck.ImageFiles))
	}

	if deck.SlideCount <= 0 {
		deck.SlideCount = 1
	}

	return deck, nil
}

func inferSlideCount(notes map[int]string, imageCount int) int {
	maxSlide := imageCount

	for n := range notes {
		if n > maxSlide {
			maxSlide = n
		}
	}

	if maxSlide == 0 {
		return 1
	}

	return maxSlide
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
		return nil, fmt.Errorf("notes file must be JSON object mapping slide numbers to strings: %w", err)
	}

	out := map[int]string{}

	for k, v := range raw {
		n, err := strconv.Atoi(k)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("invalid slide number in notes: %q", k)
		}

		out[n] = v
	}

	return out, nil
}

func registerRoutes(mux *http.ServeMux, state *ServerState) {
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/presenter?token="+state.Token, http.StatusFound)
	})

	mux.HandleFunc("/presenter", requireToken(state, presenterHandler(state)))
	mux.HandleFunc("/audience", requireToken(state, audienceHandler(state)))
	mux.HandleFunc("/config", requireToken(state, configHandler(state)))
	mux.HandleFunc("/notes/", requireToken(state, notesHandler(state)))
	mux.HandleFunc("/state", requireToken(state, stateHandler(state)))
	mux.HandleFunc("/events", requireToken(state, eventsHandler(state)))
	mux.HandleFunc("/api/goto", requireToken(state, gotoHandler(state)))
	mux.HandleFunc("/api/reset-timer", requireToken(state, resetTimerHandler(state)))
	mux.HandleFunc("/deck.pdf", requireToken(state, pdfHandler(state)))
	mux.HandleFunc("/slide/", requireToken(state, slideImageHandler(state)))
}

func requireToken(state *ServerState, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != state.Token {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}

		next(w, r)
	}
}

func presenterHandler(state *ServerState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		renderHTML(w, presenterHTML)
	}
}

func audienceHandler(state *ServerState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		renderHTML(w, audienceHTML)
	}
}

func configHandler(state *ServerState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		state.mu.RLock()
		cfg := Config{
			PDFPath:     state.Deck.PDFPath,
			PDFFileName: state.Deck.PDFFileName,
			Mode:        state.Deck.Mode,
			SlideCount:  state.Deck.SlideCount,
			Token:       state.Token,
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

func notesHandler(state *ServerState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s := strings.TrimPrefix(r.URL.Path, "/notes/")
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 {
			http.Error(w, "invalid slide", http.StatusBadRequest)
			return
		}

		state.mu.RLock()
		note := state.Deck.Notes[n]
		state.mu.RUnlock()

		if strings.TrimSpace(note) == "" {
			note = "No notes for this slide."
		}

		writeJSON(w, map[string]string{"note": note})
	}
}

func gotoHandler(state *ServerState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Index int `json:"index"`
		}

		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}

		state.GoTo(body.Index)
		writeJSON(w, state.event("state"))
	}
}

func resetTimerHandler(state *ServerState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		state.mu.Lock()
		state.StartedAt = time.Now()
		state.mu.Unlock()

		state.Broadcast("timer")
		writeJSON(w, state.event("timer"))
	}
}

func eventsHandler(state *ServerState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")

		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}

		ch := make(chan Event, 8)
		state.addClient(ch)
		defer state.removeClient(ch)

		writeSSE(w, state.event("state"))
		flusher.Flush()

		for {
			select {
			case <-r.Context().Done():
				return
			case ev := <-ch:
				writeSSE(w, ev)
				flusher.Flush()
			}
		}
	}
}

func pdfHandler(state *ServerState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if state.Deck.PDFPath == "" {
			http.NotFound(w, r)
			return
		}

		w.Header().Set("Content-Type", "application/pdf")
		http.ServeFile(w, r, state.Deck.PDFPath)
	}
}

func slideImageHandler(state *ServerState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s := strings.TrimPrefix(r.URL.Path, "/slide/")
		n, err := strconv.Atoi(s)

		if err != nil || n < 0 || n >= len(state.Deck.ImageFiles) {
			http.NotFound(w, r)
			return
		}

		path := state.Deck.ImageFiles[n]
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

	if index < 0 {
		index = 0
	}

	s.Index = index
	s.mu.Unlock()

	s.Broadcast("state")
}

func (s *ServerState) event(t string) Event {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return Event{
		Type:      t,
		Index:     s.Index,
		Slide:     s.Index + 1,
		Slides:    s.Deck.SlideCount,
		ElapsedMS: time.Since(s.StartedAt).Milliseconds(),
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
		log.Println("write json:", err)
	}
}

func writeSSE(w http.ResponseWriter, ev Event) {
	b, _ := json.Marshal(ev)

	fmt.Fprintf(w, "event: %s\n", ev.Type)
	fmt.Fprintf(w, "data: %s\n\n", b)
}

func renderHTML(w http.ResponseWriter, source string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	t := template.Must(template.New("page").Parse(source))
	if err := t.Execute(w, nil); err != nil {
		log.Println("render:", err)
	}
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)

	if _, err := rand.Read(b); err != nil {
		return "", err
	}

	return hex.EncodeToString(b), nil
}

func openBrowserWindow(url, browser string, fullscreen bool, width, height int) error {
	if runtime.GOOS != "windows" {
		return openDefaultBrowser(url)
	}

	browser = strings.ToLower(strings.TrimSpace(browser))
	if browser == "" {
		browser = "auto"
	}

	if browser == "default" {
		return openDefaultBrowser(url)
	}

	candidates := browserCandidates(browser)

	for _, c := range candidates {
		path, ok := findExecutable(c)
		if !ok {
			continue
		}

		args := browserArgs(c, url, fullscreen, width, height)
		return exec.Command(path, args...).Start()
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

func findExecutable(name string) (string, bool) {
	names := map[string][]string{
		"chromium": {
			"chromium.exe",
			"ungoogled-chromium.exe",
			filepath.Join(os.Getenv("ProgramFiles"), "Chromium", "Application", "chrome.exe"),
			filepath.Join(os.Getenv("ProgramFiles"), "Chromium", "chrome.exe"),
			filepath.Join(os.Getenv("LOCALAPPDATA"), "Chromium", "Application", "chrome.exe"),
			filepath.Join(os.Getenv("LOCALAPPDATA"), "Chromium", "chrome.exe"),
			filepath.Join(os.Getenv("ProgramFiles"), "ungoogled-chromium", "chrome.exe"),
			filepath.Join(os.Getenv("LOCALAPPDATA"), "ungoogled-chromium", "chrome.exe"),
		},
		"ungoogled-chromium": {
			"ungoogled-chromium.exe",
			"chromium.exe",
			filepath.Join(os.Getenv("ProgramFiles"), "ungoogled-chromium", "chrome.exe"),
			filepath.Join(os.Getenv("LOCALAPPDATA"), "ungoogled-chromium", "chrome.exe"),
			filepath.Join(os.Getenv("ProgramFiles"), "Chromium", "Application", "chrome.exe"),
			filepath.Join(os.Getenv("LOCALAPPDATA"), "Chromium", "Application", "chrome.exe"),
		},
		"chrome": {
			"chrome.exe",
			filepath.Join(os.Getenv("ProgramFiles"), "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(os.Getenv("ProgramFiles(x86)"), "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(os.Getenv("LOCALAPPDATA"), "Google", "Chrome", "Application", "chrome.exe"),
		},
		"msedge": {
			"msedge.exe",
			filepath.Join(os.Getenv("ProgramFiles(x86)"), "Microsoft", "Edge", "Application", "msedge.exe"),
			filepath.Join(os.Getenv("ProgramFiles"), "Microsoft", "Edge", "Application", "msedge.exe"),
			filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "Edge", "Application", "msedge.exe"),
		},
		"brave": {
			"brave.exe",
			filepath.Join(os.Getenv("ProgramFiles"), "BraveSoftware", "Brave-Browser", "Application", "brave.exe"),
			filepath.Join(os.Getenv("ProgramFiles(x86)"), "BraveSoftware", "Brave-Browser", "Application", "brave.exe"),
			filepath.Join(os.Getenv("LOCALAPPDATA"), "BraveSoftware", "Brave-Browser", "Application", "brave.exe"),
		},
		"firefox": {
			"firefox.exe",
			filepath.Join(os.Getenv("ProgramFiles"), "Mozilla Firefox", "firefox.exe"),
			filepath.Join(os.Getenv("ProgramFiles(x86)"), "Mozilla Firefox", "firefox.exe"),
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

		if strings.Contains(candidate, string(os.PathSeparator)) {
			if _, err := os.Stat(candidate); err == nil {
				return candidate, true
			}
			continue
		}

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
		args := []string{"-new-window", url}

		if width > 0 && height > 0 {
			args = append(args, fmt.Sprintf("-width=%d", width), fmt.Sprintf("-height=%d", height))
		}

		return args

	default:
		return []string{url}
	}
}

func openDefaultBrowser(url string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "darwin":
		return exec.Command("open", url).Start()
	default:
		return exec.Command("xdg-open", url).Start()
	}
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

const presenterHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Typst PDF Presenter</title>
<style>
:root { color-scheme: dark; }
* { box-sizing: border-box; }
html, body {
  margin: 0;
  width: 100%;
  height: 100%;
  overflow: hidden;
  background: #111;
  color: #eee;
  font: 16px/1.4 system-ui, Segoe UI, sans-serif;
}
header {
  height: 54px;
  display: flex;
  align-items: center;
  gap: 16px;
  padding: 0 16px;
  background: #1b1b1b;
  border-bottom: 1px solid #333;
  white-space: nowrap;
}
button {
  background: #2b2b2b;
  color: #eee;
  border: 1px solid #555;
  border-radius: 8px;
  padding: 7px 12px;
  cursor: pointer;
}
button:hover { background: #3a3a3a; }
main {
  height: calc(100vh - 55px);
  display: grid;
  grid-template-rows: minmax(0, 72%) minmax(0, 28%);
  gap: 12px;
  padding: 12px;
}
.previews {
  display: grid;
  gap: 12px;
  min-height: 0;
}
.panel {
  min-width: 0;
  min-height: 0;
  background: #181818;
  border: 1px solid #333;
  border-radius: 12px;
  overflow: hidden;
  display: flex;
  flex-direction: column;
}
.panel.current { border-color: #777; }
.panel h2 {
  flex: 0 0 auto;
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-size: 14px;
  font-weight: 600;
  color: #bbb;
  margin: 0;
  padding: 8px 10px;
  background: #202020;
  border-bottom: 1px solid #333;
}
.panel.current h2 { color: #fff; }
.page-label {
  color: #aaa;
  font-weight: 500;
  font-variant-numeric: tabular-nums;
}
.slidebox {
  position: relative;
  flex: 1 1 auto;
  min-width: 0;
  min-height: 0;
  overflow: hidden;
  background: #050505;
}
.slidebox iframe,
.slidebox img,
.no-more {
  position: absolute;
  inset: 0;
  display: none;
  width: 100%;
  height: 100%;
  border: 0;
  background: #050505;
  overflow: hidden;
}
.slidebox img { object-fit: contain; }
.slidebox .active-slide {
  display: block;
}
.no-more.active-slide {
  display: flex;
  align-items: center;
  justify-content: center;
  color: #aaa;
  font-size: 28px;
  font-weight: 700;
}
.notes-panel { min-height: 0; }
.notes {
  flex: 1 1 auto;
  padding: 12px 16px;
  overflow: auto;
  white-space: pre-wrap;
}
.spacer { flex: 1; }
#timer {
  font-weight: 700;
  font-variant-numeric: tabular-nums;
}
small { color: #999; }
</style>
</head>
<body>
<header>
<strong>Presenter Console</strong>
<span id="counter">Slide 1 / 1</span>
<span id="timer">00:00:00</span>
<button onclick="prev()">Previous</button>
<button onclick="next()">Next</button>
<button onclick="resetTimer()">Reset timer</button>
<button onclick="openAudience()">Open audience</button>
<button onclick="toggleFullscreen()">Fullscreen</button>
<span class="spacer"></span>
<small>Use arrows, Space, Home/End, F, R</small>
</header>

<main>
<section class="previews" id="previews">
  <div class="panel current">
    <h2><span>Current</span><span class="page-label" id="currentPageLabel">Page 1</span></h2>
    <div class="slidebox" id="current"></div>
  </div>

  <div class="panel">
    <h2><span>Next</span><span class="page-label" id="nextPageLabel">Page 2</span></h2>
    <div class="slidebox" id="nextslide"></div>
  </div>
</section>

<section class="panel notes-panel">
  <h2><span>Notes</span><span class="page-label" id="notesPageLabel">Page 1</span></h2>
  <div class="notes" id="notes">Loading…</div>
</section>
</main>

<script>
const params = new URLSearchParams(location.search);
const token = params.get('token') || '';

let cfg = null;
let index = 0;
let slideCount = 1;
let startedOffset = 0;
let lastElapsedMs = 0;
const slideCaches = {};

async function init() {
  cfg = await fetchJSON('/config?token=' + encodeURIComponent(token));
  slideCount = Math.max(1, cfg.slideCount || 1);

  document.getElementById('previews').style.gridTemplateColumns =
    'minmax(0, ' + cfg.options.presenterCurrentFr + 'fr) minmax(0, ' + cfg.options.presenterNextFr + 'fr)';

  document.getElementById('timer').style.fontSize = cfg.options.timerFontPx + 'px';
  document.getElementById('notes').style.fontSize = cfg.options.notesFontPx + 'px';

  initSlideBox('current');
  initSlideBox('nextslide');

  const st = await fetchJSON('/state?token=' + encodeURIComponent(token));
  applyState(st);

  connectEvents();
  setInterval(tickTimer, 250);
}

function initSlideBox(id) {
  slideCaches[id] = {
    root: document.getElementById(id),
    nodes: new Map()
  };
}

function connectEvents() {
  const ev = new EventSource('/events?token=' + encodeURIComponent(token));
  ev.onmessage = e => applyState(JSON.parse(e.data));
  ev.addEventListener('state', e => applyState(JSON.parse(e.data)));
  ev.addEventListener('timer', e => applyState(JSON.parse(e.data)));
}

async function fetchJSON(url, options) {
  const r = await fetch(url, options);
  if (!r.ok) throw new Error(await r.text());
  return await r.json();
}

async function applyState(st) {
  index = st.index || 0;
  slideCount = st.slides || slideCount;
  lastElapsedMs = st.elapsedMs || 0;
  startedOffset = Date.now() - lastElapsedMs;

  const currentPage = index + 1;
  const hasNext = index + 1 < slideCount;
  const nextIndex = index + 1;

  document.getElementById('counter').textContent = 'Slide ' + currentPage + ' / ' + slideCount;
  document.getElementById('currentPageLabel').textContent = 'Page ' + currentPage + ' / ' + slideCount;
  document.getElementById('nextPageLabel').textContent = hasNext ? 'Page ' + (nextIndex + 1) + ' / ' + slideCount : 'End';
  document.getElementById('notesPageLabel').textContent = 'Page ' + currentPage;

  showSlide('current', index);

  if (hasNext) {
    showSlide('nextslide', nextIndex);
  } else {
    showNoMore('nextslide');
  }

  const n = await fetchJSON('/notes/' + currentPage + '?token=' + encodeURIComponent(token));
  document.getElementById('notes').textContent = n.note;
}

function slideSrc(i) {
  if (cfg.mode === 'images') {
    return '/slide/' + i + '?token=' + encodeURIComponent(token);
  }

  const page = i + 1;

  return '/deck.pdf?token=' + encodeURIComponent(token) +
    '&viewPage=' + page +
    '#page=' + page +
    '&zoom=page-fit' +
    '&view=Fit' +
    '&toolbar=0' +
    '&navpanes=0' +
    '&scrollbar=0';
}

function ensureSlide(boxID, i) {
  if (i < 0 || i >= slideCount) {
    return null;
  }

  const cache = slideCaches[boxID];

  if (cache.nodes.has(i)) {
    return cache.nodes.get(i);
  }

  let node;

  if (cfg.mode === 'images') {
    node = document.createElement('img');
    node.alt = 'slide';
    node.decoding = 'async';
    node.loading = 'eager';
    node.src = slideSrc(i);
  } else {
    node = document.createElement('iframe');
    node.setAttribute('scrolling', 'no');
    node.setAttribute('loading', 'eager');
    node.src = slideSrc(i);
  }

  node.dataset.slideIndex = String(i);
  cache.root.appendChild(node);
  cache.nodes.set(i, node);

  return node;
}

function hideAll(boxID) {
  const cache = slideCaches[boxID];

  for (const child of cache.nodes.values()) {
    child.classList.remove('active-slide');
  }
}

function showSlide(boxID, i) {
  const cache = slideCaches[boxID];
  const noMore = cache.root.querySelector('.no-more');

  if (noMore) {
    noMore.classList.remove('active-slide');
  }

  const node = ensureSlide(boxID, i);

  hideAll(boxID);

  if (node) {
    node.classList.add('active-slide');
  }
}

function showNoMore(boxID) {
  const cache = slideCaches[boxID];

  hideAll(boxID);

  let node = cache.root.querySelector('.no-more');
  if (!node) {
    node = document.createElement('div');
    node.className = 'no-more';
    node.textContent = 'No more slides';
    cache.root.appendChild(node);
  }

  node.classList.add('active-slide');
}

async function goTo(i) {
  i = Math.max(0, Math.min(slideCount - 1, i));

  await fetchJSON('/api/goto?token=' + encodeURIComponent(token), {
    method: 'POST',
    headers: {'Content-Type': 'application/json'},
    body: JSON.stringify({index: i})
  });
}

function next() { goTo(index + 1); }
function prev() { goTo(index - 1); }

async function resetTimer() {
  await fetchJSON('/api/reset-timer?token=' + encodeURIComponent(token), {
    method: 'POST'
  });
}

function openAudience() {
  const features =
    'popup=yes,width=' + cfg.options.audienceWidth +
    ',height=' + cfg.options.audienceHeight +
    ',menubar=no,toolbar=no,location=no,status=no,scrollbars=no,resizable=yes';

  const w = window.open(
    '/audience?token=' + encodeURIComponent(token),
    'typst_pdf_presenter_audience',
    features
  );

  if (w) {
    w.focus();
  }
}

function toggleFullscreen() {
  if (!document.fullscreenElement) {
    document.documentElement.requestFullscreen();
  } else {
    document.exitFullscreen();
  }
}

function tickTimer() {
  const ms = Date.now() - startedOffset;
  document.getElementById('timer').textContent = formatTime(ms);
}

function formatTime(ms) {
  const total = Math.floor(ms / 1000);
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  const s = total % 60;

  return String(h).padStart(2, '0') + ':' +
         String(m).padStart(2, '0') + ':' +
         String(s).padStart(2, '0');
}

window.addEventListener('keydown', e => {
  if (['ArrowRight', 'ArrowDown', ' ', 'PageDown'].includes(e.key)) {
    e.preventDefault();
    next();
  }

  if (['ArrowLeft', 'ArrowUp', 'Backspace', 'PageUp'].includes(e.key)) {
    e.preventDefault();
    prev();
  }

  if (e.key === 'Home') {
    e.preventDefault();
    goTo(0);
  }

  if (e.key === 'End') {
    e.preventDefault();
    goTo(slideCount - 1);
  }

  if (e.key.toLowerCase() === 'f') {
    e.preventDefault();
    toggleFullscreen();
  }

  if (e.key.toLowerCase() === 'r') {
    e.preventDefault();
    resetTimer();
  }
});

init().catch(err => {
  document.body.textContent = err.stack || err.message;
});
</script>
</body>
</html>`

const audienceHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Audience</title>
<style>
* { box-sizing: border-box; }
html, body {
  margin: 0;
  width: 100%;
  height: 100%;
  overflow: hidden !important;
  background: #000;
  scrollbar-width: none;
}
body::-webkit-scrollbar,
html::-webkit-scrollbar {
  display: none;
}
#stage {
  position: fixed;
  inset: 0;
  width: 100vw;
  height: 100vh;
  overflow: hidden !important;
  background: #000;
}
#stage iframe,
#stage img {
  position: absolute;
  inset: 0;
  display: none;
  width: 100vw;
  height: 100vh;
  max-width: 100vw;
  max-height: 100vh;
  border: 0;
  background: #000;
  overflow: hidden !important;
}
#stage img {
  object-fit: contain;
}
#stage .active-slide {
  display: block;
}
.hint {
  position: fixed;
  right: 12px;
  bottom: 12px;
  color: #888;
  font: 12px system-ui;
  background: rgba(0, 0, 0, .5);
  padding: 6px 8px;
  border-radius: 6px;
}
</style>
</head>
<body>
<div id="stage"></div>
<div class="hint" id="hint">F = fullscreen</div>

<script>
const params = new URLSearchParams(location.search);
const token = params.get('token') || '';

let cfg = null;
let index = 0;
let slideCount = 1;
const slideCache = new Map();
const stage = document.getElementById('stage');

async function init() {
  cfg = await fetchJSON('/config?token=' + encodeURIComponent(token));
  slideCount = Math.max(1, cfg.slideCount || 1);

  if (cfg.options.hideAudienceHint) {
    document.getElementById('hint').style.display = 'none';
  }

  const st = await fetchJSON('/state?token=' + encodeURIComponent(token));
  applyState(st);

  connectEvents();

  if (cfg.options.audienceFullscreen) {
    setTimeout(requestFullscreenBestEffort, 300);
  }
}

function connectEvents() {
  const ev = new EventSource('/events?token=' + encodeURIComponent(token));
  ev.onmessage = e => applyState(JSON.parse(e.data));
  ev.addEventListener('state', e => applyState(JSON.parse(e.data)));
}

async function fetchJSON(url, options) {
  const r = await fetch(url, options);
  if (!r.ok) throw new Error(await r.text());
  return await r.json();
}

function applyState(st) {
  index = st.index || 0;
  slideCount = st.slides || slideCount;

  showSlide(index);
}

function slideSrc(i) {
  if (cfg.mode === 'images') {
    return '/slide/' + i + '?token=' + encodeURIComponent(token);
  }

  const page = i + 1;

  return '/deck.pdf?token=' + encodeURIComponent(token) +
    '&viewPage=' + page +
    '#page=' + page +
    '&zoom=page-fit' +
    '&view=Fit' +
    '&toolbar=0' +
    '&navpanes=0' +
    '&scrollbar=0';
}

function ensureSlide(i) {
  if (i < 0 || i >= slideCount) {
    return null;
  }

  if (slideCache.has(i)) {
    return slideCache.get(i);
  }

  let node;

  if (cfg.mode === 'images') {
    node = document.createElement('img');
    node.alt = 'slide';
    node.decoding = 'async';
    node.loading = 'eager';
    node.src = slideSrc(i);
  } else {
    node = document.createElement('iframe');
    node.setAttribute('scrolling', 'no');
    node.setAttribute('loading', 'eager');
    node.src = slideSrc(i);
  }

  node.dataset.slideIndex = String(i);
  stage.appendChild(node);
  slideCache.set(i, node);

  return node;
}

function showSlide(i) {
  const node = ensureSlide(i);

  for (const child of slideCache.values()) {
    child.classList.remove('active-slide');
  }

  if (node) {
    node.classList.add('active-slide');
  }
}

async function goTo(i) {
  i = Math.max(0, Math.min(slideCount - 1, i));

  await fetchJSON('/api/goto?token=' + encodeURIComponent(token), {
    method: 'POST',
    headers: {'Content-Type': 'application/json'},
    body: JSON.stringify({index: i})
  });
}

function next() { goTo(index + 1); }
function prev() { goTo(index - 1); }

function requestFullscreenBestEffort() {
  if (!document.fullscreenElement && document.documentElement.requestFullscreen) {
    document.documentElement.requestFullscreen().catch(() => {});
  }
}

function toggleFullscreen() {
  if (!document.fullscreenElement) {
    requestFullscreenBestEffort();
  } else {
    document.exitFullscreen();
  }
}

window.addEventListener('keydown', e => {
  if (['ArrowRight', 'ArrowDown', ' ', 'PageDown'].includes(e.key)) {
    e.preventDefault();
    next();
  }

  if (['ArrowLeft', 'ArrowUp', 'Backspace', 'PageUp'].includes(e.key)) {
    e.preventDefault();
    prev();
  }

  if (e.key === 'Home') {
    e.preventDefault();
    goTo(0);
  }

  if (e.key === 'End') {
    e.preventDefault();
    goTo(slideCount - 1);
  }

  if (e.key.toLowerCase() === 'f') {
    e.preventDefault();
    toggleFullscreen();
  }
});

window.addEventListener('resize', () => {
  showSlide(index);
});

init().catch(err => {
  document.body.textContent = err.stack || err.message;
});
</script>
</body>
</html>`
