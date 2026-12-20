package library

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeTokensVietnamese(t *testing.T) {
	got := NormalizeTokens("Đêm Đông - Sơn Tùng M-TP (Official).mp3")
	want := []string{"dem", "dong", "son", "tung", "m", "tp", "official", "mp3"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	got2 := NormalizeTokens("Ước Mơ Đẹp Đẽ")
	want2 := []string{"uoc", "mo", "dep", "de"}
	if !reflect.DeepEqual(got2, want2) {
		t.Fatalf("got %v, want %v", got2, want2)
	}
}

func TestSanitizeFilename(t *testing.T) {
	name, err := SanitizeFilename(`../../folder/..Ca sĩ - Bài hát.MP3`)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if name != "Ca sĩ - Bài hát.mp3" {
		t.Fatalf("got %q, want %q", name, "Ca sĩ - Bài hát.mp3")
	}

	if _, err := SanitizeFilename("malware.exe"); err == nil {
		t.Fatal("expected error for unsupported extension")
	}
	if _, err := SanitizeFilename("...mp3"); err == nil {
		t.Fatal("expected error for dot-only filename")
	}
	if _, err := SanitizeFilename("   "); err == nil {
		t.Fatal("expected error for blank filename")
	}
}

func TestSafePathAndTraversalProtection(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret.mp3")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	insideFile := filepath.Join(base, "song.mp3")
	if err := os.WriteFile(insideFile, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	lib := New(base, nil)

	if p, err := lib.SafePath("song.mp3"); err != nil || p == "" {
		t.Fatalf("expected valid path, got (%q, %v)", p, err)
	}

	bad := []string{
		"",
		"../secret.mp3",
		"..\\secret.mp3",
		"/etc/passwd",
		"song.mp3\x00.txt",
		"sub/../../secret.mp3",
		"nonexistent.mp3",
	}
	for _, rel := range bad {
		if _, err := lib.SafePath(rel); err == nil {
			t.Errorf("expected SafePath(%q) to fail", rel)
		}
	}

	// Symlink escaping MUSIC_DIR must be rejected.
	linkPath := filepath.Join(base, "escape.mp3")
	if err := os.Symlink(outsideFile, linkPath); err == nil {
		if _, err := lib.SafePath("escape.mp3"); err == nil {
			t.Fatal("expected symlink escaping MUSIC_DIR to be rejected")
		}
	}
}

func TestLibraryUploadSearchRenameDelete(t *testing.T) {
	base := t.TempDir()
	lib := New(base, nil)

	// Upload with collision auto-suffix.
	first, err := lib.SaveUpload("Sơn Tùng - Nơi Này Có Anh.mp3", bytes.NewReader([]byte("mp3data1")))
	if err != nil {
		t.Fatalf("SaveUpload failed: %v", err)
	}
	if first != "Sơn Tùng - Nơi Này Có Anh.mp3" {
		t.Fatalf("unexpected filename: %q", first)
	}

	second, err := lib.SaveUpload("Sơn Tùng - Nơi Này Có Anh.mp3", bytes.NewReader([]byte("mp3data2")))
	if err != nil {
		t.Fatalf("second SaveUpload failed: %v", err)
	}
	if !strings.Contains(second, "(1)") {
		t.Fatalf("expected collision suffix (1), got %q", second)
	}

	// Empty upload rejected.
	if _, err := lib.SaveUpload("empty.mp3", bytes.NewReader(nil)); err == nil {
		t.Fatal("expected error for empty upload")
	}

	// Diacritic-insensitive search.
	res := lib.Search("noi nay co anh", 10)
	if len(res) != 2 {
		t.Fatalf("expected 2 search hits, got %d", len(res))
	}
	if res[0].Source != "library" || res[0].Channel != "Sơn Tùng" {
		t.Fatalf("unexpected search item: %+v", res[0])
	}

	// Detailed list.
	list := lib.ListDetailed("")
	if list.TotalCount != 2 || list.TotalBytes != 16 {
		t.Fatalf("unexpected stats: count=%d bytes=%d", list.TotalCount, list.TotalBytes)
	}

	// Rename preserving extension when omitted.
	renamed, err := lib.RenameFile(second, "Bản Phối Mới")
	if err != nil {
		t.Fatalf("RenameFile failed: %v", err)
	}
	if renamed != "Bản Phối Mới.mp3" {
		t.Fatalf("got renamed=%q, want %q", renamed, "Bản Phối Mới.mp3")
	}

	// Rename preventing overwrite.
	if _, err := lib.RenameFile(renamed, first); err == nil {
		t.Fatal("expected error when renaming onto existing file")
	}

	// Rename preventing traversal.
	if _, err := lib.RenameFile(renamed, "../outside.mp3"); err == nil {
		t.Fatal("expected error when renaming with path separator")
	}

	// Delete file.
	if err := lib.DeleteFile(renamed); err != nil {
		t.Fatalf("DeleteFile failed: %v", err)
	}
	listAfter := lib.ListDetailed("")
	if listAfter.TotalCount != 1 {
		t.Fatalf("expected 1 file after delete, got %d", listAfter.TotalCount)
	}
}

func TestVideoLibraryKeepsFullTitleWithDash(t *testing.T) {
	dir := t.TempDir()
	name := "UỐNG NHẦM ÁNH MẮT - LƯƠNG BÍCH HỮU [pjCzK_-dm-c].mp4"
	if err := os.WriteFile(filepath.Join(dir, name), []byte("fake-mp4"), 0o644); err != nil {
		t.Fatal(err)
	}
	vlib := NewVideoLibrary(dir, loghub.New())
	list := vlib.ListDetailed("")
	if len(list.Items) != 1 {
		t.Fatalf("expected 1 video item, got %d", len(list.Items))
	}
	want := "UỐNG NHẦM ÁNH MẮT - LƯƠNG BÍCH HỮU [pjCzK_-dm-c]"
	if list.Items[0].Title != want {
		t.Fatalf("video title truncated: got %q, want %q", list.Items[0].Title, want)
	}
}
