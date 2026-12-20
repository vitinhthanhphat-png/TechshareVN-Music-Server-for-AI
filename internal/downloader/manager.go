package downloader

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/library"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/loghub"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/security"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/ytdlp"
)

const (
	maxConcurrentDownloads = 2
	maxRetainedJobs        = 100
)

var validQualities = map[string]bool{
	"mp3_192": true,
	"mp3_320": true,
	"720p":    true,
	"1080p":   true,
	"1440p":   true,
	"2160p":   true,
}

// Job represents one background YouTube audio/video download task.
type Job struct {
	ID          string  `json:"id"`
	VideoID     string  `json:"video_id"`
	URL         string  `json:"url"`
	Title       string  `json:"title"`
	Quality     string  `json:"quality"`
	Target      string  `json:"target"` // "music" | "video"
	AutoBrowser bool    `json:"auto_browser"`
	DeleteAfter bool    `json:"delete_after"`
	Status      string  `json:"status"` // "queued" | "downloading" | "merging" | "done" | "error" | "canceled"
	Progress    float64 `json:"progress"`
	Speed       string  `json:"speed"`
	ETA         string  `json:"eta"`
	FileRel     string  `json:"file_rel"`
	FileName    string  `json:"file_name"`
	FileSize    int64   `json:"file_size"`
	Error       string  `json:"error"`
	CreatedAt   string  `json:"created_at"`
	UpdatedAt   string  `json:"updated_at"`
}

// EnqueueRequest describes a download request submitted from the Web Admin UI.
type EnqueueRequest struct {
	URL         string `json:"url"`
	VideoID     string `json:"video_id"`
	Title       string `json:"title"`
	Quality     string `json:"quality"`
	AutoBrowser bool   `json:"auto_browser"`
	DeleteAfter bool   `json:"delete_after"`
}

// Manager runs up to 2 concurrent yt-dlp downloads into musicLib or videoLib.
type Manager struct {
	ytdlpMgr  *ytdlp.Manager
	musicLib  *library.Library
	videoLib  *library.Library
	ffmpegBin string
	log       *loghub.Hub

	ctx    context.Context
	cancel context.CancelFunc
	sem    chan struct{}

	mu      sync.RWMutex
	jobs    map[string]*Job
	order   []string
	cancels map[string]context.CancelFunc
}

// NewManager creates a background download Manager.
func NewManager(ytdlpMgr *ytdlp.Manager, musicLib, videoLib *library.Library, ffmpegBin string, log *loghub.Hub) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{
		ytdlpMgr:  ytdlpMgr,
		musicLib:  musicLib,
		videoLib:  videoLib,
		ffmpegBin: ffmpegBin,
		log:       log,
		ctx:       ctx,
		cancel:    cancel,
		sem:       make(chan struct{}, maxConcurrentDownloads),
		jobs:      make(map[string]*Job),
		cancels:   make(map[string]context.CancelFunc),
	}
}

// Close cancels all queued and active downloads.
func (m *Manager) Close() {
	m.cancel()
	m.mu.Lock()
	for _, fn := range m.cancels {
		fn()
	}
	m.mu.Unlock()
}

