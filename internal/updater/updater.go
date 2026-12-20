package updater

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/config"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/loghub"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/pot"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/security"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/ytdlp"
)

const (
	// RestartExitCode instructs the supervisor to swap staged binary and restart.
	RestartExitCode = 42

	// DefaultPotRepo is the upstream repository for bgutil PO Token provider.
	DefaultPotRepo = "Brainicism/bgutil-ytdlp-pot-provider"

	maxChecksumsBytes = 1 << 20   // 1 MB
	maxBinaryBytes    = 200 << 20 // 200 MB
)

// Status matches the /api/admin/updates/status and /api/admin/updates/check JSON schema.
type Status struct {
	AppVersion           string `json:"app_version"`
	AppLatest            string `json:"app_latest"`
	AppUpdateAvailable   bool   `json:"app_update_available"`
	AppReleaseNotes      string `json:"app_release_notes"`
	AppReleaseURL        string `json:"app_release_url"`
	HasPrevious          bool   `json:"has_previous"`
	YtDlpVersion         string `json:"ytdlp_version"`
	YtDlpLatest          string `json:"ytdlp_latest"`
	YtDlpUpdateAvailable bool   `json:"ytdlp_update_available"`
	PotAvailable         bool   `json:"pot_available"`
	PotReady             bool   `json:"pot_ready"`
	PotVersion           string `json:"pot_version"`
	PotLatest            string `json:"pot_latest"`
	PotUpdateAvailable   bool   `json:"pot_update_available"`
	PotReleaseURL        string `json:"pot_release_url"`
	AutoUpdateYtDlp      bool   `json:"auto_update_ytdlp"`
	AutoUpdateHour       int    `json:"auto_update_hour"`
	LastCheck            string `json:"last_check"`
	Updating             bool   `json:"updating"`
	GitHubRepo           string `json:"github_repo"`
}

// PotUpdateResult matches POST /api/admin/updates/pot response.
type PotUpdateResult struct {
	OK         bool   `json:"ok"`
	OldVersion string `json:"old_version"`
	NewVersion string `json:"new_version"`
	Error      string `json:"error"`
}

// YtDlpUpdateResult matches POST /api/admin/updates/ytdlp response.
type YtDlpUpdateResult struct {
	OK         bool   `json:"ok"`
	OldVersion string `json:"old_version"`
	NewVersion string `json:"new_version"`
	Error      string `json:"error"`
}

// AppUpdateResult matches POST /api/admin/updates/app response.
type AppUpdateResult struct {
	OK            bool   `json:"ok"`
	TargetVersion string `json:"target_version"`
	Restarting    bool   `json:"restarting"`
	Error         string `json:"error"`
}

// RollbackResult matches POST /api/admin/updates/rollback response.
type RollbackResult struct {
	OK         bool   `json:"ok"`
	Restarting bool   `json:"restarting"`
	Error      string `json:"error"`
}

type githubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

type githubRelease struct {
	TagName string        `json:"tag_name"`
	Body    string        `json:"body"`
	HTMLURL string        `json:"html_url"`
	Assets  []githubAsset `json:"assets"`
}

type pypiResponse struct {
	Info struct {
		Version string `json:"version"`
	} `json:"info"`
}

// Updater manages hot-updates for yt-dlp and SHA-256 verified self-updates for the Go binary.
type Updater struct {
	store     *config.Store
	ytdlpMgr  *ytdlp.Manager
	potMgr    *pot.Manager
	log       *loghub.Hub
	httpCli   *http.Client
	onRestart func()

	mu       sync.Mutex
	updating bool
	state    Status
}

// New creates an Updater instance.
func New(store *config.Store, ytdlpMgr *ytdlp.Manager, potMgr *pot.Manager, log *loghub.Hub, onRestart func()) *Updater {
	cfg := store.Get()
	u := &Updater{
		store:     store,
		ytdlpMgr:  ytdlpMgr,
		potMgr:    potMgr,
		log:       log,
		httpCli:   security.NewSafeHTTPClient(10 * time.Minute),
		onRestart: onRestart,
		state: Status{
			AppVersion:      config.AppVersion,
			AutoUpdateYtDlp: cfg.AutoUpdateYtDlp,
			AutoUpdateHour:  cfg.AutoUpdateHour,
			GitHubRepo:      cfg.GitHubRepo,
		},
	}
	u.state.HasPrevious = u.HasPrevious()
	return u
}

