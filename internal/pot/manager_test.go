package pot

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/loghub"
)

func TestManagerUnavailable(t *testing.T) {
	m := NewManager(t.TempDir(), loghub.New())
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

	m := NewManager(t.TempDir(), loghub.New())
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
