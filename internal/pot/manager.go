package pot

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/loghub"
)

const (
	// DefaultDir is the bundled bgutil PO Token server directory inside the Docker image.
	DefaultDir = "/opt/bgutil-pot"
	// DefaultHost is strictly loopback so the unauthenticated token server is never exposed.
	DefaultHost = "127.0.0.1"
	// DefaultPort matches bgutil-ytdlp-pot-provider's default HTTP server port.
	DefaultPort = 4416
)

// Manager supervises the local bgutil Deno PO Token HTTP server bound strictly to 127.0.0.1:4416.
type Manager struct {
	dataDir string
	seedDir string
	dir     string
	denoBin string
	host    string
	port    int
	pingURL string
	log     *loghub.Hub
	httpCli *http.Client

	mu         sync.Mutex
	cmd        *exec.Cmd
	loopCancel context.CancelFunc
	loopDone   chan struct{}
	closed     bool
	ready      bool
	version    string
}

// NewManager creates a PO Token server Manager that prefers persistent dataDir
// unless seedDir contains a strictly newer version.
func NewManager(dataDir, seedDir string, log *loghub.Hub) *Manager {
	if strings.TrimSpace(seedDir) == "" {
		seedDir = DefaultDir
	}
	activeDir := chooseActiveDir(dataDir, seedDir)
	denoBin, _ := exec.LookPath("deno")
	if denoBin == "" {
		if fi, err := os.Stat("/usr/local/bin/deno"); err == nil && !fi.IsDir() {
			denoBin = "/usr/local/bin/deno"
		}
	}
	return &Manager{
		dataDir: dataDir,
		seedDir: seedDir,
		dir:     activeDir,
		denoBin: denoBin,
		host:    DefaultHost,
		port:    DefaultPort,
		pingURL: fmt.Sprintf("http://%s:%d/ping", DefaultHost, DefaultPort),
		log:     log,
		httpCli: &http.Client{Timeout: 2 * time.Second},
		version: ReadPackageVersion(activeDir),
	}
}

func chooseActiveDir(dataDir, seedDir string) string {
	hasData := hasMainTS(dataDir)
	hasSeed := hasMainTS(seedDir)
	if hasData && hasSeed {
		dv := ReadPackageVersion(dataDir)
		sv := ReadPackageVersion(seedDir)
		if sv != "" && (dv == "" || compareSimpleVer(sv, dv) > 0) {
			return seedDir
		}
		return dataDir
	}
	if hasData {
		return dataDir
	}
	return seedDir
}

func hasMainTS(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	fi, err := os.Stat(filepath.Join(dir, "src", "main.ts"))
	return err == nil && !fi.IsDir()
}

// ReadPackageVersion reads the "version" field from <dir>/package.json.
func ReadPackageVersion(dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return ""
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil {
		return ""
	}
	return strings.TrimSpace(pkg.Version)
}

func compareSimpleVer(a, b string) int {
	pa := parseVerParts(a)
	pb := parseVerParts(b)
	maxLen := len(pa)
	if len(pb) > maxLen {
		maxLen = len(pb)
	}
	for i := 0; i < maxLen; i++ {
		var va, vb int
		if i < len(pa) {
			va = pa[i]
		}
		if i < len(pb) {
			vb = pb[i]
		}
		if va < vb {
			return -1
		}
		if va > vb {
			return 1
		}
	}
	return 0
}

func parseVerParts(v string) []int {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "v")
	v = strings.TrimPrefix(v, "V")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	if v == "" {
		return nil
	}
	segs := strings.Split(v, ".")
	out := make([]int, 0, len(segs))
	for _, s := range segs {
		n, err := strconv.Atoi(s)
		if err != nil {
			n = 0
		}
		out = append(out, n)
	}
	return out
}

// DenoBin returns the detected deno executable path.
func (m *Manager) DenoBin() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.denoBin
}

// Dir returns the currently active bgutil server directory.
func (m *Manager) Dir() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dir
}

