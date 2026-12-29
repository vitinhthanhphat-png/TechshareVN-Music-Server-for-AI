package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/config"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/loghub"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/security"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/ytdlp"
)

const defaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Safari/537.36"

// ErrBusy is returned when all concurrent stream slots are occupied.
var ErrBusy = errors.New("server is busy, max concurrent streams reached")

// Streamer handles audio and video transcoding/proxying with concurrency limits.
type Streamer struct {
	ytdlp     *ytdlp.Manager
	log       *loghub.Hub
	ffmpegBin string

	semMu       sync.RWMutex
	sem         chan struct{}
	active      atomic.Int64
	proxyClient *http.Client
}

// NewStreamer creates a Streamer with a semaphore sized to maxStreams.
func NewStreamer(ytdlpMgr *ytdlp.Manager, ffmpegBin string, maxStreams int, log *loghub.Hub) *Streamer {
	maxStreams = config.ClampStreams(maxStreams)
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           security.SafeDialContext(dialer),
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   0, // Allow long-running video/audio stream bodies.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			return security.ValidateExternalURL(req.URL.String())
		},
	}
	return &Streamer{
		ytdlp:       ytdlpMgr,
		log:         log,
		ffmpegBin:   ffmpegBin,
		sem:         make(chan struct{}, maxStreams),
		proxyClient: client,
	}
}

// Resize updates the concurrency semaphore capacity cleanly for future streams.
func (s *Streamer) Resize(maxStreams int) {
	maxStreams = config.ClampStreams(maxStreams)
	s.semMu.Lock()
	if cap(s.sem) != maxStreams {
		s.sem = make(chan struct{}, maxStreams)
	}
	s.semMu.Unlock()
}

// Active returns the number of currently active streams.
func (s *Streamer) Active() int {
	return int(s.active.Load())
}

// MaxStreams returns the current semaphore capacity.
func (s *Streamer) MaxStreams() int {
	s.semMu.RLock()
	defer s.semMu.RUnlock()
	return cap(s.sem)
}

func (s *Streamer) tryAcquire() (func(), bool) {
	s.semMu.RLock()
	ch := s.sem
	s.semMu.RUnlock()
	select {
	case ch <- struct{}{}:
		s.active.Add(1)
		return func() {
			<-ch
			s.active.Add(-1)
		}, true
	default:
		return nil, false
	}
}

