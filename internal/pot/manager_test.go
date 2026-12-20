package pot

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/loghub"
)

func TestManagerUnavailable(t *testing.T) {
	m := NewManager(t.TempDir(), t.TempDir(), loghub.New())
	if m.Available() {
		t.Fatalf("expected Available() == false for empty dir")
	}
	if err := m.Start(); err != nil {
		t.Fatalf("expected Start() == nil when unavailable, got %v", err)
	}
	if m.Ready() {
		t.Fatalf("expected Ready() == false when unavailable")
	}
	m.Close()
}

func TestManagerProbePing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ping" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"server_uptime":1.2,"version":"2.0.2"}`))
	}))
	defer srv.Close()

	m := NewManager(t.TempDir(), t.TempDir(), loghub.New())
	m.pingURL = srv.URL + "/ping"

	ver, ok := m.probePing()
	if !ok {
		t.Fatalf("expected probePing() ok == true")
	}
	if ver != "2.0.2" {
		t.Fatalf("expected version 2.0.2, got %q", ver)
	}
	if m.Version() != "2.0.2" {
		t.Fatalf("expected Version() == 2.0.2, got %q", m.Version())
	}
}

func TestReadPackageVersionAndDirSelection(t *testing.T) {
	writeFakePot := func(dir, version string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "src", "main.ts"), []byte("// fake"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"version":"`+version+`"}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	dataDir := t.TempDir()
	seedDir := t.TempDir()
	writeFakePot(dataDir, "2.1.0")
	writeFakePot(seedDir, "2.0.2")

	if got := ReadPackageVersion(dataDir); got != "2.1.0" {
		t.Fatalf("ReadPackageVersion = %q, want 2.1.0", got)
	}
	m := NewManager(dataDir, seedDir, loghub.New())
	if m.Dir() != dataDir {
		t.Fatalf("expected newer dataDir %s, got %s", dataDir, m.Dir())
	}
	if m.Version() != "2.1.0" {
		t.Fatalf("expected version 2.1.0, got %q", m.Version())
	}

	// If seedDir is strictly newer (e.g. Docker image upgraded), pick seedDir.
	writeFakePot(seedDir, "2.2.0")
	m2 := NewManager(dataDir, seedDir, loghub.New())
	if m2.Dir() != seedDir {
		t.Fatalf("expected newer seedDir %s, got %s", seedDir, m2.Dir())
	}
	if m2.Version() != "2.2.0" {
		t.Fatalf("expected version 2.2.0, got %q", m2.Version())
	}
}
