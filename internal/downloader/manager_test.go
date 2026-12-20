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

	for _, q := range []string{"1080p", "2160p"} {
		strats := buildDownloadStrategies("https://www.youtube.com/watch?v=jNQXAC9IVRw", q, "/tmp/out", "/tmp/cookies.txt", "/usr/bin/ffmpeg")
		if len(strats) != 4 {
			t.Fatalf("%s: expected 4 strategies, got %d", q, len(strats))
		}
		if strats[0].Name != "ytdlp-default" || strats[1].Name != "web_safari-hls" || strats[2].Name != "client-alt" || strats[3].Name != "android_vr" {
			t.Fatalf("%s: unexpected strategy order: %s, %s, %s, %s", q, strats[0].Name, strats[1].Name, strats[2].Name, strats[3].Name)
		}
		// Strategy 1 runs pure native yt-dlp default (NO player_client override).
		if hasArg(strats[0].Args, "player_client=") {
			t.Fatalf("%s strategy 1 (ytdlp-default) must NOT override player_client", q)
		}
		if !hasArg(strats[0].Args, "res:") {
			t.Fatalf("%s strategy 1 missing res: sort preference", q)
		}
		// Strategy 2 uses strict web_safari HLS (m3u8) with --no-cache-dir.
		if !hasArg(strats[1].Args, "youtube:player_client=web_safari") || !hasArg(strats[1].Args, "protocol^=m3u8") || !hasArg(strats[1].Args, "--no-cache-dir") {
			t.Fatalf("%s strategy 2 must use web_safari HLS with --no-cache-dir", q)
		}
		// Strategy 3 uses default,-mweb with --no-cache-dir.
		if !hasArg(strats[2].Args, "default,-mweb") || !hasArg(strats[2].Args, "--no-cache-dir") {
			t.Fatalf("%s strategy 3 must use default,-mweb with --no-cache-dir", q)
		}
		// Strategy 4 uses android_vr WITHOUT --cookies and with --no-cache-dir.
		if !hasArg(strats[3].Args, "youtube:player_client=android_vr") || !hasArg(strats[3].Args, "--no-cache-dir") {
			t.Fatalf("%s strategy 4 must use android_vr with --no-cache-dir", q)
		}
		if hasArg(strats[3].Args, "--cookies") {
			t.Fatalf("%s strategy 4 (android_vr) must NOT pass --cookies", q)
		}
		for i, s := range strats {
			if hasArg(s.Args, "-hdr") {
				t.Fatalf("%s strategy %d must NOT contain invalid -hdr sort flag", q, i+1)
			}
			if !hasArg(s.Args, "TSVN_FMT|") {
				t.Fatalf("%s strategy %d missing TSVN_FMT print", q, i+1)
			}
			if !hasArg(s.Args, "-fflags +genpts") {
				t.Fatalf("%s strategy %d missing -fflags +genpts", q, i+1)
			}
			if !hasArg(s.Args, "-movflags +faststart") {
				t.Fatalf("%s strategy %d missing -movflags +faststart", q, i+1)
			}
		}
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
