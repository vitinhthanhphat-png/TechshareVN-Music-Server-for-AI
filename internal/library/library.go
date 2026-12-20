package library

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/loghub"
)

const (
	// MaxUploadBytes limits individual uploaded audio files to 200 MB.
	MaxUploadBytes int64 = 200 << 20
	cacheTTL             = 30 * time.Second
)

var allowedExts = map[string]bool{
	".mp3":  true,
	".m4a":  true,
	".flac": true,
	".wav":  true,
	".ogg":  true,
	".opus": true,
	".aac":  true,
}

var videoExts = map[string]bool{
	".mp4":  true,
	".mkv":  true,
	".webm": true,
	".mov":  true,
	".m4v":  true,
}

// SearchItem matches the public /library API schema.
type SearchItem struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Channel  string `json:"channel"`
	Duration int    `json:"duration"`
	Source   string `json:"source"`
}

// DetailedItem matches the admin /api/admin/music item schema.
type DetailedItem struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Artist string `json:"artist"`
	Size   int64  `json:"size"`
	Mtime  string `json:"mtime"`
}

// DetailedList matches the admin /api/admin/music response schema.
type DetailedList struct {
	Items      []DetailedItem `json:"items"`
	TotalCount int            `json:"total_count"`
	TotalBytes int64          `json:"total_bytes"`
}

type cachedEntry struct {
	id     string
	title  string
	artist string
	size   int64
	mtime  time.Time
	words  map[string]struct{}
}

// Library manages local media files inside a root directory (audio or video).
type Library struct {
	musicDir string
	exts     map[string]bool
	isVideo  bool
	log      *loghub.Hub

	mu       sync.RWMutex
	cachedAt time.Time
	items    []cachedEntry
}

// New creates an audio Library rooted at musicDir.
func New(musicDir string, log *loghub.Hub) *Library {
	_ = os.MkdirAll(musicDir, 0o755)
	return &Library{
		musicDir: musicDir,
		exts:     allowedExts,
		log:      log,
	}
}

// NewVideoLibrary creates a video Library rooted at videoDir.
func NewVideoLibrary(videoDir string, log *loghub.Hub) *Library {
	_ = os.MkdirAll(videoDir, 0o755)
	return &Library{
		musicDir: videoDir,
		exts:     videoExts,
		isVideo:  true,
		log:      log,
	}
}

// Dir returns the root directory managed by this Library.
func (l *Library) Dir() string {
	return l.musicDir
}

func (l *Library) getExts() map[string]bool {
	if len(l.exts) > 0 {
		return l.exts
	}
	return allowedExts
}

// Invalidate clears the cached directory index.
func (l *Library) Invalidate() {
	l.mu.Lock()
	l.cachedAt = time.Time{}
	l.items = nil
	l.mu.Unlock()
}

// Stats returns the total count and size of indexed audio files.
func (l *Library) Stats() (int, int64) {
	items := l.loadItems()
	var total int64
	for _, it := range items {
		total += it.size
	}
	return len(items), total
}

// Search performs Vietnamese diacritic-insensitive search across the local library.
func (l *Library) Search(q string, n int) []SearchItem {
	if n <= 0 {
		n = 30
	}
	items := l.filter(q)
	if len(items) > n {
		items = items[:n]
	}
	out := make([]SearchItem, 0, len(items))
	for _, it := range items {
		out = append(out, SearchItem{
			ID:       it.id,
			Title:    it.title,
			Channel:  it.artist,
			Duration: 0,
			Source:   "library",
		})
	}
	return out
}

