package main

import (
	"context"
	"crypto/rand"
	_ "embed"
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
	"os/signal"
	"path/filepath"
	"runtime"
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

	if options.OpenPresenter {
		_ = openBrowserWindow(presenterURL, options.Browser, false, options.PresenterWidth, options.PresenterHeight)
	}

	if options.OpenAudience {
		time.Sleep(500 * time.Millisecond)
		_ = openBrowserWindow(audienceURL, options.Browser, options.AudienceFullscreen, options.AudienceWidth, options.AudienceHeight)
	}

	// Create HTTP Server with hardened timeouts
	server := &http.Server{
		Handler:      mux,
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 10 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	// Run server in a goroutine
	go func() {
		if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Fatal HTTP Server Error: %v", err)
		}
	}()

	// Graceful shutdown listener
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	fmt.Println("\nShutting down presenter server gracefully...")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := server.Shutdown(ctx); err != nil {
		log.Fatalf("Server forced to shutdown: %v", err)
	}
	fmt.Println("Shutdown complete.")
}

func LoadDeck(pdfPath, notesPath, imageDir, mode string) (*Deck, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "pdf"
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
	mux.HandleFunc("/api/timer", requireToken(state, timerHandler(state)))
	mux.HandleFunc("/api/reset-view", requireToken(state, resetViewHandler(state)))
	mux.HandleFunc("/deck.pdf", requireToken(state, pdfHandler(state)))
	mux.HandleFunc("/slide/", requireToken(state, slideImageHandler(state)))
}

func requireToken(state *ServerState, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != state.Token {
			http.Error(w, "Forbidden: Invalid or missing session token", http.StatusForbidden)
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
			http.Error(w, "Bad Request: Invalid slide index", http.StatusBadRequest)
			return
		}
		state.mu.RLock()
		note := state.Deck.Notes[n]
		state.mu.RUnlock()
		if strings.TrimSpace(note) == "" {
			note = "No notes available for this slide."
		}
		writeJSON(w, map[string]string{"note": note})
	}
}

func gotoHandler(state *ServerState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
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
		if r.Method != http.MethodPost {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		state.GoTo(0)
		writeJSON(w, map[string]string{"status": "ok"})
	}
}

func timerHandler(state *ServerState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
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
		case "stop":
			state.Timer.Running = false
			state.Timer.Accumulated = 0
		}
		state.mu.Unlock()

		state.Broadcast("timer")
		writeJSON(w, map[string]string{"status": "ok"})
	}
}

func eventsHandler(state *ServerState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")

		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "Internal Server Error: Streaming unsupported", http.StatusInternalServerError)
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
		s := strings.TrimPrefix(r.URL.Path, "/slide/")
		n, err := strconv.Atoi(s)

		state.mu.RLock()
		imagesLen := len(state.Deck.ImageFiles)
		state.mu.RUnlock()

		if err != nil || n < 0 || n >= imagesLen {
			http.NotFound(w, r)
			return
		}

		state.mu.RLock()
		path := state.Deck.ImageFiles[n]
		state.mu.RUnlock()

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

func renderHTML(w http.ResponseWriter, source string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	t, err := template.New("page").Parse(source)
	if err != nil {
		http.Error(w, "Internal Server Error: Template parse failure", http.StatusInternalServerError)
		log.Printf("Template parse error: %v", err)
		return
	}
	if err := t.Execute(w, nil); err != nil {
		log.Printf("Template execution error: %v", err)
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