// Enqueue validates and schedules a single download job.
func (m *Manager) Enqueue(req EnqueueRequest) (*Job, error) {
	q := strings.ToLower(strings.TrimSpace(req.Quality))
	if !validQualities[q] {
		return nil, fmt.Errorf("invalid quality %q", req.Quality)
	}
	vid := strings.TrimSpace(req.VideoID)
	rawURL, normErr := NormalizeVideoURL(req.URL, vid)
	if normErr != nil {
		return nil, normErr
	}
	if err := security.ValidateExternalURL(rawURL); err != nil {
		return nil, fmt.Errorf("blocked URL: %w", err)
	}
	target := "video"
	if strings.HasPrefix(q, "mp3_") {
		target = "music"
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		if vid != "" {
			title = vid
		} else {
			title = rawURL
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	job := &Job{
		ID:          newJobID(),
		VideoID:     vid,
		URL:         rawURL,
		Title:       title,
		Quality:     q,
		Target:      target,
		AutoBrowser: req.AutoBrowser || req.DeleteAfter,
		DeleteAfter: req.DeleteAfter,
		Status:      "queued",
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	jobCtx, jobCancel := context.WithCancel(m.ctx)
	m.mu.Lock()
	m.jobs[job.ID] = job
	m.order = append(m.order, job.ID)
	m.cancels[job.ID] = jobCancel
	m.pruneLocked()
	cp := *job
	m.mu.Unlock()

	if m.log != nil {
		m.log.Info("download queued: %s (%s -> %s)", title, q, target)
	}
	go m.runJob(jobCtx, job.ID)
	return &cp, nil
}

// EnqueueBatch schedules multiple download jobs sequentially into the queue.
func (m *Manager) EnqueueBatch(reqs []EnqueueRequest) ([]*Job, error) {
	if len(reqs) == 0 {
		return nil, errors.New("no items to download")
	}
	if len(reqs) > 200 {
		return nil, errors.New("maximum 200 items per batch")
	}
	out := make([]*Job, 0, len(reqs))
	for _, r := range reqs {
		j, err := m.Enqueue(r)
		if err != nil {
			continue
		}
		out = append(out, j)
	}
	if len(out) == 0 {
		return nil, errors.New("no valid items could be queued")
	}
	return out, nil
}

// List returns snapshots of all retained jobs, newest first.
func (m *Manager) List() []*Job {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*Job, 0, len(m.order))
	for i := len(m.order) - 1; i >= 0; i-- {
		if j, ok := m.jobs[m.order[i]]; ok {
			cp := *j
			out = append(out, &cp)
		}
	}
	return out
}

// Get returns a snapshot of one job by ID.
func (m *Manager) Get(id string) (*Job, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	j, ok := m.jobs[id]
	if !ok {
		return nil, false
	}
	cp := *j
	return &cp, true
}

// ActiveCount returns the number of queued, downloading, or merging jobs.
func (m *Manager) ActiveCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	n := 0
	for _, j := range m.jobs {
		if j.Status == "queued" || j.Status == "downloading" || j.Status == "merging" {
			n++
		}
	}
	return n
}

// Cancel cancels a queued or running job by ID.
func (m *Manager) Cancel(id string) bool {
	m.mu.Lock()
	j, ok := m.jobs[id]
	if !ok {
		m.mu.Unlock()
		return false
	}
	if j.Status == "done" || j.Status == "error" || j.Status == "canceled" {
		m.mu.Unlock()
		return false
	}
	j.Status = "canceled"
	j.Speed = ""
	j.ETA = ""
	j.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	cancelFn := m.cancels[id]
	m.mu.Unlock()
	if cancelFn != nil {
		cancelFn()
	}
	return true
}

// ClearCompleted removes finished (done/error/canceled) jobs, or a single finished job if id is set.
func (m *Manager) ClearCompleted(id string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	removed := 0
	keep := make([]string, 0, len(m.order))
	for _, jid := range m.order {
		j, ok := m.jobs[jid]
		if !ok {
			continue
		}
		isDone := j.Status == "done" || j.Status == "error" || j.Status == "canceled"
		if id != "" {
			if jid == id && isDone {
				delete(m.jobs, jid)
				delete(m.cancels, jid)
				removed++
				continue
			}
			keep = append(keep, jid)
			continue
		}
		if isDone {
			delete(m.jobs, jid)
			delete(m.cancels, jid)
			removed++
			continue
		}
		keep = append(keep, jid)
	}
	m.order = keep
	return removed
}

// ResolveJobFile validates and returns the absolute file path, download filename, and target scope.
func (m *Manager) ResolveJobFile(id string) (absPath, fileName, scope string, err error) {
	j, ok := m.Get(id)
	if !ok {
		return "", "", "", errors.New("job not found")
	}
	if j.Status != "done" || j.FileRel == "" {
		return "", "", "", errors.New("download is not finished")
	}
	lib := m.videoLib
	scope = "video"
	if j.Target == "music" {
		lib = m.musicLib
		scope = "music"
	}
	abs, err := lib.SafePath(j.FileRel)
	if err != nil {
		return "", "", "", errors.New("downloaded file no longer exists")
	}
	name := j.FileName
	if name == "" {
		name = filepath.Base(abs)
	}
	return abs, name, scope, nil
}

// InvalidateTargetLibrary invalidates the music or video library cache after deleting a file.
func (m *Manager) InvalidateTargetLibrary(scope string) {
	if scope == "music" {
		m.musicLib.Invalidate()
	} else {
		m.videoLib.Invalidate()
	}
}

func (m *Manager) pruneLocked() {
	if len(m.order) <= maxRetainedJobs {
		return
	}
	excess := len(m.order) - maxRetainedJobs
	keep := make([]string, 0, len(m.order))
	for _, jid := range m.order {
		j, ok := m.jobs[jid]
		if !ok {
			continue
		}
		isDone := j.Status == "done" || j.Status == "error" || j.Status == "canceled"
		if excess > 0 && isDone {
			delete(m.jobs, jid)
			delete(m.cancels, jid)
			excess--
			continue
		}
		keep = append(keep, jid)
	}
	m.order = keep
}

func (m *Manager) runJob(ctx context.Context, id string) {
	// Wait for concurrency slot while respecting cancellation.
	select {
	case m.sem <- struct{}{}:
		defer func() { <-m.sem }()
	case <-ctx.Done():
		m.finishJob(id, "canceled", "", "", 0, "")
		return
	}

	m.mu.Lock()
	j, ok := m.jobs[id]
	if !ok || j.Status == "canceled" {
		m.mu.Unlock()
		return
	}
	j.Status = "downloading"
	j.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	jobSnap := *j
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		delete(m.cancels, id)
		m.mu.Unlock()
	}()

	pyBin := m.ytdlpMgr.PythonBin()
	if pyBin == "" {
		m.finishJob(id, "error", "", "", 0, "python binary not found")
		return
	}
	targetLib := m.videoLib
	if jobSnap.Target == "music" {
		targetLib = m.musicLib
	}
	targetDir := targetLib.Dir()
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		m.finishJob(id, "error", "", "", 0, fmt.Sprintf("cannot create target dir: %v", err))
		return
	}

	cookieTmp, cleanupCookie := snapshotCookieTemp(m.ytdlpMgr.CookiesPath())
	defer cleanupCookie()
	hasCookies := cookieTmp != ""

	strategies := buildDownloadStrategies(jobSnap.URL, jobSnap.Quality, targetDir, cookieTmp, m.ffmpegBin)
	var (
		fp      string
		lastMsg string
	)
	for i, strat := range strategies {
		if ctx.Err() != nil {
			cleanupPartFiles(targetDir, jobSnap.VideoID)
			m.finishJob(id, "canceled", "", "", 0, "")
			return
		}
		if m.log != nil {
			m.log.Info("download attempt %d/%d (%s): %s [%s]", i+1, len(strategies), strat.Name, jobSnap.Title, jobSnap.Quality)
		}
		attemptFP, errLines, attemptErr := m.runSingleAttempt(ctx, id, jobSnap.Quality, pyBin, strat.Args)
		if ctx.Err() != nil {
			cleanupPartFiles(targetDir, jobSnap.VideoID)
			m.finishJob(id, "canceled", "", "", 0, "")
			return
		}
		if attemptErr == nil {
			fp = attemptFP
			lastMsg = ""
			break
		}
		cleanupPartFiles(targetDir, jobSnap.VideoID)
		lastMsg = summarizeDownloadError(errLines, attemptErr.Error(), jobSnap.Quality, hasCookies)
		if i < len(strategies)-1 {
			m.mu.Lock()
			if cur, exists := m.jobs[id]; exists && cur.Status != "canceled" {
				cur.Status = "downloading"
				cur.Progress = 0
				cur.Speed = ""
				cur.ETA = ""
				cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			}
			m.mu.Unlock()
			if m.log != nil {
				m.log.Warn("download attempt %d/%d (%s) failed for %s [%s]: %s", i+1, len(strategies), strat.Name, jobSnap.Title, jobSnap.Quality, lastMsg)
			}
		}
	}

	if lastMsg != "" {
		if m.log != nil {
			m.log.Error("download failed (%s, %s): %s", jobSnap.Title, jobSnap.Quality, lastMsg)
		}
		m.finishJob(id, "error", "", "", 0, lastMsg)
		return
	}

	var rel string
	var fileName string
	var fileSize int64
	if fp != "" {
		if r, rErr := filepath.Rel(targetDir, fp); rErr == nil && !strings.HasPrefix(r, "..") {
			if fi, sErr := os.Stat(fp); sErr == nil && !fi.IsDir() {
				rel = filepath.ToSlash(r)
				fileName = filepath.Base(fp)
				fileSize = fi.Size()
			}
		}
	}
	if rel == "" && jobSnap.VideoID != "" {
		// Fallback lookup by [VideoID] suffix inside targetDir.
		if entries, rErr := os.ReadDir(targetDir); rErr == nil {
			needle := "[" + jobSnap.VideoID + "]."
			for _, e := range entries {
				if e.IsDir() || strings.HasSuffix(e.Name(), ".part") || strings.HasSuffix(e.Name(), ".ytdl") {
					continue
				}
				if strings.Contains(e.Name(), needle) {
					if fi, sErr := e.Info(); sErr == nil {
						rel = e.Name()
						fileName = e.Name()
						fileSize = fi.Size()
						break
					}
				}
			}
		}
	}
	if rel == "" {
		m.finishJob(id, "error", "", "", 0, "download completed but output file was not found")
		return
	}

	targetLib.Invalidate()
	if m.log != nil {
		m.log.Info("download complete: %s (%s, %.1f MB)", fileName, jobSnap.Quality, float64(fileSize)/(1024*1024))
	}
	m.finishJob(id, "done", rel, fileName, fileSize, "")
}

