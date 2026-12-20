package updater

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func TestExtractServerTarGz(t *testing.T) {
	tmp := t.TempDir()
	tarPath := filepath.Join(tmp, "src.tar.gz")
	dest := filepath.Join(tmp, "out")

	writeTar := func(entries [][2]string) {
		f, err := os.Create(tarPath)
		if err != nil {
			t.Fatal(err)
		}
		gw := gzip.NewWriter(f)
		tw := tar.NewWriter(gw)
		for _, e := range entries {
			if err := tw.WriteHeader(&tar.Header{Name: e[0], Mode: 0o644, Size: int64(len(e[1])), Typeflag: tar.TypeReg}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write([]byte(e[1])); err != nil {
				t.Fatal(err)
			}
		}
		_ = tw.Close()
		_ = gw.Close()
		_ = f.Close()
	}

	writeTar([][2]string{
		{"bgutil-2.1.0/README.md", "ignored"},
		{"bgutil-2.1.0/server/src/main.ts", "console.log('ok')"},
		{"bgutil-2.1.0/server/package.json", `{"version":"2.1.0"}`},
	})
	if err := extractServerTarGz(tarPath, dest); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !fileExistsSimple(filepath.Join(dest, "src", "main.ts")) {
		t.Fatalf("expected src/main.ts to exist")
	}
	if fileExistsSimple(filepath.Join(dest, "README.md")) {
		t.Fatalf("expected README.md outside server/ to be skipped")
	}

	// Path traversal must fail.
	writeTar([][2]string{
		{"bgutil-2.1.0/server/../evil.txt", "boom"},
	})
	if err := extractServerTarGz(tarPath, filepath.Join(tmp, "evil")); err == nil {
		t.Fatalf("expected traversal error")
	}
}

func TestExtractPluginZip(t *testing.T) {
	tmp := t.TempDir()
	zipPath := filepath.Join(tmp, "plugin.zip")
	dest := filepath.Join(tmp, "out")

	writeZip := func(entries [][2]string) {
		f, err := os.Create(zipPath)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		for _, e := range entries {
			w, err := zw.Create(e[0])
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte(e[1])); err != nil {
				t.Fatal(err)
			}
		}
		_ = zw.Close()
		_ = f.Close()
	}

	writeZip([][2]string{
		{"yt_dlp_plugins/extractor/getpot_bgutil.py", "__version__ = '2.1.0'"},
	})
	if err := extractPluginZip(zipPath, dest); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !fileExistsSimple(filepath.Join(dest, "yt_dlp_plugins", "extractor", "getpot_bgutil.py")) {
		t.Fatalf("expected plugin file to exist")
	}

	writeZip([][2]string{
		{"../evil.py", "bad"},
	})
	if err := extractPluginZip(zipPath, filepath.Join(tmp, "evil")); err == nil {
		t.Fatalf("expected zip-slip error")
	}
}
