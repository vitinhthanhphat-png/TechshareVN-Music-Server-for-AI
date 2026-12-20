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
	dir     string
	denoBin string
	host    string
	port    int
	pingURL string
	log     *loghub.Hub
	httpCli *http.Client

	mu      sync.Mutex
	cmd     *exec.Cmd
	closed  bool
	ready   bool
	version string
	stopCh  chan struct{}
}

// NewManager creates a PO Token server Manager.
func NewManager(dir string, log *loghub.Hub) *Manager {
	if strings.TrimSpace(dir) == "" {
		dir = DefaultDir
	}
	denoBin, _ := exec.LookPath("deno")
	if denoBin == "" {
		if fi, err := os.Stat("/usr/local/bin/deno"); err == nil && !fi.IsDir() {
			denoBin = "/usr/local/bin/deno"
		}
	}
	return &Manager{
		dir:     dir,
		denoBin: denoBin,
		host:    DefaultHost,
		port:    DefaultPort,
		pingURL: fmt.Sprintf("http://%s:%d/ping", DefaultHost, DefaultPort),
		log:     log,
		httpCli: &http.Client{Timeout: 2 * time.Second},
		stopCh:  make(chan struct{}),
	}
}

// Available reports whether deno and the bundled bgutil server entrypoint exist.
func (m *Manager) Available() bool {
	if m.denoBin == "" {
		return false
	}
	mainTS := filepath.Join(m.dir, "src", "main.ts")
	fi, err := os.Stat(mainTS)
	return err == nil && !fi.IsDir()
}

// Start launches the supervised PO Token server in the background if installed.
func (m *Manager) Start() error {
	if !m.Available() {
		if m.log != nil {
			m.log.Info("bgutil PO Token server not installed (skipping; update Docker image to v1.1.0+ to enable)")
		}
		return nil
	}
	go m.runLoop()
	return nil
}

// Close permanently stops the PO Token server subprocess.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	m.ready = false
	close(m.stopCh)
	cmd := m.cmd
	m.cmd = nil
	m.mu.Unlock()

	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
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

func (m *Manager) runLoop() {
	backoff := 2 * time.Second
	mainTS := filepath.Join(m.dir, "src", "main.ts")
	nodeModules := filepath.Join(m.dir, "node_modules")
	denoCacheDir := filepath.Join(m.dir, ".cache", "deno")

	for {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return
		}
		m.mu.Unlock()

		args := []string{
			"run", "--allow-env", "--allow-net",
			"--allow-ffi=" + nodeModules,
			"--allow-read=" + m.dir,
			mainTS,
			"--host", m.host,
			"--port", strconv.Itoa(m.port),
		}
		cmd := exec.Command(m.denoBin, args...)
		cmd.Dir = m.dir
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
			if !m.sleepOrStop(backoff) {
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
			if !m.sleepOrStop(backoff) {
				return
			}
			backoff = nextBackoff(backoff)
			continue
		}

		m.mu.Lock()
		if m.closed {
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
		go m.waitUntilReady(probeStop)

		waitErr := cmd.Wait()
		close(probeStop)

		m.mu.Lock()
		wasClosed := m.closed
		if m.cmd == cmd {
			m.cmd = nil
		}
		m.ready = false
		m.mu.Unlock()

		if wasClosed {
			return
		}
		if time.Since(startedAt) > 30*time.Second {
			backoff = 2 * time.Second
		}
		if m.log != nil {
			m.log.Warn("bgutil-pot exited (%v), restarting in %s", waitErr, backoff)
		}
		if !m.sleepOrStop(backoff) {
			return
		}
		backoff = nextBackoff(backoff)
	}
}

func (m *Manager) waitUntilReady(done <-chan struct{}) {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-done:
			return
		case <-m.stopCh:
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
		case <-m.stopCh:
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

func (m *Manager) sleepOrStop(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-m.stopCh:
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
