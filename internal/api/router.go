package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/auth"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/config"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/devices"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/downloader"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/library"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/loghub"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/media"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/playlists"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/pot"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/radio"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/security"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/updater"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/ytdlp"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/web"
)

const maxCookiesBytes = 5 << 20 // 5 MB

type ctxKey string

const (
	ctxKeyPrefix   ctxKey = "bridge_prefix"
	ctxKeyHasKey   ctxKey = "has_valid_bridge_key"
	ctxKeyDeviceID ctxKey = "device_key_id"
)

// Server wires all HTTP routes for the public API, Web Admin UI, and Admin API.
type Server struct {
	store     *config.Store
	authMgr   *auth.Manager
	log       *loghub.Hub
	ytdlpMgr  *ytdlp.Manager
	streamer  *media.Streamer
	lib       *library.Library
	videoLib  *library.Library
	dlMgr     *downloader.Manager
	plMgr     *playlists.Manager
	devMgr    *devices.Manager
	radioSvc  *radio.Service
	updater   *updater.Updater
	potMgr    *pot.Manager
	ffmpegBin string
	ffmpegOK  bool
	port            int
	startedAt       time.Time
	selfTestToken   string
	selfTestRunning atomic.Bool
	mux             *http.ServeMux
}

// NewServer creates and configures the HTTP API Server.
func NewServer(
	store *config.Store,
	authMgr *auth.Manager,
	log *loghub.Hub,
	ytdlpMgr *ytdlp.Manager,
	streamer *media.Streamer,
	lib *library.Library,
	videoLib *library.Library,
	dlMgr *downloader.Manager,
	plMgr *playlists.Manager,
	devMgr *devices.Manager,
	radioSvc *radio.Service,
	upd *updater.Updater,
	potMgr *pot.Manager,
	ffmpegBin string,
	port int,
) *Server {
	var tok [32]byte
	var selfTestToken string
	if _, err := rand.Read(tok[:]); err == nil {
		selfTestToken = hex.EncodeToString(tok[:])
	}
	s := &Server{
		store:         store,
		authMgr:       authMgr,
		log:           log,
		ytdlpMgr:      ytdlpMgr,
		streamer:      streamer,
		lib:           lib,
		videoLib:      videoLib,
		dlMgr:         dlMgr,
		plMgr:         plMgr,
		devMgr:        devMgr,
		radioSvc:      radioSvc,
		updater:       upd,
		potMgr:        potMgr,
		ffmpegBin:     ffmpegBin,
		ffmpegOK:      media.CheckFFmpeg(ffmpegBin),
		port:          port,
		startedAt:     time.Now(),
		selfTestToken: selfTestToken,
		mux:           http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

// Handler returns the root http.Handler with /k/<key>/ prefix stripping.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if strings.HasPrefix(path, "/k/") {
			rest := path[3:]
			key, tail, hasSlash := strings.Cut(rest, "/")
			bridgeKey := s.store.Get().BridgeKey
			ctx := r.Context()
			matchedGlobal := key != "" && subtle.ConstantTimeCompare([]byte(key), []byte(bridgeKey)) == 1
			if !matchedGlobal {
				dk, ok := s.devMgr.MatchKey(key)
				if !ok {
					s.log.Warn("forbidden (invalid key) from %s", auth.ClientIP(r))
					setCORSHeaders(w)
					writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
					return
				}
				if !dk.Enabled {
					s.log.Warn("forbidden (disabled device %q) from %s", dk.Name, auth.ClientIP(r))
					setCORSHeaders(w)
					writeJSON(w, http.StatusForbidden, map[string]string{"error": "device disabled"})
					return
				}
				ctx = context.WithValue(ctx, ctxKeyDeviceID, dk.ID)
			}
			prefix := "/k/" + key
			ctx = context.WithValue(ctx, ctxKeyPrefix, prefix)
			ctx = context.WithValue(ctx, ctxKeyHasKey, true)
			r2 := r.Clone(ctx)
			if hasSlash {
				r2.URL.Path = "/" + tail
			} else {
				r2.URL.Path = "/"
			}
			r2.URL.RawPath = ""
			s.mux.ServeHTTP(w, r2)
			return
		}
		s.mux.ServeHTTP(w, r)
	})
}

func (s *Server) registerRoutes() {
	// Public Music & Video API
	s.mux.HandleFunc("/health", s.public(s.handleHealth))
	s.mux.HandleFunc("/search", s.public(s.handleSearch))
	s.mux.HandleFunc("/related", s.public(s.handleRelated))
	s.mux.HandleFunc("/stream_pcm", s.public(s.handleStreamPCM))
	s.mux.HandleFunc("/stream.mp3", s.public(s.handleStreamAudio))
	s.mux.HandleFunc("/proxy.mp3", s.public(s.handleStreamAudio))
	s.mux.HandleFunc("/stream.mp4", s.public(s.handleStreamVideo))
	s.mux.HandleFunc("/video_play", s.public(s.handleVideoPlay))
	s.mux.HandleFunc("/stream.mjpeg", s.public(s.handleStreamMJPEG))
	s.mux.HandleFunc("/videos/search", s.public(s.handleVideosSearch))
	s.mux.HandleFunc("/videos/audio.mp3", s.public(s.handleVideoAudioMP3))
	s.mux.HandleFunc("/library", s.public(s.handleLibrarySearch))
	s.mux.HandleFunc("/library/find", s.public(s.handleLibraryFind))
	s.mux.HandleFunc("/library/stream", s.public(s.handleLibraryStream))
	s.mux.HandleFunc("/radio", s.public(s.handleRadio))

	// Web Admin UI
	s.mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin", http.StatusFound)
	})
	s.mux.HandleFunc("GET /admin", s.handleAdminIndex)
	s.mux.HandleFunc("GET /admin/", s.handleAdminIndex)
	s.mux.HandleFunc("GET /admin/assets/{file}", s.handleAdminAsset)

	// Web Admin Auth API (unauthenticated endpoints)
	s.mux.HandleFunc("GET /api/admin/auth/status", s.adminNoAuth(s.handleAuthStatus))
	s.mux.HandleFunc("POST /api/admin/auth/setup", s.adminNoAuth(s.handleAuthSetup))
	s.mux.HandleFunc("POST /api/admin/auth/login", s.adminNoAuth(s.handleAuthLogin))
	s.mux.HandleFunc("POST /api/admin/auth/logout", s.adminNoAuth(s.handleAuthLogout))

	// Web Admin API (session cookie required)
	s.mux.HandleFunc("POST /api/admin/auth/password", s.adminAuth(s.handleAuthPassword))
	s.mux.HandleFunc("GET /api/admin/dashboard", s.adminAuth(s.handleDashboard))
	s.mux.HandleFunc("GET /api/admin/logs", s.adminAuth(s.handleLogsSSE))
	s.mux.HandleFunc("GET /api/admin/music", s.adminAuth(s.handleAdminMusicList))
	s.mux.HandleFunc("POST /api/admin/music/upload", s.adminAuth(s.handleAdminMusicUpload))
	s.mux.HandleFunc("POST /api/admin/music/rename", s.adminAuth(s.handleAdminMusicRename))
	s.mux.HandleFunc("DELETE /api/admin/music", s.adminAuth(s.handleAdminMusicDelete))
	s.mux.HandleFunc("GET /api/admin/cookies", s.adminAuth(s.handleAdminCookiesGet))
	s.mux.HandleFunc("POST /api/admin/cookies", s.adminAuth(s.handleAdminCookiesSave))
	s.mux.HandleFunc("POST /api/admin/cookies/test", s.adminAuth(s.handleAdminCookiesTest))
	s.mux.HandleFunc("DELETE /api/admin/cookies", s.adminAuth(s.handleAdminCookiesDelete))
	s.mux.HandleFunc("GET /api/admin/updates/status", s.adminAuth(s.handleAdminUpdatesStatus))
	s.mux.HandleFunc("POST /api/admin/updates/check", s.adminAuth(s.handleAdminUpdatesCheck))
	s.mux.HandleFunc("POST /api/admin/updates/ytdlp", s.adminAuth(s.handleAdminUpdatesYtDlp))
	s.mux.HandleFunc("POST /api/admin/updates/pot", s.adminAuth(s.handleAdminUpdatesPot))
	s.mux.HandleFunc("POST /api/admin/updates/app", s.adminAuth(s.handleAdminUpdatesApp))
	s.mux.HandleFunc("POST /api/admin/updates/rollback", s.adminAuth(s.handleAdminUpdatesRollback))
	s.mux.HandleFunc("POST /api/admin/downloads/inspect", s.adminAuth(s.handleAdminDownloadsInspect))
	s.mux.HandleFunc("GET /api/admin/downloads", s.adminAuth(s.handleAdminDownloadsList))
	s.mux.HandleFunc("POST /api/admin/downloads", s.adminAuth(s.handleAdminDownloadsCreate))
	s.mux.HandleFunc("POST /api/admin/downloads/cancel", s.adminAuth(s.handleAdminDownloadsCancel))
	s.mux.HandleFunc("DELETE /api/admin/downloads", s.adminAuth(s.handleAdminDownloadsClear))
	s.mux.HandleFunc("GET /api/admin/downloads/file", s.adminAuth(s.handleAdminDownloadsFile))
	s.mux.HandleFunc("GET /api/admin/videos", s.adminAuth(s.handleAdminVideosList))
	s.mux.HandleFunc("GET /api/admin/videos/stream", s.adminAuth(s.handleAdminVideoStream))
	s.mux.HandleFunc("POST /api/admin/videos/rename", s.adminAuth(s.handleAdminVideoRename))
	s.mux.HandleFunc("DELETE /api/admin/videos", s.adminAuth(s.handleAdminVideoDelete))
	s.mux.HandleFunc("GET /api/admin/media/download", s.adminAuth(s.handleAdminMediaDownload))
	s.mux.HandleFunc("GET /api/admin/playlists", s.adminAuth(s.handleAdminPlaylistsList))
	s.mux.HandleFunc("POST /api/admin/playlists", s.adminAuth(s.handleAdminPlaylistsCreate))
	s.mux.HandleFunc("POST /api/admin/playlists/update", s.adminAuth(s.handleAdminPlaylistsUpdate))
	s.mux.HandleFunc("POST /api/admin/playlists/tracks", s.adminAuth(s.handleAdminPlaylistsAddTracks))
	s.mux.HandleFunc("DELETE /api/admin/playlists/tracks", s.adminAuth(s.handleAdminPlaylistsRemoveTrack))
	s.mux.HandleFunc("DELETE /api/admin/playlists", s.adminAuth(s.handleAdminPlaylistsDelete))
	s.mux.HandleFunc("POST /api/admin/playlists/import", s.adminAuth(s.handleAdminPlaylistsImport))
	s.mux.HandleFunc("GET /api/admin/settings", s.adminAuth(s.handleAdminSettingsGet))
	s.mux.HandleFunc("POST /api/admin/settings", s.adminAuth(s.handleAdminSettingsSave))
	s.mux.HandleFunc("GET /api/admin/devices", s.adminAuth(s.handleAdminDevicesGet))
	s.mux.HandleFunc("POST /api/admin/devices/selftest", s.adminAuth(s.handleAdminDevicesSelfTest))
	s.mux.HandleFunc("POST /api/admin/devices/client", s.adminAuth(s.handleAdminDeviceClientUpdate))
	s.mux.HandleFunc("DELETE /api/admin/devices/client", s.adminAuth(s.handleAdminDeviceClientDelete))
	s.mux.HandleFunc("POST /api/admin/devices/keys", s.adminAuth(s.handleAdminDeviceKeyCreate))
	s.mux.HandleFunc("POST /api/admin/devices/keys/update", s.adminAuth(s.handleAdminDeviceKeyUpdate))
	s.mux.HandleFunc("DELETE /api/admin/devices/keys", s.adminAuth(s.handleAdminDeviceKeyDelete))
}

