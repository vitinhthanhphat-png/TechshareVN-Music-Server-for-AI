package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/auth"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/config"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/devices"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/library"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/loghub"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/media"
)

func newHybridTestFixture(t *testing.T) (*Server, *config.Store, *devices.Manager, *library.Library) {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())
	store, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	devMgr, err := devices.NewManager(store.Paths().ConfigDir)
	if err != nil {
		t.Fatalf("devices.NewManager: %v", err)
	}
	t.Cleanup(devMgr.Close)

	log := loghub.New()
	musicLib := library.New(store.Paths().MusicDir, log)
	videoDir := filepath.Join(store.Paths().DownloadsDir, "videos")
	videoLib := library.NewVideoLibrary(videoDir, log)
	streamer := media.NewStreamer(nil, "", 4, log)
	authMgr := auth.NewManager(func() string { return store.Get().SessionSecret })
	srv := NewServer(store, authMgr, log, nil, streamer, musicLib, videoLib, nil, nil, devMgr, nil, nil, nil, "", 8765)
	return srv, store, devMgr, videoLib
}

func TestStreamTokenSignAndVerify(t *testing.T) {
	const secret = "super-secret-session-key"
	const path = "/stream.mjpeg"
	const target = "dQw4w9WgXcQ"

	tok := signStreamToken(secret, path, target, 2*time.Hour)
	if tok == "" {
		t.Fatal("expected non-empty stream token")
	}
	if !verifyStreamToken(secret, path, target, tok) {
		t.Fatal("expected valid token to verify")
	}

	// Expired token must fail.
	expired := signStreamToken(secret, path, target, -10*time.Second)
	if verifyStreamToken(secret, path, target, expired) {
		t.Fatal("expected expired token to be rejected")
	}

	// Wrong path must fail.
	if verifyStreamToken(secret, "/stream.mp3", target, tok) {
		t.Fatal("expected token for wrong path to be rejected")
	}

	// Disallowed path must neither sign nor verify.
	if signStreamToken(secret, "/stream_pcm", target, time.Hour) != "" {
		t.Fatal("expected /stream_pcm not to sign stream tokens")
	}
	if verifyStreamToken(secret, "/stream_pcm", target, tok) {
		t.Fatal("expected /stream_pcm not to verify stream tokens")
	}

	// Wrong target must fail.
	if verifyStreamToken(secret, path, "other123456", tok) {
		t.Fatal("expected token for wrong target to be rejected")
	}

	// Tampered signature must fail.
	parts := strings.SplitN(tok, ".", 2)
	if len(parts) != 2 {
		t.Fatalf("unexpected token format: %q", tok)
	}
	flip := "0"
	if parts[1][0] == '0' {
		flip = "1"
	}
	tampered := parts[0] + "." + flip + parts[1][1:]
	if verifyStreamToken(secret, path, target, tampered) {
		t.Fatal("expected tampered token to be rejected")
	}

	// All 5 stream paths allowed; admin/API/search paths rejected.
	for _, p := range []string{"/stream.mp3", "/proxy.mp3", "/stream.mjpeg", "/library/stream", "/videos/audio.mp3"} {
		if !isStreamTokenPath(p) {
			t.Errorf("expected %s to allow stream tokens", p)
		}
	}
	for _, p := range []string{"/admin", "/search", "/stream_pcm", "/video_play", "/videos/search", "/api/admin/settings"} {
		if isStreamTokenPath(p) {
			t.Errorf("expected %s to forbid stream tokens", p)
		}
	}
}