// HasPrevious reports whether a previous binary backup exists for rollback.
func (u *Updater) HasPrevious() bool {
	prevPath := filepath.Join(u.store.Paths().BinDir, "music-server.prev")
	fi, err := os.Stat(prevPath)
	return err == nil && !fi.IsDir() && fi.Size() > 0
}

// Status returns the current cached update status snapshot.
func (u *Updater) Status() Status {
	cfg := u.store.Get()
	u.mu.Lock()
	st := u.state
	st.AppVersion = config.AppVersion
	st.YtDlpVersion = u.ytdlpMgr.Version()
	if u.potMgr != nil {
		st.PotAvailable = u.potMgr.Available()
		st.PotReady = u.potMgr.Ready()
		st.PotVersion = u.potMgr.Version()
	}
	st.AutoUpdateYtDlp = cfg.AutoUpdateYtDlp
	st.AutoUpdateHour = cfg.AutoUpdateHour
	st.GitHubRepo = cfg.GitHubRepo
	st.HasPrevious = u.HasPrevious()
	st.Updating = u.updating
	if st.YtDlpLatest != "" && st.YtDlpVersion != "" {
		st.YtDlpUpdateAvailable = CompareSemVer(st.YtDlpLatest, st.YtDlpVersion) > 0
	}
	if st.PotLatest != "" && st.PotVersion != "" {
		st.PotUpdateAvailable = CompareSemVer(st.PotLatest, st.PotVersion) > 0
	}
	if st.AppLatest != "" {
		st.AppUpdateAvailable = CompareSemVer(st.AppLatest, st.AppVersion) > 0
	}
	u.mu.Unlock()
	return st
}

// CheckAll checks PyPI (yt-dlp), GitHub Releases (bgutil-pot), and GitHub Releases (Go binary).
func (u *Updater) CheckAll(ctx context.Context) Status {
	cfg := u.store.Get()
	ytLatest, ytErr := u.CheckYtDlp(ctx)
	if ytErr != nil && u.log != nil {
		u.log.Warn("yt-dlp update check failed: %v", ytErr)
	}

	rel, appErr := u.CheckApp(ctx, cfg.GitHubRepo)
	if appErr != nil && u.log != nil {
		u.log.Warn("app update check failed: %v", appErr)
	}

	potRel, potErr := u.CheckApp(ctx, DefaultPotRepo)
	if potErr != nil && u.log != nil {
		u.log.Warn("bgutil-pot update check failed: %v", potErr)
	}

	u.mu.Lock()
	if ytErr == nil && ytLatest != "" {
		u.state.YtDlpLatest = ytLatest
	}
	if appErr == nil && rel != nil {
		u.state.AppLatest = rel.TagName
		u.state.AppReleaseNotes = rel.Body
		u.state.AppReleaseURL = rel.HTMLURL
	}
	if potErr == nil && potRel != nil {
		u.state.PotLatest = potRel.TagName
		u.state.PotReleaseURL = potRel.HTMLURL
	}
	u.state.LastCheck = time.Now().UTC().Format(time.RFC3339)
	u.mu.Unlock()

	return u.Status()
}

// CheckYtDlp fetches the latest yt-dlp version from PyPI.
func (u *Updater) CheckYtDlp(ctx context.Context) (string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "https://pypi.org/pypi/yt-dlp/json", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "TechshareVN-MusicServer")

	resp, err := u.httpCli.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("PyPI returned HTTP %d", resp.StatusCode)
	}
	var payload pypiResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&payload); err != nil {
		return "", err
	}
	if payload.Info.Version == "" {
		return "", errors.New("PyPI response missing version")
	}
	return payload.Info.Version, nil
}