func (s *Server) public(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		setCORSHeaders(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		clientIP := auth.ClientIP(r)
		isSelfTest := s.isInternalSelfTest(r)
		isLoopbackHealth := r.URL.Path == "/health" && (clientIP == "127.0.0.1" || clientIP == "::1")
		isAdmin := s.authMgr.IsAuthenticated(r)
		hasKey, _ := r.Context().Value(ctxKeyHasKey).(bool)
		hasValidStreamToken := s.hasValidStreamToken(r)
		deviceID, _ := r.Context().Value(ctxKeyDeviceID).(string)
		cfg := s.store.Get()

		if !isAdmin && s.devMgr.IsIPBlocked(clientIP) {
			s.log.Warn("forbidden (blocked IP) from %s on %s", clientIP, r.URL.Path)
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "device blocked"})
			return
		}
		if !s.checkBridgeAccess(r) {
			if !isLoopbackHealth && !isSelfTest {
				s.devMgr.RecordAttempt(clientIP, r.UserAgent(), r.URL.Path, requestDetail(r), false)
			}
			s.log.Warn("forbidden (missing/invalid key) from %s on %s", clientIP, r.URL.Path)
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		if !hasKey && !hasValidStreamToken && !isAdmin && !isSelfTest && cfg.RequireDeviceApproval && !isLoopbackHealth && !s.devMgr.IsIPApproved(clientIP) {
			s.devMgr.RecordAttempt(clientIP, r.UserAgent(), r.URL.Path, requestDetail(r), true)
			s.log.Warn("pending approval: IP %s on %s", clientIP, r.URL.Path)
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "device pending approval"})
			return
		}
		if !isSelfTest {
			switch r.URL.Path {
			case "/health":
				// Only record external/device health checks when called via key or non-loopback so Docker healthcheck stays quiet.
				if deviceID != "" || !isLoopbackHealth {
					s.devMgr.RecordActivity(clientIP, r.UserAgent(), deviceID, "health", "")
				}
			case "/search":
				s.devMgr.RecordActivity(clientIP, r.UserAgent(), deviceID, "search", strings.TrimSpace(r.URL.Query().Get("q")))
			case "/radio":
				s.devMgr.RecordActivity(clientIP, r.UserAgent(), deviceID, "radio", strings.TrimSpace(r.URL.Query().Get("q")))
			case "/stream_pcm":
				track := strings.TrimSpace(r.URL.Query().Get("song") + " " + r.URL.Query().Get("artist"))
				s.devMgr.RecordActivity(clientIP, r.UserAgent(), deviceID, "voice", track)
			case "/video_play":
				s.devMgr.RecordActivity(clientIP, r.UserAgent(), deviceID, "video_play", strings.TrimSpace(r.URL.Query().Get("q")))
			case "/videos/search":
				s.devMgr.RecordActivity(clientIP, r.UserAgent(), deviceID, "video_search", strings.TrimSpace(r.URL.Query().Get("q")))
			}
		}
		next(w, r)
	}
}

func (s *Server) isInternalSelfTest(r *http.Request) bool {
	if s.selfTestToken == "" {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, parseErr := netip.ParseAddr(strings.Trim(host, "[]"))
	if parseErr != nil || !addr.Unmap().IsLoopback() {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Internal-SelfTest")), []byte(s.selfTestToken)) == 1
}

func (s *Server) checkBridgeAccess(r *http.Request) bool {
	if hasKey, _ := r.Context().Value(ctxKeyHasKey).(bool); hasKey {
		return true
	}
	if s.hasValidStreamToken(r) {
		return true
	}
	if s.authMgr.IsAuthenticated(r) {
		return true
	}
	cfg := s.store.Get()
	if !cfg.RequireKeyOnLAN && !isExternalRequest(r) {
		return true
	}
	return false
}

func (s *Server) adminNoAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		setAdminSecurityHeaders(w)
		next(w, r)
	}
}

func (s *Server) adminAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		setAdminSecurityHeaders(w)
		if !s.authMgr.IsAuthenticated(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		next(w, r)
	}
}

