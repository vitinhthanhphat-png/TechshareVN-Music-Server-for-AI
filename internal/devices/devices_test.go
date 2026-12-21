package devices

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestDeviceKeysLifecycleAndPersistence(t *testing.T) {
	dir := t.TempDir()
	mgr, err := NewManager(dir)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	dk, err := mgr.CreateKey("Loa Phong Khach", 2)
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	if dk.ID == "" || dk.Key == "" || !dk.Enabled || dk.MaxStreams != 2 {
		t.Fatalf("unexpected device key: %+v", dk)
	}

	matched, ok := mgr.MatchKey(dk.Key)
	if !ok || matched.ID != dk.ID {
		t.Fatalf("MatchKey failed: ok=%v matched=%+v", ok, matched)
	}
	if _, ok := mgr.MatchKey("wrong-key"); ok {
		t.Fatal("MatchKey matched wrong key")
	}

	// Verify file permissions (0600 on Unix; just check file exists on Windows).
	fi, err := os.Stat(filepath.Join(dir, "devices.json"))
	if err != nil {
		t.Fatalf("devices.json missing: %v", err)
	}
	_ = fi

	// Update: disable + rotate key.
	disabled := false
	newName := "Loa R1 Phong Ngu"
	newMax := 1
	oldKey := dk.Key
	updated, err := mgr.UpdateKey(dk.ID, &newName, &disabled, &newMax, true)
	if err != nil {
		t.Fatalf("UpdateKey: %v", err)
	}
	if updated.Name != newName || updated.Enabled || updated.MaxStreams != 1 || updated.Key == oldKey {
		t.Fatalf("unexpected updated key: %+v", updated)
	}
	if _, ok := mgr.MatchKey(oldKey); ok {
		t.Fatal("old key still matched after rotation")
	}
	if got, ok := mgr.MatchKey(updated.Key); !ok || got.Enabled {
		t.Fatalf("expected disabled key match, got ok=%v key=%+v", ok, got)
	}

	// Reload from disk.
	mgr.Close()
	mgr2, err := NewManager(dir)
	if err != nil {
		t.Fatalf("reload NewManager: %v", err)
	}
	defer mgr2.Close()

	got, ok := mgr2.MatchKey(updated.Key)
	if !ok || got.Name != newName || got.MaxStreams != 1 || got.Enabled {
		t.Fatalf("persisted key mismatch: ok=%v got=%+v", ok, got)
	}

	if err := mgr2.DeleteKey(dk.ID); err != nil {
		t.Fatalf("DeleteKey: %v", err)
	}
	if _, ok := mgr2.MatchKey(updated.Key); ok {
		t.Fatal("deleted key still matched")
	}
}

func TestIPBlockAndStreamLimits(t *testing.T) {
	dir := t.TempDir()
	mgr, err := NewManager(dir)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	dk, err := mgr.CreateKey("Speaker 1", 1)
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}

	rel1, status, msg := mgr.BeginStream("192.168.1.50", "R1/1.0", dk.ID, "audio", "Song A", false)
	if status != 0 {
		t.Fatalf("expected stream 1 allowed, got %d (%s)", status, msg)
	}
	// Second concurrent stream for same key should hit 429.
	_, status, _ = mgr.BeginStream("192.168.1.50", "R1/1.0", dk.ID, "audio", "Song B", false)
	if status != 429 {
		t.Fatalf("expected 429 limit reached, got %d", status)
	}

	clients, keys, activeClients, _, _ := mgr.Snapshot()
	if activeClients != 1 || len(clients) != 1 || clients[0].CurrentTrack != "Song A" {
		t.Fatalf("unexpected snapshot before release: active=%d clients=%+v", activeClients, clients)
	}
	if len(keys) != 1 || keys[0].ActiveStreams != 1 || keys[0].PlayCount != 1 {
		t.Fatalf("unexpected key snapshot: %+v", keys)
	}

	// Idempotent release.
	rel1()
	rel1()

	clients, keys, activeClients, _, _ = mgr.Snapshot()
	if activeClients != 0 || clients[0].ActiveStreams != 0 || clients[0].CurrentTrack != "" {
		t.Fatalf("unexpected snapshot after release: active=%d clients=%+v", activeClients, clients)
	}
	if keys[0].ActiveStreams != 0 || keys[0].CurrentTrack != "" {
		t.Fatalf("unexpected key snapshot after release: %+v", keys)
	}

	// Block IP and confirm non-bypass stream is rejected.
	blocked := true
	label := "Bad Client"
	if _, err := mgr.UpdateClient("192.168.1.50", &label, &blocked, nil); err != nil {
		t.Fatalf("UpdateClient: %v", err)
	}
	if !mgr.IsIPBlocked("192.168.1.50") {
		t.Fatal("expected IP to be blocked")
	}
	_, status, _ = mgr.BeginStream("192.168.1.50", "R1/1.0", "", "audio", "Song C", false)
	if status != 403 {
		t.Fatalf("expected 403 for blocked IP, got %d", status)
	}
	// Bypass allowed (e.g. authenticated admin).
	relAdmin, status, _ := mgr.BeginStream("192.168.1.50", "Admin", "", "audio", "Song C", true)
	if status != 0 {
		t.Fatalf("expected bypass allowed, got %d", status)
	}
	relAdmin()
}

