package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/api"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/auth"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/config"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/devices"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/downloader"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/library"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/loghub"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/media"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/playlists"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/pot"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/radio"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/security"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/updater"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/ytdlp"
)

const (
	seedVenvDir   = "/opt/ytdlp-seed/.venv"
	imageBinPath  = "/usr/local/bin/music-server"
	fastCrashTime = 10 * time.Second
)

func main() {
	supervise := flag.Bool("supervise", false, "Run supervisor loop managing yt-dlp venv seed, active binary, and auto-rollback")
	serve := flag.Bool("serve", false, "Run HTTP music server")
	host := flag.String("host", "0.0.0.0", "HTTP listen host")
	port := flag.Int("port", 8765, "HTTP listen port")
	showVersion := flag.Bool("version", false, "Print version and exit")
	selfTest := flag.Bool("self-test", false, "Run quick internal self-test and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(config.AppVersion)
		return
	}
	if *selfTest {
		if err := runSelfTest(); err != nil {
			fmt.Fprintf(os.Stderr, "self-test failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Println("self-test ok")
		return
	}
	if *supervise {
		os.Exit(runSupervisor(*host, *port))
	}
	// Default mode (neither --supervise nor --serve specified) is --serve.
	_ = *serve
	os.Exit(runServer(*host, *port))
}

func runSelfTest() error {
	if config.AppVersion == "" {
		return errors.New("empty AppVersion")
	}
	hash, err := auth.HashPassword("selftest-pass")
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}
	if !auth.VerifyPassword("selftest-pass", hash) {
		return errors.New("password verify failed")
	}
	if auth.VerifyPassword("wrong-pass", hash) {
		return errors.New("password verify accepted wrong password")
	}
	if !security.ValidYouTubeID("jNQXAC9IVRw") || security.ValidYouTubeID("bad") {
		return errors.New("ValidYouTubeID check failed")
	}
	if !security.ValidGitHubRepo("vitinhthanhphat-png/TechshareVN-Music-Server-for-AI") || security.ValidGitHubRepo("../etc") {
		return errors.New("ValidGitHubRepo check failed")
	}
	if !security.IsBlockedAddr(netip.MustParseAddr("127.0.0.1")) {
		return errors.New("IsBlockedAddr failed to block loopback")
	}
	if security.IsBlockedAddr(netip.MustParseAddr("8.8.8.8")) {
		return errors.New("IsBlockedAddr incorrectly blocked public IP")
	}
	if updater.CompareSemVer("1.2.0", "1.10.0") >= 0 {
		return errors.New("CompareSemVer failed")
	}
	return nil
}

func runServer(host string, port int) int {
	log := loghub.New()

	store, err := config.Load()
	if err != nil {
		log.Error("failed to load config: %v", err)
		return 1
	}
	if err := store.BootstrapAdminPassword(auth.HashPassword); err != nil {
		log.Error("failed to bootstrap admin password: %v", err)
		return 1
	}

	paths := store.Paths()
	authMgr := auth.NewManager(func() string {
		return store.Get().SessionSecret
	})

	ffmpegBin, _ := exec.LookPath("ffmpeg")
	if ffmpegBin == "" {
		log.Warn("ffmpeg not found in PATH; transcoding and muxed video will be unavailable")
	}

	potMgr := pot.NewManager(paths.PotDir, pot.DefaultDir, log)
	defer potMgr.Close()
	// Ensure the yt-dlp bgutil plugin directory matches whichever bgutil server dir is active.
	xdgPluginDir := filepath.Join(paths.YtDlpDir, "xdg", "yt-dlp", "plugins", "bgutil-ytdlp-pot-provider")
	sysPluginDir := "/etc/yt-dlp/plugins/bgutil-ytdlp-pot-provider"
	if potMgr.Dir() == paths.PotDir {
		if fi, statErr := os.Stat(filepath.Join(xdgPluginDir, "yt_dlp_plugins")); statErr == nil && fi.IsDir() {
			_ = os.RemoveAll(sysPluginDir)
		}
	} else if potMgr.Dir() == pot.DefaultDir {
		if fi, statErr := os.Stat(xdgPluginDir); statErr == nil && fi.IsDir() {
			_ = os.RemoveAll(xdgPluginDir)
		}
	}
	if err := potMgr.Start(); err != nil {
		log.Warn("pot server start error: %v", err)
	}

	ytdlpMgr, err := ytdlp.NewManager(paths.DataDir, paths.RuntimeDir, paths.YtDlpDir, paths.CookieFile, log)
	if err != nil {
		log.Error("failed to initialize yt-dlp manager: %v", err)
		return 1
	}
	defer ytdlpMgr.Close()
	if err := ytdlpMgr.Start(); err != nil {
		log.Warn("yt-dlp worker start error (will retry on demand): %v", err)
	}

	lib := library.New(paths.MusicDir, log)
	videoLib := library.NewVideoLibrary(paths.DownloadsDir, log)
	dlMgr := downloader.NewManager(ytdlpMgr, lib, videoLib, ffmpegBin, log)
	defer dlMgr.Close()
	plMgr, err := playlists.NewManager(paths.PlaylistsFile)
	if err != nil {
		log.Warn("failed to load playlists (%s): %v", paths.PlaylistsFile, err)
		plMgr, _ = playlists.NewManager(filepath.Join(paths.ConfigDir, "playlists-fallback.json"))
	}
	devMgr, err := devices.NewManager(paths.ConfigDir)
	if err != nil {
		log.Error("failed to initialize devices manager: %v", err)
		return 1
	}
	defer devMgr.Close()
	radioSvc := radio.NewService(store, log)
	cfg := store.Get()
	streamer := media.NewStreamer(ytdlpMgr, ffmpegBin, cfg.MaxConcurrentStreams, log)

	exitCodeCh := make(chan int, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	upd := updater.New(store, ytdlpMgr, potMgr, log, func() {
		select {
		case exitCodeCh <- updater.RestartExitCode:
		default:
		}
	})
	upd.StartScheduler(ctx)

	apiSrv := api.NewServer(store, authMgr, log, ytdlpMgr, streamer, lib, videoLib, dlMgr, plMgr, devMgr, radioSvc, upd, potMgr, ffmpegBin, port)
	addr := fmt.Sprintf("%s:%d", host, port)
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           apiSrv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		log.Info("%s v%s listening on http://%s (admin: /admin, music: %s)", config.AppName, config.AppVersion, addr, paths.MusicDir)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("HTTP server error: %v", err)
			select {
			case exitCodeCh <- 1:
			default:
			}
		}
	}()

	var exitCode int
	select {
	case sig := <-sigCh:
		log.Info("received signal %v, shutting down", sig)
		exitCode = 0
	case code := <-exitCodeCh:
		exitCode = code
	}

	cancel()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	return exitCode
}