// ===================== Public Music & Video Handlers =====================

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"deno":           s.ytdlpMgr.HasDeno(),
		"pot_ok":         s.potMgr != nil && s.potMgr.Ready(),
		"version":        config.AppVersion,
		"ytdlp_version":  s.ytdlpMgr.Version(),
		"active_streams": s.streamer.Active(),
	})
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, http.StatusOK, []ytdlp.SearchItem{})
		return
	}
	n := parseClampedInt(r.URL.Query().Get("n"), 20, 1, 30)
	s.log.Info("search: %s (n=%d)", q, n)
	items, err := s.ytdlpMgr.Search(r.Context(), q, n)
	if err != nil {
		s.log.Error("search error: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleRelated(w http.ResponseWriter, r *http.Request) {
	vid := strings.TrimSpace(r.URL.Query().Get("id"))
	if !security.ValidYouTubeID(vid) {
		writeJSON(w, http.StatusOK, []ytdlp.SearchItem{})
		return
	}
	n := parseClampedInt(r.URL.Query().Get("n"), 25, 1, 50)
	fallbackQ := strings.TrimSpace(r.URL.Query().Get("q"))

	s.log.Info("related: %s (n=%d)", vid, n)
	items, err := s.ytdlpMgr.Related(r.Context(), vid, n)
	if err != nil {
		s.log.Warn("related error for %s: %v", vid, err)
		items = nil
	}
	if len(items) == 0 && fallbackQ != "" {
		res, sErr := s.ytdlpMgr.Search(r.Context(), fallbackQ, n+1)
		if sErr == nil {
			filtered := make([]ytdlp.SearchItem, 0, n)
			for _, it := range res {
				if it.ID != vid && !it.Live {
					filtered = append(filtered, it)
					if len(filtered) >= n {
						break
					}
				}
			}
			items = filtered
		}
	}
	if items == nil {
		items = []ytdlp.SearchItem{}
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleStreamPCM(w http.ResponseWriter, r *http.Request) {
	song := strings.TrimSpace(r.URL.Query().Get("song") + " " + r.URL.Query().Get("artist"))
	if song == "" {
		writeJSON(w, http.StatusOK, map[string]string{
			"title": "", "artist": "", "audio_url": "", "lan_audio_url": "", "public_audio_url": "", "lyric_url": "",
		})
		return
	}
	res, err := s.ytdlpMgr.Search(r.Context(), song, 1)
	if err != nil || len(res) == 0 {
		writeJSON(w, http.StatusOK, map[string]string{
			"title": song, "artist": "", "audio_url": "", "lan_audio_url": "", "public_audio_url": "", "lyric_url": "",
		})
		return
	}
	item := res[0]
	primaryURL, lanAudioURL, publicAudioURL := s.buildHybridStreamURLs(r, "/stream.mp3", "id="+url.QueryEscape(item.ID), item.ID)
	s.log.Info("voice stream_pcm: %s -> %s", song, item.Title)
	writeJSON(w, http.StatusOK, map[string]string{
		"title":            item.Title,
		"artist":           item.Channel,
		"id":               item.ID,
		"audio_url":        primaryURL,
		"lan_audio_url":    lanAudioURL,
		"public_audio_url": publicAudioURL,
		"lyric_url":        "",
	})
}

func (s *Server) handleStreamAudio(w http.ResponseWriter, r *http.Request) {
	vid := strings.TrimSpace(r.URL.Query().Get("id"))
	rawURL := strings.TrimSpace(r.URL.Query().Get("url"))
	if vid == "" && rawURL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing id/url"})
		return
	}
	if vid != "" && !security.ValidYouTubeID(vid) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
		return
	}
	deviceID, _ := r.Context().Value(ctxKeyDeviceID).(string)
	label := vid
	if label == "" {
		label = rawURL
	}
	if !s.isInternalSelfTest(r) {
		release, status, errMsg := s.devMgr.BeginStream(auth.ClientIP(r), r.UserAgent(), deviceID, "audio", label, s.authMgr.IsAuthenticated(r))
		if status != 0 {
			writeJSON(w, status, map[string]string{"error": errMsg})
			return
		}
		defer release()
	}
	startSec := parseClampedInt(r.URL.Query().Get("t"), 0, 0, 86400)
	if err := s.streamer.StreamAudio(w, r, vid, rawURL, startSec); err != nil {
		if errors.Is(err, context.Canceled) || r.Context().Err() != nil {
			return
		}
		if errors.Is(err, media.ErrBusy) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
		if strings.Contains(err.Error(), "blocked") || strings.Contains(err.Error(), "only http") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		s.log.Error("stream audio error: %v", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
	}
}

func (s *Server) handleStreamVideo(w http.ResponseWriter, r *http.Request) {
	vid := strings.TrimSpace(r.URL.Query().Get("id"))
	if !security.ValidYouTubeID(vid) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		q = "360"
	}
	if q != "360" && q != "480" && q != "720" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "q must be 360, 480, or 720"})
		return
	}
	deviceID, _ := r.Context().Value(ctxKeyDeviceID).(string)
	release, status, errMsg := s.devMgr.BeginStream(auth.ClientIP(r), r.UserAgent(), deviceID, "video", vid+" ("+q+"p)", s.authMgr.IsAuthenticated(r))
	if status != 0 {
		writeJSON(w, status, map[string]string{"error": errMsg})
		return
	}
	defer release()
	startSec := parseClampedInt(r.URL.Query().Get("t"), 0, 0, 86400)
	if err := s.streamer.StreamVideo(w, r, vid, q, startSec); err != nil {
		if errors.Is(err, context.Canceled) || r.Context().Err() != nil {
			return
		}
		if errors.Is(err, media.ErrBusy) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
		if strings.Contains(err.Error(), "blocked") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		s.log.Error("stream video error: %v", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
	}
}

func (s *Server) handleLibrarySearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	n := parseClampedInt(r.URL.Query().Get("n"), 30, 1, 200)
	writeJSON(w, http.StatusOK, s.lib.Search(q, n))
}

func (s *Server) handleLibraryFind(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	res := s.lib.Search(q, 1)
	if len(res) == 0 {
		writeJSON(w, http.StatusOK, map[string]string{
			"title": "", "artist": "", "audio_url": "", "lan_audio_url": "", "public_audio_url": "", "lyric_url": "",
		})
		return
	}
	it := res[0]
	rawQ := "f=" + url.QueryEscape(it.ID)
	_, lanAudioURL, publicAudioURL := s.buildHybridStreamURLs(r, "/library/stream", rawQ, it.ID)
	s.log.Info("library find: %s -> %s", q, it.ID)
	writeJSON(w, http.StatusOK, map[string]string{
		"title":            it.Title,
		"artist":           it.Channel,
		"lyric_url":        "",
		"audio_url":        "/library/stream?" + rawQ,
		"lan_audio_url":    lanAudioURL,
		"public_audio_url": publicAudioURL,
	})
}

type videoSearchItem struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Channel string `json:"channel"`
	Source  string `json:"source"`
}

func parseMJPEGParams(q url.Values) (width, height, fps, quality int) {
	width = parseClampedInt(q.Get("w"), 288, 120, 480)
	height = parseClampedInt(q.Get("h"), 192, 90, 320)
	fps = parseClampedInt(q.Get("fps"), 10, 2, 15)
	quality = parseClampedInt(q.Get("q"), 8, 4, 20)
	return width, height, fps, quality
}