// ListDetailed returns full metadata for the Admin Music Manager UI.
func (l *Library) ListDetailed(q string) DetailedList {
	all := l.loadItems()
	var totalBytes int64
	for _, it := range all {
		totalBytes += it.size
	}
	filtered := all
	if strings.TrimSpace(q) != "" {
		filtered = l.filter(q)
	}
	out := make([]DetailedItem, 0, len(filtered))
	for _, it := range filtered {
		out = append(out, DetailedItem{
			ID:     it.id,
			Title:  it.title,
			Artist: it.artist,
			Size:   it.size,
			Mtime:  it.mtime.UTC().Format(time.RFC3339),
		})
	}
	return DetailedList{
		Items:      out,
		TotalCount: len(all),
		TotalBytes: totalBytes,
	}
}

func (l *Library) filter(q string) []cachedEntry {
	items := l.loadItems()
	words := NormalizeTokens(q)
	if len(words) == 0 {
		return items
	}
	type scoredItem struct {
		score int
		entry cachedEntry
	}
	var scored []scoredItem
	minHit := len(words) / 2
	if minHit < 1 {
		minHit = 1
	}
	for _, it := range items {
		hits := 0
		for _, w := range words {
			if _, ok := it.words[w]; ok {
				hits++
				continue
			}
			for existing := range it.words {
				if strings.HasPrefix(existing, w) {
					hits++
					break
				}
			}
		}
		if hits >= minHit {
			scored = append(scored, scoredItem{score: hits, entry: it})
		}
	}
	sort.SliceStable(scored, func(i, j int) bool {
		return scored[i].score > scored[j].score
	})
	out := make([]cachedEntry, 0, len(scored))
	for _, s := range scored {
		out = append(out, s.entry)
	}
	return out
}

func (l *Library) loadItems() []cachedEntry {
	l.mu.RLock()
	if !l.cachedAt.IsZero() && time.Since(l.cachedAt) < cacheTTL {
		cp := l.items
		l.mu.RUnlock()
		return cp
	}
	l.mu.RUnlock()

	_ = os.MkdirAll(l.musicDir, 0o755)
	baseReal, err := filepath.EvalSymlinks(l.musicDir)
	if err != nil {
		baseReal, _ = filepath.Abs(l.musicDir)
	}

	var items []cachedEntry
	_ = filepath.WalkDir(baseReal, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".tmp-") {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") {
			return nil
		}
		if !l.getExts()[strings.ToLower(filepath.Ext(name))] {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(baseReal, path)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		baseName := strings.TrimSuffix(name, filepath.Ext(name))
		artist, title := "", strings.TrimSpace(baseName)
		if !l.isVideo {
			artist, title = splitArtistTitle(name)
		}
		tokens := NormalizeTokens(baseName + " " + relSlash)
		wordSet := make(map[string]struct{}, len(tokens))
		for _, tok := range tokens {
			wordSet[tok] = struct{}{}
		}
		items = append(items, cachedEntry{
			id:     relSlash,
			title:  title,
			artist: artist,
			size:   info.Size(),
			mtime:  info.ModTime(),
			words:  wordSet,
		})
		return nil
	})

	sort.Slice(items, func(i, j int) bool {
		return strings.ToLower(items[i].id) < strings.ToLower(items[j].id)
	})

	l.mu.Lock()
	l.items = items
	l.cachedAt = time.Now()
	l.mu.Unlock()
	return items
}

// SafePath resolves rel inside MUSIC_DIR, rejecting absolute paths, null bytes,
// traversal segments, and symlinks escaping MUSIC_DIR.
func (l *Library) SafePath(rel string) (string, error) {
	if rel == "" {
		return "", errors.New("empty path")
	}
	if strings.ContainsRune(rel, 0) {
		return "", errors.New("null byte in path")
	}
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "\\") {
		return "", errors.New("absolute path not allowed")
	}
	normalized := strings.ReplaceAll(rel, "\\", "/")
	for _, part := range strings.Split(normalized, "/") {
		if part == ".." {
			return "", errors.New("path traversal not allowed")
		}
	}

	baseReal, err := filepath.EvalSymlinks(l.musicDir)
	if err != nil {
		baseReal, err = filepath.Abs(l.musicDir)
		if err != nil {
			return "", err
		}
	}
	candidate := filepath.Join(baseReal, filepath.FromSlash(normalized))
	targetReal, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", errors.New("file not found")
	}

	relCheck, err := filepath.Rel(baseReal, targetReal)
	if err != nil || relCheck == "." || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", errors.New("path escapes music directory")
	}
	fi, err := os.Stat(targetReal)
	if err != nil || fi.IsDir() {
		return "", errors.New("file not found")
	}
	return targetReal, nil
}