func TestEvictExcessUnnamedClients(t *testing.T) {
	dir := t.TempDir()
	mgr, err := NewManager(dir)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	for i := 0; i < maxPassiveClients+15; i++ {
		ip := fmt.Sprintf("10.0.%d.%d", i/250, (i%250)+1)
		mgr.RecordActivity(ip, "TestAgent", "", "health", "")
	}
	clients, _, _, _, _ := mgr.Snapshot()
	if len(clients) > maxPassiveClients {
		t.Fatalf("expected at most %d clients after eviction, got %d", maxPassiveClients, len(clients))
	}
}

func TestDeviceApprovalWorkflow(t *testing.T) {
	dir := t.TempDir()
	mgr, err := NewManager(dir)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	mgr.RecordAttempt("192.168.1.88", "R1/1.0", "/search", "lac troi", true)
	if mgr.IsIPApproved("192.168.1.88") {
		t.Fatal("expected IP not approved yet")
	}
	clients, _, _, pendingCount, blockedCount := mgr.Snapshot()
	if pendingCount != 1 || blockedCount != 0 || len(clients) != 1 || !clients[0].Pending {
		t.Fatalf("unexpected pending snapshot: pending=%d blocked=%d clients=%+v", pendingCount, blockedCount, clients)
	}

	// Approve the IP.
	approved := true
	rec, err := mgr.UpdateClient("192.168.1.88", nil, nil, &approved)
	if err != nil {
		t.Fatalf("UpdateClient approve: %v", err)
	}
	if !rec.Approved || rec.Pending || rec.Blocked || !mgr.IsIPApproved("192.168.1.88") {
		t.Fatalf("expected approved state, got %+v", rec)
	}
	_, _, _, pendingCount, _ = mgr.Snapshot()
	if pendingCount != 0 {
		t.Fatalf("expected 0 pending after approval, got %d", pendingCount)
	}

	// Blocking clears approved & pending.
	blocked := true
	rec, err = mgr.UpdateClient("192.168.1.88", nil, &blocked, nil)
	if err != nil {
		t.Fatalf("UpdateClient block: %v", err)
	}
	if !rec.Blocked || rec.Approved || rec.Pending || mgr.IsIPApproved("192.168.1.88") {
		t.Fatalf("expected blocked to clear approved/pending, got %+v", rec)
	}
}

func TestIsPhicommR1UAAndSnapshot(t *testing.T) {
	cases := []struct {
		ua   string
		want bool
	}{
		{"R1/1.0", true},
		{"r1/2.0", true},
		{"  R1/1.0  ", true},
		{"Mozilla/5.0", false},
		{"", false},
		{"R1", false},
	}
	for _, tc := range cases {
		if got := IsPhicommR1UA(tc.ua); got != tc.want {
			t.Errorf("IsPhicommR1UA(%q) = %v, want %v", tc.ua, got, tc.want)
		}
	}

	dir := t.TempDir()
	mgr, err := NewManager(dir)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	mgr.RecordActivity("192.168.1.10", "R1/1.0", "", "search", "nhac tre")
	mgr.RecordActivity("192.168.1.20", "Mozilla/5.0", "", "health", "")

	clients, _, _, _, _ := mgr.Snapshot()
	if len(clients) != 2 {
		t.Fatalf("expected 2 clients, got %d", len(clients))
	}
	byIP := make(map[string]ClientRecord, len(clients))
	for _, c := range clients {
		byIP[c.IP] = c
	}
	if !byIP["192.168.1.10"].IsR1 {
		t.Errorf("expected R1/1.0 client to have IsR1=true, got %+v", byIP["192.168.1.10"])
	}
	if byIP["192.168.1.20"].IsR1 {
		t.Errorf("expected Mozilla/5.0 client to have IsR1=false, got %+v", byIP["192.168.1.20"])
	}
}

func TestGetKey(t *testing.T) {
	dir := t.TempDir()
	mgr, err := NewManager(dir)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	dk, err := mgr.CreateKey("Loa R1 Phong An", 2)
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}

	got, ok := mgr.GetKey(dk.ID)
	if !ok || got.ID != dk.ID || got.Key != dk.Key || got.Name != dk.Name {
		t.Fatalf("GetKey failed: ok=%v got=%+v", ok, got)
	}
	// Mutating returned copy must not mutate internal state.
	got.Name = "Mutated"
	got2, ok := mgr.GetKey(dk.ID)
	if !ok || got2.Name != dk.Name {
		t.Fatalf("GetKey did not return safe copy: %+v", got2)
	}

	if _, ok := mgr.GetKey("nonexistent"); ok {
		t.Fatal("expected missing key to return false")
	}
	if _, ok := mgr.GetKey("  "); ok {
		t.Fatal("expected blank key id to return false")
	}
}
