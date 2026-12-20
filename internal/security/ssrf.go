package security

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var (
	ytIDRegex       = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	githubRepoRegex = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	cgnatPrefix     = netip.MustParsePrefix("100.64.0.0/10")
)

// ValidYouTubeID checks that id is strictly 11 URL-safe base64 characters.
func ValidYouTubeID(id string) bool {
	return ytIDRegex.MatchString(id)
}

// ValidGitHubRepo checks that repo strictly matches owner/repo with no path traversal segments.
func ValidGitHubRepo(repo string) bool {
	if !githubRepoRegex.MatchString(repo) {
		return false
	}
	if strings.Contains(repo, "..") {
		return false
	}
	parts := strings.Split(repo, "/")
	if len(parts) != 2 {
		return false
	}
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return false
		}
	}
	return true
}

// IsBlockedAddr returns true if the IP address must not be dialed (SSRF protection).
func IsBlockedAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() {
		return true
	}
	return addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsUnspecified() ||
		addr.IsMulticast() ||
		cgnatPrefix.Contains(addr)
}

// ValidateScheme checks only that rawURL parses cleanly with http/https scheme, host, and no userinfo.
func ValidateScheme(rawURL string) (*url.URL, error) {
	if strings.TrimSpace(rawURL) == "" {
		return nil, errors.New("empty URL")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, errors.New("only http and https URLs are allowed")
	}
	if u.User != nil {
		return nil, errors.New("URL userinfo is not allowed")
	}
	host := u.Hostname()
	if host == "" {
		return nil, errors.New("URL host is required")
	}
	return u, nil
}

// ValidateExternalURL validates that rawURL uses http/https, has no userinfo, and
// does not resolve to a loopback, private, link-local, unspecified, or multicast IP.
func ValidateExternalURL(rawURL string) error {
	u, err := ValidateScheme(rawURL)
	if err != nil {
		return err
	}
	host := u.Hostname()
	lowerHost := strings.ToLower(host)
	if lowerHost == "localhost" || strings.HasSuffix(lowerHost, ".localhost") {
		return errors.New("blocked host: localhost")
	}

	if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
		if IsBlockedAddr(ip) {
			return fmt.Errorf("blocked IP address: %s", ip.String())
		}
		return nil
	}

	ips, err := net.DefaultResolver.LookupNetIP(context.Background(), "ip", host)
	if err != nil {
		return fmt.Errorf("DNS lookup failed for %q: %w", host, err)
	}
	if len(ips) == 0 {
		return fmt.Errorf("no IP addresses resolved for %q", host)
	}
	for _, ip := range ips {
		if IsBlockedAddr(ip) {
			return fmt.Errorf("blocked IP address %s for host %s", ip.String(), host)
		}
	}
	return nil
}

// SafeDialContext resolves host at dial time, validates every resolved IP against
// SSRF rules, and dials the validated IP directly to prevent DNS rebinding.
func SafeDialContext(dialer *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if dialer == nil {
		dialer = &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("invalid dial address: %w", err)
		}
		lowerHost := strings.ToLower(host)
		if lowerHost == "localhost" || strings.HasSuffix(lowerHost, ".localhost") {
			return nil, errors.New("blocked host: localhost")
		}

		if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
			if IsBlockedAddr(ip) {
				return nil, fmt.Errorf("blocked IP address: %s", ip.String())
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		}

		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, fmt.Errorf("DNS lookup failed for %q: %w", host, err)
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("no IP addresses resolved for %q", host)
		}
		for _, ip := range ips {
			if IsBlockedAddr(ip) {
				return nil, fmt.Errorf("blocked IP address %s for host %s", ip.String(), host)
			}
		}

		var lastErr error
		for _, ip := range ips {
			target := net.JoinHostPort(ip.Unmap().String(), port)
			conn, dialErr := dialer.DialContext(ctx, network, target)
			if dialErr == nil {
				return conn, nil
			}
			lastErr = dialErr
		}
		return nil, lastErr
	}
}

// NewSafeHTTPClient creates an HTTP client that blocks SSRF and DNS rebinding,
// and re-validates redirect destinations.
func NewSafeHTTPClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           SafeDialContext(dialer),
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			return ValidateExternalURL(req.URL.String())
		},
	}
}