// DataDir returns the persistent data directory path for updated bgutil server files.
func (m *Manager) DataDir() string {
	return m.dataDir
}

// SeedDir returns the bundled Docker image bgutil directory path.
func (m *Manager) SeedDir() string {
	return m.seedDir
}

// Available reports whether deno and the active bgutil server entrypoint exist.
func (m *Manager) Available() bool {
	m.mu.Lock()
	deno := m.denoBin
	dir := m.dir
	m.mu.Unlock()
	if deno == "" {
		return false
	}
	return hasMainTS(dir)
}

// Start launches the supervised PO Token server in the background if installed.
func (m *Manager) Start() error {
	if !m.Available() {
		if m.log != nil {
			m.log.Info("bgutil PO Token server not installed (skipping; update Docker image to v1.1.1+ to enable)")
		}
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.loopDone != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	m.loopCancel = cancel
	m.loopDone = done
	go m.runLoop(ctx, done)
	return nil
}

// StopForSwap stops the running PO Token server and waits for exit so port 4416 is freed.
func (m *Manager) StopForSwap() {
	m.mu.Lock()
	cancel := m.loopCancel
	done := m.loopDone
	cmd := m.cmd
	m.loopCancel = nil
	m.loopDone = nil
	m.cmd = nil
	m.ready = false
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}
}

// RestartWithDir switches the active directory, starts the server, and waits up to 15s for /ping.
func (m *Manager) RestartWithDir(newDir string) (string, error) {
	m.StopForSwap()
	if !hasMainTS(newDir) {
		return "", fmt.Errorf("missing src/main.ts in %s", newDir)
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return "", fmt.Errorf("pot manager is closed")
	}
	m.dir = newDir
	m.version = ReadPackageVersion(newDir)
	m.ready = false
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	m.loopCancel = cancel
	m.loopDone = done
	m.mu.Unlock()

	go m.runLoop(ctx, done)

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-done:
			return "", fmt.Errorf("bgutil-pot exited before passing health check")
		default:
		}
		if ver, ok := m.probePing(); ok {
			return ver, nil
		}
		time.Sleep(300 * time.Millisecond)
	}
	return "", fmt.Errorf("bgutil-pot health check timed out on %s", m.pingURL)
}

// Close permanently stops the PO Token server subprocess.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	m.mu.Unlock()
	m.StopForSwap()
}

// Ready reports whether the local PO Token server is responding to /ping.
func (m *Manager) Ready() bool {
	m.mu.Lock()
	ready := m.ready
	m.mu.Unlock()
	if ready {
		return true
	}
	if !m.Available() {
		return false
	}
	_, ok := m.probePing()
	return ok
}

// Version returns the last reported bgutil PO Token server version.
func (m *Manager) Version() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.version
}

type pingResp struct {
	Version string `json:"version"`
}

func (m *Manager) probePing() (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.pingURL, nil)
	if err != nil {
		return "", false
	}
	resp, err := m.httpCli.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", false
	}
	var pr pingResp
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&pr)

	m.mu.Lock()
	m.ready = true
	if pr.Version != "" {
		m.version = pr.Version
	}
	ver := m.version
	m.mu.Unlock()
	return ver, true
}