// StreamFile streams a local library file. MP3 files use http.ServeContent (Range support);
// other formats are transcoded on the fly to MP3 24kHz mono 64k via ffmpeg.
func (l *Library) StreamFile(w http.ResponseWriter, r *http.Request, rel, ffmpegBin string) error {
	fullPath, err := l.SafePath(rel)
	if err != nil {
		return err
	}
	if l.log != nil {
		l.log.Info("stream library file: %s", filepath.Base(fullPath))
	}

	if strings.ToLower(filepath.Ext(fullPath)) == ".mp3" {
		f, openErr := os.Open(fullPath)
		if openErr != nil {
			return openErr
		}
		defer f.Close()
		fi, statErr := f.Stat()
		if statErr != nil {
			return statErr
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		http.ServeContent(w, r, fi.Name(), fi.ModTime(), f)
		return nil
	}

	if ffmpegBin == "" {
		return errors.New("ffmpeg not available")
	}
	cmd := exec.CommandContext(r.Context(), ffmpegBin,
		"-hide_banner", "-loglevel", "error",
		"-i", fullPath,
		"-vn", "-ac", "1", "-ar", "24000", "-b:a", "64k",
		"-f", "mp3", "pipe:1",
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 8192)
	for {
		n, readErr := stdout.Read(buf)
		if n > 0 {
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				return nil
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if readErr != nil {
			return nil
		}
	}
}

// SaveUpload sanitizes filename, enforces MaxUploadBytes (200 MB), and writes atomically to MUSIC_DIR.
// Colliding filenames are auto-suffixed with " (1)", " (2)", etc.
func (l *Library) SaveUpload(filename string, r io.Reader) (string, error) {
	if err := os.MkdirAll(l.musicDir, 0o755); err != nil {
		return "", fmt.Errorf("create music dir: %w", err)
	}
	cleanName, err := sanitizeFilenameWithExts(filename, l.getExts())
	if err != nil {
		return "", err
	}

	tmp, err := os.CreateTemp(l.musicDir, ".tmp-upload-*")
	if err != nil {
		return "", fmt.Errorf("create temp upload: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = os.Remove(tmpName)
	}

	limited := io.LimitReader(r, MaxUploadBytes+1)
	written, copyErr := io.Copy(tmp, limited)
	closeErr := tmp.Close()
	if copyErr != nil {
		cleanup()
		return "", fmt.Errorf("save upload: %w", copyErr)
	}
	if closeErr != nil {
		cleanup()
		return "", fmt.Errorf("close upload: %w", closeErr)
	}
	if written > MaxUploadBytes {
		cleanup()
		return "", errors.New("file exceeds 200 MB limit")
	}
	if written == 0 {
		cleanup()
		return "", errors.New("file is empty")
	}
	_ = os.Chmod(tmpName, 0o644)

	finalName := uniqueFilename(l.musicDir, cleanName)
	destPath := filepath.Join(l.musicDir, finalName)
	if err := os.Rename(tmpName, destPath); err != nil {
		cleanup()
		return "", fmt.Errorf("finalize upload: %w", err)
	}
	l.Invalidate()
	return finalName, nil
}

// RenameFile renames an existing file within its same directory, preserving valid audio extensions
// and preventing overwrites or path traversal.
func (l *Library) RenameFile(rel, newName string) (string, error) {
	oldPath, err := l.SafePath(rel)
	if err != nil {
		return "", err
	}
	oldExt := strings.ToLower(filepath.Ext(oldPath))
	rawName := strings.TrimSpace(newName)
	if rawName == "" {
		return "", errors.New("new name is required")
	}
	if strings.ContainsAny(rawName, `/\`) {
		return "", errors.New("new name cannot contain path separators")
	}
	if filepath.Ext(rawName) == "" {
		rawName += oldExt
	}
	cleanName, err := sanitizeFilenameWithExts(rawName, l.getExts())
	if err != nil {
		return "", err
	}

	dir := filepath.Dir(oldPath)
	newPath := filepath.Join(dir, cleanName)
	if strings.EqualFold(oldPath, newPath) && oldPath != newPath {
		// Allow case-only rename.
	} else if _, statErr := os.Stat(newPath); statErr == nil {
		return "", errors.New("a file with that name already exists")
	}
	if err := os.Rename(oldPath, newPath); err != nil {
		return "", fmt.Errorf("rename file: %w", err)
	}

	baseReal, _ := filepath.EvalSymlinks(l.musicDir)
	if baseReal == "" {
		baseReal, _ = filepath.Abs(l.musicDir)
	}
	newRel, err := filepath.Rel(baseReal, newPath)
	if err != nil {
		newRel = cleanName
	}
	l.Invalidate()
	return filepath.ToSlash(newRel), nil
}

// DeleteFile removes an audio file safely from MUSIC_DIR.
func (l *Library) DeleteFile(rel string) error {
	fullPath, err := l.SafePath(rel)
	if err != nil {
		return err
	}
	if err := os.Remove(fullPath); err != nil {
		return fmt.Errorf("delete file: %w", err)
	}
	l.Invalidate()
	return nil
}

// SanitizeFilename keeps readable UTF-8/spaces/dashes, strips path separators, control chars,
// and leading dots, and enforces an allowed audio extension.
func SanitizeFilename(raw string) (string, error) {
	return sanitizeFilenameWithExts(raw, allowedExts)
}

func sanitizeFilenameWithExts(raw string, exts map[string]bool) (string, error) {
	// Take basename across both Unix and Windows separators.
	name := strings.ReplaceAll(raw, "\\", "/")
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	var b strings.Builder
	for _, r := range name {
		if unicode.IsControl(r) || r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|' {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	cleaned = strings.TrimLeft(cleaned, ".")
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		return "", errors.New("invalid filename")
	}
	ext := strings.ToLower(filepath.Ext(cleaned))
	if !exts[ext] {
		return "", fmt.Errorf("unsupported file extension: %s", ext)
	}
	base := strings.TrimSpace(strings.TrimSuffix(cleaned, filepath.Ext(cleaned)))
	if base == "" {
		return "", errors.New("invalid filename")
	}
	return base + ext, nil
}

func uniqueFilename(dir, filename string) string {
	ext := filepath.Ext(filename)
	base := strings.TrimSuffix(filename, ext)
	candidate := filename
	for i := 1; i < 1000; i++ {
		if _, err := os.Stat(filepath.Join(dir, candidate)); errors.Is(err, os.ErrNotExist) {
			return candidate
		}
		candidate = fmt.Sprintf("%s (%d)%s", base, i, ext)
	}
	return fmt.Sprintf("%s (%d)%s", base, time.Now().Unix(), ext)
}

func splitArtistTitle(filename string) (artist, title string) {
	base := strings.TrimSuffix(filename, filepath.Ext(filename))
	if a, t, ok := strings.Cut(base, " - "); ok && strings.TrimSpace(t) != "" {
		return strings.TrimSpace(a), strings.TrimSpace(t)
	}
	return "", strings.TrimSpace(base)
}

// NormalizeTokens folds Vietnamese diacritics and splits text into lowercase alphanumeric words.
func NormalizeTokens(s string) []string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		if mapped, ok := vietnameseFold[r]; ok {
			b.WriteRune(mapped)
			continue
		}
		lr := unicode.ToLower(r)
		if mapped, ok := vietnameseFold[lr]; ok {
			b.WriteRune(mapped)
			continue
		}
		if unicode.IsLetter(lr) || unicode.IsDigit(lr) {
			b.WriteRune(lr)
		} else {
			b.WriteByte(' ')
		}
	}
	return strings.Fields(b.String())
}

// vietnameseFold maps precomposed Vietnamese (and common Latin-1) accented characters to ASCII.
var vietnameseFold = map[rune]rune{
	'à': 'a', 'á': 'a', 'ạ': 'a', 'ả': 'a', 'ã': 'a',
	'â': 'a', 'ầ': 'a', 'ấ': 'a', 'ậ': 'a', 'ẩ': 'a', 'ẫ': 'a',
	'ă': 'a', 'ằ': 'a', 'ắ': 'a', 'ặ': 'a', 'ẳ': 'a', 'ẵ': 'a',
	'è': 'e', 'é': 'e', 'ẹ': 'e', 'ẻ': 'e', 'ẽ': 'e',
	'ê': 'e', 'ề': 'e', 'ế': 'e', 'ệ': 'e', 'ể': 'e', 'ễ': 'e',
	'ì': 'i', 'í': 'i', 'ị': 'i', 'ỉ': 'i', 'ĩ': 'i',
	'ò': 'o', 'ó': 'o', 'ọ': 'o', 'ỏ': 'o', 'õ': 'o',
	'ô': 'o', 'ồ': 'o', 'ố': 'o', 'ộ': 'o', 'ổ': 'o', 'ỗ': 'o',
	'ơ': 'o', 'ờ': 'o', 'ớ': 'o', 'ợ': 'o', 'ở': 'o', 'ỡ': 'o',
	'ù': 'u', 'ú': 'u', 'ụ': 'u', 'ủ': 'u', 'ũ': 'u',
	'ư': 'u', 'ừ': 'u', 'ứ': 'u', 'ự': 'u', 'ử': 'u', 'ữ': 'u',
	'ỳ': 'y', 'ý': 'y', 'ỵ': 'y', 'ỷ': 'y', 'ỹ': 'y',
	'đ': 'd', 'Đ': 'd',
	'À': 'a', 'Á': 'a', 'Ạ': 'a', 'Ả': 'a', 'Ã': 'a',
	'Â': 'a', 'Ầ': 'a', 'Ấ': 'a', 'Ậ': 'a', 'Ẩ': 'a', 'Ẫ': 'a',
	'Ă': 'a', 'Ằ': 'a', 'Ắ': 'a', 'Ặ': 'a', 'Ẳ': 'a', 'Ẵ': 'a',
	'È': 'e', 'É': 'e', 'Ẹ': 'e', 'Ẻ': 'e', 'Ẽ': 'e',
	'Ê': 'e', 'Ề': 'e', 'Ế': 'e', 'Ệ': 'e', 'Ể': 'e', 'Ễ': 'e',
	'Ì': 'i', 'Í': 'i', 'Ị': 'i', 'Ỉ': 'i', 'Ĩ': 'i',
	'Ò': 'o', 'Ó': 'o', 'Ọ': 'o', 'Ỏ': 'o', 'Õ': 'o',
	'Ô': 'o', 'Ồ': 'o', 'Ố': 'o', 'Ộ': 'o', 'Ổ': 'o', 'Ỗ': 'o',
	'Ơ': 'o', 'Ờ': 'o', 'Ớ': 'o', 'Ợ': 'o', 'Ở': 'o', 'Ỡ': 'o',
	'Ù': 'u', 'Ú': 'u', 'Ụ': 'u', 'Ủ': 'u', 'Ũ': 'u',
	'Ư': 'u', 'Ừ': 'u', 'Ứ': 'u', 'Ự': 'u', 'Ử': 'u', 'Ữ': 'u',
	'Ỳ': 'y', 'Ý': 'y', 'Ỵ': 'y', 'Ỷ': 'y', 'Ỹ': 'y',
}