// StreamAudio resolves and transcodes audio to MP3 24kHz mono 64k for robot speakers.
// When startSec > 0, ffmpeg seeks before decoding (-ss).
func (s *Streamer) StreamAudio(w http.ResponseWriter, r *http.Request, vid, rawURL string, startSec int) error {
	if startSec < 0 {
		startSec = 0
	} else if startSec > 86400 {
		startSec = 86400
	}
	if vid != "" && !security.ValidYouTubeID(vid) {
		return errors.New("invalid YouTube video id")
	}
	if rawURL != "" {
		if err := security.ValidateExternalURL(rawURL); err != nil {
			return fmt.Errorf("blocked URL: %w", err)
		}
		if vid == "" {
			if resolvedURL, err := s.resolveSafeRedirects(r.Context(), rawURL); err != nil {
				return fmt.Errorf("blocked URL: %w", err)
			} else if resolvedURL != "" {
				rawURL = resolvedURL
			}
		}
	}
	if s.ffmpegBin == "" {
		return errors.New("ffmpeg not available")
	}
	release, ok := s.tryAcquire()
	if !ok {
		return ErrBusy
	}
	defer release()

	cacheKey := vid
	if cacheKey == "" {
		cacheKey = rawURL
	}

	var cmd *exec.Cmd
	var stdout io.ReadCloser
	var first []byte
	var title string
	var resFormatID string
	var resProtocol string
	var resDuration int
	var lastStderr string
	var lastErr error

	for attempt := 0; attempt < 2; attempt++ {
		res, err := s.ytdlp.ResolveAudioWithFallback(r.Context(), vid, rawURL, attempt > 0 && vid != "")
		if err != nil {
			if r.Context().Err() != nil {
				return r.Context().Err()
			}
			lastErr = err
			if attempt == 0 && vid != "" {
				s.log.Warn("resolve audio attempt 1 failed for %s: %v", vid, err)
				s.ytdlp.Invalidate(cacheKey)
				continue
			}
			break
		}
		if err := security.ValidateExternalURL(res.URL); err != nil {
			return fmt.Errorf("blocked resolved stream URL: %w", err)
		}
		title = res.Title
		resFormatID = res.FormatID
		resProtocol = res.Protocol
		resDuration = res.Duration

		args := []string{
			"-hide_banner", "-loglevel", "error",
			"-protocol_whitelist", "http,https,tcp,tls,crypto,data,hls",
			"-fflags", "+nobuffer",
			"-probesize", "131072",
			"-analyzeduration", "500000",
		}
		args = append(args, netOpts(res.URL, res.Protocol, res.HTTPHeaders)...)
		if startSec > 0 {
			args = append(args, "-ss", strconv.Itoa(startSec))
		}
		args = append(args, "-i", res.URL, "-vn", "-ac", "1", "-ar", "24000", "-b:a", "64k", "-f", "mp3", "pipe:1")

		stderrBuf := &limitedBuffer{max: 4096}
		c := exec.CommandContext(r.Context(), s.ffmpegBin, args...)
		c.Stderr = stderrBuf
		pipe, pipeErr := c.StdoutPipe()
		if pipeErr != nil {
			return pipeErr
		}
		if startErr := c.Start(); startErr != nil {
			_ = pipe.Close()
			return startErr
		}

		peek := make([]byte, 4096)
		n, _ := readAtLeastOneChunk(pipe, peek)
		if n > 0 {
			cmd = c
			stdout = pipe
			first = peek[:n]
			break
		}

		_ = c.Process.Kill()
		_ = c.Wait()
		if r.Context().Err() != nil {
			return r.Context().Err()
		}
		lastStderr = stderrBuf.Summary()
		if lastStderr != "" {
			s.log.Warn("ffmpeg audio attempt %d empty for %s (fmt=%s, proto=%s): %s", attempt+1, title, resFormatID, resProtocol, lastStderr)
		} else {
			s.log.Warn("ffmpeg audio attempt %d empty for %s (fmt=%s, proto=%s)", attempt+1, title, resFormatID, resProtocol)
		}
		if attempt == 0 {
			s.ytdlp.Invalidate(cacheKey)
			continue
		}
	}

	if cmd == nil {
		if vid != "" {
			s.log.Info("falling back to yt-dlp pipe for audio %s", vid)
			if err := s.streamAudioViaYtDlpPipe(w, r, vid, title); err == nil {
				return nil
			} else {
				if lastErr != nil {
					return fmt.Errorf("upstream audio stream unavailable (resolve: %v; pipe fallback: %w)", lastErr, err)
				}
				return fmt.Errorf("upstream audio stream returned no data (pipe fallback: %w)", err)
			}
		}
		if lastErr != nil {
			return lastErr
		}
		if lastStderr != "" {
			return fmt.Errorf("upstream audio stream returned no data (%s)", lastStderr)
		}
		return errors.New("upstream audio stream returned no data")
	}

	defer func() {
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		if cmd != nil {
			_ = cmd.Wait()
		}
	}()

	s.log.Info("stream audio (fmt=%s, proto=%s): %s", resFormatID, resProtocol, title)

	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "close")
	if resDuration > 0 {
		w.Header().Set("X-Duration-Seconds", strconv.Itoa(resDuration))
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	if _, err := w.Write(first); err != nil {
		return nil
	}
	if flusher != nil {
		flusher.Flush()
	}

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

// StreamVideo streams a YouTube video in progressive MP4 proxy mode (with Range seeking)
// or fragmented MP4 HLS/mux mode via ffmpeg. When startSec > 0, ffmpeg seeks via -ss.
func (s *Streamer) StreamVideo(w http.ResponseWriter, r *http.Request, vid, quality string, startSec int) error {
	if startSec < 0 {
		startSec = 0
	} else if startSec > 86400 {
		startSec = 86400
	}
	if !security.ValidYouTubeID(vid) {
		return errors.New("invalid YouTube video id")
	}
	if quality == "" {
		quality = "360"
	}
	if quality != "360" && quality != "480" && quality != "720" {
		return errors.New("quality must be 360, 480, or 720")
	}

	release, ok := s.tryAcquire()
	if !ok {
		return ErrBusy
	}
	defer release()

	cacheKey := vid + ":" + quality
	res, err := s.ytdlp.ResolveVideo(r.Context(), vid, quality)
	if err != nil {
		if r.Context().Err() != nil {
			return err
		}
		s.log.Warn("resolve video attempt 1 failed for %s (%sp): %v", vid, quality, err)
		s.ytdlp.Invalidate(cacheKey)
		res, err = s.ytdlp.ResolveVideoWithFallback(r.Context(), vid, quality, true)
		if err != nil {
			if r.Context().Err() != nil {
				return err
			}
			s.log.Info("falling back to yt-dlp pipe for video %s (%sp)", vid, quality)
			if pipeErr := s.streamVideoViaYtDlpPipe(w, r, vid, quality, vid); pipeErr == nil {
				return nil
			}
			return err
		}
	}

	if res.Mode == "hls" || (res.URL != "" && isHLSStream(res.URL, res.Protocol)) {
		return s.streamHLSVideo(w, r, vid, quality, cacheKey, res, startSec)
	}
	if res.URL != "" && s.ffmpegBin != "" {
		// Remux progressive MP4 through ffmpeg fragmented MP4 (-c:v copy) so t=0
		// gets identical instant-start, readAtLeastOneChunk validation, retry, and pipe fallback.
		return s.streamHLSVideo(w, r, vid, quality, cacheKey, res, startSec)
	}
	if res.Mode == "progressive" && res.URL != "" {
		return s.streamProgressiveVideo(w, r, vid, quality, cacheKey, res, startSec)
	}
	if res.Mode == "mux" && res.VideoURL != "" && res.AudioURL != "" {
		return s.streamMuxedVideo(w, r, vid, quality, cacheKey, res, startSec)
	}
	if res.URL != "" {
		return s.streamProgressiveVideo(w, r, vid, quality, cacheKey, res, startSec)
	}
	return errors.New("no playable video stream resolved")
}

func (s *Streamer) streamHLSVideo(w http.ResponseWriter, r *http.Request, vid, quality, cacheKey string, res ytdlp.VideoResult, startSec int) error {
	if s.ffmpegBin == "" {
		return errors.New("ffmpeg not available")
	}
	var cmd *exec.Cmd
	var stdout io.ReadCloser
	var first []byte
	title := res.Title
	var lastStderr string

	for attempt := 0; attempt < 2; attempt++ {
		if err := security.ValidateExternalURL(res.URL); err != nil {
			return fmt.Errorf("blocked video stream URL: %w", err)
		}

		args := []string{
			"-hide_banner", "-loglevel", "error",
			"-protocol_whitelist", "http,https,tcp,tls,crypto,data,hls",
			"-fflags", "+nobuffer",
			"-probesize", "524288",
			"-analyzeduration", "1000000",
		}
		args = append(args, netOpts(res.URL, res.Protocol, res.HTTPHeaders)...)
		if startSec > 0 {
			args = append(args, "-ss", strconv.Itoa(startSec))
		}
		args = append(args,
			"-i", res.URL,
			"-c:v", "copy",
			"-c:a", "aac", "-b:a", "128k",
			"-movflags", "frag_keyframe+empty_moov+default_base_moof",
			"-f", "mp4", "pipe:1",
		)

		stderrBuf := &limitedBuffer{max: 4096}
		c := exec.CommandContext(r.Context(), s.ffmpegBin, args...)
		c.Stderr = stderrBuf
		pipe, pipeErr := c.StdoutPipe()
		if pipeErr != nil {
			return pipeErr
		}
		if startErr := c.Start(); startErr != nil {
			_ = pipe.Close()
			return startErr
		}

		peek := make([]byte, 4096)
		n, _ := readAtLeastOneChunk(pipe, peek)
		if n > 0 {
			cmd = c
			stdout = pipe
			first = peek[:n]
			break
		}
		_ = c.Process.Kill()
		_ = c.Wait()
		if r.Context().Err() != nil {
			return r.Context().Err()
		}
		lastStderr = stderrBuf.Summary()
		if lastStderr != "" {
			s.log.Warn("ffmpeg hls attempt %d empty for %s (fmt=%s, proto=%s): %s", attempt+1, title, res.FormatID, res.Protocol, lastStderr)
		} else {
			s.log.Warn("ffmpeg hls attempt %d empty for %s (fmt=%s, proto=%s)", attempt+1, title, res.FormatID, res.Protocol)
		}
		if attempt == 0 {
			s.ytdlp.Invalidate(cacheKey)
			refreshed, refErr := s.ytdlp.ResolveVideoWithFallback(r.Context(), vid, quality, true)
			if refErr == nil {
				if refreshed.Mode == "hls" || (refreshed.URL != "" && isHLSStream(refreshed.URL, refreshed.Protocol)) {
					res = refreshed
					title = refreshed.Title
					continue
				}
				if refreshed.Mode == "progressive" && refreshed.URL != "" {
					return s.streamProgressiveVideo(w, r, vid, quality, cacheKey, refreshed, startSec)
				}
				if refreshed.Mode == "mux" && refreshed.VideoURL != "" && refreshed.AudioURL != "" {
					return s.streamMuxedVideo(w, r, vid, quality, cacheKey, refreshed, startSec)
				}
				if refreshed.URL != "" {
					return s.streamProgressiveVideo(w, r, vid, quality, cacheKey, refreshed, startSec)
				}
			}
		}
	}

	if cmd == nil {
		s.log.Info("falling back to yt-dlp pipe for video %s (%sp)", vid, quality)
		if err := s.streamVideoViaYtDlpPipe(w, r, vid, quality, title); err == nil {
			return nil
		} else {
			if lastStderr != "" {
				return fmt.Errorf("upstream hls video stream returned no data (direct: %s; pipe: %w)", lastStderr, err)
			}
			return fmt.Errorf("upstream hls video stream returned no data (pipe fallback: %w)", err)
		}
	}

	defer func() {
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		if cmd != nil {
			_ = cmd.Wait()
		}
	}()

	s.log.Info("stream video (hls %sp, fmt=%s): %s", quality, res.FormatID, title)

	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "close")
	if res.Duration > 0 {
		w.Header().Set("X-Duration-Seconds", strconv.Itoa(res.Duration))
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	if _, err := w.Write(first); err != nil {
		return nil
	}
	if flusher != nil {
		flusher.Flush()
	}

	buf := make([]byte, 32*1024)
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

func (s *Streamer) streamProgressiveVideo(w http.ResponseWriter, r *http.Request, vid, quality, cacheKey string, res ytdlp.VideoResult, startSec int) error {
	if isHLSStream(res.URL, res.Protocol) || startSec > 0 {
		return s.streamHLSVideo(w, r, vid, quality, cacheKey, res, startSec)
	}
	var resp *http.Response
	for attempt := 0; attempt < 2; attempt++ {
		if err := security.ValidateExternalURL(res.URL); err != nil {
			return fmt.Errorf("blocked video stream URL: %w", err)
		}
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, res.URL, nil)
		if err != nil {
			return err
		}
		applySafeHeaders(req.Header, res.HTTPHeaders)
		if req.Header.Get("User-Agent") == "" {
			req.Header.Set("User-Agent", defaultUserAgent)
		}
		if rng := r.Header.Get("Range"); rng != "" {
			req.Header.Set("Range", rng)
		}

		upstream, doErr := s.proxyClient.Do(req)
		if doErr != nil {
			if attempt == 0 {
				s.ytdlp.Invalidate(cacheKey)
				refreshed, refErr := s.ytdlp.ResolveVideoWithFallback(r.Context(), vid, quality, true)
				if refErr == nil {
					if refreshed.Mode == "hls" || (refreshed.URL != "" && isHLSStream(refreshed.URL, refreshed.Protocol)) {
						return s.streamHLSVideo(w, r, vid, quality, cacheKey, refreshed, startSec)
					}
					if refreshed.Mode == "mux" && refreshed.VideoURL != "" && refreshed.AudioURL != "" {
						return s.streamMuxedVideo(w, r, vid, quality, cacheKey, refreshed, startSec)
					}
					if refreshed.URL != "" {
						res = refreshed
						continue
					}
				}
			}
			return doErr
		}
		if upstream.StatusCode >= 400 {
			code := upstream.StatusCode
			_ = upstream.Body.Close()
			if (code == http.StatusForbidden || code == http.StatusGone) && attempt == 0 {
				s.ytdlp.Invalidate(cacheKey)
				refreshed, refErr := s.ytdlp.ResolveVideoWithFallback(r.Context(), vid, quality, true)
				if refErr == nil {
					if refreshed.Mode == "hls" || (refreshed.URL != "" && isHLSStream(refreshed.URL, refreshed.Protocol)) {
						return s.streamHLSVideo(w, r, vid, quality, cacheKey, refreshed, startSec)
					}
					if refreshed.Mode == "mux" && refreshed.VideoURL != "" && refreshed.AudioURL != "" {
						return s.streamMuxedVideo(w, r, vid, quality, cacheKey, refreshed, startSec)
					}
					if refreshed.URL != "" {
						res = refreshed
						continue
					}
				}
			}
			return fmt.Errorf("upstream video returned HTTP %d", code)
		}
		resp = upstream
		break
	}
	defer resp.Body.Close()

	s.log.Info("stream video (progressive %sp): %s", quality, res.Title)

	ctype := resp.Header.Get("Content-Type")
	if ctype == "" {
		ctype = "video/mp4"
	}
	w.Header().Set("Content-Type", ctype)
	if res.Duration > 0 {
		w.Header().Set("X-Duration-Seconds", strconv.Itoa(res.Duration))
	}
	if cl := resp.Header.Get("Content-Length"); cl != "" {
		w.Header().Set("Content-Length", cl)
	}
	if cr := resp.Header.Get("Content-Range"); cr != "" {
		w.Header().Set("Content-Range", cr)
	}
	if ar := resp.Header.Get("Accept-Ranges"); ar != "" {
		w.Header().Set("Accept-Ranges", ar)
	} else {
		w.Header().Set("Accept-Ranges", "bytes")
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	w.Header().Set("Access-Control-Expose-Headers", "Content-Length, Content-Range, Accept-Ranges")
	w.WriteHeader(resp.StatusCode)

	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		n, readErr := resp.Body.Read(buf)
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

func (s *Streamer) streamMuxedVideo(w http.ResponseWriter, r *http.Request, vid, quality, cacheKey string, res ytdlp.VideoResult, startSec int) error {
	if s.ffmpegBin == "" {
		return errors.New("ffmpeg not available")
	}
	var cmd *exec.Cmd
	var stdout io.ReadCloser
	var first []byte
	title := res.Title
	var lastStderr string

	for attempt := 0; attempt < 2; attempt++ {
		if err := security.ValidateExternalURL(res.VideoURL); err != nil {
			return fmt.Errorf("blocked video stream URL: %w", err)
		}
		if err := security.ValidateExternalURL(res.AudioURL); err != nil {
			return fmt.Errorf("blocked audio stream URL: %w", err)
		}

		args := []string{"-hide_banner", "-loglevel", "error"}
		args = append(args, "-protocol_whitelist", "http,https,tcp,tls,crypto,data,hls", "-fflags", "+nobuffer", "-probesize", "524288", "-analyzeduration", "1000000")
		args = append(args, netOpts(res.VideoURL, res.Protocol, res.HTTPHeaders)...)
		if startSec > 0 {
			args = append(args, "-ss", strconv.Itoa(startSec))
		}
		args = append(args, "-i", res.VideoURL)
		args = append(args, "-protocol_whitelist", "http,https,tcp,tls,crypto,data,hls", "-fflags", "+nobuffer", "-probesize", "524288", "-analyzeduration", "1000000")
		args = append(args, netOpts(res.AudioURL, res.Protocol, res.HTTPHeaders)...)
		if startSec > 0 {
			args = append(args, "-ss", strconv.Itoa(startSec))
		}
		args = append(args, "-i", res.AudioURL)
		args = append(args,
			"-c:v", "copy",
			"-c:a", "aac", "-b:a", "128k",
			"-movflags", "frag_keyframe+empty_moov+default_base_moof",
			"-f", "mp4", "pipe:1",
		)

		stderrBuf := &limitedBuffer{max: 4096}
		c := exec.CommandContext(r.Context(), s.ffmpegBin, args...)
		c.Stderr = stderrBuf
		pipe, pipeErr := c.StdoutPipe()
		if pipeErr != nil {
			return pipeErr
		}
		if startErr := c.Start(); startErr != nil {
			_ = pipe.Close()
			return startErr
		}

		peek := make([]byte, 4096)
		n, _ := readAtLeastOneChunk(pipe, peek)
		if n > 0 {
			cmd = c
			stdout = pipe
			first = peek[:n]
			break
		}
		_ = c.Process.Kill()
		_ = c.Wait()
		if r.Context().Err() != nil {
			return r.Context().Err()
		}
		lastStderr = stderrBuf.Summary()
		if lastStderr != "" {
			s.log.Warn("ffmpeg mux attempt %d empty for %s (fmt=%s, proto=%s): %s", attempt+1, title, res.FormatID, res.Protocol, lastStderr)
		} else {
			s.log.Warn("ffmpeg mux attempt %d empty for %s (fmt=%s, proto=%s)", attempt+1, title, res.FormatID, res.Protocol)
		}
		if attempt == 0 {
			s.ytdlp.Invalidate(cacheKey)
			refreshed, refErr := s.ytdlp.ResolveVideoWithFallback(r.Context(), vid, quality, true)
			if refErr == nil {
				if refreshed.Mode == "hls" || (refreshed.URL != "" && isHLSStream(refreshed.URL, refreshed.Protocol)) {
					return s.streamHLSVideo(w, r, vid, quality, cacheKey, refreshed, startSec)
				}
				if refreshed.Mode == "progressive" && refreshed.URL != "" {
					return s.streamProgressiveVideo(w, r, vid, quality, cacheKey, refreshed, startSec)
				}
				if refreshed.VideoURL != "" && refreshed.AudioURL != "" {
					res = refreshed
					title = refreshed.Title
					continue
				}
			}
		}
	}

	if cmd == nil {
		s.log.Info("falling back to yt-dlp pipe for video %s (%sp)", vid, quality)
		if err := s.streamVideoViaYtDlpPipe(w, r, vid, quality, title); err == nil {
			return nil
		} else {
			if lastStderr != "" {
				return fmt.Errorf("upstream muxed video stream returned no data (direct: %s; pipe: %w)", lastStderr, err)
			}
			return fmt.Errorf("upstream muxed video stream returned no data (pipe fallback: %w)", err)
		}
	}

	defer func() {
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		if cmd != nil {
			_ = cmd.Wait()
		}
	}()

	s.log.Info("stream video (mux %sp): %s", quality, title)

	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "close")
	if res.Duration > 0 {
		w.Header().Set("X-Duration-Seconds", strconv.Itoa(res.Duration))
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	if _, err := w.Write(first); err != nil {
		return nil
	}
	if flusher != nil {
		flusher.Flush()
	}

	buf := make([]byte, 32*1024)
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

func (s *Streamer) resolveSafeRedirects(parent context.Context, rawURL string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", defaultUserAgent)
	req.Header.Set("Range", "bytes=0-0")
	resp, err := s.proxyClient.Do(req)
	if err != nil {
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "blocked") || strings.Contains(msg, "only http") || strings.Contains(msg, "userinfo") || strings.Contains(msg, "redirects") {
			return "", err
		}
		// Non-security probe failures (e.g. timeout on quirky radio server) fall back to the already-validated URL.
		return rawURL, nil
	}
	_ = resp.Body.Close()
	finalURL := resp.Request.URL.String()
	if err := security.ValidateExternalURL(finalURL); err != nil {
		return "", err
	}
	return finalURL, nil
}

func readAtLeastOneChunk(r io.Reader, buf []byte) (int, error) {
	return r.Read(buf)
}

func (s *Streamer) streamAudioViaYtDlpPipe(w http.ResponseWriter, r *http.Request, vid, title string) error {
	pyBin := s.ytdlp.PythonBin()
	if pyBin == "" {
		return errors.New("python binary not available")
	}
	cookieTmp, cleanupCookie := snapshotCookieTemp(s.ytdlp.CookiesPath())
	defer cleanupCookie()

	ytArgs := buildYtDlpPipeArgs("bestaudio[protocol^=m3u8]/best[protocol^=m3u8][acodec!=none]/bestaudio[ext=m4a]/bestaudio[acodec=opus]/18/bestaudio/best", vid, cookieTmp)
	ytErrBuf := &limitedBuffer{max: 4096}
	ytCmd := exec.CommandContext(r.Context(), pyBin, ytArgs...)
	ytCmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+s.ytdlp.XDGConfigHome())
	ytCmd.Stderr = ytErrBuf
	ytOut, err := ytCmd.StdoutPipe()
	if err != nil {
		return err
	}

	ffArgs := []string{"-hide_banner", "-loglevel", "error", "-i", "pipe:0", "-vn", "-ac", "1", "-ar", "24000", "-b:a", "64k", "-f", "mp3", "pipe:1"}
	ffErrBuf := &limitedBuffer{max: 4096}
	ffCmd := exec.CommandContext(r.Context(), s.ffmpegBin, ffArgs...)
	ffCmd.Stdin = ytOut
	ffCmd.Stderr = ffErrBuf
	ffOut, err := ffCmd.StdoutPipe()
	if err != nil {
		_ = ytOut.Close()
		return err
	}

	if err := ytCmd.Start(); err != nil {
		_ = ytOut.Close()
		_ = ffOut.Close()
		return err
	}
	if err := ffCmd.Start(); err != nil {
		_ = ytCmd.Process.Kill()
		_ = ytCmd.Wait()
		_ = ffOut.Close()
		return err
	}
	_ = ytOut.Close()

	cleaned := false
	cleanupProcs := func(graceWait bool) {
		if cleaned {
			return
		}
		cleaned = true
		if ffCmd.Process != nil {
			_ = ffCmd.Process.Kill()
		}
		_ = ffCmd.Wait()
		if graceWait {
			waitDone := make(chan struct{}, 1)
			go func() {
				_ = ytCmd.Wait()
				waitDone <- struct{}{}
			}()
			select {
			case <-waitDone:
			case <-time.After(2 * time.Second):
				if ytCmd.Process != nil {
					_ = ytCmd.Process.Kill()
				}
				<-waitDone
			}
		} else {
			if ytCmd.Process != nil {
				_ = ytCmd.Process.Kill()
			}
			_ = ytCmd.Wait()
		}
	}
	defer cleanupProcs(false)

	peek := make([]byte, 4096)
	n, _ := readAtLeastOneChunk(ffOut, peek)
	if n == 0 {
		// Wait for both processes to exit and flush stderr before reading summaries.
		cleanupProcs(true)
		ytMsg := ytErrBuf.Summary()
		ffMsg := ffErrBuf.Summary()
		if ytMsg != "" {
			s.log.Warn("yt-dlp pipe audio stderr for %s: %s", vid, ytMsg)
		}
		if ffMsg != "" {
			s.log.Warn("ffmpeg pipe audio stderr for %s: %s", vid, ffMsg)
		}
		if r.Context().Err() != nil && ytMsg == "" && ffMsg == "" {
			return r.Context().Err()
		}
		if ytMsg != "" && ffMsg != "" {
			return fmt.Errorf("yt-dlp: %s | ffmpeg: %s", ytMsg, ffMsg)
		}
		if ytMsg != "" {
			return errors.New("yt-dlp: " + ytMsg)
		}
		if ffMsg != "" {
			return errors.New("ffmpeg: " + ffMsg)
		}
		return errors.New("pipe returned no data")
	}

	s.log.Info("stream audio (yt-dlp pipe): %s", title)
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "close")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	if _, err := w.Write(peek[:n]); err != nil {
		return nil
	}
	if flusher != nil {
		flusher.Flush()
	}

	buf := make([]byte, 8192)
	for {
		rn, readErr := ffOut.Read(buf)
		if rn > 0 {
			if _, writeErr := w.Write(buf[:rn]); writeErr != nil {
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

func (s *Streamer) streamVideoViaYtDlpPipe(w http.ResponseWriter, r *http.Request, vid, quality, title string) error {
	pyBin := s.ytdlp.PythonBin()
	if pyBin == "" {
		return errors.New("python binary not available")
	}
	cookieTmp, cleanupCookie := snapshotCookieTemp(s.ytdlp.CookiesPath())
	defer cleanupCookie()

	fmtSpec := fmt.Sprintf("best[protocol^=m3u8][height<=%s][acodec!=none][vcodec!=none]/18/best[ext=mp4][height<=%s][acodec!=none][vcodec!=none]/best[height<=%s]", quality, quality, quality)
	ytArgs := buildYtDlpPipeArgs(fmtSpec, vid, cookieTmp)
	ytErrBuf := &limitedBuffer{max: 4096}
	ytCmd := exec.CommandContext(r.Context(), pyBin, ytArgs...)
	ytCmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+s.ytdlp.XDGConfigHome())
	ytCmd.Stderr = ytErrBuf
	ytOut, err := ytCmd.StdoutPipe()
	if err != nil {
		return err
	}

	ffArgs := []string{
		"-hide_banner", "-loglevel", "error", "-i", "pipe:0",
		"-c:v", "copy", "-c:a", "aac", "-b:a", "128k",
		"-movflags", "frag_keyframe+empty_moov+default_base_moof",
		"-f", "mp4", "pipe:1",
	}
	ffErrBuf := &limitedBuffer{max: 4096}
	ffCmd := exec.CommandContext(r.Context(), s.ffmpegBin, ffArgs...)
	ffCmd.Stdin = ytOut
	ffCmd.Stderr = ffErrBuf
	ffOut, err := ffCmd.StdoutPipe()
	if err != nil {
		_ = ytOut.Close()
		return err
	}

	if err := ytCmd.Start(); err != nil {
		_ = ytOut.Close()
		_ = ffOut.Close()
		return err
	}
	if err := ffCmd.Start(); err != nil {
		_ = ytCmd.Process.Kill()
		_ = ytCmd.Wait()
		_ = ffOut.Close()
		return err
	}
	_ = ytOut.Close()

	cleaned := false
	cleanupProcs := func(graceWait bool) {
		if cleaned {
			return
		}
		cleaned = true
		if ffCmd.Process != nil {
			_ = ffCmd.Process.Kill()
		}
		_ = ffCmd.Wait()
		if graceWait {
			waitDone := make(chan struct{}, 1)
			go func() {
				_ = ytCmd.Wait()
				waitDone <- struct{}{}
			}()
			select {
			case <-waitDone:
			case <-time.After(2 * time.Second):
				if ytCmd.Process != nil {
					_ = ytCmd.Process.Kill()
				}
				<-waitDone
			}
		} else {
			if ytCmd.Process != nil {
				_ = ytCmd.Process.Kill()
			}
			_ = ytCmd.Wait()
		}
	}
	defer cleanupProcs(false)

	peek := make([]byte, 4096)
	n, _ := readAtLeastOneChunk(ffOut, peek)
	if n == 0 {
		cleanupProcs(true)
		ytMsg := ytErrBuf.Summary()
		ffMsg := ffErrBuf.Summary()
		if ytMsg != "" {
			s.log.Warn("yt-dlp pipe video stderr for %s: %s", vid, ytMsg)
		}
		if ffMsg != "" {
			s.log.Warn("ffmpeg pipe video stderr for %s: %s", vid, ffMsg)
		}
		if r.Context().Err() != nil && ytMsg == "" && ffMsg == "" {
			return r.Context().Err()
		}
		if ytMsg != "" && ffMsg != "" {
			return fmt.Errorf("yt-dlp: %s | ffmpeg: %s", ytMsg, ffMsg)
		}
		if ytMsg != "" {
			return errors.New("yt-dlp: " + ytMsg)
		}
		if ffMsg != "" {
			return errors.New("ffmpeg: " + ffMsg)
		}
		return errors.New("pipe returned no data")
	}

	s.log.Info("stream video (yt-dlp pipe %sp): %s", quality, title)
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "close")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	if _, err := w.Write(peek[:n]); err != nil {
		return nil
	}
	if flusher != nil {
		flusher.Flush()
	}

	buf := make([]byte, 32*1024)
	for {
		rn, readErr := ffOut.Read(buf)
		if rn > 0 {
			if _, writeErr := w.Write(buf[:rn]); writeErr != nil {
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

func buildYtDlpPipeArgs(formatSpec, vid, cookieTmp string) []string {
	args := []string{
		"-m", "yt_dlp",
		"--no-playlist",
		"--no-progress",
		"--color", "no_color",
		"--extractor-args", "youtube:player_client=web_safari,mweb,web,tv_simply,default",
	}
	if denoPath, err := exec.LookPath("deno"); err == nil && denoPath != "" {
		args = append(args, "--js-runtimes", "deno:"+denoPath, "--remote-components", "ejs:github")
	}
	if cookieTmp != "" {
		args = append(args, "--cookies", cookieTmp)
	}
	args = append(args, "-f", formatSpec, "-o", "-", "https://www.youtube.com/watch?v="+vid)
	return args
}

var longURLRegex = regexp.MustCompile(`https?://([^/\s:]+)[^\s]*`)

func (b *limitedBuffer) Summary() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := strings.TrimSpace(string(b.buf))
	if s == "" {
		return ""
	}
	// Shorten long signed URLs (like 700-char googlevideo.com URLs) so the real error reason stays visible.
	s = longURLRegex.ReplaceAllStringFunc(s, func(match string) string {
		if len(match) <= 50 {
			return match
		}
		sub := longURLRegex.FindStringSubmatch(match)
		if len(sub) >= 2 {
			return "https://" + sub[1] + "/..."
		}
		return match[:40] + "..."
	})
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " | ")
	if len(s) > 350 {
		s = "..." + s[len(s)-347:]
	}
	return s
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
	tmp, err := os.CreateTemp("", "tsvn_pipe_cookies_*.txt")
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

type limitedBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.max - len(b.buf)
	if rem > 0 {
		if len(p) > rem {
			b.buf = append(b.buf, p[:rem]...)
		} else {
			b.buf = append(b.buf, p...)
		}
	}
	return len(p), nil
}

func isHLSStream(src, proto string) bool {
	lp := strings.ToLower(proto)
	lu := strings.ToLower(src)
	return strings.Contains(lp, "m3u8") ||
		strings.Contains(lu, ".m3u8") ||
		strings.Contains(lu, "hls_playlist") ||
		strings.Contains(lu, "manifest.googlevideo.com")
}

func netOpts(src, proto string, headers map[string]string) []string {
	lower := strings.ToLower(src)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return nil
	}
	ua := defaultUserAgent
	var hdrBuilder strings.Builder
	for k, v := range headers {
		ck := sanitizeHeaderPart(k)
		cv := sanitizeHeaderPart(v)
		if ck == "" || cv == "" {
			continue
		}
		if strings.EqualFold(ck, "User-Agent") {
			ua = cv
			continue
		}
		// Forward only stream-relevant auth/origin headers; skip browser navigation headers (Sec-Fetch-*, Accept*, etc.)
		if !strings.EqualFold(ck, "Referer") &&
			!strings.EqualFold(ck, "Origin") &&
			!strings.EqualFold(ck, "Cookie") &&
			!strings.EqualFold(ck, "Authorization") {
			continue
		}
		hdrBuilder.WriteString(ck)
		hdrBuilder.WriteString(": ")
		hdrBuilder.WriteString(cv)
		hdrBuilder.WriteString("\r\n")
	}
	opts := []string{"-user_agent", ua}
	if isHLSStream(src, proto) {
		opts = append(opts, "-allowed_extensions", "ALL")
	} else {
		opts = append(opts,
			"-reconnect", "1",
			"-reconnect_streamed", "1",
			"-reconnect_delay_max", "5",
		)
	}
	if hdrBuilder.Len() > 0 {
		opts = append(opts, "-headers", hdrBuilder.String())
	}
	return opts
}

func applySafeHeaders(dst http.Header, src map[string]string) {
	for k, v := range src {
		ck := sanitizeHeaderPart(k)
		cv := sanitizeHeaderPart(v)
		if ck == "" || cv == "" {
			continue
		}
		if strings.EqualFold(ck, "Host") || strings.EqualFold(ck, "Content-Length") || strings.EqualFold(ck, "Accept-Encoding") {
			continue
		}
		dst.Set(ck, cv)
	}
}

func sanitizeHeaderPart(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "")
	return strings.TrimSpace(s)
}

// CheckFFmpeg verifies that the ffmpeg binary is executable.
func CheckFFmpeg(ffmpegBin string) bool {
	if ffmpegBin == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, ffmpegBin, "-version").Run() == nil
}

// ClampMJPEGParams enforces safe dimensions, frame rate, and JPEG quality bounds.
func ClampMJPEGParams(width, height, fps, quality int) (int, int, int, int) {
	if width < 120 {
		if width == 0 {
			width = 288
		} else {
			width = 120
		}
	} else if width > 480 {
		width = 480
	}
	if height < 90 {
		if height == 0 {
			height = 192
		} else {
			height = 90
		}
	} else if height > 320 {
		height = 320
	}
	if fps < 2 {
		if fps == 0 {
			fps = 10
		} else {
			fps = 2
		}
	} else if fps > 15 {
		fps = 15
	}
	if quality < 4 {
		if quality == 0 {
			quality = 8
		} else {
			quality = 4
		}
	} else if quality > 20 {
		quality = 20
	}
	return width, height, fps, quality
}

var (
	jpegSOI = []byte{0xFF, 0xD8}
	jpegEOI = []byte{0xFF, 0xD9}
)

const maxMJPEGFrameBuf = 2 * 1024 * 1024 // 2 MB cap prevents runaway memory usage

// StreamMJPEG transcodes a local video file or YouTube video into a multipart/x-mixed-replace MJPEG stream.
func (s *Streamer) StreamMJPEG(w http.ResponseWriter, r *http.Request, vid, localFilePath string, width, height, fps, quality int) error {
	width, height, fps, quality = ClampMJPEGParams(width, height, fps, quality)
	if localFilePath == "" && !security.ValidYouTubeID(vid) {
		return errors.New("invalid YouTube video id")
	}
	if s.ffmpegBin == "" {
		return errors.New("ffmpeg not available")
	}
	release, ok := s.tryAcquire()
	if !ok {
		return ErrBusy
	}
	defer release()

	vf := fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2,fps=%d", width, height, width, height, fps)

	if localFilePath != "" {
		args := []string{
			"-hide_banner", "-loglevel", "error",
			"-re",
			"-i", localFilePath,
			"-vf", vf,
			"-q:v", strconv.Itoa(quality),
			"-an",
			"-f", "image2pipe",
			"-vcodec", "mjpeg",
			"pipe:1",
		}
		stderrBuf := &limitedBuffer{max: 4096}
		cmd := exec.CommandContext(r.Context(), s.ffmpegBin, args...)
		cmd.Stderr = stderrBuf
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		if err := cmd.Start(); err != nil {
			_ = stdout.Close()
			return err
		}
		defer func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
		}()

		wroteAny, streamErr := writeMJPEGMultipart(w, r, stdout)
		if !wroteAny {
			if r.Context().Err() != nil {
				return r.Context().Err()
			}
			if msg := stderrBuf.Summary(); msg != "" {
				return fmt.Errorf("local mjpeg returned no frames (%s)", msg)
			}
			if streamErr != nil {
				return streamErr
			}
			return errors.New("local mjpeg returned no frames")
		}
		if s.log != nil {
			s.log.Info("stream mjpeg (local %dx%d@%dfps q=%d): %s", width, height, fps, quality, localFilePath)
		}
		return nil
	}

	// YouTube MJPEG: try resolved URL first (faster, cached), fallback to yt-dlp pipe.
	if s.ytdlp != nil {
		if res, err := s.ytdlp.ResolveVideo(r.Context(), vid, "360"); err == nil {
			srcURL := res.URL
			if srcURL == "" {
				srcURL = res.VideoURL
			}
			if srcURL != "" && security.ValidateExternalURL(srcURL) == nil {
				if !isHLSStream(srcURL, res.Protocol) {
					if safeURL, redirErr := s.resolveSafeRedirects(r.Context(), srcURL); redirErr == nil && safeURL != "" {
						srcURL = safeURL
					}
				}
				if security.ValidateExternalURL(srcURL) == nil {
					wroteAny, directErr := s.streamMJPEGFromURL(w, r, srcURL, res.Protocol, res.HTTPHeaders, vf, width, height, fps, quality, res.Title)
					if wroteAny || r.Context().Err() != nil {
						return r.Context().Err()
					}
					if directErr != nil && s.log != nil {
						s.log.Warn("direct mjpeg failed for %s: %v", vid, directErr)
					}
				}
			}
		} else if r.Context().Err() != nil {
			return r.Context().Err()
		}
	}

	return s.streamMJPEGViaYtDlpPipe(w, r, vid, vf, width, height, fps, quality)
}

func (s *Streamer) streamMJPEGFromURL(w http.ResponseWriter, r *http.Request, srcURL, proto string, headers map[string]string, vf string, width, height, fps, quality int, title string) (bool, error) {
	args := []string{
		"-hide_banner", "-loglevel", "error",
		"-protocol_whitelist", "http,https,tcp,tls,crypto,data,hls",
		"-fflags", "+nobuffer",
		"-probesize", "524288",
		"-analyzeduration", "1000000",
	}
	args = append(args, netOpts(srcURL, proto, headers)...)
	args = append(args,
		"-re",
		"-i", srcURL,
		"-vf", vf,
		"-q:v", strconv.Itoa(quality),
		"-an",
		"-f", "image2pipe",
		"-vcodec", "mjpeg",
		"pipe:1",
	)

	stderrBuf := &limitedBuffer{max: 4096}
	cmd := exec.CommandContext(r.Context(), s.ffmpegBin, args...)
	cmd.Stderr = stderrBuf
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return false, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		return false, err
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	if s.log != nil {
		s.log.Info("stream mjpeg (youtube %dx%d@%dfps q=%d): %s", width, height, fps, quality, title)
	}
	wroteAny, streamErr := writeMJPEGMultipart(w, r, stdout)
	if !wroteAny {
		if msg := stderrBuf.Summary(); msg != "" {
			return false, errors.New(msg)
		}
		return false, streamErr
	}
	return true, nil
}

func (s *Streamer) streamMJPEGViaYtDlpPipe(w http.ResponseWriter, r *http.Request, vid, vf string, width, height, fps, quality int) error {
	if s.ytdlp == nil {
		return errors.New("yt-dlp manager not available")
	}
	pyBin := s.ytdlp.PythonBin()
	if pyBin == "" {
		return errors.New("python binary not available")
	}
	cookieTmp, cleanupCookie := snapshotCookieTemp(s.ytdlp.CookiesPath())
	defer cleanupCookie()

	ytArgs := buildYtDlpPipeArgs("best[height<=360]/bestvideo[height<=360]/best", vid, cookieTmp)
	ytErrBuf := &limitedBuffer{max: 4096}
	ytCmd := exec.CommandContext(r.Context(), pyBin, ytArgs...)
	ytCmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+s.ytdlp.XDGConfigHome())
	ytCmd.Stderr = ytErrBuf
	ytOut, err := ytCmd.StdoutPipe()
	if err != nil {
		return err
	}

	ffArgs := []string{
		"-hide_banner", "-loglevel", "error",
		"-i", "pipe:0",
		"-vf", vf,
		"-q:v", strconv.Itoa(quality),
		"-an",
		"-f", "image2pipe",
		"-vcodec", "mjpeg",
		"pipe:1",
	}
	ffErrBuf := &limitedBuffer{max: 4096}
	ffCmd := exec.CommandContext(r.Context(), s.ffmpegBin, ffArgs...)
	ffCmd.Stdin = ytOut
	ffCmd.Stderr = ffErrBuf
	ffOut, err := ffCmd.StdoutPipe()
	if err != nil {
		_ = ytOut.Close()
		return err
	}

	if err := ytCmd.Start(); err != nil {
		_ = ytOut.Close()
		_ = ffOut.Close()
		return err
	}
	if err := ffCmd.Start(); err != nil {
		_ = ytCmd.Process.Kill()
		_ = ytCmd.Wait()
		_ = ffOut.Close()
		return err
	}
	_ = ytOut.Close()

	cleaned := false
	cleanupProcs := func(graceWait bool) {
		if cleaned {
			return
		}
		cleaned = true
		if ffCmd.Process != nil {
			_ = ffCmd.Process.Kill()
		}
		_ = ffCmd.Wait()
		if graceWait {
			waitDone := make(chan struct{}, 1)
			go func() {
				_ = ytCmd.Wait()
				waitDone <- struct{}{}
			}()
			select {
			case <-waitDone:
			case <-time.After(2 * time.Second):
				if ytCmd.Process != nil {
					_ = ytCmd.Process.Kill()
				}
				<-waitDone
			}
		} else {
			if ytCmd.Process != nil {
				_ = ytCmd.Process.Kill()
			}
			_ = ytCmd.Wait()
		}
	}
	defer cleanupProcs(false)

	if s.log != nil {
		s.log.Info("stream mjpeg (yt-dlp pipe %dx%d@%dfps q=%d): %s", width, height, fps, quality, vid)
	}
	wroteAny, streamErr := writeMJPEGMultipart(w, r, ffOut)
	if !wroteAny {
		cleanupProcs(true)
		ytMsg := ytErrBuf.Summary()
		ffMsg := ffErrBuf.Summary()
		if r.Context().Err() != nil && ytMsg == "" && ffMsg == "" {
			return r.Context().Err()
		}
		if ytMsg != "" && ffMsg != "" {
			return fmt.Errorf("yt-dlp: %s | ffmpeg: %s", ytMsg, ffMsg)
		}
		if ytMsg != "" {
			return errors.New("yt-dlp: " + ytMsg)
		}
		if ffMsg != "" {
			return errors.New("ffmpeg: " + ffMsg)
		}
		if streamErr != nil {
			return streamErr
		}
		return errors.New("mjpeg pipe returned no frames")
	}
	return nil
}