func (m *Manager) runLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	backoff := 2 * time.Second

	for {
		if ctx.Err() != nil {
			return
		}
		m.mu.Lock()
		dir := m.dir
		denoBin := m.denoBin
		if m.closed {
			m.mu.Unlock()
			return
		}
		m.mu.Unlock()

		mainTS := filepath.Join(dir, "src", "main.ts")
		nodeModules := filepath.Join(dir, "node_modules")
		denoCacheDir := filepath.Join(dir, ".cache", "deno")

		args := []string{
			"run", "--allow-env", "--allow-net",
			"--allow-ffi=" + nodeModules,
			"--allow-read=" + dir,
			mainTS,
			"--host", m.host,
			"--port", strconv.Itoa(m.port),
		}
		cmd := exec.CommandContext(ctx, denoBin, args...)
		cmd.Dir = dir
		cmd.Env = buildEnv(os.Environ(), map[string]string{
			"DENO_DIR":             denoCacheDir,
			"DENO_NO_PROMPT":       "1",
			"DENO_NO_UPDATE_CHECK": "1",
		})

		stdout, outErr := cmd.StdoutPipe()
		stderr, errErr := cmd.StderrPipe()
		if outErr != nil || errErr != nil {
			if stdout != nil {
				_ = stdout.Close()
			}
			if stderr != nil {
				_ = stderr.Close()
			}
			if m.log != nil {
				m.log.Warn("bgutil-pot pipe error: out=%v err=%v", outErr, errErr)
			}
			if !sleepOrCtx(ctx, backoff) {
				return
			}
			backoff = nextBackoff(backoff)
			continue
		}

		startedAt := time.Now()
		if err := cmd.Start(); err != nil {
			_ = stdout.Close()
			_ = stderr.Close()
			if m.log != nil {
				m.log.Warn("bgutil-pot failed to start: %v", err)
			}
			if !sleepOrCtx(ctx, backoff) {
				return
			}
			backoff = nextBackoff(backoff)
			continue
		}

		m.mu.Lock()
		if m.closed || ctx.Err() != nil {
			m.mu.Unlock()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return
		}
		m.cmd = cmd
		m.ready = false
		m.mu.Unlock()

		go m.scanLogs(stdout, false)
		go m.scanLogs(stderr, true)

		probeStop := make(chan struct{})
		go m.waitUntilReady(ctx, probeStop)

		waitErr := cmd.Wait()
		close(probeStop)

		m.mu.Lock()
		if m.cmd == cmd {
			m.cmd = nil
		}
		m.ready = false
		wasClosed := m.closed
		m.mu.Unlock()

		if wasClosed || ctx.Err() != nil {
			return
		}
		if time.Since(startedAt) > 30*time.Second {
			backoff = 2 * time.Second
		}
		if m.log != nil {
			m.log.Warn("bgutil-pot exited (%v), restarting in %s", waitErr, backoff)
		}
		if !sleepOrCtx(ctx, backoff) {
			return
		}
		backoff = nextBackoff(backoff)
	}
}

func (m *Manager) waitUntilReady(ctx context.Context, done <-chan struct{}) {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-done:
			return
		case <-ctx.Done():
			return
		default:
		}
		if ver, ok := m.probePing(); ok {
			if m.log != nil {
				m.log.Info("bgutil PO Token server ready (http://%s:%d, v%s)", m.host, m.port, ver)
			}
			go m.warmUp()
			return
		}
		select {
		case <-done:
			return
		case <-ctx.Done():
			return
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func (m *Manager) warmUp() {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	url := fmt.Sprintf("http://%s:%d/get_pot", m.host, m.port)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader("{}"))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	cli := &http.Client{Timeout: 15 * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	_ = resp.Body.Close()
}

func (m *Manager) scanLogs(r io.Reader, isErr bool) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 16*1024), 256*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || m.log == nil {
			continue
		}
		if isErr {
			m.log.Warn("bgutil-pot: %s", line)
			continue
		}
		if strings.Contains(line, "Started POT server") ||
			strings.Contains(line, "poToken:") ||
			strings.Contains(line, "Generated IntegrityToken:") ||
			strings.Contains(line, "Generating POT for") ||
			strings.Contains(line, "Using challenge from") {
			continue
		}
		m.log.Info("bgutil-pot: %s", line)
	}
}

func sleepOrCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func nextBackoff(cur time.Duration) time.Duration {
	cur *= 2
	if cur > 15*time.Second {
		return 15 * time.Second
	}
	return cur
}

func buildEnv(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if ok {
			if _, skip := overrides[k]; skip {
				continue
			}
		}
		out = append(out, kv)
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}