func (s *Server) handleVideoPlay(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing q"})
		return
	}
	preferLocal := r.URL.Query().Get("prefer_local") == "1" || strings.EqualFold(r.URL.Query().Get("prefer_local"), "true")
	if preferLocal && s.videoLib != nil {
		localList := s.videoLib.ListDetailed(q)
		if len(localList.Items) > 0 {
			it := localList.Items[0]
			rel := it.ID
			escaped := url.QueryEscape(rel)
			channel := it.Artist
			if channel == "" {
				channel = "Offline Library"
			}
			videoPrimary, lanVideoURL, _ := s.buildHybridStreamURLs(r, "/stream.mjpeg", "f="+escaped+"&w=288&h=192&fps=10&q=8", rel)
			_, _, pubVideoURL := s.buildHybridStreamURLs(r, "/stream.mjpeg", "f="+escaped+"&w=240&h=160&fps=8&q=11", rel)
			audioPrimary, lanAudioURL, pubAudioURL := s.buildHybridStreamURLs(r, "/videos/audio.mp3", "f="+escaped, rel)
			s.log.Info("video_play (local): %s -> %s", q, rel)
			writeJSON(w, http.StatusOK, map[string]string{
				"id":               rel,
				"title":            it.Title,
				"artist":           channel,
				"source":           "local",
				"video_url":        videoPrimary,
				"lan_video_url":    lanVideoURL,
				"public_video_url": pubVideoURL,
				"audio_url":        audioPrimary,
				"lan_audio_url":    lanAudioURL,
				"public_audio_url": pubAudioURL,
			})
			return
		}
	}

	if s.ytdlpMgr == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "yt-dlp unavailable"})
		return
	}
	res, err := s.ytdlpMgr.Search(r.Context(), q, 1)
	if err != nil {
		s.log.Error("video_play search error: %v", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	if len(res) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "video not found"})
		return
	}
	item := res[0]
	escaped := url.QueryEscape(item.ID)
	videoPrimary, lanVideoURL, _ := s.buildHybridStreamURLs(r, "/stream.mjpeg", "id="+escaped+"&w=288&h=192&fps=10&q=8", item.ID)
	_, _, pubVideoURL := s.buildHybridStreamURLs(r, "/stream.mjpeg", "id="+escaped+"&w=240&h=160&fps=8&q=11", item.ID)
	audioPrimary, lanAudioURL, pubAudioURL := s.buildHybridStreamURLs(r, "/stream.mp3", "id="+escaped, item.ID)
	s.log.Info("video_play (youtube): %s -> %s", q, item.Title)
	writeJSON(w, http.StatusOK, map[string]string{
		"id":               item.ID,
		"title":            item.Title,
		"artist":           item.Channel,
		"source":           "youtube",
		"video_url":        videoPrimary,
		"lan_video_url":    lanVideoURL,
		"public_video_url": pubVideoURL,
		"audio_url":        audioPrimary,
		"lan_audio_url":    lanAudioURL,
		"public_audio_url": pubAudioURL,
	})
}

func (s *Server) handleStreamMJPEG(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	vid := strings.TrimSpace(q.Get("id"))
	rel := strings.TrimSpace(q.Get("f"))
	if vid == "" && rel == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing id or f"})
		return
	}
	if vid != "" && rel != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "specify only one of id or f"})
		return
	}
	localPath := ""
	label := ""
	if vid != "" {
		if !security.ValidYouTubeID(vid) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
			return
		}
		label = vid
	} else {
		if s.videoLib == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "video library unavailable"})
			return
		}
		absPath, err := s.videoLib.SafePath(rel)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid video path"})
			return
		}
		localPath = absPath
		label = rel
	}
	if s.streamer == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "streamer unavailable"})
		return
	}
	width, height, fps, jq := parseMJPEGParams(q)
	deviceID, _ := r.Context().Value(ctxKeyDeviceID).(string)
	if !s.isInternalSelfTest(r) {
		release, status, errMsg := s.devMgr.BeginStream(auth.ClientIP(r), r.UserAgent(), deviceID, "mjpeg", label, s.authMgr.IsAuthenticated(r))
		if status != 0 {
			writeJSON(w, status, map[string]string{"error": errMsg})
			return
		}
		defer release()
	}
	if err := s.streamer.StreamMJPEG(w, r, vid, localPath, width, height, fps, jq); err != nil {
		if errors.Is(err, context.Canceled) || r.Context().Err() != nil {
			return
		}
		if errors.Is(err, media.ErrBusy) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
		if strings.Contains(err.Error(), "blocked") || strings.Contains(err.Error(), "invalid YouTube") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		s.log.Error("stream mjpeg error: %v", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
	}
}

func (s *Server) handleVideosSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	n := parseClampedInt(r.URL.Query().Get("n"), 5, 1, 20)
	out := make([]videoSearchItem, 0, n)

	if s.videoLib != nil {
		localList := s.videoLib.ListDetailed(q)
		for _, it := range localList.Items {
			channel := it.Artist
			if channel == "" {
				channel = "Offline Library"
			}
			out = append(out, videoSearchItem{
				ID:      it.ID,
				Title:   it.Title,
				Channel: channel,
				Source:  "local",
			})
			if len(out) >= n {
				break
			}
		}
	}

	if len(out) < n && q != "" && s.ytdlpMgr != nil {
		ytItems, err := s.ytdlpMgr.Search(r.Context(), q, n-len(out))
		if err != nil {
			s.log.Warn("videos/search youtube error for %q: %v", q, err)
		} else {
			for _, it := range ytItems {
				out = append(out, videoSearchItem{
					ID:      it.ID,
					Title:   it.Title,
					Channel: it.Channel,
					Source:  "youtube",
				})
				if len(out) >= n {
					break
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleVideoAudioMP3(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimSpace(r.URL.Query().Get("f"))
	if rel == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing f"})
		return
	}
	if s.videoLib == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "video library unavailable"})
		return
	}
	absPath, err := s.videoLib.SafePath(rel)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid video path"})
		return
	}
	if s.streamer == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "streamer unavailable"})
		return
	}
	deviceID, _ := r.Context().Value(ctxKeyDeviceID).(string)
	if !s.isInternalSelfTest(r) {
		release, status, errMsg := s.devMgr.BeginStream(auth.ClientIP(r), r.UserAgent(), deviceID, "video_audio", rel, s.authMgr.IsAuthenticated(r))
		if status != 0 {
			writeJSON(w, status, map[string]string{"error": errMsg})
			return
		}
		defer release()
	}
	if err := s.streamer.StreamVideoAudioMP3(w, r, absPath); err != nil {
		if errors.Is(err, context.Canceled) || r.Context().Err() != nil {
			return
		}
		if errors.Is(err, media.ErrBusy) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
		s.log.Error("video audio mp3 error: %v", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
	}
}

func (s *Server) handleLibraryStream(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("f")
	deviceID, _ := r.Context().Value(ctxKeyDeviceID).(string)
	release, status, errMsg := s.devMgr.BeginStream(auth.ClientIP(r), r.UserAgent(), deviceID, "library", rel, s.authMgr.IsAuthenticated(r))
	if status != 0 {
		writeJSON(w, status, map[string]string{"error": errMsg})
		return
	}
	defer release()
	if err := s.lib.StreamFile(w, r, rel, s.ffmpegBin); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	}
}

func (s *Server) handleRadio(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	writeJSON(w, http.StatusOK, s.radioSvc.Search(r.Context(), q))
}

// ===================== Web Admin UI Handlers =====================

func (s *Server) handleAdminIndex(w http.ResponseWriter, r *http.Request) {
	data, err := web.Assets.ReadFile("index.html")
	if err != nil {
		http.Error(w, "admin UI missing", http.StatusNotFound)
		return
	}
	ver := url.QueryEscape(config.AppVersion)
	html := strings.ReplaceAll(string(data), `"/admin/assets/style.css"`, `"/admin/assets/style.css?v=`+ver+`"`)
	html = strings.ReplaceAll(html, `"/admin/assets/app.js"`, `"/admin/assets/app.js?v=`+ver+`"`)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, html)
}