func (m *Manager) runSingleAttempt(ctx context.Context, id, quality, pyBin string, args []string) (string, []string, error) {
	cmd := exec.CommandContext(ctx, pyBin, args...)
	cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+m.ytdlpMgr.XDGConfigHome(), "PYTHONUNBUFFERED=1")

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdout.Close()
		return "", nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		_ = stderr.Close()
		return "", nil, err
	}

	var (
		finalPathMu sync.Mutex
		finalPath   string
		errTailMu   sync.Mutex
		errLines    []string
	)
	recordErr := func(line string) {
		line = strings.TrimSpace(line)
		if line == "" {
			return
		}
		errTailMu.Lock()
		errLines = append(errLines, line)
		if len(errLines) > 16 {
			errLines = errLines[len(errLines)-16:]
		}
		errTailMu.Unlock()
	}
	handleLine := func(line string, isErr bool) {
		line = strings.TrimSpace(line)
		if line == "" {
			return
		}
		if pct, speed, eta, ok := parseProgressLine(line); ok {
			m.mu.Lock()
			if cur, exists := m.jobs[id]; exists && cur.Status != "canceled" {
				if cur.Status == "queued" {
					cur.Status = "downloading"
				}
				if pct > cur.Progress || cur.Status == "downloading" {
					cur.Progress = pct
				}
				if speed != "" {
					cur.Speed = speed
				}
				if eta != "" {
					cur.ETA = eta
				}
				cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			}
			m.mu.Unlock()
			return
		}
		if strings.HasPrefix(line, "TSVN_FMT|") {
			info := strings.TrimSpace(strings.TrimPrefix(line, "TSVN_FMT|"))
			if info != "" && m.log != nil {
				m.log.Info("download stream selected (%s): %s", quality, info)
			}
			return
		}
		if strings.HasPrefix(line, "TSVN_FILE|") {
			p := strings.TrimSpace(strings.TrimPrefix(line, "TSVN_FILE|"))
			if p != "" {
				finalPathMu.Lock()
				finalPath = p
				finalPathMu.Unlock()
			}
			return
		}
		if strings.Contains(line, "[Merger]") || strings.Contains(line, "[ExtractAudio]") || strings.Contains(line, "[Fixup") {
			m.mu.Lock()
			if cur, exists := m.jobs[id]; exists && cur.Status != "canceled" {
				cur.Status = "merging"
				if cur.Progress < 99 {
					cur.Progress = 99
				}
				cur.Speed = ""
				cur.ETA = ""
				cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			}
			m.mu.Unlock()
			return
		}
		if isErr || strings.HasPrefix(line, "ERROR:") {
			recordErr(line)
		}
	}

	var wg sync.WaitGroup
	wg.Add(2)
	scan := func(r io.Reader, isErr bool) {
		defer wg.Done()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 16*1024), 512*1024)
		for sc.Scan() {
			handleLine(sc.Text(), isErr)
		}
	}
	go scan(stdout, false)
	go scan(stderr, true)

	wg.Wait()
	waitErr := cmd.Wait()

	finalPathMu.Lock()
	fp := finalPath
	finalPathMu.Unlock()
	errTailMu.Lock()
	errsCopy := append([]string(nil), errLines...)
	errTailMu.Unlock()
	return fp, errsCopy, waitErr
}

