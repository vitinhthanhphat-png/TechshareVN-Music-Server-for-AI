package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// SessionCookieName is the HTTP cookie name for admin sessions.
	SessionCookieName = "tsvn_session"
	// SessionMaxAge is 30 days in seconds.
	SessionMaxAge = 2592000

	pbkdf2Iterations = 100000
	pbkdf2SaltLen    = 16
	pbkdf2KeyLen     = 32

	rateLimitMaxFailures = 5
	rateLimitWindow      = 60 * time.Second
)

// HashPassword hashes a password using PBKDF2-HMAC-SHA256 (100,000 iterations, 16-byte random salt).
// Output format: saltHex:iterations:hashHex.
func HashPassword(password string) (string, error) {
	if len(password) < 6 {
		return "", errors.New("password must be at least 6 characters")
	}
	salt := make([]byte, pbkdf2SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	dk := pbkdf2SHA256([]byte(password), salt, pbkdf2Iterations, pbkdf2KeyLen)
	return fmt.Sprintf("%s:%d:%s", hex.EncodeToString(salt), pbkdf2Iterations, hex.EncodeToString(dk)), nil
}

// VerifyPassword verifies a plaintext password against a saltHex:iterations:hashHex string
// using constant-time comparison.
func VerifyPassword(password, encoded string) bool {
	parts := strings.Split(encoded, ":")
	if len(parts) != 3 {
		return false
	}
	salt, err := hex.DecodeString(parts[0])
	if err != nil || len(salt) == 0 {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 1000 || iter > 5000000 {
		return false
	}
	expected, err := hex.DecodeString(parts[2])
	if err != nil || len(expected) == 0 {
		return false
	}
	actual := pbkdf2SHA256([]byte(password), salt, iter, len(expected))
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

// pbkdf2SHA256 implements RFC 2898 PBKDF2 using HMAC-SHA256 with pure Go stdlib.
func pbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	hashLen := sha256.Size
	numBlocks := (keyLen + hashLen - 1) / hashLen

	var buf [4]byte
	dk := make([]byte, 0, numBlocks*hashLen)
	u := make([]byte, hashLen)

	for block := 1; block <= numBlocks; block++ {
		prf := hmac.New(sha256.New, password)
		prf.Write(salt)
		binary.BigEndian.PutUint32(buf[:], uint32(block))
		prf.Write(buf[:])
		dk = prf.Sum(dk)
		t := dk[len(dk)-hashLen:]
		copy(u, t)

		for n := 2; n <= iter; n++ {
			prf.Reset()
			prf.Write(u)
			u = u[:0]
			u = prf.Sum(u)
			for i := range u {
				t[i] ^= u[i]
			}
		}
	}
	return dk[:keyLen]
}

type sessionPayload struct {
	Exp int64 `json:"exp"`
	Ver int   `json:"ver"`
}

// Manager handles stateless HMAC-SHA256 session cookies and per-IP login rate limiting.
type Manager struct {
	secretFn func() string
	nowFn    func() time.Time

	mu       sync.Mutex
	failures map[string][]time.Time
}

// NewManager creates an auth Manager using secretFn to fetch the active HMAC signing secret.
func NewManager(secretFn func() string) *Manager {
	return &Manager{
		secretFn: secretFn,
		nowFn:    time.Now,
		failures: make(map[string][]time.Time),
	}
}

// CreateToken signs a stateless session token valid for SessionMaxAge seconds.
func (m *Manager) CreateToken() (string, error) {
	secret := m.secretFn()
	if secret == "" {
		return "", errors.New("session secret is empty")
	}
	payloadBytes, err := json.Marshal(sessionPayload{
		Exp: m.nowFn().Add(SessionMaxAge * time.Second).Unix(),
		Ver: 1,
	})
	if err != nil {
		return "", err
	}
	payloadB64 := base64.RawURLEncoding.EncodeToString(payloadBytes)
	sigB64 := signToken(secret, payloadB64)
	return payloadB64 + "." + sigB64, nil
}

// VerifyToken checks the HMAC-SHA256 signature (constant-time) and expiration of a session token.
func (m *Manager) VerifyToken(token string) bool {
	secret := m.secretFn()
	if secret == "" || token == "" {
		return false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return false
	}
	payloadB64, sigB64 := parts[0], parts[1]
	expectedSig := signToken(secret, payloadB64)
	if subtle.ConstantTimeCompare([]byte(sigB64), []byte(expectedSig)) != 1 {
		return false
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(payloadB64)
	if err != nil {
		return false
	}
	var payload sessionPayload
	if err := json.Unmarshal(payloadBytes, &payload); err != nil {
		return false
	}
	if payload.Ver != 1 {
		return false
	}
	return m.nowFn().Unix() < payload.Exp
}

func signToken(secret, payloadB64 string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payloadB64))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// SetSessionCookie writes the signed tsvn_session cookie to w.
func (m *Manager) SetSessionCookie(w http.ResponseWriter, r *http.Request) error {
	token, err := m.CreateToken()
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   SessionMaxAge,
		HttpOnly: true,
		Secure:   IsHTTPS(r),
		SameSite: http.SameSiteStrictMode,
	})
	return nil
}

// ClearSessionCookie removes the tsvn_session cookie.
func (m *Manager) ClearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   IsHTTPS(r),
		SameSite: http.SameSiteStrictMode,
	})
}

// IsAuthenticated reports whether the request carries a valid admin session cookie.
func (m *Manager) IsAuthenticated(r *http.Request) bool {
	c, err := r.Cookie(SessionCookieName)
	if err != nil || c == nil {
		return false
	}
	return m.VerifyToken(c.Value)
}

// IsHTTPS detects TLS directly or via reverse-proxy headers.
func IsHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		return true
	}
	if r.Header.Get("Cf-Ray") != "" {
		return true
	}
	return false
}

// AllowLogin returns true if ip has fewer than 5 failed attempts in the past 60 seconds.
func (m *Manager) AllowLogin(ip string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.nowFn()
	m.cleanupLocked(now)
	attempts := m.failures[ip]
	return len(attempts) < rateLimitMaxFailures
}

// RecordFailure records a failed login attempt for ip.
func (m *Manager) RecordFailure(ip string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.nowFn()
	m.cleanupLocked(now)
	m.failures[ip] = append(m.failures[ip], now)
}

// RecordSuccess clears recorded failed login attempts for ip.
func (m *Manager) RecordSuccess(ip string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.failures, ip)
}

func (m *Manager) cleanupLocked(now time.Time) {
	cutoff := now.Add(-rateLimitWindow)
	for ip, times := range m.failures {
		kept := times[:0]
		for _, t := range times {
			if t.After(cutoff) {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			delete(m.failures, ip)
		} else {
			m.failures[ip] = kept
		}
	}
}

// ClientIP extracts the client IP from Cloudflare/proxy headers or RemoteAddr.
// Header values are strictly validated as IP addresses to prevent log/key injection.
func ClientIP(r *http.Request) string {
	if cf := strings.TrimSpace(r.Header.Get("Cf-Connecting-Ip")); cf != "" {
		if addr, err := netip.ParseAddr(cf); err == nil {
			return addr.Unmap().String()
		}
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		first, _, _ := strings.Cut(xff, ",")
		if ip := strings.TrimSpace(first); ip != "" {
			if addr, err := netip.ParseAddr(ip); err == nil {
				return addr.Unmap().String()
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}