func (s *Server) handleAdminAsset(w http.ResponseWriter, r *http.Request) {
	file := r.PathValue("file")
	var ctype string
	switch file {
	case "style.css":
		ctype = "text/css; charset=utf-8"
	case "app.js":
		ctype = "application/javascript; charset=utf-8"
	default:
		http.NotFound(w, r)
		return
	}
	data, err := web.Assets.ReadFile(file)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.URL.Query().Get("v") != "" {
		w.Header().Set("Cache-Control", "public, max-age=86400")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// ===================== Web Admin Auth Handlers =====================

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	cfg := s.store.Get()
	writeJSON(w, http.StatusOK, map[string]any{
		"configured":    cfg.AdminPassHash != "",
		"authenticated": s.authMgr.IsAuthenticated(r),
		"app_name":      config.AppName,
		"version":       config.AppVersion,
	})
}

func (s *Server) handleAuthSetup(w http.ResponseWriter, r *http.Request) {
	if s.store.Get().AdminPassHash != "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "admin password already configured"})
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if len(body.Password) < 6 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "password must be at least 6 characters"})
		return
	}
	hashed, err := auth.HashPassword(body.Password)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	err = s.store.Update(func(cfg *config.Settings) error {
		if cfg.AdminPassHash != "" {
			return errors.New("already configured")
		}
		cfg.AdminPassHash = hashed
		return nil
	})
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	if err := s.authMgr.SetSessionCookie(w, r); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.log.Info("admin password configured from %s", auth.ClientIP(r))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	ip := auth.ClientIP(r)
	if !s.authMgr.AllowLogin(ip) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many failed login attempts, please wait 60 seconds"})
		return
	}
	cfg := s.store.Get()
	if cfg.AdminPassHash == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "admin password not configured"})
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if !auth.VerifyPassword(body.Password, cfg.AdminPassHash) {
		s.authMgr.RecordFailure(ip)
		s.log.Warn("failed admin login from %s", ip)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid password"})
		return
	}
	s.authMgr.RecordSuccess(ip)
	if err := s.authMgr.SetSessionCookie(w, r); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.log.Info("admin logged in from %s", ip)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	s.authMgr.ClearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAuthPassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	cfg := s.store.Get()
	if !auth.VerifyPassword(body.CurrentPassword, cfg.AdminPassHash) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "current password is incorrect"})
		return
	}
	if len(body.NewPassword) < 6 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "new password must be at least 6 characters"})
		return
	}
	hashed, err := auth.HashPassword(body.NewPassword)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	newSecret, err := config.GenerateSessionSecret()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if err := s.store.Update(func(st *config.Settings) error {
		st.AdminPassHash = hashed
		st.SessionSecret = newSecret
		return nil
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	_ = s.authMgr.SetSessionCookie(w, r)
	s.log.Info("admin password updated from %s", auth.ClientIP(r))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ===================== Web Admin Dashboard & Logs =====================

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	cfg := s.store.Get()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	musicCount, musicBytes := s.lib.Stats()
	videoCount, videoBytes := 0, int64(0)
	if s.videoLib != nil {
		videoCount, videoBytes = s.videoLib.Stats()
	}
	activeDownloads := 0
	if s.dlMgr != nil {
		activeDownloads = s.dlMgr.ActiveCount()
	}
	cookies := s.store.CookiesInfo()
	_, _, activeDevices, pendingDevices, _ := s.devMgr.Snapshot()

	lanURL, extBase := resolveBaseURLs(r, cfg, s.port)
	extTemplate := fmt.Sprintf("%s/k/%s", extBase, cfg.BridgeKey)

	writeJSON(w, http.StatusOK, map[string]any{
		"app_name":                config.AppName,
		"version":                 config.AppVersion,
		"arch":                    runtime.GOARCH,
		"go_version":              runtime.Version(),
		"ytdlp_version":           s.ytdlpMgr.Version(),
		"ffmpeg_ok":               s.ffmpegOK,
		"deno_ok":                 s.ytdlpMgr.HasDeno(),
		"pot_ok":                  s.potMgr != nil && s.potMgr.Ready(),
		"pot_version":             func() string { if s.potMgr != nil { return s.potMgr.Version() }; return "" }(),
		"cookies_active":          cookies.Exists,
		"uptime_sec":              int64(time.Since(s.startedAt).Seconds()),
		"mem_alloc_mb":            float64(ms.Alloc) / (1024 * 1024),
		"mem_sys_mb":              float64(ms.Sys) / (1024 * 1024),
		"active_streams":          s.streamer.Active(),
		"active_devices":          activeDevices,
		"pending_devices":         pendingDevices,
		"max_streams":             s.streamer.MaxStreams(),
		"music_count":             musicCount,
		"music_bytes":             musicBytes,
		"video_count":             videoCount,
		"video_bytes":             videoBytes,
		"active_downloads":        activeDownloads,
		"bridge_key":              cfg.BridgeKey,
		"require_key_on_lan":      cfg.RequireKeyOnLAN,
		"require_device_approval": cfg.RequireDeviceApproval,
		"lan_url_override":        cfg.LANURL,
		"public_url_override":     cfg.PublicURL,
		"github_repo":             cfg.GitHubRepo,
		"has_previous":            s.updater.HasPrevious(),
		"lan_url":                 lanURL,
		"public_url":              resolvePublicBase(r, cfg),
		"external_url_template":   extTemplate,
	})
}

func (s *Server) handleLogsSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming unsupported"})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	writeEntry := func(entry loghub.Entry) {
		b, err := json.Marshal(entry)
		if err != nil {
			return
		}
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
	}

	for _, entry := range s.log.Recent() {
		writeEntry(entry)
	}
	flusher.Flush()

	ch, cancel := s.log.Subscribe()
	defer cancel()

	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case entry, open := <-ch:
			if !open {
				return
			}
			writeEntry(entry)
			flusher.Flush()
		case <-ping.C:
			_, _ = w.Write([]byte(": keepalive\n\n"))
			flusher.Flush()
		}
	}
}

// ===================== Web Admin Music Handlers =====================

func (s *Server) handleAdminMusicList(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	writeJSON(w, http.StatusOK, s.lib.ListDetailed(q))
}

func (s *Server) handleAdminMusicUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, library.MaxUploadBytes*4+4<<20)
	reader, err := r.MultipartReader()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "expected multipart/form-data upload"})
		return
	}

	uploaded := []string{}
	errs := []string{}
	for {
		part, partErr := reader.NextPart()
		if errors.Is(partErr, io.EOF) {
			break
		}
		if partErr != nil {
			errs = append(errs, partErr.Error())
			break
		}
		if part.FormName() != "files" && part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		filename := part.FileName()
		if filename == "" {
			_ = part.Close()
			continue
		}
		saved, saveErr := s.lib.SaveUpload(filename, part)
		_ = part.Close()
		if saveErr != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", filename, saveErr))
		} else {
			uploaded = append(uploaded, saved)
			s.log.Info("uploaded music file: %s", saved)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"uploaded": uploaded,
		"errors":   errs,
	})
}