func runSupervisor(host string, port int) int {
	paths := config.ResolvePaths()
	if err := paths.EnsureDirs(); err != nil {
		fmt.Fprintf(os.Stderr, "[supervisor] ensure dirs failed: %v\n", err)
		return 1
	}

	// Seed yt-dlp venv on first boot if missing.
	targetVenv := filepath.Join(paths.YtDlpDir, ".venv")
	targetPython := filepath.Join(targetVenv, "bin", "python3")
	if _, err := os.Stat(targetPython); errors.Is(err, os.ErrNotExist) {
		if fi, seedErr := os.Stat(seedVenvDir); seedErr == nil && fi.IsDir() {
			fmt.Fprintf(os.Stderr, "[supervisor] seeding yt-dlp venv from %s -> %s\n", seedVenvDir, targetVenv)
			if err := copyDirRecursive(seedVenvDir, targetVenv); err != nil {
				fmt.Fprintf(os.Stderr, "[supervisor] seed venv failed: %v\n", err)
			}
		}
	}

	activeBin := filepath.Join(paths.BinDir, "music-server")
	prevBin := filepath.Join(paths.BinDir, "music-server.prev")
	stagedBin := filepath.Join(paths.BinDir, "music-server.staged")

	// Sync image binary into /data/bin/music-server if missing or newer than active.
	syncImageBinary(imageBinPath, activeBin)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	backoff := 2 * time.Second
	justUpdated := false
	shuttingDown := false

	for {
		runBin := activeBin
		if _, err := os.Stat(runBin); err != nil {
			// Fallback to self executable without overwriting activeBin (avoids cross-device rename).
			if selfExe, selfErr := os.Executable(); selfErr == nil {
				runBin = selfExe
			}
		}

		cmd := exec.Command(runBin, "--serve", "--host", host, "--port", fmt.Sprintf("%d", port))
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		cmd.Stdin = os.Stdin

		startedAt := time.Now()
		if err := cmd.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "[supervisor] failed to start %s: %v\n", runBin, err)
			if justUpdated && fileExists(prevBin) {
				fmt.Fprintf(os.Stderr, "[supervisor] rolling back after start failure\n")
				_ = copyFilePreserveMode(prevBin, activeBin)
				justUpdated = false
				continue
			}
			time.Sleep(backoff)
			backoff = nextBackoff(backoff)
			continue
		}

		waitCh := make(chan error, 1)
		go func() {
			waitCh <- cmd.Wait()
		}()

		var waitErr error
		select {
		case sig := <-sigCh:
			fmt.Fprintf(os.Stderr, "[supervisor] forwarding signal %v to server\n", sig)
			shuttingDown = true
			if cmd.Process != nil {
				_ = cmd.Process.Signal(sig)
			}
			select {
			case waitErr = <-waitCh:
			case <-time.After(8 * time.Second):
				if cmd.Process != nil {
					_ = cmd.Process.Kill()
				}
				waitErr = <-waitCh
			}
		case waitErr = <-waitCh:
		}

		elapsed := time.Since(startedAt)
		exitCode := processExitCode(waitErr)

		if shuttingDown {
			return 0
		}

		if exitCode == updater.RestartExitCode {
			fmt.Fprintf(os.Stderr, "[supervisor] received restart exit code %d\n", exitCode)
			if fileExists(stagedBin) {
				if fileExists(activeBin) {
					_ = copyFilePreserveMode(activeBin, prevBin)
				}
				if err := os.Rename(stagedBin, activeBin); err != nil {
					if copyErr := copyFilePreserveMode(stagedBin, activeBin); copyErr != nil {
						fmt.Fprintf(os.Stderr, "[supervisor] failed to promote staged binary: rename=%v copy=%v\n", err, copyErr)
					} else {
						_ = os.Remove(stagedBin)
						_ = os.Chmod(activeBin, 0o755)
						justUpdated = true
						backoff = 2 * time.Second
						continue
					}
				} else {
					_ = os.Chmod(activeBin, 0o755)
					justUpdated = true
					backoff = 2 * time.Second
					continue
				}
			}
			continue
		}

		if justUpdated && elapsed < fastCrashTime && exitCode != 0 {
			if fileExists(prevBin) {
				fmt.Fprintf(os.Stderr, "[supervisor] newly updated binary crashed in %v (code=%d); auto-rolling back!\n", elapsed.Round(time.Millisecond), exitCode)
				if err := copyFilePreserveMode(prevBin, activeBin); err != nil {
					fmt.Fprintf(os.Stderr, "[supervisor] auto-rollback failed: %v\n", err)
				}
				justUpdated = false
				backoff = 2 * time.Second
				continue
			}
		}

		if elapsed >= fastCrashTime {
			justUpdated = false
			backoff = 2 * time.Second
		}

		fmt.Fprintf(os.Stderr, "[supervisor] server exited (code=%d, elapsed=%v); restarting in %v\n", exitCode, elapsed.Round(time.Second), backoff)
		select {
		case sig := <-sigCh:
			fmt.Fprintf(os.Stderr, "[supervisor] received %v during backoff, exiting\n", sig)
			return 0
		case <-time.After(backoff):
		}
		backoff = nextBackoff(backoff)
	}
}