// UpdateYtDlp upgrades yt-dlp via pip inside the venv and hot-restarts the worker.
func (u *Updater) UpdateYtDlp(ctx context.Context) YtDlpUpdateResult {
	u.mu.Lock()
	if u.updating {
		u.mu.Unlock()
		return YtDlpUpdateResult{OK: false, Error: "another update is already in progress"}
	}
	u.updating = true
	u.mu.Unlock()
	defer func() {
		u.mu.Lock()
		u.updating = false
		u.mu.Unlock()
	}()

	oldVer := u.ytdlpMgr.Version()
	pipBin := u.detectPip()
	if pipBin == "" {
		return YtDlpUpdateResult{OK: false, OldVersion: oldVer, Error: "pip executable not found"}
	}

	if u.log != nil {
		u.log.Info("updating yt-dlp using %s (current=%s)", pipBin, oldVer)
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, pipBin, "install", "-q", "--upgrade", "yt-dlp[default]")
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		if len(msg) > 400 {
			msg = msg[:400]
		}
		if u.log != nil {
			u.log.Error("yt-dlp pip upgrade failed: %s", msg)
		}
		return YtDlpUpdateResult{OK: false, OldVersion: oldVer, Error: msg}
	}

	if err := u.ytdlpMgr.Restart(); err != nil {
		if u.log != nil {
			u.log.Error("yt-dlp worker restart failed: %v", err)
		}
		return YtDlpUpdateResult{OK: false, OldVersion: oldVer, Error: fmt.Sprintf("worker restart failed: %v", err)}
	}

	newVer := u.ytdlpMgr.Version()
	if u.log != nil {
		u.log.Info("yt-dlp updated: %s -> %s", oldVer, newVer)
	}
	u.mu.Lock()
	u.state.YtDlpVersion = newVer
	if u.state.YtDlpLatest != "" && CompareSemVer(u.state.YtDlpLatest, newVer) <= 0 {
		u.state.YtDlpUpdateAvailable = false
	}
	u.mu.Unlock()

	return YtDlpUpdateResult{OK: true, OldVersion: oldVer, NewVersion: newVer}
}

// StartScheduler ticks every minute and runs UpdateYtDlp once per day at auto_update_hour.
func (u *Updater) StartScheduler(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		lastRunDay := ""
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				cfg := u.store.Get()
				if !cfg.AutoUpdateYtDlp {
					continue
				}
				dayKey := now.Format("2006-01-02")
				if now.Hour() == cfg.AutoUpdateHour && lastRunDay != dayKey {
					lastRunDay = dayKey
					if u.log != nil {
						u.log.Info("scheduled daily yt-dlp auto-update starting")
					}
					u.UpdateYtDlp(ctx)
				}
			}
		}
	}()
}

// CheckApp queries GitHub Releases for the latest release of repo.
func (u *Updater) CheckApp(ctx context.Context, repo string) (*githubRelease, error) {
	repo = strings.TrimSpace(repo)
	if !security.ValidGitHubRepo(repo) {
		return nil, fmt.Errorf("invalid GitHub repo: %q", repo)
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	apiURL := "https://api.github.com/repos/" + repo + "/releases/latest"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "TechshareVN-MusicServer")

	resp, err := u.httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API returned HTTP %d", resp.StatusCode)
	}
	var rel githubRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&rel); err != nil {
		return nil, err
	}
	if rel.TagName == "" {
		return nil, errors.New("GitHub release missing tag_name")
	}
	return &rel, nil
}