func (m *Manager) finishJob(id, status, fileRel, fileName string, fileSize int64, errMsg string) {
	m.mu.Lock()
	if j, ok := m.jobs[id]; ok {
		j.Status = status
		j.Speed = ""
		j.ETA = ""
		if status == "done" {
			j.Progress = 100
			j.FileRel = fileRel
			j.FileName = fileName
			j.FileSize = fileSize
			j.Error = ""
		} else if errMsg != "" {
			j.Error = errMsg
		}
		j.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	m.mu.Unlock()
}

type downloadStrategy struct {
	Name string
	Args []string
}

func qualityHeightBounds(quality string) (minH, maxH int) {
	switch quality {
	case "720p":
		return 680, 900
	case "1080p":
		return 1000, 1250
	case "1440p":
		return 1350, 1700
	case "2160p":
		return 2000, 2600
	default:
		return 0, 1250
	}
}

func buildDownloadStrategies(rawURL, quality, targetDir, cookieTmp, ffmpegBin string) []downloadStrategy {
	outTmpl := filepath.Join(targetDir, "%(title).120B [%(id)s].%(ext)s")
	denoPath, _ := exec.LookPath("deno")

	makeBase := func(includeCookies bool, clientArg string) []string {
		args := []string{
			"-m", "yt_dlp",
			"--no-playlist",
			"--newline",
			"--color", "no_color",
			"--windows-filenames",
			"--concurrent-fragments", "4",
			"--retries", "3",
			"--fragment-retries", "5",
			"--progress-template", "download:TSVN_PROG|%(progress._percent_str)s|%(progress._speed_str)s|%(progress._eta_str)s",
			"--print", "before_dl:TSVN_FMT|%(format_id)s|%(vcodec)s|%(acodec)s|%(height)s|%(protocol)s",
			"--print", "after_move:TSVN_FILE|%(filepath)s",
		}
		if ffmpegBin != "" {
			args = append(args, "--ffmpeg-location", ffmpegBin)
		}
		if denoPath != "" {
			args = append(args, "--js-runtimes", "deno:"+denoPath, "--remote-components", "ejs:github")
		}
		if includeCookies && cookieTmp != "" {
			args = append(args, "--cookies", cookieTmp)
		}
		if clientArg != "" {
			args = append(args, "--extractor-args", clientArg)
		}
		return args
	}

	isAudio := quality == "mp3_192" || quality == "mp3_320"
	bitrate := "192K"
	if quality == "mp3_320" {
		bitrate = "320K"
	}
	minH, maxH := qualityHeightBounds(quality)

	appendVideoMergeArgs := func(args []string) []string {
		return append(args,
			"--merge-output-format", "mp4",
			"--postprocessor-args", "Merger+ffmpeg_i:-fflags +genpts",
			"--postprocessor-args", "Merger+ffmpeg_o:-movflags +faststart",
		)
	}

	buildSafariHLS := func() downloadStrategy {
		s := makeBase(true, "youtube:player_client=web_safari")
		if isAudio {
			s = append(s,
				"-f", "bestaudio[protocol^=m3u8]/best[protocol^=m3u8][acodec!=none]/bestaudio/best",
				"-x", "--audio-format", "mp3", "--audio-quality", bitrate,
				"--embed-metadata",
			)
		} else if quality == "720p" {
			s = append(s,
				"-f", fmt.Sprintf("bestvideo[protocol^=m3u8][height<=%d][vcodec^=avc1]+bestaudio[protocol^=m3u8]/bestvideo[protocol^=m3u8][height<=%d][dynamic_range=SDR]+bestaudio[protocol^=m3u8]/bestvideo[protocol^=m3u8][height<=%d]+bestaudio[protocol^=m3u8]/best[protocol^=m3u8][height<=%d][acodec!=none][vcodec!=none]", maxH, maxH, maxH, maxH),
			)
			s = appendVideoMergeArgs(s)
		} else if quality == "1080p" {
			s = append(s,
				"-f", fmt.Sprintf("bestvideo[protocol^=m3u8][height<=%d][height>=%d][vcodec^=avc1]+bestaudio[protocol^=m3u8]/bestvideo[protocol^=m3u8][height<=%d][height>=%d][dynamic_range=SDR]+bestaudio[protocol^=m3u8]/bestvideo[protocol^=m3u8][height<=%d][height>=%d]+bestaudio[protocol^=m3u8]/best[protocol^=m3u8][height<=%d][height>=%d][acodec!=none][vcodec!=none]", maxH, minH, maxH, minH, maxH, minH, maxH, minH),
			)
			s = appendVideoMergeArgs(s)
		} else {
			// 1440p / 2160p: prefer SDR HLS streams.
			s = append(s,
				"-f", fmt.Sprintf("bestvideo[protocol^=m3u8][height<=%d][height>=%d][dynamic_range=SDR]+bestaudio[protocol^=m3u8]/bestvideo[protocol^=m3u8][height<=%d][height>=%d]+bestaudio[protocol^=m3u8]/best[protocol^=m3u8][height<=%d][height>=%d][acodec!=none][vcodec!=none]", maxH, minH, maxH, minH, maxH, minH),
			)
			s = appendVideoMergeArgs(s)
		}
		s = append(s, "-o", outTmpl, rawURL)
		return downloadStrategy{Name: "web_safari-hls", Args: s}
	}

	buildAndroidVR := func() downloadStrategy {
		// Intentionally omit --cookies because yt-dlp skips android_vr when cookies are passed.
		s := makeBase(false, "youtube:player_client=android_vr")
		if isAudio {
			s = append(s,
				"-f", "bestaudio/best",
				"-x", "--audio-format", "mp3", "--audio-quality", bitrate,
				"--embed-metadata",
			)
		} else if quality == "720p" {
			s = append(s,
				"-f", fmt.Sprintf("bestvideo[height<=%d][vcodec^=avc1]+bestaudio[acodec^=mp4a]/bestvideo[height<=%d][dynamic_range=SDR]+bestaudio[ext=m4a]/bestvideo[height<=%d]+bestaudio[ext=m4a]/bestvideo[height<=%d]+bestaudio/best[height<=%d]", maxH, maxH, maxH, maxH, maxH),
			)
			s = appendVideoMergeArgs(s)
		} else if quality == "1080p" {
			s = append(s,
				"-f", fmt.Sprintf("bestvideo[height<=%d][height>=%d][vcodec^=avc1]+bestaudio[acodec^=mp4a]/bestvideo[height<=%d][height>=%d][dynamic_range=SDR]+bestaudio[ext=m4a]/bestvideo[height<=%d][height>=%d]+bestaudio[ext=m4a]/bestvideo[height<=%d][height>=%d]+bestaudio/best[height<=%d][height>=%d]", maxH, minH, maxH, minH, maxH, minH, maxH, minH, maxH, minH),
			)
			s = appendVideoMergeArgs(s)
		} else {
			// 1440p / 2160p: clean non-fragmented DASH with exact byte size & SDR VP9+AAC priority.
			s = append(s,
				"-f", fmt.Sprintf("bestvideo[height<=%d][height>=%d][dynamic_range=SDR][vcodec^=vp09]+bestaudio[acodec^=mp4a]/bestvideo[height<=%d][height>=%d][dynamic_range=SDR]+bestaudio[ext=m4a]/bestvideo[height<=%d][height>=%d]+bestaudio[ext=m4a]/bestvideo[height<=%d][height>=%d]+bestaudio", maxH, minH, maxH, minH, maxH, minH, maxH, minH),
			)
			s = appendVideoMergeArgs(s)
		}
		s = append(s, "-o", outTmpl, rawURL)
		return downloadStrategy{Name: "android_vr", Args: s}
	}

	buildFallbackAuto := func() downloadStrategy {
		s := makeBase(true, "youtube:player_client=web_safari,mweb,web,tv_simply,default")
		if isAudio {
			s = append(s,
				"-f", "bestaudio[protocol^=m3u8]/bestaudio/best",
				"-x", "--audio-format", "mp3", "--audio-quality", bitrate,
				"--embed-metadata",
			)
		} else {
			s = append(s,
				"-f", fmt.Sprintf("bestvideo[height<=%d][dynamic_range=SDR][vcodec^=avc1]+bestaudio[acodec^=mp4a]/bestvideo[protocol^=m3u8][height<=%d][dynamic_range=SDR]+bestaudio[protocol^=m3u8]/bestvideo[protocol^=m3u8][height<=%d]+bestaudio[protocol^=m3u8]/best[protocol^=m3u8][height<=%d][acodec!=none][vcodec!=none]/bestvideo[height<=%d]+bestaudio[ext=m4a]/bestvideo[height<=%d]+bestaudio/best[height<=%d]", maxH, maxH, maxH, maxH, maxH, maxH, maxH),
			)
			s = appendVideoMergeArgs(s)
		}
		s = append(s, "-o", outTmpl, rawURL)
		return downloadStrategy{Name: "fallback-auto", Args: s}
	}

	// For 2K/4K (1440p/2160p), try android_vr DASH first for clean timestamps & exact sizes;
	// for MP3/720p/1080p, keep web_safari HLS first.
	if quality == "1440p" || quality == "2160p" {
		return []downloadStrategy{
			buildAndroidVR(),
			buildSafariHLS(),
			buildFallbackAuto(),
		}
	}
	return []downloadStrategy{
		buildSafariHLS(),
		buildAndroidVR(),
		buildFallbackAuto(),
	}
}

func summarizeDownloadError(errLines []string, fallback, quality string, hasCookies bool) string {
	var fatal []string
	var nonNoisy []string
	for _, line := range errLines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "ERROR:") {
			fatal = append(fatal, trimmed)
			continue
		}
		if strings.Contains(trimmed, "SABR-only") || strings.Contains(trimmed, "issues/12482") {
			continue
		}
		nonNoisy = append(nonNoisy, trimmed)
	}
	var msg string
	switch {
	case len(fatal) > 0:
		msg = strings.Join(fatal, " | ")
	case len(nonNoisy) > 0:
		msg = strings.Join(nonNoisy, " | ")
	default:
		msg = strings.TrimSpace(fallback)
	}
	if len(msg) > 280 {
		msg = "..." + msg[len(msg)-277:]
	}
	if strings.Contains(msg, "403") && (quality == "1440p" || quality == "2160p") && !hasCookies {
		msg += " (Gợi ý: thử 1080p hoặc nạp cookies.txt)"
	}
	return msg
}