func (s *Server) handleAdminMusicRename(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID      string `json:"id"`
		NewName string `json:"new_name"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	newID, err := s.lib.RenameFile(body.ID, body.NewName)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.log.Info("renamed music file: %s -> %s", body.ID, newID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": newID})
}

func (s *Server) handleAdminMusicDelete(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing id"})
		return
	}
	if err := s.lib.DeleteFile(id); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.log.Info("deleted music file: %s", id)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ===================== Web Admin Cookies Handlers =====================

func (s *Server) handleAdminCookiesGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.store.CookiesInfo())
}

func (s *Server) handleAdminCookiesSave(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxCookiesBytes+64*1024)
	ct := r.Header.Get("Content-Type")
	var data []byte
	var err error

	if strings.HasPrefix(strings.ToLower(ct), "multipart/form-data") {
		if parseErr := r.ParseMultipartForm(maxCookiesBytes); parseErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid multipart upload"})
			return
		}
		file, _, openErr := r.FormFile("file")
		if openErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing file field"})
			return
		}
		defer file.Close()
		data, err = io.ReadAll(io.LimitReader(file, maxCookiesBytes+1))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read cookies file"})
			return
		}
	} else {
		var body struct {
			Content string `json:"content"`
		}
		if decErr := decodeJSONBody(r, &body); decErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
			return
		}
		data = []byte(body.Content)
	}

	if int64(len(data)) > maxCookiesBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "cookies.txt exceeds 5 MB limit"})
		return
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cookies content is empty"})
		return
	}

	info, err := s.store.WriteCookies(data)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.ytdlpMgr.ClearResolveCaches()
	s.log.Info("updated cookies.txt (%d bytes, mode 0600)", info.Size)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"size":       info.Size,
		"updated_at": info.UpdatedAt,
	})
}

func (s *Server) handleAdminCookiesTest(w http.ResponseWriter, r *http.Request) {
	res, err := s.ytdlpMgr.TestCookies(r.Context())
	if err != nil {
		writeJSON(w, http.StatusOK, ytdlp.CookieTestResult{
			OK:          false,
			CookiesUsed: s.store.CookiesInfo().Exists,
			Error:       err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAdminCookiesDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteCookies(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.ytdlpMgr.ClearResolveCaches()
	s.log.Info("deleted cookies.txt")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ===================== Web Admin Updates Handlers =====================

func (s *Server) handleAdminUpdatesStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.updater.Status())
}

func (s *Server) handleAdminUpdatesCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.updater.CheckAll(r.Context()))
}

func (s *Server) handleAdminUpdatesYtDlp(w http.ResponseWriter, r *http.Request) {
	res := s.updater.UpdateYtDlp(r.Context())
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAdminUpdatesPot(w http.ResponseWriter, r *http.Request) {
	res := s.updater.UpdatePot(r.Context())
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAdminUpdatesApp(w http.ResponseWriter, r *http.Request) {
	repo := s.store.Get().GitHubRepo
	res := s.updater.ApplyAppUpdate(r.Context(), repo)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAdminUpdatesRollback(w http.ResponseWriter, r *http.Request) {
	res := s.updater.TriggerRollback()
	writeJSON(w, http.StatusOK, res)
}

// ===================== Web Admin Settings Handlers =====================

func (s *Server) handleAdminSettingsGet(w http.ResponseWriter, r *http.Request) {
	cfg := s.store.Get()
	writeJSON(w, http.StatusOK, map[string]any{
		"bridge_key":              cfg.BridgeKey,
		"require_key_on_lan":      cfg.RequireKeyOnLAN,
		"require_device_approval": cfg.RequireDeviceApproval,
		"lan_url":                 cfg.LANURL,
		"public_url":              cfg.PublicURL,
		"max_concurrent_streams":  cfg.MaxConcurrentStreams,
		"github_repo":             cfg.GitHubRepo,
		"auto_update_ytdlp":       cfg.AutoUpdateYtDlp,
		"auto_update_hour":        cfg.AutoUpdateHour,
		"custom_radios":           cfg.CustomRadios,
	})
}

func (s *Server) handleAdminSettingsSave(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RequireKeyOnLAN       *bool                 `json:"require_key_on_lan"`
		RequireDeviceApproval *bool                 `json:"require_device_approval"`
		LANURL                *string               `json:"lan_url"`
		PublicURL             *string               `json:"public_url"`
		MaxConcurrentStreams  *int                  `json:"max_concurrent_streams"`
		GitHubRepo            *string               `json:"github_repo"`
		AutoUpdateYtDlp       *bool                 `json:"auto_update_ytdlp"`
		AutoUpdateHour        *int                  `json:"auto_update_hour"`
		CustomRadios          []config.RadioStation `json:"custom_radios"`
		RotateBridgeKey       bool                  `json:"rotate_bridge_key"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	if body.LANURL != nil {
		trimmed := strings.TrimRight(strings.TrimSpace(*body.LANURL), "/")
		if trimmed != "" {
			if _, err := security.ValidateScheme(trimmed); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "lan_url must start with http:// or https://"})
				return
			}
		}
	}
	if body.PublicURL != nil {
		trimmed := strings.TrimRight(strings.TrimSpace(*body.PublicURL), "/")
		if trimmed != "" {
			if _, err := security.ValidateScheme(trimmed); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "public_url must start with http:// or https://"})
				return
			}
		}
	}

	if body.GitHubRepo != nil {
		repo := strings.TrimSpace(*body.GitHubRepo)
		if !security.ValidGitHubRepo(repo) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid github_repo format (expected owner/repo)"})
			return
		}
	}
	if body.AutoUpdateHour != nil && (*body.AutoUpdateHour < 0 || *body.AutoUpdateHour > 23) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "auto_update_hour must be between 0 and 23"})
		return
	}
	if body.CustomRadios != nil {
		for _, cr := range body.CustomRadios {
			if strings.TrimSpace(cr.URL) == "" {
				continue
			}
			if _, err := security.ValidateScheme(cr.URL); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("invalid custom radio URL %q: %v", cr.URL, err)})
				return
			}
		}
	}

	var rotatedKey string
	if body.RotateBridgeKey {
		var err error
		rotatedKey, err = config.GenerateBridgeKey()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}

	err := s.store.Update(func(cfg *config.Settings) error {
		if body.RequireKeyOnLAN != nil {
			cfg.RequireKeyOnLAN = *body.RequireKeyOnLAN
		}
		if body.RequireDeviceApproval != nil {
			cfg.RequireDeviceApproval = *body.RequireDeviceApproval
		}
		if body.LANURL != nil {
			cfg.LANURL = strings.TrimRight(strings.TrimSpace(*body.LANURL), "/")
		}
		if body.PublicURL != nil {
			cfg.PublicURL = sanitizePublicBase(*body.PublicURL)
		}
		if body.MaxConcurrentStreams != nil {
			cfg.MaxConcurrentStreams = config.ClampStreams(*body.MaxConcurrentStreams)
		}
		if body.GitHubRepo != nil {
			cfg.GitHubRepo = strings.TrimSpace(*body.GitHubRepo)
		}
		if body.AutoUpdateYtDlp != nil {
			cfg.AutoUpdateYtDlp = *body.AutoUpdateYtDlp
		}
		if body.AutoUpdateHour != nil {
			cfg.AutoUpdateHour = *body.AutoUpdateHour
		}
		if body.CustomRadios != nil {
			cleaned := make([]config.RadioStation, 0, len(body.CustomRadios))
			for _, cr := range body.CustomRadios {
				u := strings.TrimSpace(cr.URL)
				if u == "" {
					continue
				}
				src := strings.TrimSpace(cr.Source)
				if src == "" {
					src = "Custom"
				}
				cleaned = append(cleaned, config.RadioStation{
					Name:   strings.TrimSpace(cr.Name),
					URL:    u,
					Source: src,
				})
			}
			cfg.CustomRadios = cleaned
		}
		if rotatedKey != "" {
			cfg.BridgeKey = rotatedKey
		}
		return nil
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	cfg := s.store.Get()
	s.streamer.Resize(cfg.MaxConcurrentStreams)
	s.log.Info("settings updated by admin")

	writeJSON(w, http.StatusOK, map[string]any{
		"bridge_key":              cfg.BridgeKey,
		"require_key_on_lan":      cfg.RequireKeyOnLAN,
		"require_device_approval": cfg.RequireDeviceApproval,
		"lan_url":                 cfg.LANURL,
		"public_url":              cfg.PublicURL,
		"max_concurrent_streams":  cfg.MaxConcurrentStreams,
		"github_repo":             cfg.GitHubRepo,
		"auto_update_ytdlp":       cfg.AutoUpdateYtDlp,
		"auto_update_hour":        cfg.AutoUpdateHour,
		"custom_radios":           cfg.CustomRadios,
	})
}

// ===================== Web Admin Device Management =====================

func (s *Server) handleAdminDevicesGet(w http.ResponseWriter, r *http.Request) {
	cfg := s.store.Get()
	clients, keys, activeClients, pendingCount, blockedCount := s.devMgr.Snapshot()
	lanURL, extBase := resolveBaseURLs(r, cfg, s.port)
	writeJSON(w, http.StatusOK, map[string]any{
		"clients":                 clients,
		"keys":                    keys,
		"active_clients":          activeClients,
		"pending_count":           pendingCount,
		"blocked_count":           blockedCount,
		"require_device_approval": cfg.RequireDeviceApproval,
		"lan_base_url":            lanURL,
		"external_base_url":       extBase,
	})
}

func (s *Server) handleAdminDeviceClientUpdate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IP       string  `json:"ip"`
		Name     *string `json:"name"`
		Blocked  *bool   `json:"blocked"`
		Approved *bool   `json:"approved"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	rec, err := s.devMgr.UpdateClient(body.IP, body.Name, body.Blocked, body.Approved)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if body.Approved != nil {
		if *body.Approved {
			s.log.Info("admin approved IP %s (%s)", rec.IP, rec.Name)
		} else {
			s.log.Info("admin revoked approval for IP %s (%s)", rec.IP, rec.Name)
		}
	}
	if body.Blocked != nil {
		if *body.Blocked {
			s.log.Warn("admin blocked IP %s (%s)", rec.IP, rec.Name)
		} else {
			s.log.Info("admin unblocked IP %s (%s)", rec.IP, rec.Name)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "client": rec})
}

func (s *Server) handleAdminDeviceClientDelete(w http.ResponseWriter, r *http.Request) {
	ip := strings.TrimSpace(r.URL.Query().Get("ip"))
	if err := s.devMgr.DeleteClient(ip); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAdminDeviceKeyCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name       string `json:"name"`
		MaxStreams int    `json:"max_streams"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	dk, err := s.devMgr.CreateKey(body.Name, body.MaxStreams)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.log.Info("admin created device key %q", dk.Name)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "key": dk})
}