// ApplyAppUpdate downloads SHA256SUMS + music-server-linux-<GOARCH>, verifies SHA-256,
// runs --self-test, stages the binary, and schedules supervisor restart (exit code 42).
func (u *Updater) ApplyAppUpdate(ctx context.Context, repo string) AppUpdateResult {
	u.mu.Lock()
	if u.updating {
		u.mu.Unlock()
		return AppUpdateResult{OK: false, Error: "another update is already in progress"}
	}
	u.updating = true
	u.mu.Unlock()

	releaseLock := func() {
		u.mu.Lock()
		u.updating = false
		u.mu.Unlock()
	}

	rel, err := u.CheckApp(ctx, repo)
	if err != nil {
		releaseLock()
		return AppUpdateResult{OK: false, Error: err.Error()}
	}

	targetAsset := "music-server-linux-" + runtime.GOARCH
	var binURL, sumsURL string
	for _, a := range rel.Assets {
		switch a.Name {
		case targetAsset:
			binURL = a.BrowserDownloadURL
		case "SHA256SUMS":
			sumsURL = a.BrowserDownloadURL
		}
	}
	if sumsURL == "" {
		releaseLock()
		return AppUpdateResult{OK: false, TargetVersion: rel.TagName, Error: "release is missing SHA256SUMS"}
	}
	if binURL == "" {
		releaseLock()
		return AppUpdateResult{OK: false, TargetVersion: rel.TagName, Error: fmt.Sprintf("release is missing asset %s", targetAsset)}
	}
	if !strings.HasPrefix(strings.ToLower(sumsURL), "https://") || !strings.HasPrefix(strings.ToLower(binURL), "https://") {
		releaseLock()
		return AppUpdateResult{OK: false, TargetVersion: rel.TagName, Error: "release asset URLs must use HTTPS"}
	}

	sumsBytes, err := u.downloadBytes(ctx, sumsURL, maxChecksumsBytes)
	if err != nil {
		releaseLock()
		return AppUpdateResult{OK: false, TargetVersion: rel.TagName, Error: fmt.Sprintf("download SHA256SUMS: %v", err)}
	}
	expectedHash, err := ParseSHA256SUMS(string(sumsBytes), targetAsset)
	if err != nil {
		releaseLock()
		return AppUpdateResult{OK: false, TargetVersion: rel.TagName, Error: err.Error()}
	}

	binDir := u.store.Paths().BinDir
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		releaseLock()
		return AppUpdateResult{OK: false, TargetVersion: rel.TagName, Error: err.Error()}
	}

	tmp, err := os.CreateTemp(binDir, ".tmp-update-*")
	if err != nil {
		releaseLock()
		return AppUpdateResult{OK: false, TargetVersion: rel.TagName, Error: err.Error()}
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = os.Remove(tmpPath)
	}

	actualHash, err := u.downloadToFile(ctx, binURL, tmp, maxBinaryBytes)
	closeErr := tmp.Close()
	if err != nil {
		cleanup()
		releaseLock()
		return AppUpdateResult{OK: false, TargetVersion: rel.TagName, Error: fmt.Sprintf("download binary: %v", err)}
	}
	if closeErr != nil {
		cleanup()
		releaseLock()
		return AppUpdateResult{OK: false, TargetVersion: rel.TagName, Error: closeErr.Error()}
	}

	if subtle.ConstantTimeCompare([]byte(actualHash), []byte(expectedHash)) != 1 {
		cleanup()
		releaseLock()
		return AppUpdateResult{OK: false, TargetVersion: rel.TagName, Error: "SHA-256 verification failed"}
	}

	if err := os.Chmod(tmpPath, 0o755); err != nil {
		cleanup()
		releaseLock()
		return AppUpdateResult{OK: false, TargetVersion: rel.TagName, Error: err.Error()}
	}

	testCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	testOut, testErr := exec.CommandContext(testCtx, tmpPath, "--self-test").CombinedOutput()
	cancel()
	if testErr != nil {
		cleanup()
		releaseLock()
		msg := strings.TrimSpace(string(testOut))
		if msg == "" {
			msg = testErr.Error()
		}
		return AppUpdateResult{OK: false, TargetVersion: rel.TagName, Error: fmt.Sprintf("self-test failed: %s", msg)}
	}

	stagedPath := filepath.Join(binDir, "music-server.staged")
	if err := os.Rename(tmpPath, stagedPath); err != nil {
		cleanup()
		releaseLock()
		return AppUpdateResult{OK: false, TargetVersion: rel.TagName, Error: fmt.Sprintf("stage binary: %v", err)}
	}

	if u.log != nil {
		u.log.Info("app update %s verified and staged; restarting", rel.TagName)
	}
	u.scheduleRestart()
	return AppUpdateResult{OK: true, TargetVersion: rel.TagName, Restarting: true}
}

// TriggerRollback copies music-server.prev to music-server.staged and restarts via supervisor.
func (u *Updater) TriggerRollback() RollbackResult {
	binDir := u.store.Paths().BinDir
	prevPath := filepath.Join(binDir, "music-server.prev")
	stagedPath := filepath.Join(binDir, "music-server.staged")

	fi, err := os.Stat(prevPath)
	if err != nil || fi.IsDir() || fi.Size() == 0 {
		return RollbackResult{OK: false, Error: "no previous binary available for rollback"}
	}
	if err := copyFileAtomic(prevPath, stagedPath, 0o755); err != nil {
		return RollbackResult{OK: false, Error: fmt.Sprintf("stage rollback binary: %v", err)}
	}
	if u.log != nil {
		u.log.Info("rollback staged from previous binary; restarting")
	}
	u.scheduleRestart()
	return RollbackResult{OK: true, Restarting: true}
}

