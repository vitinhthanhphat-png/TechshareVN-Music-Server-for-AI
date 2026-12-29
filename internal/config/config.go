package config

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// AppVersion is overridden at build time via -ldflags "-X github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/config.AppVersion=..."
var AppVersion = "1.3.0"

// AppName is the display name of the server.
const AppName = "TechshareVN - Music Server for AI"

// DefaultGitHubRepo is the default repository checked for app updates.
const DefaultGitHubRepo = "vitinhthanhphat-png/TechshareVN-Music-Server-for-AI"

// RadioStation represents a user-defined custom radio stream.
type RadioStation struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Source string `json:"source"`
}

// Settings holds persisted server configuration stored in config.json.
type Settings struct {
	BridgeKey            string         `json:"bridge_key"`
	AdminPassHash        string         `json:"admin_pass_hash"`
	SessionSecret        string         `json:"session_secret"`
	RequireKeyOnLAN       bool           `json:"require_key_on_lan"`
	RequireDeviceApproval bool           `json:"require_device_approval"`
	LANURL                string         `json:"lan_url"`
	PublicURL             string         `json:"public_url"`
	MaxConcurrentStreams  int            `json:"max_concurrent_streams"`
	GitHubRepo           string         `json:"github_repo"`
	AutoUpdateYtDlp      bool           `json:"auto_update_ytdlp"`
	AutoUpdateHour       int            `json:"auto_update_hour"`
	CustomRadios         []RadioStation `json:"custom_radios"`
}

// Paths holds the resolved directory and file layout under DATA_DIR.
type Paths struct {
	DataDir       string
	BinDir        string
	ConfigDir     string
	MusicDir      string
	DownloadsDir  string
	RuntimeDir    string
	YtDlpDir      string
	PotDir        string
	ConfigFile    string
	BridgeFile    string
	CookieFile    string
	PlaylistsFile string
}

// CookiesInfo describes the current state of cookies.txt.
type CookiesInfo struct {
	Exists    bool   `json:"exists"`
	Size      int64  `json:"size"`
	UpdatedAt string `json:"updated_at"`
}

// Store provides thread-safe access and atomic persistence for Settings and cookies.
type Store struct {
	mu       sync.RWMutex
	paths    Paths
	settings Settings
}

// ResolvePaths computes directory and file paths from environment variables.
func ResolvePaths() Paths {
	dataDir := strings.TrimSpace(os.Getenv("DATA_DIR"))
	if dataDir == "" {
		dataDir = "/data"
	}
	musicDir := strings.TrimSpace(os.Getenv("MUSIC_DIR"))
	if musicDir == "" {
		musicDir = filepath.Join(dataDir, "music")
	}
	downloadsDir := strings.TrimSpace(os.Getenv("DOWNLOADS_DIR"))
	if downloadsDir == "" {
		downloadsDir = filepath.Join(dataDir, "downloads")
	}
	configDir := filepath.Join(dataDir, "config")
	return Paths{
		DataDir:       dataDir,
		BinDir:        filepath.Join(dataDir, "bin"),
		ConfigDir:     configDir,
		MusicDir:      musicDir,
		DownloadsDir:  downloadsDir,
		RuntimeDir:    filepath.Join(dataDir, "runtime"),
		YtDlpDir:      filepath.Join(dataDir, "ytdlp"),
		PotDir:        filepath.Join(dataDir, "pot"),
		ConfigFile:    filepath.Join(configDir, "config.json"),
		BridgeFile:    filepath.Join(configDir, "bridge_key.txt"),
		CookieFile:    filepath.Join(configDir, "cookies.txt"),
		PlaylistsFile: filepath.Join(configDir, "playlists.json"),
	}
}

// EnsureDirs creates all required runtime subdirectories.
func (p Paths) EnsureDirs() error {
	for _, dir := range []string{p.DataDir, p.BinDir, p.ConfigDir, p.MusicDir, p.DownloadsDir, p.RuntimeDir, p.YtDlpDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create dir %s: %w", dir, err)
		}
	}
	return nil
}

