package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/auth"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/config"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/devices"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/loghub"
)

func TestLooksLikeMP3(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want bool
	}{
		{"id3v2", []byte("ID3\x03\x00\x00\x00\x00\x00\x00"), true},
		{"mpeg1_l3_sync", []byte{0xFF, 0xFB, 0x90, 0x00}, true},
		{"mpeg2_l3_sync", []byte{0xFF, 0xF3, 0x80, 0x00}, true},
		{"html", []byte("<!DOCTYPE html><html><body>err</body></html>"), false},
		{"json", []byte(`{"error":"forbidden"}`), false},
		{"empty", nil, false},
		{"single_byte", []byte{0xFF}, false},
	}
	for _, tc := range cases {
		if got := looksLikeMP3(tc.data); got != tc.want {
			t.Errorf("looksLikeMP3(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestClassifyR1ForbiddenHint(t *testing.T) {
	cases := []struct {
		msg      string
		contains string
	}{
		{"forbidden", "LAN"},
		{"device pending approval", "Approval"},
		{"device disabled", "Disabled"},
		{"device blocked", "chặn"},
		{"something else", "/k/<key>"},
	}
	for _, tc := range cases {
		got := classifyR1ForbiddenHint(tc.msg)
		if !strings.Contains(got, tc.contains) {
			t.Errorf("classifyR1ForbiddenHint(%q) = %q, expected substring %q", tc.msg, got, tc.contains)
		}
	}
}

func newSelfTestFixture(t *testing.T) (*Server, *config.Store, *devices.Manager) {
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

	authMgr := auth.NewManager(func() string { return store.Get().SessionSecret })
	log := loghub.New()
	srv := NewServer(store, authMgr, log, nil, nil, nil, nil, nil, nil, devMgr, nil, nil, nil, "", 8765)
	return srv, store, devMgr
}

func findStep(report selfTestReport, id string) (selfTestStep, bool) {
	for _, st := range report.Steps {
		if st.ID == id {
			return st, true
		}
	}
	return selfTestStep{}, false
}

func TestSelfTestDisabledKeyAndRequireKeyOnLAN(t *testing.T) {
	srv, store, devMgr := newSelfTestFixture(t)

	// (a) Disabled device key returns HTTP 403 fail in health step and does not pollute clients.
	dk, err := devMgr.CreateKey("Loa Test", 1)
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	disabled := false
	if _, err := devMgr.UpdateKey(dk.ID, nil, &disabled, nil, false); err != nil {
		t.Fatalf("UpdateKey disable: %v", err)
	}

	bodyA, _ := json.Marshal(map[string]any{
		"target":        "device_key",
		"key_id":        dk.ID,
		"include_proxy": false,
	})
	reqA := httptest.NewRequest(http.MethodPost, "/api/admin/devices/selftest", bytes.NewReader(bodyA))
	recA := httptest.NewRecorder()
	srv.handleAdminDevicesSelfTest(recA, reqA)

	if recA.Code != http.StatusOK {
		t.Fatalf("case (a): expected 200, got %d (%s)", recA.Code, recA.Body.String())
	}
	var reportA selfTestReport
	if err := json.Unmarshal(recA.Body.Bytes(), &reportA); err != nil {
		t.Fatalf("case (a): decode report: %v", err)
	}
	if reportA.OK || reportA.Overall != "fail" {
		t.Fatalf("case (a): expected fail report, got %+v", reportA)
	}
	stepA, ok := findStep(reportA, "health")
	if !ok || stepA.Status != "fail" || stepA.HTTPStatus != http.StatusForbidden || !strings.Contains(stepA.Hint, "Disabled") {
		t.Fatalf("case (a): unexpected health step: %+v", stepA)
	}
	clients, _, _, _, _ := devMgr.Snapshot()
	if len(clients) != 0 {
		t.Fatalf("case (a): expected 0 clients recorded, got %+v", clients)
	}

	// (b) RequireKeyOnLAN=true with target="lan" returns HTTP 403 fail and 0 clients.
	if err := store.Update(func(s *config.Settings) error {
		s.RequireKeyOnLAN = true
		return nil
	}); err != nil {
		t.Fatalf("store.Update: %v", err)
	}

	bodyB, _ := json.Marshal(map[string]any{
		"target":        "lan",
		"include_proxy": false,
	})
	reqB := httptest.NewRequest(http.MethodPost, "/api/admin/devices/selftest", bytes.NewReader(bodyB))
	recB := httptest.NewRecorder()
	srv.handleAdminDevicesSelfTest(recB, reqB)

	if recB.Code != http.StatusOK {
		t.Fatalf("case (b): expected 200, got %d (%s)", recB.Code, recB.Body.String())
	}
	var reportB selfTestReport
	if err := json.Unmarshal(recB.Body.Bytes(), &reportB); err != nil {
		t.Fatalf("case (b): decode report: %v", err)
	}
	if reportB.OK || reportB.Overall != "fail" {
		t.Fatalf("case (b): expected fail report, got %+v", reportB)
	}
	stepB, ok := findStep(reportB, "health")
	if !ok || stepB.Status != "fail" || stepB.HTTPStatus != http.StatusForbidden || !strings.Contains(stepB.Hint, "LAN") {
		t.Fatalf("case (b): unexpected health step: %+v", stepB)
	}
	clients, _, _, _, _ = devMgr.Snapshot()
	if len(clients) != 0 {
		t.Fatalf("case (b): expected 0 clients recorded, got %+v", clients)
	}

	// (c) Invalid target -> 400.
	reqC := httptest.NewRequest(http.MethodPost, "/api/admin/devices/selftest", strings.NewReader(`{"target":"bogus"}`))
	recC := httptest.NewRecorder()
	srv.handleAdminDevicesSelfTest(recC, reqC)
	if recC.Code != http.StatusBadRequest {
		t.Fatalf("case (c): expected 400, got %d", recC.Code)
	}

	// (d) Missing device key -> 404.
	reqD := httptest.NewRequest(http.MethodPost, "/api/admin/devices/selftest", strings.NewReader(`{"target":"device_key","key_id":"missing"}`))
	recD := httptest.NewRecorder()
	srv.handleAdminDevicesSelfTest(recD, reqD)
	if recD.Code != http.StatusNotFound {
		t.Fatalf("case (d): expected 404, got %d", recD.Code)
	}
}

func TestSelfTestApprovalModeLoopbackOnly(t *testing.T) {
	srv, store, devMgr := newSelfTestFixture(t)
	if err := store.Update(func(s *config.Settings) error {
		s.RequireDeviceApproval = true
		s.RequireKeyOnLAN = false
		return nil
	}); err != nil {
		t.Fatalf("store.Update: %v", err)
	}

	h := srv.public(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	// 1. LAN IP without approval -> 403 device pending approval, recorded as pending.
	req1 := httptest.NewRequest(http.MethodGet, "/search?q=test", nil)
	req1.RemoteAddr = "192.168.50.50:12345"
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusForbidden || !strings.Contains(rec1.Body.String(), "device pending approval") {
		t.Fatalf("case 1: expected 403 device pending approval, got %d (%s)", rec1.Code, rec1.Body.String())
	}
	clients, _, _, _, _ := devMgr.Snapshot()
	foundPending := false
	for _, c := range clients {
		if c.IP == "192.168.50.50" && c.Pending {
			foundPending = true
		}
	}
	if !foundPending {
		t.Fatalf("case 1: expected 192.168.50.50 recorded as pending, got %+v", clients)
	}

	// 2. Non-loopback IP spoofing X-Internal-SelfTest token -> still 403.
	req2 := httptest.NewRequest(http.MethodGet, "/search?q=test", nil)
	req2.RemoteAddr = "192.168.50.51:12345"
	req2.Header.Set("X-Internal-SelfTest", srv.selfTestToken)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("case 2: expected 403 for non-loopback spoof attempt, got %d (%s)", rec2.Code, rec2.Body.String())
	}

	// 3. Loopback IP with valid X-Internal-SelfTest token -> 200 and not recorded in clients.
	req3 := httptest.NewRequest(http.MethodGet, "/search?q=test", nil)
	req3.RemoteAddr = "127.0.0.1:12345"
	req3.Header.Set("X-Internal-SelfTest", srv.selfTestToken)
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("case 3: expected 200 for loopback self-test, got %d (%s)", rec3.Code, rec3.Body.String())
	}
	clients, _, _, _, _ = devMgr.Snapshot()
	for _, c := range clients {
		if c.IP == "127.0.0.1" {
			t.Fatalf("case 3: expected 127.0.0.1 not recorded in clients, got %+v", clients)
		}
	}
}