func (u *Updater) scheduleRestart() {
	if u.onRestart == nil {
		return
	}
	go func() {
		time.Sleep(400 * time.Millisecond)
		u.onRestart()
	}()
}

func (u *Updater) detectPip() string {
	ytdlpDir := u.store.Paths().YtDlpDir
	candidates := []string{
		filepath.Join(ytdlpDir, ".venv", "bin", "pip3"),
		filepath.Join(ytdlpDir, ".venv", "bin", "pip"),
		filepath.Join(ytdlpDir, ".venv", "Scripts", "pip.exe"),
	}
	for _, p := range candidates {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	if p, err := exec.LookPath("pip3"); err == nil {
		return p
	}
	if p, err := exec.LookPath("pip"); err == nil {
		return p
	}
	return ""
}

func (u *Updater) downloadBytes(ctx context.Context, rawURL string, maxBytes int64) ([]byte, error) {
	if !strings.HasPrefix(strings.ToLower(rawURL), "https://") {
		return nil, errors.New("only https URLs are allowed for updates")
	}
	if err := security.ValidateExternalURL(rawURL); err != nil {
		return nil, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "TechshareVN-MusicServer")
	resp, err := u.httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New("downloaded file too large")
	}
	return data, nil
}

func (u *Updater) downloadToFile(ctx context.Context, rawURL string, dst *os.File, maxBytes int64) (string, error) {
	if !strings.HasPrefix(strings.ToLower(rawURL), "https://") {
		return "", errors.New("only https URLs are allowed for updates")
	}
	if err := security.ValidateExternalURL(rawURL); err != nil {
		return "", err
	}
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "TechshareVN-MusicServer")
	resp, err := u.httpCli.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	h := sha256.New()
	limited := io.LimitReader(resp.Body, maxBytes+1)
	written, err := io.Copy(io.MultiWriter(dst, h), limited)
	if err != nil {
		return "", err
	}
	if written > maxBytes {
		return "", errors.New("downloaded binary exceeds maximum allowed size")
	}
	if written == 0 {
		return "", errors.New("downloaded binary is empty")
	}
	if err := dst.Sync(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ParseSHA256SUMS extracts the SHA-256 hex digest for filename from a SHA256SUMS text file.
// Supports both "hash  filename" and "hash *filename" formats.
func ParseSHA256SUMS(content, filename string) (string, error) {
	target := strings.TrimPrefix(strings.TrimSpace(filename), "./")
	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		hash := strings.ToLower(fields[0])
		name := strings.TrimPrefix(fields[1], "*")
		name = strings.TrimPrefix(name, "./")
		if name == target {
			if len(hash) != 64 {
				return "", fmt.Errorf("invalid SHA-256 hash length for %s", filename)
			}
			if _, err := hex.DecodeString(hash); err != nil {
				return "", fmt.Errorf("invalid SHA-256 hex for %s", filename)
			}
			return hash, nil
		}
	}
	return "", fmt.Errorf("checksum entry not found for %s", filename)
}

// CompareSemVer compares two version strings (optional leading 'v').
// Returns -1 if a < b, 0 if a == b, +1 if a > b.
func CompareSemVer(a, b string) int {
	pa, preA := parseSemVer(a)
	pb, preB := parseSemVer(b)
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
	if preA == preB {
		return 0
	}
	if preA == "" {
		return 1
	}
	if preB == "" {
		return -1
	}
	if preA < preB {
		return -1
	}
	return 1
}

func parseSemVer(s string) ([]int, string) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	var pre string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
	}
	rawParts := strings.Split(s, ".")
	parts := make([]int, 0, len(rawParts))
	for _, p := range rawParts {
		n, err := strconv.Atoi(p)
		if err != nil {
			parts = append(parts, 0)
		} else {
			parts = append(parts, n)
		}
	}
	return parts, pre
}

func copyFileAtomic(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".tmp-copy-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = os.Remove(tmpName)
	}
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		cleanup()
		return err
	}
	return nil
}