// writeMJPEGMultipart parses JPEG SOI (0xFF 0xD8)..EOI (0xFF 0xD9) frames from r
// and writes multipart/x-mixed-replace parts, flushing immediately after each frame.
func writeMJPEGMultipart(w http.ResponseWriter, r *http.Request, src io.Reader) (bool, error) {
	flusher, _ := w.(http.Flusher)
	readBuf := make([]byte, 32*1024)
	var acc []byte
	headersSent := false

	sendFrame := func(frame []byte) error {
		if !headersSent {
			w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=frame")
			w.Header().Set("Cache-Control", "no-cache, no-store")
			w.Header().Set("X-Accel-Buffering", "no")
			w.Header().Set("Connection", "close")
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Headers", "*")
			w.WriteHeader(http.StatusOK)
			headersSent = true
		}
		hdr := fmt.Sprintf("--frame\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(frame))
		if _, err := io.WriteString(w, hdr); err != nil {
			return err
		}
		if _, err := w.Write(frame); err != nil {
			return err
		}
		if _, err := io.WriteString(w, "\r\n"); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}

	for {
		if r.Context().Err() != nil {
			return headersSent, r.Context().Err()
		}
		n, readErr := src.Read(readBuf)
		if n > 0 {
			acc = append(acc, readBuf[:n]...)
			for {
				soi := bytes.Index(acc, jpegSOI)
				if soi < 0 {
					if len(acc) > 1 {
						acc = acc[len(acc)-1:]
					}
					break
				}
				if soi > 0 {
					acc = acc[soi:]
				}
				eoiRel := bytes.Index(acc[2:], jpegEOI)
				if eoiRel < 0 {
					if len(acc) > maxMJPEGFrameBuf {
						acc = nil
					}
					break
				}
				frameEnd := 2 + eoiRel + 2
				frame := acc[:frameEnd]
				if err := sendFrame(frame); err != nil {
					return headersSent, err
				}
				acc = acc[frameEnd:]
			}
			// Reclaim backing array periodically when buffer is empty.
			if len(acc) == 0 && cap(acc) > 256*1024 {
				acc = nil
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return headersSent, nil
			}
			return headersSent, readErr
		}
	}
}

// StreamVideoAudioMP3 extracts the audio track of an offline video file as mono 24kHz 96kbps MP3.
func (s *Streamer) StreamVideoAudioMP3(w http.ResponseWriter, r *http.Request, localFilePath string) error {
	if s.ffmpegBin == "" {
		return errors.New("ffmpeg not available")
	}
	release, ok := s.tryAcquire()
	if !ok {
		return ErrBusy
	}
	defer release()

	args := []string{
		"-hide_banner", "-loglevel", "error",
		"-i", localFilePath,
		"-vn",
		"-acodec", "libmp3lame",
		"-b:a", "96k",
		"-ar", "24000",
		"-ac", "1",
		"-f", "mp3",
		"pipe:1",
	}
	stderrBuf := &limitedBuffer{max: 4096}
	cmd := exec.CommandContext(r.Context(), s.ffmpegBin, args...)
	cmd.Stderr = stderrBuf
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		return err
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	peek := make([]byte, 4096)
	n, _ := readAtLeastOneChunk(stdout, peek)
	if n == 0 {
		if r.Context().Err() != nil {
			return r.Context().Err()
		}
		if msg := stderrBuf.Summary(); msg != "" {
			return fmt.Errorf("video audio stream returned no data (%s)", msg)
		}
		return errors.New("video audio stream returned no data")
	}

	if s.log != nil {
		s.log.Info("stream video audio mp3: %s", localFilePath)
	}
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Connection", "close")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	if _, err := w.Write(peek[:n]); err != nil {
		return nil
	}
	if flusher != nil {
		flusher.Flush()
	}

	buf := make([]byte, 8192)
	for {
		rn, readErr := stdout.Read(buf)
		if rn > 0 {
			if _, writeErr := w.Write(buf[:rn]); writeErr != nil {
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