// Load initializes directories and loads or creates config.json and bridge_key.txt.
func Load() (*Store, error) {
	paths := ResolvePaths()
	if err := paths.EnsureDirs(); err != nil {
		return nil, err
	}

	defaultRepo := strings.TrimSpace(os.Getenv("GITHUB_REPO"))
	if defaultRepo == "" {
		defaultRepo = DefaultGitHubRepo
	}

	defaultStreams := 6
	if raw := strings.TrimSpace(os.Getenv("MAX_STREAMS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			defaultStreams = ClampStreams(n)
		}
	}

	s := Settings{
		LANURL:               strings.TrimRight(strings.TrimSpace(os.Getenv("LAN_URL")), "/"),
		PublicURL:            strings.TrimRight(strings.TrimSpace(os.Getenv("PUBLIC_URL")), "/"),
		MaxConcurrentStreams: defaultStreams,
		GitHubRepo:           defaultRepo,
		AutoUpdateYtDlp:      true,
		AutoUpdateHour:       3,
		CustomRadios:         []RadioStation{},
	}

	dirty := false
	raw, err := os.ReadFile(paths.ConfigFile)
	if err == nil {
		if unmarshalErr := json.Unmarshal(raw, &s); unmarshalErr != nil {
			return nil, fmt.Errorf("parse %s: %w", paths.ConfigFile, unmarshalErr)
		}
	} else if errors.Is(err, os.ErrNotExist) {
		dirty = true
	} else {
		return nil, fmt.Errorf("read %s: %w", paths.ConfigFile, err)
	}

	if s.BridgeKey == "" {
		if k, ok := readBridgeKeyFile(paths.BridgeFile); ok {
			s.BridgeKey = k
		} else {
			key, genErr := GenerateBridgeKey()
			if genErr != nil {
				return nil, genErr
			}
			s.BridgeKey = key
		}
		dirty = true
	}
	if s.SessionSecret == "" {
		secret, genErr := GenerateSessionSecret()
		if genErr != nil {
			return nil, genErr
		}
		s.SessionSecret = secret
		dirty = true
	}
	if s.MaxConcurrentStreams == 0 {
		s.MaxConcurrentStreams = 6
		dirty = true
	} else {
		clamped := ClampStreams(s.MaxConcurrentStreams)
		if clamped != s.MaxConcurrentStreams {
			s.MaxConcurrentStreams = clamped
			dirty = true
		}
	}
	if strings.TrimSpace(s.GitHubRepo) == "" {
		s.GitHubRepo = defaultRepo
		dirty = true
	}
	if s.AutoUpdateHour < 0 || s.AutoUpdateHour > 23 {
		s.AutoUpdateHour = 3
		dirty = true
	}
	if s.CustomRadios == nil {
		s.CustomRadios = []RadioStation{}
	}

	store := &Store{paths: paths, settings: s}
	if dirty {
		if err := store.saveLocked(); err != nil {
			return nil, err
		}
	} else {
		// Ensure config.json and bridge_key.txt stay protected with 0600 permissions.
		_ = os.Chmod(paths.ConfigFile, 0o600)
		if err := WriteFileAtomic(paths.BridgeFile, []byte(s.BridgeKey+"\n"), 0o600); err != nil {
			return nil, err
		}
	}
	return store, nil
}

// Paths returns the resolved filesystem layout.
func (st *Store) Paths() Paths {
	return st.paths
}

// Get returns a deep copy of current settings.
func (st *Store) Get() Settings {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return cloneSettings(st.settings)
}

