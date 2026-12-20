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
	strats := buildDownloadStrategies("https://www.youtube.com/watch?v=jNQXAC9IVRw", "2160p", "/tmp/out", "/tmp/cookies.txt", "/usr/bin/ffmpeg")
	if len(strats) != 3 {
		t.Fatalf("expected 3 strategies, got %d", len(strats))
	}
	if strats[0].Name != "web_safari-hls" || strats[1].Name != "android_vr" || strats[2].Name != "fallback-auto" {
		t.Fatalf("unexpected strategy order: %s, %s, %s", strats[0].Name, strats[1].Name, strats[2].Name)
	}

	hasArg := func(args []string, needle string) bool {
		for _, a := range args {
			if strings.Contains(a, needle) {
				return true
			}
		}
		return false
	}

	if !hasArg(strats[0].Args, "youtube:player_client=web_safari") {
		t.Fatalf("strategy 1 must use web_safari")
	}
	if !hasArg(strats[0].Args, "protocol^=m3u8") {
		t.Fatalf("strategy 1 must prefer m3u8 HLS formats")
	}
	if !hasArg(strats[0].Args, "--concurrent-fragments") {
		t.Fatalf("strategy 1 must include --concurrent-fragments")
	}
	if !hasArg(strats[0].Args, "--cookies") {
		t.Fatalf("strategy 1 should include --cookies when provided")
	}
	if !hasArg(strats[1].Args, "youtube:player_client=android_vr") {
		t.Fatalf("strategy 2 must use android_vr")
	}
	if hasArg(strats[1].Args, "--cookies") {
		t.Fatalf("strategy 2 (android_vr) must NOT pass --cookies")
	}
	if !hasArg(strats[2].Args, "--cookies") {
		t.Fatalf("strategy 3 should include --cookies when provided")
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
