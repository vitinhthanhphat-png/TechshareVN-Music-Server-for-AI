package ytdlp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/loghub"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/worker"
)

const (
	callTimeout      = 30 * time.Second
	pingTimeout      = 10 * time.Second
	resolveCacheTTL  = 30 * time.Minute
	relatedCacheTTL  = 1 * time.Hour
	scannerMaxBuffer = 16 * 1024 * 1024
)

// SearchItem represents a YouTube search or related video entry.
type SearchItem struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Channel  string `json:"channel"`
	Duration int    `json:"duration"`
	Thumb    string `json:"thumb"`
	Live     bool   `json:"live"`
}

// PingResult contains worker health and version details.
type PingResult struct {
	OK            bool   `json:"ok"`
	YtDlpVersion  string `json:"ytdlp_version"`
	JSRuntime     string `json:"js_runtime"`
	Deno          bool   `json:"deno"`
	POTPlugin     bool   `json:"pot_plugin"`
	CookiesExists bool   `json:"cookies_exists"`
}

// AudioResult contains a resolved audio stream URL and metadata.
type AudioResult struct {
	URL         string            `json:"url"`
	Title       string            `json:"title"`
	HTTPHeaders map[string]string `json:"http_headers"`
	Protocol    string            `json:"protocol,omitempty"`
	Ext         string            `json:"ext,omitempty"`
	FormatID    string            `json:"format_id,omitempty"`
	Duration    int               `json:"duration,omitempty"`
}

// VideoResult contains a resolved video stream (progressive, hls, or muxed audio+video).
type VideoResult struct {
	Mode        string            `json:"mode"`
	URL         string            `json:"url,omitempty"`
	VideoURL    string            `json:"video_url,omitempty"`
	AudioURL    string            `json:"audio_url,omitempty"`
	Title       string            `json:"title"`
	HTTPHeaders map[string]string `json:"http_headers"`
	Protocol    string            `json:"protocol,omitempty"`
	FormatID    string            `json:"format_id,omitempty"`
	Duration    int               `json:"duration,omitempty"`
}

// CookieTestResult describes the outcome of testing cookies.txt against YouTube.
type CookieTestResult struct {
	OK          bool   `json:"ok"`
	Title       string `json:"title"`
	CookiesUsed bool   `json:"cookies_used"`
	Error       string `json:"error"`
}

// FormatOption describes one downloadable format tier returned by inspect_formats.
type FormatOption struct {
	Quality   string `json:"quality"`
	Label     string `json:"label"`
	Target    string `json:"target"`
	Supported bool   `json:"supported"`
	Height    int    `json:"height"`
	VCodec    string `json:"vcodec"`
	EstBytes  int64  `json:"est_bytes"`
}

// InspectResult holds format inspection or playlist discovery output for a URL.
type InspectResult struct {
	IsPlaylist    bool           `json:"is_playlist"`
	HasPlaylist   bool           `json:"has_playlist"`
	PlaylistURL   string         `json:"playlist_url,omitempty"`
	PlaylistTitle string         `json:"playlist_title,omitempty"`
	ID            string         `json:"id,omitempty"`
	URL           string         `json:"url,omitempty"`
	Title         string         `json:"title,omitempty"`
	Channel       string         `json:"channel,omitempty"`
	Duration      int            `json:"duration,omitempty"`
	Thumb         string         `json:"thumb,omitempty"`
	Formats       []FormatOption `json:"formats"`
	Items         []SearchItem   `json:"items,omitempty"`
}

// PlaylistExtractResult holds flat playlist entries from YouTube.
type PlaylistExtractResult struct {
	Title string       `json:"title"`
	Count int          `json:"count"`
	Items []SearchItem `json:"items"`
}

type rpcResponse struct {
	ReqID string          `json:"req_id"`
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data"`
	Error string          `json:"error"`
}

type cacheEntry[T any] struct {
	value   T
	expires time.Time
}

// Manager supervises the persistent Python yt-dlp JSON-line RPC worker and caches results.
type Manager struct {
	dataDir     string
	runtimeDir  string
	ytdlpDir    string
	cookiesPath string
	scriptPath  string
	log         *loghub.Hub

	procMu    sync.Mutex
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	writeMu   sync.Mutex
	pythonBin string
	closed    bool

	pendingMu sync.Mutex
	pending   map[string]chan rpcResponse
	reqSeq    atomic.Uint64

	metaMu       sync.RWMutex
	ytdlpVersion string
	denoOK       bool
	jsRuntime    string

	audioCacheMu   sync.RWMutex
	audioCache     map[string]cacheEntry[AudioResult]
	videoCacheMu   sync.RWMutex
	videoCache     map[string]cacheEntry[VideoResult]
	relatedCacheMu sync.RWMutex
	relatedCache   map[string]cacheEntry[[]SearchItem]

	stopCh chan struct{}
}

