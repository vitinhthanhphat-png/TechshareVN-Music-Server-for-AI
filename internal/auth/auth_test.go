package auth

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHashAndVerifyPassword(t *testing.T) {
	if _, err := HashPassword("12345"); err == nil {
		t.Fatal("expected error for password shorter than 6 chars")
	}

	hash1, err := HashPassword("supersecret")
	if err != nil {
		t.Fatalf("HashPassword failed: %v", err)
	}
	hash2, err := HashPassword("supersecret")
	if err != nil {
		t.Fatalf("HashPassword failed: %v", err)
	}
	if hash1 == hash2 {
		t.Fatal("expected unique salts to produce different hashes")
	}

	parts := strings.Split(hash1, ":")
	if len(parts) != 3 {
		t.Fatalf("expected salt:iter:hex format, got %q", hash1)
	}
	if parts[1] != "100000" {
		t.Fatalf("expected 100000 iterations, got %q", parts[1])
	}

	if !VerifyPassword("supersecret", hash1) {
		t.Fatal("expected VerifyPassword to accept valid password")
	}
	if VerifyPassword("wrongsecret", hash1) {
		t.Fatal("expected VerifyPassword to reject invalid password")
	}
	if VerifyPassword("supersecret", "badformat") {
		t.Fatal("expected VerifyPassword to reject malformed hash")
	}
	if VerifyPassword("supersecret", "zz:100000:aa") {
		t.Fatal("expected VerifyPassword to reject invalid hex salt")
	}
}

func TestSessionTokenAndCookie(t *testing.T) {
	secret := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	now := time.Unix(1700000000, 0)
	mgr := NewManager(func() string { return secret })
	mgr.nowFn = func() time.Time { return now }

	token, err := mgr.CreateToken()
	if err != nil {
		t.Fatalf("CreateToken failed: %v", err)
	}
	if !mgr.VerifyToken(token) {
		t.Fatal("expected token to verify")
	}
	if mgr.VerifyToken(token + "x") {
		t.Fatal("expected tampered signature to fail verification")
	}

	// Secret rotation invalidates existing tokens.
	secret = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	if mgr.VerifyToken(token) {
		t.Fatal("expected token signed with old secret to fail verification")
	}

	// Token expires after SessionMaxAge.
	token2, err := mgr.CreateToken()
	if err != nil {
		t.Fatalf("CreateToken failed: %v", err)
	}
	now = now.Add((SessionMaxAge + 1) * time.Second)
	if mgr.VerifyToken(token2) {
		t.Fatal("expected expired token to fail verification")
	}

	// Cookie flags over HTTPS proxy header.
	now = time.Unix(1700000000, 0)
	req := httptest.NewRequest(http.MethodPost, "/api/admin/auth/login", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	if err := mgr.SetSessionCookie(rec, req); err != nil {
		t.Fatalf("SetSessionCookie failed: %v", err)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected 1 cookie, got %d", len(cookies))
	}
	c := cookies[0]
	if c.Name != SessionCookieName || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.MaxAge != SessionMaxAge {
		t.Fatalf("unexpected cookie attributes: %+v", c)
	}

	checkReq := httptest.NewRequest(http.MethodGet, "/api/admin/dashboard", nil)
	checkReq.AddCookie(c)
	if !mgr.IsAuthenticated(checkReq) {
		t.Fatal("expected IsAuthenticated = true with valid cookie")
	}
}

func TestIsHTTPS(t *testing.T) {
	req1 := httptest.NewRequest(http.MethodGet, "/", nil)
	if IsHTTPS(req1) {
		t.Fatal("expected plain HTTP request to return false")
	}
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.Header.Set("X-Forwarded-Proto", "https")
	if !IsHTTPS(req2) {
		t.Fatal("expected X-Forwarded-Proto: https to return true")
	}
	req3 := httptest.NewRequest(http.MethodGet, "/", nil)
	req3.Header.Set("Cf-Ray", "abc123")
	if !IsHTTPS(req3) {
		t.Fatal("expected Cf-Ray to return true")
	}
	req4 := httptest.NewRequest(http.MethodGet, "/", nil)
	req4.TLS = &tls.ConnectionState{}
	if !IsHTTPS(req4) {
		t.Fatal("expected TLS request to return true")
	}
}

func TestLoginRateLimiter(t *testing.T) {
	now := time.Unix(1700000000, 0)
	mgr := NewManager(func() string { return "secret" })
	mgr.nowFn = func() time.Time { return now }

	ip := "203.0.113.10"
	for i := 0; i < 5; i++ {
		if !mgr.AllowLogin(ip) {
			t.Fatalf("expected AllowLogin=true before failure %d", i+1)
		}
		mgr.RecordFailure(ip)
	}
	if mgr.AllowLogin(ip) {
		t.Fatal("expected AllowLogin=false after 5 failed attempts")
	}
	// Another IP is still allowed.
	if !mgr.AllowLogin("203.0.113.20") {
		t.Fatal("expected different IP to be allowed")
	}
	// After 61s window expires, IP is allowed again.
	now = now.Add(61 * time.Second)
	if !mgr.AllowLogin(ip) {
		t.Fatal("expected AllowLogin=true after rate-limit window elapsed")
	}
	// RecordSuccess clears failures.
	mgr.RecordFailure(ip)
	mgr.RecordFailure(ip)
	mgr.RecordSuccess(ip)
	if len(mgr.failures[ip]) != 0 {
		t.Fatal("expected failures to be cleared after success")
	}
}