func TestBuildHybridStreamURLs(t *testing.T) {
	srv, store, _, _ := newHybridTestFixture(t)
	if err := store.Update(func(cfg *config.Settings) error {
		cfg.LANURL = "http://192.168.50.176:8765"
		cfg.PublicURL = ""
		cfg.RequireKeyOnLAN = false
		return nil
	}); err != nil {
		t.Fatalf("store.Update: %v", err)
	}

	// LAN-only: publicURL must be empty.
	req := httptest.NewRequest(http.MethodGet, "/stream_pcm?song=test", nil)
	req.Host = "192.168.50.176:8765"
	primary, lanURL, publicURL := srv.buildHybridStreamURLs(req, "/stream.mp3", "id=dQw4w9WgXcQ", "dQw4w9WgXcQ")
	if primary != "http://192.168.50.176:8765/stream.mp3?id=dQw4w9WgXcQ" {
		t.Fatalf("unexpected primary URL: %s", primary)
	}
	if lanURL != "http://192.168.50.176:8765/stream.mp3?id=dQw4w9WgXcQ" {
		t.Fatalf("unexpected lan URL: %s", lanURL)
	}
	if publicURL != "" {
		t.Fatalf("expected empty public URL when PublicURL unset and HTTP, got %s", publicURL)
	}

	// With PublicURL accidentally containing /k/<key>/ suffix -> stripped cleanly, zero /k/ leak!
	if err := store.Update(func(cfg *config.Settings) error {
		cfg.PublicURL = "https://music.example.com/k/secret_bridge_key/"
		return nil
	}); err != nil {
		t.Fatalf("store.Update: %v", err)
	}
	_, lanURL2, publicURL2 := srv.buildHybridStreamURLs(req, "/stream.mjpeg", "id=dQw4w9WgXcQ&w=240&h=160&fps=8&q=11", "dQw4w9WgXcQ")
	if strings.Contains(lanURL2, "/k/") {
		t.Fatalf("unexpected /k/ in LAN URL without RequireKeyOnLAN: %s", lanURL2)
	}
	if strings.Contains(publicURL2, "/k/") {
		t.Fatalf("SECURITY: /k/ leaked into public URL: %s", publicURL2)
	}
	if !strings.HasPrefix(publicURL2, "https://music.example.com/stream.mjpeg?") {
		t.Fatalf("unexpected public URL prefix: %s", publicURL2)
	}
	parsedPub, err := url.Parse(publicURL2)
	if err != nil {
		t.Fatalf("parse public URL: %v", err)
	}
	tok := parsedPub.Query().Get("st")
	if !verifyStreamToken(store.Get().SessionSecret, "/stream.mjpeg", "dQw4w9WgXcQ", tok) {
		t.Fatalf("expected public URL st token to verify, got %q", tok)
	}

	// Via /api/admin/settings, accidental /k/... suffix is also stripped before persistence.
	body, _ := json.Marshal(map[string]any{"public_url": "https://tunnel.example.com/k/mysecretkey"})
	saveReq := httptest.NewRequest(http.MethodPost, "/api/admin/settings", bytes.NewReader(body))
	saveRec := httptest.NewRecorder()
	srv.handleAdminSettingsSave(saveRec, saveReq)
	if saveRec.Code != http.StatusOK {
		t.Fatalf("expected 200 saving public_url, got %d (%s)", saveRec.Code, saveRec.Body.String())
	}
	if got := store.Get().PublicURL; got != "https://tunnel.example.com" {
		t.Fatalf("expected stripped PublicURL https://tunnel.example.com, got %q", got)
	}
}

func TestPublicMiddlewareStreamTokenEnforcement(t *testing.T) {
	srv, store, devMgr, _ := newHybridTestFixture(t)
	if err := store.Update(func(cfg *config.Settings) error {
		cfg.RequireKeyOnLAN = true
		cfg.RequireDeviceApproval = true
		return nil
	}); err != nil {
		t.Fatalf("store.Update: %v", err)
	}

	okHandler := srv.public(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	secret := store.Get().SessionSecret

	// Valid st on /stream.mp3 bypasses key & device approval (even from external IP).
	tokMP3 := signStreamToken(secret, "/stream.mp3", "dQw4w9WgXcQ", time.Hour)
	reqOK := httptest.NewRequest(http.MethodGet, "/stream.mp3?id=dQw4w9WgXcQ&st="+tokMP3, nil)
	reqOK.RemoteAddr = "203.0.113.10:55555"
	recOK := httptest.NewRecorder()
	okHandler.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid st on /stream.mp3, got %d (%s)", recOK.Code, recOK.Body.String())
	}

	// Confused parameter attempt (both id and url present) must be rejected.
	reqMix := httptest.NewRequest(http.MethodGet, "/stream.mp3?id=dQw4w9WgXcQ&url=https://evil.example/a.mp3&st="+tokMP3, nil)
	reqMix.RemoteAddr = "203.0.113.10:55555"
	recMix := httptest.NewRecorder()
	okHandler.ServeHTTP(recMix, reqMix)
	if recMix.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for mixed target params with st, got %d", recMix.Code)
	}

	// Blocked IP must STILL be rejected even with valid st.
	blocked := true
	if _, err := devMgr.UpdateClient("203.0.113.99", nil, &blocked, nil); err != nil {
		t.Fatalf("UpdateClient block: %v", err)
	}
	reqBlocked := httptest.NewRequest(http.MethodGet, "/stream.mp3?id=dQw4w9WgXcQ&st="+tokMP3, nil)
	reqBlocked.RemoteAddr = "203.0.113.99:55555"
	recBlocked := httptest.NewRecorder()
	okHandler.ServeHTTP(recBlocked, reqBlocked)
	if recBlocked.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for blocked IP even with valid st, got %d", recBlocked.Code)
	}

	// st MUST be rejected on /stream_pcm and /video_play even if signed directly with HMAC.
	for _, disallowed := range []string{"/stream_pcm?song=abc&id=dQw4w9WgXcQ", "/video_play?q=abc&id=dQw4w9WgXcQ"} {
		u, _ := url.Parse(disallowed)
		rawTok := "9999999999." + computeStreamTokenMAC(secret, u.Path, "dQw4w9WgXcQ", 9999999999)
		reqBad := httptest.NewRequest(http.MethodGet, disallowed+"&st="+rawTok, nil)
		reqBad.RemoteAddr = "203.0.113.10:55555"
		recBad := httptest.NewRecorder()
		okHandler.ServeHTTP(recBad, reqBad)
		if recBad.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for st on %s, got %d", u.Path, recBad.Code)
		}
	}
}