// NewManager creates a Manager and writes the embedded Python worker script to runtime/.
func NewManager(dataDir, runtimeDir, ytdlpDir, cookiesPath string, log *loghub.Hub) (*Manager, error) {
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		return nil, fmt.Errorf("create runtime dir: %w", err)
	}
	scriptPath := filepath.Join(runtimeDir, "ytdlp_worker.py")
	if err := os.WriteFile(scriptPath, worker.WorkerScript, 0o644); err != nil {
		return nil, fmt.Errorf("write worker script: %w", err)
	}

	m := &Manager{
		dataDir:      dataDir,
		runtimeDir:   runtimeDir,
		ytdlpDir:     ytdlpDir,
		cookiesPath:  cookiesPath,
		scriptPath:   scriptPath,
		log:          log,
		pending:      make(map[string]chan rpcResponse),
		audioCache:   make(map[string]cacheEntry[AudioResult]),
		videoCache:   make(map[string]cacheEntry[VideoResult]),
		relatedCache: make(map[string]cacheEntry[[]SearchItem]),
		stopCh:       make(chan struct{}),
	}
	m.pythonBin = m.detectPython()
	return m, nil
}

// Start launches the worker process and starts a background watchdog for auto-restart.
func (m *Manager) Start() error {
	if err := m.startProcess(); err != nil {
		return err
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), pingTimeout)
		defer cancel()
		if ping, err := m.Ping(ctx); err == nil {
			m.log.Info("yt-dlp worker ready (version=%s, js=%s, pot_plugin=%v, cookies=%v)",
				ping.YtDlpVersion, ping.JSRuntime, ping.POTPlugin, ping.CookiesExists)
		} else {
			m.log.Warn("yt-dlp initial ping failed: %v", err)
		}
	}()
	return nil
}

