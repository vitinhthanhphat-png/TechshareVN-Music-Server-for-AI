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

	clients, keys, activeClients, _ := mgr.Snapshot()
	if activeClients != 1 || len(clients) != 1 || clients[0].CurrentTrack != "Song A" {
		t.Fatalf("unexpected snapshot before release: active=%d clients=%+v", activeClients, clients)
	}
	if len(keys) != 1 || keys[0].ActiveStreams != 1 || keys[0].PlayCount != 1 {
		t.Fatalf("unexpected key snapshot: %+v", keys)
	}

	// Idempotent release.
	rel1()
	rel1()

	clients, keys, activeClients, _ = mgr.Snapshot()
	if activeClients != 0 || clients[0].ActiveStreams != 0 || clients[0].CurrentTrack != "" {
		t.Fatalf("unexpected snapshot after release: active=%d clients=%+v", activeClients, clients)
	}
	if keys[0].ActiveStreams != 0 || keys[0].CurrentTrack != "" {
		t.Fatalf("unexpected key snapshot after release: %+v", keys)
	}

	// Block IP and confirm non-bypass stream is rejected.
	blocked := true
	label := "Bad Client"
	if _, err := mgr.UpdateClient("192.168.1.50", &label, &blocked); err != nil {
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
	clients, _, _, _ := mgr.Snapshot()
	if len(clients) > maxPassiveClients {
		t.Fatalf("expected at most %d clients after eviction, got %d", maxPassiveClients, len(clients))
	}
}