func (s *Server) handleAdminDeviceKeyUpdate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID         string  `json:"id"`
		Name       *string `json:"name"`
		Enabled    *bool   `json:"enabled"`
		MaxStreams *int    `json:"max_streams"`
		RotateKey  bool    `json:"rotate_key"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	dk, err := s.devMgr.UpdateKey(body.ID, body.Name, body.Enabled, body.MaxStreams, body.RotateKey)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.log.Info("admin updated device key %q (enabled=%v, rotated=%v)", dk.Name, dk.Enabled, body.RotateKey)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "key": dk})
}

func (s *Server) handleAdminDeviceKeyDelete(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if err := s.devMgr.DeleteKey(id); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	s.log.Info("admin deleted device key %s", id)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ===================== Helpers =====================

func setCORSHeaders(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
}

func setAdminSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Cache-Control", "no-store")
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(payload)
}

func decodeJSONBody(r *http.Request, dst any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	return dec.Decode(dst)
}

func parseClampedInt(raw string, defVal, minVal, maxVal int) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return defVal
	}
	if n < minVal {
		return minVal
	}
	if n > maxVal {
		return maxVal
	}
	return n
}

func isExternalRequest(r *http.Request) bool {
	if r.Header.Get("Cf-Connecting-Ip") != "" ||
		r.Header.Get("X-Forwarded-For") != "" ||
		r.Header.Get("Cf-Ray") != "" {
		return true
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, parseErr := netip.ParseAddr(host)
	if parseErr != nil {
		return true
	}
	addr = addr.Unmap()
	return !(addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast())
}

func requestDetail(r *http.Request) string {
	q := r.URL.Query()
	for _, k := range []string{"q", "song", "id", "f", "url"} {
		if v := strings.TrimSpace(q.Get(k)); v != "" {
			return v
		}
	}
	return ""
}

const streamTokenTTL = 2 * time.Hour

func isStreamTokenPath(path string) bool {
	switch path {
	case "/stream.mp3", "/proxy.mp3", "/stream.mjpeg", "/library/stream", "/videos/audio.mp3":
		return true
	default:
		return false
	}
}

func streamTokenTarget(r *http.Request) (string, bool) {
	q := r.URL.Query()
	var target string
	for _, k := range []string{"id", "f", "url"} {
		v := strings.TrimSpace(q.Get(k))
		if v == "" {
			continue
		}
		if target != "" {
			return "", false
		}
		target = v
	}
	if target == "" {
		return "", false
	}
	return target, true
}

func computeStreamTokenMAC(secret, path, target string, exp int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("st-v1\n"))
	mac.Write([]byte(path))
	mac.Write([]byte("\n"))
	mac.Write([]byte(target))
	mac.Write([]byte("\n"))
	mac.Write([]byte(strconv.FormatInt(exp, 10)))
	return hex.EncodeToString(mac.Sum(nil))
}

func signStreamToken(secret, path, target string, ttl time.Duration) string {
	if secret == "" || target == "" || !isStreamTokenPath(path) {
		return ""
	}
	exp := time.Now().Add(ttl).Unix()
	return strconv.FormatInt(exp, 10) + "." + computeStreamTokenMAC(secret, path, target, exp)
}

func verifyStreamToken(secret, path, target, token string) bool {
	if secret == "" || target == "" || token == "" || !isStreamTokenPath(path) {
		return false
	}
	expStr, sigHex, ok := strings.Cut(strings.TrimSpace(token), ".")
	if !ok || expStr == "" || sigHex == "" {
		return false
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return false
	}
	expected := computeStreamTokenMAC(secret, path, target, exp)
	if len(sigHex) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.ToLower(sigHex)), []byte(expected)) == 1
}

func (s *Server) hasValidStreamToken(r *http.Request) bool {
	if !isStreamTokenPath(r.URL.Path) {
		return false
	}
	tok := r.URL.Query().Get("st")
	if tok == "" {
		return false
	}
	target, ok := streamTokenTarget(r)
	if !ok {
		return false
	}
	return verifyStreamToken(s.store.Get().SessionSecret, r.URL.Path, target, tok)
}

func sanitizePublicBase(raw string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	p := u.Path
	if idx := strings.Index(p, "/k/"); idx >= 0 {
		p = p[:idx]
	} else if strings.HasSuffix(p, "/k") {
		p = p[:len(p)-2]
	}
	u.Path = strings.TrimRight(p, "/")
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/")
}

func resolvePublicBase(r *http.Request, cfg config.Settings) string {
	if pub := sanitizePublicBase(cfg.PublicURL); pub != "" {
		return pub
	}
	if auth.IsHTTPS(r) && strings.TrimSpace(r.Host) != "" {
		return "https://" + r.Host
	}
	return ""
}

func (s *Server) buildHybridStreamURLs(r *http.Request, relPath, rawQuery, signTarget string) (primary, lanURL, publicURL string) {
	cfg := s.store.Get()
	scheme := "http"
	if auth.IsHTTPS(r) {
		scheme = "https"
	}
	host := r.Host
	if host == "" {
		host = fmt.Sprintf("localhost:%d", s.port)
	}
	prefix, _ := r.Context().Value(ctxKeyPrefix).(string)
	primary = fmt.Sprintf("%s://%s%s%s?%s", scheme, host, prefix, relPath, rawQuery)

	lanBase, _ := resolveBaseURLs(r, cfg, s.port)
	lanPrefix := ""
	if prefix != "" {
		lanPrefix = prefix
	} else if cfg.RequireKeyOnLAN && cfg.BridgeKey != "" {
		lanPrefix = "/k/" + cfg.BridgeKey
	}
	lanURL = fmt.Sprintf("%s%s%s?%s", lanBase, lanPrefix, relPath, rawQuery)

	if pubBase := resolvePublicBase(r, cfg); pubBase != "" {
		if tok := signStreamToken(cfg.SessionSecret, relPath, signTarget, streamTokenTTL); tok != "" {
			publicURL = fmt.Sprintf("%s%s?%s&st=%s", pubBase, relPath, rawQuery, tok)
		}
	}
	return primary, lanURL, publicURL
}

func resolveBaseURLs(r *http.Request, cfg config.Settings, port int) (lanURL string, extBase string) {
	override := strings.TrimRight(strings.TrimSpace(cfg.LANURL), "/")
	if override != "" {
		lanURL = override
	} else if !auth.IsHTTPS(r) && strings.TrimSpace(r.Host) != "" {
		hostOnly := r.Host
		if h, _, err := net.SplitHostPort(r.Host); err == nil {
			hostOnly = h
		}
		lower := strings.ToLower(strings.Trim(hostOnly, "[]"))
		if lower != "" && lower != "localhost" && lower != "127.0.0.1" && lower != "::1" {
			lanURL = "http://" + r.Host
		}
	}
	if lanURL == "" {
		lanURL = fmt.Sprintf("http://%s:%d", detectLANIP(), port)
	}
	if auth.IsHTTPS(r) && strings.TrimSpace(r.Host) != "" {
		extBase = "https://" + r.Host
	} else {
		extBase = "https://<your-domain>"
	}
	return lanURL, extBase
}

func detectLANIP() string {
	conn, err := net.DialTimeout("udp", "8.8.8.8:80", 200*time.Millisecond)
	if err == nil {
		defer conn.Close()
		if udpAddr, ok := conn.LocalAddr().(*net.UDPAddr); ok && udpAddr.IP != nil {
			return udpAddr.IP.String()
		}
	}
	ifaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, aErr := iface.Addrs()
			if aErr != nil {
				continue
			}
			for _, a := range addrs {
				var ip net.IP
				switch v := a.(type) {
				case *net.IPNet:
					ip = v.IP
				case *net.IPAddr:
					ip = v.IP
				}
				if ip != nil && ip.To4() != nil && !ip.IsLoopback() {
					return ip.String()
				}
			}
		}
	}
	return "127.0.0.1"
}

// ===================== Downloads, Offline Video Library & Playlists =====================

func (s *Server) handleAdminDownloadsInspect(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL string `json:"url"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	raw := strings.TrimSpace(body.URL)
	if raw == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing url"})
		return
	}
	if !security.ValidYouTubeID(raw) {
		if err := security.ValidateExternalURL(raw); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	res, err := s.ytdlpMgr.InspectFormats(r.Context(), raw)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAdminDownloadsList(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"jobs": s.dlMgr.List(),
	})
}