// Update mutates settings under lock and persists them atomically.
func (st *Store) Update(fn func(s *Settings) error) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	next := cloneSettings(st.settings)
	if err := fn(&next); err != nil {
		return err
	}
	next.MaxConcurrentStreams = ClampStreams(next.MaxConcurrentStreams)
	if next.AutoUpdateHour < 0 || next.AutoUpdateHour > 23 {
		return errors.New("auto_update_hour must be between 0 and 23")
	}
	if next.CustomRadios == nil {
		next.CustomRadios = []RadioStation{}
	}
	st.settings = next
	return st.saveLocked()
}

// BootstrapAdminPassword sets admin_pass_hash from ADMIN_PASSWORD env if unset and len >= 6.
func (st *Store) BootstrapAdminPassword(hashFn func(string) (string, error)) error {
	pw := os.Getenv("ADMIN_PASSWORD")
	if len(pw) < 6 {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.settings.AdminPassHash != "" {
		return nil
	}
	hashed, err := hashFn(pw)
	if err != nil {
		return err
	}
	st.settings.AdminPassHash = hashed
	return st.saveLocked()
}

// RotateBridgeKey generates a new bridge key, persists it, and mirrors bridge_key.txt.
func (st *Store) RotateBridgeKey() (string, error) {
	newKey, err := GenerateBridgeKey()
	if err != nil {
		return "", err
	}
	err = st.Update(func(s *Settings) error {
		s.BridgeKey = newKey
		return nil
	})
	if err != nil {
		return "", err
	}
	return newKey, nil
}

// WriteCookies writes cookies.txt atomically with 0600 permissions.
func (st *Store) WriteCookies(data []byte) (CookiesInfo, error) {
	if err := WriteFileAtomic(st.paths.CookieFile, data, 0o600); err != nil {
		return CookiesInfo{}, err
	}
	return st.CookiesInfo(), nil
}

// DeleteCookies removes cookies.txt if it exists.
func (st *Store) DeleteCookies() error {
	err := os.Remove(st.paths.CookieFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// CookiesInfo returns metadata for cookies.txt.
func (st *Store) CookiesInfo() CookiesInfo {
	fi, err := os.Stat(st.paths.CookieFile)
	if err != nil || fi.IsDir() {
		return CookiesInfo{Exists: false}
	}
	return CookiesInfo{
		Exists:    fi.Size() > 0,
		Size:      fi.Size(),
		UpdatedAt: fi.ModTime().UTC().Format(time.RFC3339),
	}
}

func (st *Store) saveLocked() error {
	data, err := json.MarshalIndent(st.settings, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	data = append(data, '\n')
	if err := WriteFileAtomic(st.paths.ConfigFile, data, 0o600); err != nil {
		return err
	}
	if err := WriteFileAtomic(st.paths.BridgeFile, []byte(st.settings.BridgeKey+"\n"), 0o600); err != nil {
		return err
	}
	return nil
}

func cloneSettings(s Settings) Settings {
	cp := s
	if s.CustomRadios != nil {
		cp.CustomRadios = make([]RadioStation, len(s.CustomRadios))
		copy(cp.CustomRadios, s.CustomRadios)
	} else {
		cp.CustomRadios = []RadioStation{}
	}
	return cp
}

func readBridgeKeyFile(path string) (string, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	k := strings.TrimSpace(string(b))
	if len(k) < 16 {
		return "", false
	}
	return k, true
}

// ClampStreams enforces max_concurrent_streams in [1, 32].
func ClampStreams(n int) int {
	if n < 1 {
		return 1
	}
	if n > 32 {
		return 32
	}
	return n
}

// GenerateBridgeKey generates 18 random bytes encoded as base64url (no padding).
func GenerateBridgeKey() (string, error) {
	buf := make([]byte, 18)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate bridge key: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// GenerateSessionSecret generates 32 random bytes encoded as hex.
func GenerateSessionSecret() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate session secret: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// WriteFileAtomic writes data to a temp file in the target directory, fsyncs, sets mode, and renames it.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create dir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = os.Remove(tmpName)
	}

	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return fmt.Errorf("rename temp file to %s: %w", path, err)
	}
	_ = os.Chmod(path, perm)
	return nil
}
