package updater

import "testing"

func TestCompareSemVer(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"1.0.0", "1.0.0", 0},
		{"v1.0.0", "1.0.0", 0},
		{"V2.1.3", "v2.1.3", 0},
		{"1.2.0", "1.10.0", -1},
		{"1.10.0", "1.2.0", 1},
		{"2.0.0", "1.9.9", 1},
		{"1.0", "1.0.0", 0},
		{"1.0.0", "1.0.1", -1},
		{"2025.01.15", "2025.02.01", -1},
		{"2025.03.10", "2025.02.28", 1},
		{"1.0.0-alpha", "1.0.0", -1},
		{"1.0.0", "1.0.0-beta", 1},
	}
	for _, tc := range tests {
		got := CompareSemVer(tc.a, tc.b)
		if got != tc.want {
			t.Errorf("CompareSemVer(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestParseSHA256SUMS(t *testing.T) {
	amdHash := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	armHash := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	content := "# Release checksums\n" +
		amdHash + "  music-server-linux-amd64\n" +
		armHash + " *./music-server-linux-arm64\n"

	gotAMD, err := ParseSHA256SUMS(content, "music-server-linux-amd64")
	if err != nil {
		t.Fatalf("unexpected error for amd64: %v", err)
	}
	if gotAMD != amdHash {
		t.Fatalf("got %q, want %q", gotAMD, amdHash)
	}

	gotARM, err := ParseSHA256SUMS(content, "music-server-linux-arm64")
	if err != nil {
		t.Fatalf("unexpected error for arm64: %v", err)
	}
	if gotARM != armHash {
		t.Fatalf("got %q, want %q", gotARM, armHash)
	}

	if _, err := ParseSHA256SUMS(content, "missing-file"); err == nil {
		t.Fatal("expected error for missing file")
	}

	if _, err := ParseSHA256SUMS("tooshort  music-server-linux-amd64\n", "music-server-linux-amd64"); err == nil {
		t.Fatal("expected error for invalid hash length")
	}

	if _, err := ParseSHA256SUMS("zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz  music-server-linux-amd64\n", "music-server-linux-amd64"); err == nil {
		t.Fatal("expected error for non-hex hash")
	}
}
