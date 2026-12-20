package downloader

import (
	"context"
	"strings"
	"testing"
)

func TestParseProgressLine(t *testing.T) {
	pct, speed, eta, ok := parseProgressLine("TSVN_PROG| 42.5%| 5.20MiB/s|00:18")
	if !ok {
		t.Fatalf("expected ok == true")
	}
	if pct != 42.5 || speed != "5.20MiB/s" || eta != "00:18" {
		t.Fatalf("got pct=%v speed=%q eta=%q", pct, speed, eta)
	}
	if _, _, _, ok := parseProgressLine("[download] 10%"); ok {
		t.Fatalf("expected non-TSVN_PROG line to be ignored")
	}
}

func TestNormalizeVideoURL(t *testing.T) {
	u, err := NormalizeVideoURL("", "jNQXAC9IVRw")
	if err != nil || u != "https://www.youtube.com/watch?v=jNQXAC9IVRw" {
		t.Fatalf("got (%q, %v)", u, err)
	}
	u2, err := NormalizeVideoURL("jNQXAC9IVRw", "")
	if err != nil || u2 != "https://www.youtube.com/watch?v=jNQXAC9IVRw" {
		t.Fatalf("got (%q, %v)", u2, err)
	}
	if _, err := NormalizeVideoURL("file:///etc/passwd", ""); err == nil {
		t.Fatalf("expected file:// URL to be rejected")
	}
	if _, err := NormalizeVideoURL("", "bad"); err == nil {
		t.Fatalf("expected bad video id to be rejected")
	}
}

func TestValidQualities(t *testing.T) {
	for _, q := range []string{"mp3_192", "mp3_320", "720p", "1080p", "1440p", "2160p"} {
		if !validQualities[q] {
			t.Errorf("expected %q to be valid", q)
		}
	}
	if validQualities["8k"] {
		t.Errorf("expected 8k to be invalid")
	}
}

func TestCancelAndClearCompleted(t *testing.T) {
	canceled := false
	m := &Manager{
		jobs: map[string]*Job{
			"j1": {ID: "j1", Status: "queued"},
			"j2": {ID: "j2", Status: "done"},
		},
		order: []string{"j1", "j2"},
		cancels: map[string]context.CancelFunc{
			"j1": func() { canceled = true },
		},
	}
	if !m.Cancel("j1") {
		t.Fatalf("expected Cancel(j1) == true")
	}
	if !canceled {
		t.Fatalf("expected cancel func to be called")
	}
	if m.Cancel("j2") {
		t.Fatalf("expected Cancel(j2) == false for done job")
	}
	if removed := m.ClearCompleted(""); removed != 2 {
		t.Fatalf("expected 2 finished jobs removed, got %d", removed)
	}
	if len(m.List()) != 0 {
		t.Fatalf("expected empty job list after ClearCompleted")
	}
}

func TestBuildDownloadStrategies(t *testing.T) {
	hasArg := func(args []string, needle string) bool {
		for _, a := range args {
			if strings.Contains(a, needle) {
				return true
			}
		}
		return false
	}

	// 2160p (4K): android_vr DASH first (no cookies), then web_safari HLS, then fallback-auto.
	s4k := buildDownloadStrategies("https://www.youtube.com/watch?v=jNQXAC9IVRw", "2160p", "/tmp/out", "/tmp/cookies.txt", "/usr/bin/ffmpeg")
	if len(s4k) != 3 {
		t.Fatalf("expected 3 strategies, got %d", len(s4k))
	}
	if s4k[0].Name != "android_vr" || s4k[1].Name != "web_safari-hls" || s4k[2].Name != "fallback-auto" {
		t.Fatalf("unexpected 2160p strategy order: %s, %s, %s", s4k[0].Name, s4k[1].Name, s4k[2].Name)
	}
	if !hasArg(s4k[0].Args, "youtube:player_client=android_vr") {
		t.Fatalf("2160p strategy 1 must use android_vr")
	}
	if hasArg(s4k[0].Args, "--cookies") {
		t.Fatalf("android_vr strategy must NOT pass --cookies")
	}
	if !hasArg(s4k[1].Args, "youtube:player_client=web_safari") || !hasArg(s4k[1].Args, "protocol^=m3u8") || !hasArg(s4k[1].Args, "--cookies") {
		t.Fatalf("2160p strategy 2 must use web_safari HLS with --cookies")
	}
	for i, s := range s4k {
		if !hasArg(s.Args, "TSVN_FMT|") {
			t.Fatalf("2160p strategy %d missing TSVN_FMT print", i+1)
		}
		if !hasArg(s.Args, "-fflags +genpts") {
			t.Fatalf("2160p strategy %d missing -fflags +genpts", i+1)
		}
		if !hasArg(s.Args, "-movflags +faststart") {
			t.Fatalf("2160p strategy %d missing -movflags +faststart", i+1)
		}
		if !hasArg(s.Args, "--concurrent-fragments") {
			t.Fatalf("2160p strategy %d missing --concurrent-fragments", i+1)
		}
	}

	// 1080p: web_safari HLS first preferring H.264 avc1, then android_vr (no cookies), then fallback-auto.
	s1080 := buildDownloadStrategies("https://www.youtube.com/watch?v=jNQXAC9IVRw", "1080p", "/tmp/out", "/tmp/cookies.txt", "/usr/bin/ffmpeg")
	if len(s1080) != 3 {
		t.Fatalf("expected 3 strategies for 1080p, got %d", len(s1080))
	}
	if s1080[0].Name != "web_safari-hls" || s1080[1].Name != "android_vr" || s1080[2].Name != "fallback-auto" {
		t.Fatalf("unexpected 1080p strategy order: %s, %s, %s", s1080[0].Name, s1080[1].Name, s1080[2].Name)
	}
	if !hasArg(s1080[0].Args, "vcodec^=avc1") {
		t.Fatalf("1080p strategy 1 must prefer avc1 H.264")
	}
	if hasArg(s1080[1].Args, "--cookies") {
		t.Fatalf("1080p android_vr strategy must NOT pass --cookies")
	}
}

func TestSummarizeDownloadError(t *testing.T) {
	lines := []string{
		"WARNING: [youtube] abc12345678: Some mweb client https formats have been skipped as they are missing a URL. YouTube may have enabled the SABR-only streaming experiment. See https://github.com/yt-dlp/yt-dlp/issues/12482",
		"ERROR: unable to download video data: HTTP Error 403: Forbidden",
	}
	msg := summarizeDownloadError(lines, "exit status 1", "2160p", false)
	if strings.Contains(msg, "SABR-only") {
		t.Fatalf("expected SABR warning to be stripped, got: %q", msg)
	}
	if !strings.Contains(msg, "HTTP Error 403") {
		t.Fatalf("expected fatal ERROR line in message, got: %q", msg)
	}
	if !strings.Contains(msg, "cookies.txt") {
		t.Fatalf("expected helpful hint for unauthenticated 4K 403, got: %q", msg)
	}
}