// Close shuts down the persistent worker process permanently.
func (m *Manager) Close() {
	m.procMu.Lock()
	if m.closed {
		m.procMu.Unlock()
		return
	}
	m.closed = true
	close(m.stopCh)
	cmd := m.cmd
	stdin := m.stdin
	m.cmd = nil
	m.stdin = nil
	m.procMu.Unlock()

	if stdin != nil {
		_ = stdin.Close()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	m.failAllPending(errors.New("yt-dlp worker closed"))
}

// Restart hot-reloads the yt-dlp worker process (e.g. after upgrading yt-dlp)
// without affecting active ffmpeg streaming subprocesses.
func (m *Manager) Restart() error {
	m.procMu.Lock()
	oldCmd := m.cmd
	oldStdin := m.stdin
	m.cmd = nil
	m.stdin = nil
	m.procMu.Unlock()

	if oldStdin != nil {
		_ = oldStdin.Close()
	}
	if oldCmd != nil && oldCmd.Process != nil {
		_ = oldCmd.Process.Kill()
	}
	m.failAllPending(errors.New("yt-dlp worker restarting"))

	if err := m.startProcess(); err != nil {
		return err
	}
	m.ClearResolveCaches()

	ctx, cancel := context.WithTimeout(context.Background(), pingTimeout)
	defer cancel()
	ping, err := m.Ping(ctx)
	if err != nil {
		return fmt.Errorf("ping restarted worker: %w", err)
	}
	m.log.Info("yt-dlp worker restarted (version=%s, js=%s)", ping.YtDlpVersion, ping.JSRuntime)
	return nil
}

// ClearResolveCaches flushes cached audio and video stream URLs.
func (m *Manager) ClearResolveCaches() {
	m.audioCacheMu.Lock()
	m.audioCache = make(map[string]cacheEntry[AudioResult])
	m.audioCacheMu.Unlock()

	m.videoCacheMu.Lock()
	m.videoCache = make(map[string]cacheEntry[VideoResult])
	m.videoCacheMu.Unlock()
}

// Invalidate removes matching entries from audio/video/related caches.
func (m *Manager) Invalidate(key string) {
	m.audioCacheMu.Lock()
	delete(m.audioCache, key)
	m.audioCacheMu.Unlock()

	m.videoCacheMu.Lock()
	delete(m.videoCache, key)
	m.videoCacheMu.Unlock()

	m.relatedCacheMu.Lock()
	delete(m.relatedCache, key)
	m.relatedCacheMu.Unlock()
}

// Version returns the last reported yt-dlp version.
func (m *Manager) Version() string {
	m.metaMu.RLock()
	defer m.metaMu.RUnlock()
	return m.ytdlpVersion
}

// HasDeno reports whether deno was detected by the worker.
func (m *Manager) HasDeno() bool {
	m.metaMu.RLock()
	defer m.metaMu.RUnlock()
	return m.denoOK
}

// PythonBin returns the selected Python executable path.
func (m *Manager) PythonBin() string {
	m.procMu.Lock()
	defer m.procMu.Unlock()
	return m.pythonBin
}

// CookiesPath returns the configured cookies.txt path.
func (m *Manager) CookiesPath() string {
	return m.cookiesPath
}

// XDGConfigHome returns the persistent XDG config root where updated yt-dlp plugins live.
func (m *Manager) XDGConfigHome() string {
	return filepath.Join(m.ytdlpDir, "xdg")
}

// Ping checks worker liveness and refreshes version metadata.
func (m *Manager) Ping(ctx context.Context) (PingResult, error) {
	ctx, cancel := withDefaultTimeout(ctx, pingTimeout)
	defer cancel()
	var res PingResult
	if err := m.call(ctx, map[string]any{"action": "ping"}, &res); err != nil {
		return PingResult{}, err
	}
	m.metaMu.Lock()
	if res.YtDlpVersion != "" {
		m.ytdlpVersion = res.YtDlpVersion
	}
	m.denoOK = res.Deno
	m.jsRuntime = res.JSRuntime
	m.metaMu.Unlock()
	return res, nil
}

// Search queries YouTube via the persistent worker.
func (m *Manager) Search(ctx context.Context, query string, n int) ([]SearchItem, error) {
	ctx, cancel := withDefaultTimeout(ctx, callTimeout)
	defer cancel()
	var res []SearchItem
	if err := m.call(ctx, map[string]any{
		"action": "search",
		"q":      query,
		"n":      n,
	}, &res); err != nil {
		return nil, err
	}
	if res == nil {
		res = []SearchItem{}
	}
	return res, nil
}

// Related returns YouTube Mix related items for vid, cached for 1 hour.
func (m *Manager) Related(ctx context.Context, vid string, n int) ([]SearchItem, error) {
	now := time.Now()
	m.relatedCacheMu.RLock()
	if entry, ok := m.relatedCache[vid]; ok && now.Before(entry.expires) {
		items := entry.value
		m.relatedCacheMu.RUnlock()
		if len(items) > n {
			return append([]SearchItem(nil), items[:n]...), nil
		}
		return append([]SearchItem(nil), items...), nil
	}
	m.relatedCacheMu.RUnlock()

	ctx, cancel := withDefaultTimeout(ctx, callTimeout)
	defer cancel()
	var res []SearchItem
	if err := m.call(ctx, map[string]any{
		"action": "related",
		"id":     vid,
		"n":      50,
	}, &res); err != nil {
		return nil, err
	}
	if res == nil {
		res = []SearchItem{}
	}

	m.relatedCacheMu.Lock()
	m.relatedCache[vid] = cacheEntry[[]SearchItem]{value: res, expires: time.Now().Add(relatedCacheTTL)}
	m.relatedCacheMu.Unlock()

	if len(res) > n {
		return append([]SearchItem(nil), res[:n]...), nil
	}
	return append([]SearchItem(nil), res...), nil
}

// ResolveAudio resolves a direct audio stream URL (cached 30 min).
func (m *Manager) ResolveAudio(ctx context.Context, vid, rawURL string) (AudioResult, error) {
	return m.ResolveAudioWithFallback(ctx, vid, rawURL, false)
}

// ResolveAudioWithFallback resolves an audio stream URL, optionally using fallback YouTube clients (bypassing cache).
func (m *Manager) ResolveAudioWithFallback(ctx context.Context, vid, rawURL string, fallbackClient bool) (AudioResult, error) {
	cacheKey := vid
	if cacheKey == "" {
		cacheKey = rawURL
	}
	if !fallbackClient {
		now := time.Now()
		m.audioCacheMu.RLock()
		if entry, ok := m.audioCache[cacheKey]; ok && now.Before(entry.expires) {
			m.audioCacheMu.RUnlock()
			return entry.value, nil
		}
		m.audioCacheMu.RUnlock()
	}

	ctx, cancel := withDefaultTimeout(ctx, callTimeout)
	defer cancel()
	payload := map[string]any{
		"action": "resolve_audio",
		"id":     vid,
		"url":    rawURL,
	}
	if fallbackClient {
		payload["fallback_client"] = true
	}
	var res AudioResult
	if err := m.call(ctx, payload, &res); err != nil {
		return AudioResult{}, err
	}
	m.audioCacheMu.Lock()
	m.audioCache[cacheKey] = cacheEntry[AudioResult]{value: res, expires: time.Now().Add(resolveCacheTTL)}
	m.audioCacheMu.Unlock()
	return res, nil
}

// ResolveVideo resolves a YouTube video stream URL for quality in 360/480/720 (cached 30 min).
func (m *Manager) ResolveVideo(ctx context.Context, vid, quality string) (VideoResult, error) {
	return m.ResolveVideoWithFallback(ctx, vid, quality, false)
}

// ResolveVideoWithFallback resolves a YouTube video stream URL, optionally using fallback YouTube clients (bypassing cache).
func (m *Manager) ResolveVideoWithFallback(ctx context.Context, vid, quality string, fallbackClient bool) (VideoResult, error) {
	cacheKey := vid + ":" + quality
	if !fallbackClient {
		now := time.Now()
		m.videoCacheMu.RLock()
		if entry, ok := m.videoCache[cacheKey]; ok && now.Before(entry.expires) {
			m.videoCacheMu.RUnlock()
			return entry.value, nil
		}
		m.videoCacheMu.RUnlock()
	}

	ctx, cancel := withDefaultTimeout(ctx, callTimeout)
	defer cancel()
	payload := map[string]any{
		"action": "resolve_video",
		"id":     vid,
		"q":      quality,
	}
	if fallbackClient {
		payload["fallback_client"] = true
	}
	var res VideoResult
	if err := m.call(ctx, payload, &res); err != nil {
		return VideoResult{}, err
	}
	m.videoCacheMu.Lock()
	m.videoCache[cacheKey] = cacheEntry[VideoResult]{value: res, expires: time.Now().Add(resolveCacheTTL)}
	m.videoCacheMu.Unlock()
	return res, nil
}

// TestCookies tests cookies.txt against YouTube using the worker.
func (m *Manager) TestCookies(ctx context.Context) (CookieTestResult, error) {
	ctx, cancel := withDefaultTimeout(ctx, callTimeout)
	defer cancel()
	var res CookieTestResult
	if err := m.call(ctx, map[string]any{"action": "test_cookies"}, &res); err != nil {
		return CookieTestResult{}, err
	}
	return res, nil
}

// InspectFormats inspects downloadable quality tiers (or playlist entries) for a YouTube URL/ID.
func (m *Manager) InspectFormats(ctx context.Context, rawURL string) (InspectResult, error) {
	ctx, cancel := withDefaultTimeout(ctx, 45*time.Second)
	defer cancel()
	var res InspectResult
	if err := m.call(ctx, map[string]any{
		"action": "inspect_formats",
		"url":    rawURL,
	}, &res); err != nil {
		return InspectResult{}, err
	}
	if res.Formats == nil {
		res.Formats = []FormatOption{}
	}
	return res, nil
}

// ExtractPlaylist returns flat entries of a YouTube playlist URL.
func (m *Manager) ExtractPlaylist(ctx context.Context, rawURL string, limit int) (PlaylistExtractResult, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	ctx, cancel := withDefaultTimeout(ctx, 45*time.Second)
	defer cancel()
	var res PlaylistExtractResult
	if err := m.call(ctx, map[string]any{
		"action": "extract_playlist",
		"url":    rawURL,
		"limit":  limit,
	}, &res); err != nil {
		return PlaylistExtractResult{}, err
	}
	if res.Items == nil {
		res.Items = []SearchItem{}
	}
	return res, nil
}

func (m *Manager) detectPython() string {
	candidates := []string{
		filepath.Join(m.ytdlpDir, ".venv", "bin", "python3"),
		filepath.Join(m.ytdlpDir, ".venv", "bin", "python"),
		filepath.Join(m.ytdlpDir, ".venv", "Scripts", "python.exe"),
	}
	for _, p := range candidates {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	if p, err := exec.LookPath("python3"); err == nil {
		return p
	}
	if p, err := exec.LookPath("python"); err == nil {
		return p
	}
	return "python3"
}

func (m *Manager) startProcess() error {
	m.procMu.Lock()
	defer m.procMu.Unlock()
	if m.closed {
		return errors.New("yt-dlp manager is closed")
	}
	if m.cmd != nil {
		return nil
	}
	m.pythonBin = m.detectPython()
	cmd := exec.Command(m.pythonBin, "-u", m.scriptPath, "--cookies", m.cookiesPath)
	cmd.Env = append(os.Environ(), "COOKIES_FILE="+m.cookiesPath, "XDG_CONFIG_HOME="+m.XDGConfigHome(), "PYTHONUNBUFFERED=1")

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("worker stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return fmt.Errorf("worker stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return fmt.Errorf("worker stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return fmt.Errorf("start yt-dlp worker (%s): %w", m.pythonBin, err)
	}

	m.cmd = cmd
	m.stdin = stdin

	go m.readStderr(stderr)
	go m.readStdout(cmd, stdout)
	return nil
}

func (m *Manager) readStderr(r io.Reader) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if line != "" {
			m.log.Warn("yt-dlp worker: %s", line)
		}
	}
}

func (m *Manager) readStdout(cmd *exec.Cmd, r io.Reader) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), scannerMaxBuffer)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var resp rpcResponse
		if err := json.Unmarshal(line, &resp); err != nil {
			m.log.Warn("yt-dlp worker invalid JSON: %v", err)
			continue
		}
		if resp.ReqID == "" {
			continue
		}
		m.pendingMu.Lock()
		ch, ok := m.pending[resp.ReqID]
		if ok {
			delete(m.pending, resp.ReqID)
		}
		m.pendingMu.Unlock()
		if ok {
			ch <- resp
		}
	}

	waitErr := cmd.Wait()

	m.procMu.Lock()
	isCurrent := m.cmd == cmd
	closed := m.closed
	if isCurrent {
		m.cmd = nil
		if m.stdin != nil {
			_ = m.stdin.Close()
			m.stdin = nil
		}
	}
	m.procMu.Unlock()

	if isCurrent {
		m.failAllPending(errors.New("yt-dlp worker exited"))
		if !closed {
			m.log.Warn("yt-dlp worker exited (%v), scheduling restart", waitErr)
			go m.restartWithBackoff()
		}
	}
}