func TestStreamMJPEGValidationAndClamping(t *testing.T) {
	srv, _, _, videoLib := newHybridTestFixture(t)

	// Defaults & clamping bounds.
	w, h, fps, q := parseMJPEGParams(url.Values{})
	if w != 288 || h != 192 || fps != 10 || q != 8 {
		t.Fatalf("unexpected defaults: w=%d h=%d fps=%d q=%d", w, h, fps, q)
	}
	w, h, fps, q = parseMJPEGParams(url.Values{"w": {"10"}, "h": {"10"}, "fps": {"1"}, "q": {"1"}})
	if w != 120 || h != 90 || fps != 2 || q != 4 {
		t.Fatalf("unexpected lower clamp: w=%d h=%d fps=%d q=%d", w, h, fps, q)
	}
	w, h, fps, q = parseMJPEGParams(url.Values{"w": {"1920"}, "h": {"1080"}, "fps": {"60"}, "q": {"99"}})
	if w != 480 || h != 320 || fps != 15 || q != 20 {
		t.Fatalf("unexpected upper clamp: w=%d h=%d fps=%d q=%d", w, h, fps, q)
	}

	// Missing id and f -> 400.
	req := httptest.NewRequest(http.MethodGet, "/stream.mjpeg", nil)
	req.RemoteAddr = "192.168.1.10:1234"
	rec := httptest.NewRecorder()
	srv.handleStreamMJPEG(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing id/f, got %d", rec.Code)
	}

	// Invalid YouTube ID -> 400.
	req = httptest.NewRequest(http.MethodGet, "/stream.mjpeg?id=bad!id", nil)
	rec = httptest.NewRecorder()
	srv.handleStreamMJPEG(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid YouTube ID, got %d", rec.Code)
	}

	// Path traversal on f -> 400.
	for _, rel := range []string{"../secret.mp4", "..\\secret.mp4", "/etc/passwd"} {
		req = httptest.NewRequest(http.MethodGet, "/stream.mjpeg?f="+url.QueryEscape(rel), nil)
		rec = httptest.NewRecorder()
		srv.handleStreamMJPEG(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for traversal %q on /stream.mjpeg, got %d", rel, rec.Code)
		}
		reqA := httptest.NewRequest(http.MethodGet, "/videos/audio.mp3?f="+url.QueryEscape(rel), nil)
		recA := httptest.NewRecorder()
		srv.handleVideoAudioMP3(recA, reqA)
		if recA.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for traversal %q on /videos/audio.mp3, got %d", rel, recA.Code)
		}
	}

	// Local video_play returns valid hybrid URLs with zero /k/ leak in public_url.
	samplePath := filepath.Join(videoLib.Dir(), "Gau Con.mp4")
	if err := os.WriteFile(samplePath, []byte("fake mp4"), 0o644); err != nil {
		t.Fatalf("write sample video: %v", err)
	}
	videoLib.Invalidate()
	if err := srv.store.Update(func(cfg *config.Settings) error {
		cfg.LANURL = "http://192.168.50.176:8765"
		cfg.PublicURL = "https://music.example.com"
		return nil
	}); err != nil {
		t.Fatalf("store.Update: %v", err)
	}

	vpReq := httptest.NewRequest(http.MethodGet, "/video_play?q=gau+con&prefer_local=1", nil)
	vpReq.Host = "192.168.50.176:8765"
	vpRec := httptest.NewRecorder()
	srv.handleVideoPlay(vpRec, vpReq)
	if vpRec.Code != http.StatusOK {
		t.Fatalf("expected 200 from /video_play local, got %d (%s)", vpRec.Code, vpRec.Body.String())
	}
	var payload map[string]string
	if err := json.Unmarshal(vpRec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode /video_play: %v", err)
	}
	if payload["source"] != "local" {
		t.Fatalf("expected source=local, got %q", payload["source"])
	}
	if !strings.Contains(payload["lan_video_url"], "w=288&h=192&fps=10&q=8") {
		t.Fatalf("expected LAN MJPEG params, got %q", payload["lan_video_url"])
	}
	if !strings.Contains(payload["public_video_url"], "w=240&h=160&fps=8&q=11") || strings.Contains(payload["public_video_url"], "/k/") {
		t.Fatalf("unexpected public_video_url: %q", payload["public_video_url"])
	}
	if !strings.Contains(payload["public_audio_url"], "/videos/audio.mp3?") || strings.Contains(payload["public_audio_url"], "/k/") {
		t.Fatalf("unexpected public_audio_url: %q", payload["public_audio_url"])
	}

	// Verify /videos/search merges local item cleanly.
	vsReq := httptest.NewRequest(http.MethodGet, "/videos/search?q=gau&n=5", nil)
	vsRec := httptest.NewRecorder()
	srv.handleVideosSearch(vsRec, vsReq)
	if vsRec.Code != http.StatusOK {
		t.Fatalf("expected 200 from /videos/search, got %d", vsRec.Code)
	}
	var items []videoSearchItem
	if err := json.Unmarshal(vsRec.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode /videos/search: %v", err)
	}
	if len(items) != 1 || items[0].Source != "local" || items[0].ID != "Gau Con.mp4" {
		t.Fatalf("unexpected /videos/search items: %+v", items)
	}
}
