package updater

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	maxPotTarballBytes   int64 = 50 << 20  // 50 MB
	maxPotPluginZipBytes int64 = 10 << 20  // 10 MB
	maxPotExtractedBytes int64 = 200 << 20 // 200 MB
)

var validTagRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,40}$`)

// UpdatePot downloads the latest bgutil-ytdlp-pot-provider server source and matching
// Python plugin, installs/caches dependencies in staging, verifies --help, atomically swaps
// into /data/pot & /data/ytdlp/xdg/yt-dlp/plugins, hot-restarts pot & yt-dlp, and rolls back on failure.
func (u *Updater) UpdatePot(ctx context.Context) PotUpdateResult {
	u.mu.Lock()
	if u.updating {
		u.mu.Unlock()
		return PotUpdateResult{OK: false, Error: "another update is already in progress"}
	}
	u.updating = true
	u.mu.Unlock()
	defer func() {
		u.mu.Lock()
		u.updating = false
		u.mu.Unlock()
	}()

	if u.potMgr == nil || u.potMgr.DenoBin() == "" {
		return PotUpdateResult{OK: false, Error: "deno runtime not found; update Docker image to v1.1.1+"}
	}
	oldVer := u.potMgr.Version()
	denoBin := u.potMgr.DenoBin()
	paths := u.store.Paths()

	rel, err := u.CheckApp(ctx, DefaultPotRepo)
	if err != nil {
		return PotUpdateResult{OK: false, OldVersion: oldVer, Error: fmt.Sprintf("check latest bgutil-pot failed: %v", err)}
	}
	tag := strings.TrimSpace(rel.TagName)
	if !validTagRE.MatchString(tag) {
		return PotUpdateResult{OK: false, OldVersion: oldVer, Error: fmt.Sprintf("invalid release tag: %q", tag)}
	}
	cleanVer := strings.TrimPrefix(strings.TrimPrefix(tag, "v"), "V")

	if u.log != nil {
		u.log.Info("updating bgutil-pot: %s -> %s", oldVer, tag)
	}

	tarURL := fmt.Sprintf("https://github.com/%s/archive/refs/tags/%s.tar.gz", DefaultPotRepo, tag)
	tarTmp, err := u.downloadTempFile(ctx, tarURL, "tsvn-pot-*.tar.gz", maxPotTarballBytes)
	if err != nil {
		return PotUpdateResult{OK: false, OldVersion: oldVer, Error: fmt.Sprintf("download bgutil-pot source failed: %v", err)}
	}
	defer os.Remove(tarTmp)

	dataPotDir := paths.PotDir
	stageDir := dataPotDir + ".new"
	_ = os.RemoveAll(stageDir)
	if err := extractServerTarGz(tarTmp, stageDir); err != nil {
		_ = os.RemoveAll(stageDir)
		return PotUpdateResult{OK: false, OldVersion: oldVer, Error: fmt.Sprintf("extract bgutil-pot source failed: %v", err)}
	}
	if !fileExistsSimple(filepath.Join(stageDir, "src", "main.ts")) || !fileExistsSimple(filepath.Join(stageDir, "package.json")) {
		_ = os.RemoveAll(stageDir)
		return PotUpdateResult{OK: false, OldVersion: oldVer, Error: "extracted bgutil-pot archive missing src/main.ts or package.json"}
	}

	// Install & cache Deno deps and run --help self-test before touching the running server.
	cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	denoEnv := append(os.Environ(),
		"DENO_DIR="+filepath.Join(stageDir, ".cache", "deno"),
		"DENO_NO_PROMPT=1",
		"DENO_NO_UPDATE_CHECK=1",
	)
	if err := runCmdInDir(cmdCtx, stageDir, denoEnv, denoBin, "install", "--allow-scripts=npm:canvas", "--frozen"); err != nil {
		if u.log != nil {
			u.log.Warn("bgutil-pot deno install --frozen failed, retrying without --frozen: %v", err)
		}
		if err2 := runCmdInDir(cmdCtx, stageDir, denoEnv, denoBin, "install", "--allow-scripts=npm:canvas"); err2 != nil {
			_ = os.RemoveAll(stageDir)
			return PotUpdateResult{OK: false, OldVersion: oldVer, Error: fmt.Sprintf("deno install failed: %v", err2)}
		}
	}
	if err := runCmdInDir(cmdCtx, stageDir, denoEnv, denoBin, "cache", "src/main.ts"); err != nil {
		_ = os.RemoveAll(stageDir)
		return PotUpdateResult{OK: false, OldVersion: oldVer, Error: fmt.Sprintf("deno cache failed: %v", err)}
	}
	if err := runCmdInDir(cmdCtx, stageDir, denoEnv, denoBin,
		"run", "--allow-env", "--allow-net",
		"--allow-ffi="+filepath.Join(stageDir, "node_modules"),
		"--allow-read="+stageDir,
		filepath.Join(stageDir, "src", "main.ts"),
		"--help",
	); err != nil {
		_ = os.RemoveAll(stageDir)
		return PotUpdateResult{OK: false, OldVersion: oldVer, Error: fmt.Sprintf("bgutil-pot self-test failed: %v", err)}
	}

	// Stage matching Python plugin for yt-dlp.
	pluginBase := filepath.Join(paths.YtDlpDir, "xdg", "yt-dlp", "plugins")
	pluginActiveDir := filepath.Join(pluginBase, "bgutil-ytdlp-pot-provider")
	pluginStageDir := pluginActiveDir + ".new"
	_ = os.RemoveAll(pluginStageDir)
	if err := os.MkdirAll(pluginBase, 0o755); err != nil {
		_ = os.RemoveAll(stageDir)
		return PotUpdateResult{OK: false, OldVersion: oldVer, Error: fmt.Sprintf("create plugin dir failed: %v", err)}
	}

	var pluginZipURL string
	for _, a := range rel.Assets {
		if a.Name == "bgutil-ytdlp-pot-provider.zip" && strings.HasPrefix(strings.ToLower(a.BrowserDownloadURL), "https://") {
			pluginZipURL = a.BrowserDownloadURL
			break
		}
	}
	stagedPluginOK := false
	if pluginZipURL != "" {
		zipTmp, zErr := u.downloadTempFile(ctx, pluginZipURL, "tsvn-pot-plugin-*.zip", maxPotPluginZipBytes)
		if zErr == nil {
			err = extractPluginZip(zipTmp, pluginStageDir)
			_ = os.Remove(zipTmp)
			if err == nil && fileExistsSimple(filepath.Join(pluginStageDir, "yt_dlp_plugins", "extractor", "getpot_bgutil.py")) {
				stagedPluginOK = true
			}
		}
	}
	if !stagedPluginOK {
		_ = os.RemoveAll(pluginStageDir)
		pipBin := u.detectPip()
		if pipBin == "" {
			_ = os.RemoveAll(stageDir)
			return PotUpdateResult{OK: false, OldVersion: oldVer, Error: "plugin zip unavailable and pip not found"}
		}
		if err := runCmdInDir(cmdCtx, pluginBase, os.Environ(), pipBin,
			"install", "-q", "--no-cache-dir", "--no-deps",
			"--target", pluginStageDir,
			"bgutil-ytdlp-pot-provider=="+cleanVer,
		); err != nil {
			_ = os.RemoveAll(stageDir)
			_ = os.RemoveAll(pluginStageDir)
			return PotUpdateResult{OK: false, OldVersion: oldVer, Error: fmt.Sprintf("install matching plugin failed: %v", err)}
		}
	}

	// Atomic swap + health verification + rollback on failure.
	prevActiveDir := u.potMgr.Dir()
	potPrevDir := dataPotDir + ".prev"
	pluginPrevDir := pluginActiveDir + ".prev"
	sysPluginDir := "/etc/yt-dlp/plugins/bgutil-ytdlp-pot-provider"
	sysPluginBak := sysPluginDir + ".bak"

	_ = os.RemoveAll(potPrevDir)
	_ = os.RemoveAll(pluginPrevDir)
	_ = os.RemoveAll(sysPluginBak)

	u.potMgr.StopForSwap()

	hadPrevData := dirExistsSimple(dataPotDir)
	if hadPrevData {
		if err := os.Rename(dataPotDir, potPrevDir); err != nil {
			_, _ = u.potMgr.RestartWithDir(prevActiveDir)
			_ = os.RemoveAll(stageDir)
			_ = os.RemoveAll(pluginStageDir)
			return PotUpdateResult{OK: false, OldVersion: oldVer, Error: fmt.Sprintf("backup old bgutil-pot failed: %v", err)}
		}
	}
	if err := os.Rename(stageDir, dataPotDir); err != nil {
		if hadPrevData {
			_ = os.Rename(potPrevDir, dataPotDir)
		}
		_, _ = u.potMgr.RestartWithDir(prevActiveDir)
		_ = os.RemoveAll(stageDir)
		_ = os.RemoveAll(pluginStageDir)
		return PotUpdateResult{OK: false, OldVersion: oldVer, Error: fmt.Sprintf("activate new bgutil-pot failed: %v", err)}
	}

	hadPrevPlugin := dirExistsSimple(pluginActiveDir)
	if hadPrevPlugin {
		_ = os.Rename(pluginActiveDir, pluginPrevDir)
	}
	if err := os.Rename(pluginStageDir, pluginActiveDir); err != nil {
		_ = os.RemoveAll(dataPotDir)
		if hadPrevData {
			_ = os.Rename(potPrevDir, dataPotDir)
		}
		if hadPrevPlugin {
			_ = os.Rename(pluginPrevDir, pluginActiveDir)
		}
		_, _ = u.potMgr.RestartWithDir(prevActiveDir)
		_ = os.RemoveAll(pluginStageDir)
		return PotUpdateResult{OK: false, OldVersion: oldVer, Error: fmt.Sprintf("activate new plugin failed: %v", err)}
	}

	hadSysPlugin := false
	if dirExistsSimple(sysPluginDir) {
		if err := os.Rename(sysPluginDir, sysPluginBak); err == nil {
			hadSysPlugin = true
		} else {
			_ = os.RemoveAll(sysPluginDir)
		}
	}

	newVer, startErr := u.potMgr.RestartWithDir(dataPotDir)
	if startErr != nil {
		if u.log != nil {
			u.log.Error("new bgutil-pot failed health check, rolling back: %v", startErr)
		}
		u.potMgr.StopForSwap()
		_ = os.RemoveAll(dataPotDir)
		if hadPrevData {
			_ = os.Rename(potPrevDir, dataPotDir)
		}
		_ = os.RemoveAll(pluginActiveDir)
		if hadPrevPlugin {
			_ = os.Rename(pluginPrevDir, pluginActiveDir)
		}
		if hadSysPlugin {
			_ = os.Rename(sysPluginBak, sysPluginDir)
		}
		_, _ = u.potMgr.RestartWithDir(prevActiveDir)
		return PotUpdateResult{
			OK:         false,
			OldVersion: oldVer,
			Error:      "new bgutil-pot failed health check and was rolled back: " + startErr.Error(),
		}
	}

	_ = os.RemoveAll(potPrevDir)
	_ = os.RemoveAll(pluginPrevDir)
	_ = os.RemoveAll(sysPluginBak)

	if newVer == "" {
		newVer = cleanVer
	}
	if err := u.ytdlpMgr.Restart(); err != nil && u.log != nil {
		u.log.Warn("yt-dlp worker restart after bgutil-pot update failed: %v", err)
	}
	if u.log != nil {
		u.log.Info("bgutil-pot updated: %s -> %s", oldVer, newVer)
	}
	u.mu.Lock()
	u.state.PotVersion = newVer
	u.state.PotReady = true
	if u.state.PotLatest != "" && CompareSemVer(u.state.PotLatest, newVer) <= 0 {
		u.state.PotUpdateAvailable = false
	}
	u.mu.Unlock()
	return PotUpdateResult{OK: true, OldVersion: oldVer, NewVersion: newVer}
}

func (u *Updater) downloadTempFile(ctx context.Context, rawURL, pattern string, maxBytes int64) (string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "TechshareVN-MusicServer")
	resp, err := u.httpCli.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d from %s", resp.StatusCode, rawURL)
	}
	tmp, err := os.CreateTemp("", pattern)
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	n, copyErr := io.Copy(tmp, io.LimitReader(resp.Body, maxBytes+1))
	closeErr := tmp.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmpName)
		if copyErr != nil {
			return "", copyErr
		}
		return "", closeErr
	}
	if n > maxBytes {
		_ = os.Remove(tmpName)
		return "", fmt.Errorf("downloaded archive exceeded limit of %d bytes", maxBytes)
	}
	return tmpName, nil
}

func extractServerTarGz(tarPath, destDir string) error {
	f, err := os.Open(tarPath)
	if err != nil {
		return err
	}
	defer f.Close()
	gzr, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gzr.Close()
	tr := tar.NewReader(gzr)

	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	destClean := filepath.Clean(destDir)
	var totalBytes int64

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		// Match GitHub archive layout: "<repo>-<tag>/server/<relpath>"
		slash := strings.ReplaceAll(hdr.Name, "\\", "/")
		parts := strings.SplitN(slash, "/", 3)
		if len(parts) < 3 || parts[1] != "server" {
			continue
		}
		rel := strings.TrimPrefix(parts[2], "./")
		if rel == "" || rel == "." {
			continue
		}
		if strings.HasPrefix(rel, "/") || strings.Contains(rel, "..") {
			return fmt.Errorf("unsafe tar entry path: %q", hdr.Name)
		}
		target := filepath.Join(destClean, filepath.FromSlash(rel))
		if !strings.HasPrefix(filepath.Clean(target)+string(os.PathSeparator), destClean+string(os.PathSeparator)) {
			return fmt.Errorf("tar path escaped destination: %q", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			n, copyErr := io.Copy(out, io.LimitReader(tr, maxPotExtractedBytes-totalBytes+1))
			closeErr := out.Close()
			totalBytes += n
			if copyErr != nil || closeErr != nil {
				if copyErr != nil {
					return copyErr
				}
				return closeErr
			}
			if totalBytes > maxPotExtractedBytes {
				return errors.New("extracted server source exceeded size limit")
			}
		case tar.TypeSymlink, tar.TypeLink:
			return fmt.Errorf("refusing symlink/hardlink in tarball: %q", hdr.Name)
		}
	}
	return nil
}

func extractPluginZip(zipPath, destDir string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()

	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	destClean := filepath.Clean(destDir)
	var totalBytes int64

	for _, zf := range zr.File {
		if zf.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink in plugin zip: %q", zf.Name)
		}
		rel := strings.ReplaceAll(zf.Name, "\\", "/")
		rel = strings.TrimPrefix(rel, "./")
		if rel == "" || rel == "." {
			continue
		}
		if strings.HasPrefix(rel, "/") || strings.Contains(rel, "..") {
			return fmt.Errorf("unsafe zip entry path: %q", zf.Name)
		}
		target := filepath.Join(destClean, filepath.FromSlash(rel))
		if !strings.HasPrefix(filepath.Clean(target)+string(os.PathSeparator), destClean+string(os.PathSeparator)) {
			return fmt.Errorf("zip path escaped destination: %q", zf.Name)
		}
		if zf.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := zf.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			_ = rc.Close()
			return err
		}
		n, copyErr := io.Copy(out, io.LimitReader(rc, maxPotPluginZipBytes-totalBytes+1))
		_ = rc.Close()
		closeErr := out.Close()
		totalBytes += n
		if copyErr != nil || closeErr != nil {
			if copyErr != nil {
				return copyErr
			}
			return closeErr
		}
		if totalBytes > maxPotPluginZipBytes {
			return errors.New("extracted plugin exceeded size limit")
		}
	}
	return nil
}

func runCmdInDir(ctx context.Context, dir string, env []string, bin string, args ...string) error {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 350 {
			msg = "..." + msg[len(msg)-347:]
		}
		if msg != "" {
			return fmt.Errorf("%s: %s", err, msg)
		}
		return err
	}
	return nil
}

func fileExistsSimple(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

func dirExistsSimple(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}