func (m *Manager) restartWithBackoff() {
	delay := 1 * time.Second
	for {
		select {
		case <-m.stopCh:
			return
		case <-time.After(delay):
		}
		if err := m.startProcess(); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), pingTimeout)
			_, pingErr := m.Ping(ctx)
			cancel()
			if pingErr == nil {
				m.log.Info("yt-dlp worker recovered (version=%s)", m.Version())
				return
			}
			m.log.Warn("yt-dlp worker restarted but ping failed: %v", pingErr)
			return
		} else {
			m.log.Error("yt-dlp worker restart failed: %v", err)
		}
		delay *= 2
		if delay > 10*time.Second {
			delay = 10 * time.Second
		}
	}
}

func (m *Manager) call(ctx context.Context, payload map[string]any, out any) error {
	if err := m.startProcess(); err != nil {
		return err
	}

	reqID := strconv.FormatUint(m.reqSeq.Add(1), 10)
	payload["req_id"] = reqID
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')

	ch := make(chan rpcResponse, 1)
	m.pendingMu.Lock()
	m.pending[reqID] = ch
	m.pendingMu.Unlock()

	defer func() {
		m.pendingMu.Lock()
		delete(m.pending, reqID)
		m.pendingMu.Unlock()
	}()

	m.procMu.Lock()
	stdin := m.stdin
	m.procMu.Unlock()
	if stdin == nil {
		return errors.New("yt-dlp worker stdin unavailable")
	}

	m.writeMu.Lock()
	_, writeErr := stdin.Write(encoded)
	m.writeMu.Unlock()
	if writeErr != nil {
		return fmt.Errorf("write to yt-dlp worker: %w", writeErr)
	}

	select {
	case resp := <-ch:
		if !resp.OK {
			if resp.Error == "" {
				return errors.New("yt-dlp worker returned error")
			}
			return errors.New(resp.Error)
		}
		if out != nil && len(resp.Data) > 0 {
			if err := json.Unmarshal(resp.Data, out); err != nil {
				return fmt.Errorf("decode yt-dlp response: %w", err)
			}
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("yt-dlp call timed out: %w", ctx.Err())
	}
}

func (m *Manager) failAllPending(err error) {
	m.pendingMu.Lock()
	pending := m.pending
	m.pending = make(map[string]chan rpcResponse)
	m.pendingMu.Unlock()

	msg := err.Error()
	for _, ch := range pending {
		ch <- rpcResponse{OK: false, Error: msg}
	}
}

func withDefaultTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, d)
}
