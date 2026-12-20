package security

import (
	"net/netip"
	"testing"
)

func TestValidYouTubeID(t *testing.T) {
	valid := []string{
		"jNQXAC9IVRw",
		"dQw4w9WgXcQ",
		"a1_B2-c3D4E",
		"___________",
		"-----------",
	}
	for _, id := range valid {
		if !ValidYouTubeID(id) {
			t.Errorf("expected ValidYouTubeID(%q) = true", id)
		}
	}

	invalid := []string{
		"",
		"short",
		"toolong12345",
		"bad!char123",
		"abc/def/ghi",
		"jNQXAC9IVRw\n",
		"../etc/pass",
		"jNQXAC9IVR ",
	}
	for _, id := range invalid {
		if ValidYouTubeID(id) {
			t.Errorf("expected ValidYouTubeID(%q) = false", id)
		}
	}
}

func TestValidGitHubRepo(t *testing.T) {
	valid := []string{
		"vitinhthanhphat-png/TechshareVN-Music-Server-for-AI",
		"yt-dlp/yt-dlp",
		"owner_1/repo.2",
		"a/b",
	}
	for _, repo := range valid {
		if !ValidGitHubRepo(repo) {
			t.Errorf("expected ValidGitHubRepo(%q) = true", repo)
		}
	}

	invalid := []string{
		"",
		"noslash",
		"a/b/c",
		"../repo",
		"owner/..",
		"owner/repo..name",
		"./repo",
		"owner/.",
		"https://github.com/a/b",
		"owner/repo?foo=bar",
		"owner/repo#frag",
		"owner/repo ",
	}
	for _, repo := range invalid {
		if ValidGitHubRepo(repo) {
			t.Errorf("expected ValidGitHubRepo(%q) = false", repo)
		}
	}
}

func TestIsBlockedAddr(t *testing.T) {
	blocked := []string{
		"127.0.0.1",
		"127.0.0.2",
		"::1",
		"10.0.0.1",
		"10.255.255.255",
		"172.16.0.1",
		"172.31.255.254",
		"192.168.0.1",
		"192.168.1.100",
		"169.254.169.254",
		"100.64.0.1",
		"100.100.100.200",
		"0.0.0.0",
		"::",
		"224.0.0.1",
		"ff02::1",
		"fe80::1",
		"fc00::1",
		"fd12:3456:789a::1",
		"::ffff:127.0.0.1",
		"::ffff:169.254.169.254",
		"::ffff:192.168.1.1",
	}
	for _, s := range blocked {
		addr := netip.MustParseAddr(s)
		if !IsBlockedAddr(addr) {
			t.Errorf("expected IsBlockedAddr(%s) = true", s)
		}
	}

	allowed := []string{
		"8.8.8.8",
		"1.1.1.1",
		"142.250.190.46",
		"2606:4700:4700::1111",
	}
	for _, s := range allowed {
		addr := netip.MustParseAddr(s)
		if IsBlockedAddr(addr) {
			t.Errorf("expected IsBlockedAddr(%s) = false", s)
		}
	}
}

func TestValidateExternalURL(t *testing.T) {
	blocked := []string{
		"",
		"ftp://example.com/file.mp3",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"http://user:pass@8.8.8.8/test",
		"http://localhost/admin",
		"http://sub.localhost/test",
		"http://127.0.0.1:8765/health",
		"http://169.254.169.254/latest/meta-data/",
		"http://192.168.1.1/",
		"http://10.0.0.5/",
		"http://172.16.0.10/",
		"http://[::1]/",
		"http://0.0.0.0/",
		"http://[::ffff:127.0.0.1]/",
		"http:///nohost",
	}
	for _, raw := range blocked {
		if err := ValidateExternalURL(raw); err == nil {
			t.Errorf("expected ValidateExternalURL(%q) to return error", raw)
		}
	}

	allowed := []string{
		"https://8.8.8.8/stream.mp3",
		"http://1.1.1.1/audio",
		"https://[2606:4700:4700::1111]/test",
	}
	for _, raw := range allowed {
		if err := ValidateExternalURL(raw); err != nil {
			t.Errorf("expected ValidateExternalURL(%q) to succeed, got: %v", raw, err)
		}
	}
}
