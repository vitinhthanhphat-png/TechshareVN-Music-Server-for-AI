package downloader

import (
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
		cancels: map[string]contextCancelMock{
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

type contextCancelMock = func()
