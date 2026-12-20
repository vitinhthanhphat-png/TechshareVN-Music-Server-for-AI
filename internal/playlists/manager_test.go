package playlists

import (
	"path/filepath"
	"testing"
)

func TestPlaylistCRUDAndPersistence(t *testing.T) {
	file := filepath.Join(t.TempDir(), "playlists.json")
	m, err := NewManager(file)
	if err != nil {
		t.Fatal(err)
	}
	pl, err := m.Create("Nhạc 9x", "audio", []Track{
		{Type: "youtube", Mode: "audio", ID: "jNQXAC9IVRw", Title: "Me at the zoo", Duration: 19},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pl.Tracks) != 1 || pl.Tracks[0].UID == "" {
		t.Fatalf("unexpected tracks: %+v", pl.Tracks)
	}

	pl, err = m.AddTracks(pl.ID, []Track{
		{Type: "library_audio", ID: "test.mp3", Title: "Test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pl.Tracks) != 2 {
		t.Fatalf("expected 2 tracks, got %d", len(pl.Tracks))
	}

	// Reorder tracks
	reordered := []Track{pl.Tracks[1], pl.Tracks[0]}
	pl, err = m.Update(pl.ID, "Nhạc 9x Mix", "mixed", reordered, true)
	if err != nil {
		t.Fatal(err)
	}
	if pl.Name != "Nhạc 9x Mix" || pl.Tracks[0].ID != "test.mp3" {
		t.Fatalf("reorder/rename failed: %+v", pl)
	}

	// Reload from disk
	m2, err := NewManager(file)
	if err != nil {
		t.Fatal(err)
	}
	list := m2.List()
	if len(list) != 1 || len(list[0].Tracks) != 2 || list[0].Tracks[0].ID != "test.mp3" {
		t.Fatalf("persistence reload mismatch: %+v", list)
	}

	// Remove track
	pl, err = m2.RemoveTrack(pl.ID, list[0].Tracks[0].UID)
	if err != nil || len(pl.Tracks) != 1 {
		t.Fatalf("remove track failed: %v, %+v", err, pl)
	}

	// Delete playlist
	if err := m2.Delete(pl.ID); err != nil {
		t.Fatal(err)
	}
	if len(m2.List()) != 0 {
		t.Fatalf("expected empty list after delete")
	}
}