func syncImageBinary(src, dst string) {
	if !fileExists(src) {
		return
	}
	if !fileExists(dst) {
		fmt.Fprintf(os.Stderr, "[supervisor] installing initial binary %s -> %s\n", src, dst)
		if err := copyFilePreserveMode(src, dst); err != nil {
			fmt.Fprintf(os.Stderr, "[supervisor] install initial binary failed: %v\n", err)
		}
		return
	}
	imgVer := queryBinaryVersion(src)
	actVer := queryBinaryVersion(dst)
	if imgVer == "" {
		return
	}
	shouldSync := false
	if actVer == "" {
		shouldSync = true
	} else {
		cmp := updater.CompareSemVer(imgVer, actVer)
		if cmp > 0 {
			shouldSync = true
		} else if cmp == 0 {
			// Support local image rebuilds with the same APP_VERSION without overwriting newer self-updates.
			srcInfo, srcErr := os.Stat(src)
			dstInfo, dstErr := os.Stat(dst)
			if srcErr == nil && dstErr == nil && srcInfo.ModTime().After(dstInfo.ModTime()) {
				same, hashErr := filesEqualSHA256(src, dst)
				if hashErr == nil && !same {
					shouldSync = true
				}
			}
		}
	}
	if shouldSync {
		fmt.Fprintf(os.Stderr, "[supervisor] syncing image binary (%s -> %s)\n", imgVer, actVer)
		if err := copyFilePreserveMode(src, dst); err != nil {
			fmt.Fprintf(os.Stderr, "[supervisor] sync image binary failed: %v\n", err)
		}
	}
}

func filesEqualSHA256(a, b string) (bool, error) {
	ha, err := fileSHA256(a)
	if err != nil {
		return false, err
	}
	hb, err := fileSHA256(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(ha, hb), nil
}

func fileSHA256(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

func queryBinaryVersion(binPath string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, binPath, "--version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func processExitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return 1
}

func nextBackoff(cur time.Duration) time.Duration {
	cur *= 2
	if cur > 15*time.Second {
		return 15 * time.Second
	}
	return cur
}

func fileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

func copyFilePreserveMode(src, dst string) error {
	fi, err := os.Stat(src)
	if err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-bin-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = os.Remove(tmpName)
	}
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Chmod(fi.Mode().Perm()); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		cleanup()
		return err
	}
	return nil
}

// copyDirRecursive copies a directory tree in pure Go preserving symlinks and file modes.
func copyDirRecursive(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)

		info, err := os.Lstat(path)
		if err != nil {
			return err
		}

		if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return err
			}
			_ = os.Remove(target)
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			return os.Symlink(linkTarget, target)
		}

		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}

		if !info.Mode().IsRegular() {
			return nil
		}

		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()

		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}