// NormalizeVideoURL turns a valid YouTube ID or http/https URL into a normalized URL.
func NormalizeVideoURL(rawURL, videoID string) (string, error) {
	u := strings.TrimSpace(rawURL)
	v := strings.TrimSpace(videoID)
	if u == "" && v == "" {
		return "", errors.New("missing url or video_id")
	}
	if u == "" {
		if !security.ValidYouTubeID(v) {
			return "", errors.New("invalid YouTube video id")
		}
		return "https://www.youtube.com/watch?v=" + v, nil
	}
	if security.ValidYouTubeID(u) {
		return "https://www.youtube.com/watch?v=" + u, nil
	}
	lower := strings.ToLower(u)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return "", errors.New("url must start with http:// or https://")
	}
	return u, nil
}

func parseProgressLine(line string) (pct float64, speed, eta string, ok bool) {
	if !strings.HasPrefix(line, "TSVN_PROG|") {
		return 0, "", "", false
	}
	parts := strings.Split(line, "|")
	if len(parts) < 4 {
		return 0, "", "", false
	}
	rawPct := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(parts[1]), "%"))
	if p, err := strconv.ParseFloat(rawPct, 64); err == nil {
		if p < 0 {
			p = 0
		} else if p > 100 {
			p = 100
		}
		pct = p
	}
	speed = strings.TrimSpace(parts[2])
	if speed == "NA" || speed == "Unknown" {
		speed = ""
	}
	eta = strings.TrimSpace(parts[3])
	if eta == "NA" || eta == "Unknown" {
		eta = ""
	}
	return pct, speed, eta, true
}

func cleanupPartFiles(dir, vid string) {
	if vid == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	needle := "[" + vid + "]"
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.Contains(name, needle) && (strings.HasSuffix(name, ".part") || strings.HasSuffix(name, ".ytdl") || strings.Contains(name, ".temp.")) {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

func snapshotCookieTemp(cookiePath string) (string, func()) {
	noop := func() {}
	if cookiePath == "" {
		return "", noop
	}
	data, err := os.ReadFile(cookiePath)
	if err != nil || len(data) == 0 {
		return "", noop
	}
	tmp, err := os.CreateTemp("", "tsvn_dl_cookies_*.txt")
	if err != nil {
		return "", noop
	}
	_ = tmp.Chmod(0o600)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return "", noop
	}
	_ = tmp.Close()
	name := tmp.Name()
	return name, func() { _ = os.Remove(name) }
}

func newJobID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