func (s *Server) handleAdminDownloadsCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL         string `json:"url"`
		VideoID     string `json:"video_id"`
		Title       string `json:"title"`
		Quality     string `json:"quality"`
		AutoBrowser bool   `json:"auto_browser"`
		DeleteAfter bool   `json:"delete_after"`
		Items       []struct {
			URL     string `json:"url"`
			VideoID string `json:"video_id"`
			Title   string `json:"title"`
		} `json:"items"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if len(body.Items) > 0 {
		reqs := make([]downloader.EnqueueRequest, 0, len(body.Items))
		for _, it := range body.Items {
			reqs = append(reqs, downloader.EnqueueRequest{
				URL:         it.URL,
				VideoID:     it.VideoID,
				Title:       it.Title,
				Quality:     body.Quality,
				AutoBrowser: body.AutoBrowser,
				DeleteAfter: body.DeleteAfter,
			})
		}
		jobs, err := s.dlMgr.EnqueueBatch(reqs)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "jobs": jobs})
		return
	}
	job, err := s.dlMgr.Enqueue(downloader.EnqueueRequest{
		URL:         body.URL,
		VideoID:     body.VideoID,
		Title:       body.Title,
		Quality:     body.Quality,
		AutoBrowser: body.AutoBrowser,
		DeleteAfter: body.DeleteAfter,
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "job": job})
}

func (s *Server) handleAdminDownloadsCancel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if err := decodeJSONBody(r, &body); err != nil || strings.TrimSpace(body.ID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing id"})
		return
	}
	ok := s.dlMgr.Cancel(strings.TrimSpace(body.ID))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": ok})
}

func (s *Server) handleAdminDownloadsClear(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	removed := s.dlMgr.ClearCompleted(id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed})
}

func (s *Server) handleAdminDownloadsFile(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	delAfter := r.URL.Query().Get("delete") == "1"
	absPath, fileName, scope, err := s.dlMgr.ResolveJobFile(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	serveDownloadAttachment(w, r, absPath, fileName)
	if delAfter && r.Header.Get("Range") == "" {
		if rmErr := os.Remove(absPath); rmErr == nil {
			s.dlMgr.InvalidateTargetLibrary(scope)
			s.dlMgr.ClearCompleted(id)
			s.log.Info("removed NAS copy after local download: %s", fileName)
		}
	}
}

func (s *Server) handleAdminVideosList(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	writeJSON(w, http.StatusOK, s.videoLib.ListDetailed(q))
}

func (s *Server) handleAdminVideoStream(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimSpace(r.URL.Query().Get("f"))
	absPath, err := s.videoLib.SafePath(rel)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "video not found"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Accept-Ranges", "bytes")
	http.ServeFile(w, r, absPath)
}

func (s *Server) handleAdminVideoRename(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID      string `json:"id"`
		NewName string `json:"new_name"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	newID, err := s.videoLib.RenameFile(body.ID, body.NewName)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.log.Info("video renamed: %s -> %s", body.ID, newID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "new_id": newID})
}

func (s *Server) handleAdminVideoDelete(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing id"})
		return
	}
	if err := s.videoLib.DeleteFile(id); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	s.log.Info("video deleted: %s", id)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAdminMediaDownload(w http.ResponseWriter, r *http.Request) {
	scope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	rel := strings.TrimSpace(r.URL.Query().Get("f"))
	delAfter := r.URL.Query().Get("delete") == "1"

	lib := s.lib
	if scope == "video" {
		lib = s.videoLib
	}
	absPath, err := lib.SafePath(rel)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "file not found"})
		return
	}
	fileName := filepath.Base(absPath)
	serveDownloadAttachment(w, r, absPath, fileName)
	if delAfter && r.Header.Get("Range") == "" {
		if rmErr := os.Remove(absPath); rmErr == nil {
			lib.Invalidate()
		}
	}
}

func serveDownloadAttachment(w http.ResponseWriter, r *http.Request, absPath, fileName string) {
	safe := strings.ReplaceAll(fileName, "\r", "")
	safe = strings.ReplaceAll(safe, "\n", "")
	safe = strings.ReplaceAll(safe, `"`, "'")
	safe = strings.ReplaceAll(safe, "/", "_")
	safe = strings.ReplaceAll(safe, "\\", "_")
	safe = strings.TrimSpace(safe)
	if safe == "" {
		safe = "download"
	}
	encoded := url.PathEscape(safe)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, safe, encoded))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFile(w, r, absPath)
}

func (s *Server) handleAdminPlaylistsList(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"playlists": s.plMgr.List(),
	})
}

func (s *Server) handleAdminPlaylistsCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name   string            `json:"name"`
		Kind   string            `json:"kind"`
		Tracks []playlists.Track `json:"tracks"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	pl, err := s.plMgr.Create(body.Name, body.Kind, body.Tracks)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "playlist": pl})
}

func (s *Server) handleAdminPlaylistsUpdate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID            string            `json:"id"`
		Name          string            `json:"name"`
		Kind          string            `json:"kind"`
		Tracks        []playlists.Track `json:"tracks"`
		ReplaceTracks bool              `json:"replace_tracks"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	pl, err := s.plMgr.Update(body.ID, body.Name, body.Kind, body.Tracks, body.ReplaceTracks)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "playlist": pl})
}

func (s *Server) handleAdminPlaylistsAddTracks(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID     string            `json:"id"`
		Tracks []playlists.Track `json:"tracks"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	pl, err := s.plMgr.AddTracks(body.ID, body.Tracks)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "playlist": pl})
}

func (s *Server) handleAdminPlaylistsRemoveTrack(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	uid := strings.TrimSpace(r.URL.Query().Get("uid"))
	pl, err := s.plMgr.RemoveTrack(id, uid)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "playlist": pl})
}

func (s *Server) handleAdminPlaylistsDelete(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if err := s.plMgr.Delete(id); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAdminPlaylistsImport(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL        string `json:"url"`
		PlaylistID string `json:"playlist_id"`
		Name       string `json:"name"`
		Kind       string `json:"kind"`
		Limit      int    `json:"limit"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	rawURL := strings.TrimSpace(body.URL)
	if err := security.ValidateExternalURL(rawURL); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	res, err := s.ytdlpMgr.ExtractPlaylist(r.Context(), rawURL, body.Limit)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	if len(res.Items) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "playlist has no playable YouTube videos"})
		return
	}
	mode := "audio"
	if strings.EqualFold(body.Kind, "video") {
		mode = "video"
	}
	tracks := make([]playlists.Track, 0, len(res.Items))
	for _, it := range res.Items {
		tracks = append(tracks, playlists.Track{
			Type:     "youtube",
			Mode:     mode,
			ID:       it.ID,
			Title:    it.Title,
			Channel:  it.Channel,
			Duration: it.Duration,
			Thumb:    it.Thumb,
		})
	}
	var pl playlists.Playlist
	if pid := strings.TrimSpace(body.PlaylistID); pid != "" {
		pl, err = s.plMgr.AddTracks(pid, tracks)
	} else {
		name := strings.TrimSpace(body.Name)
		if name == "" {
			name = res.Title
		}
		pl, err = s.plMgr.Create(name, body.Kind, tracks)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.log.Info("imported YouTube playlist %q (%d tracks)", pl.Name, len(tracks))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "playlist": pl, "imported": len(tracks)})
}
