package devices

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/config"
)

const (
	maxPassiveClients = 200
	maxUserAgentLen   = 120
	maxTrackLen       = 160
	maxNameLen        = 80
	maxDeviceStreams  = 16
	flushInterval     = 30 * time.Second
)

// IsPhicommR1UA reports whether a User-Agent header matches the Phicomm Loa R1 client ("R1/...").
func IsPhicommR1UA(ua string) bool {
	return strings.HasPrefix(strings.ToUpper(strings.TrimSpace(ua)), "R1/")
}

// ClientRecord tracks a connecting IP address (LAN or Internet) and its activity.
type ClientRecord struct {
	IP            string `json:"ip"`
	Name          string `json:"name"`
	Blocked       bool   `json:"blocked"`
	Approved      bool   `json:"approved"`
	Pending       bool   `json:"pending"`
	UserAgent     string `json:"user_agent"`
	IsR1          bool   `json:"is_r1"`
	DeviceID      string `json:"device_id"`
	DeviceName    string `json:"device_name"`
	LastTrack     string `json:"last_track"`
	LastAction    string `json:"last_action"`
	FirstSeen     string `json:"first_seen"`
	LastSeen      string `json:"last_seen"`
	PlayCount     int64  `json:"play_count"`
	ActiveStreams int    `json:"active_streams"`
	CurrentTrack  string `json:"current_track"`
}

// DeviceKey represents a per-device access key (/k/<key>/...).
type DeviceKey struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Key           string `json:"key"`
	Enabled       bool   `json:"enabled"`
	MaxStreams    int    `json:"max_streams"` // 0 = follow global server limit
	CreatedAt     string `json:"created_at"`
	LastIP        string `json:"last_ip"`
	LastSeen      string `json:"last_seen"`
	LastTrack     string `json:"last_track"`
	PlayCount     int64  `json:"play_count"`
	ActiveStreams int    `json:"active_streams"`
	CurrentTrack  string `json:"current_track"`
}

type persistedState struct {
	Clients []*ClientRecord `json:"clients"`
	Keys    []*DeviceKey    `json:"keys"`
}

// Manager tracks connected client IPs, block rules, and per-device access keys.
type Manager struct {
	filePath string

	mu      sync.Mutex
	clients map[string]*ClientRecord
	keys    map[string]*DeviceKey // keyed by DeviceKey.ID
	dirty   bool

	// Tracks per-client/key currently playing stack so releasing a stream
	// leaves an accurate CurrentTrack when multiple streams run concurrently.
	clientActiveTracks map[string][]string
	keyActiveTracks    map[string][]string

	stopCh chan struct{}
	doneCh chan struct{}
	once   sync.Once
}

// NewManager loads or initializes <configDir>/devices.json and starts a periodic flusher.
func NewManager(configDir string) (*Manager, error) {
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		return nil, fmt.Errorf("create config dir: %w", err)
	}
	m := &Manager{
		filePath:           filepath.Join(configDir, "devices.json"),
		clients:            make(map[string]*ClientRecord),
		keys:               make(map[string]*DeviceKey),
		clientActiveTracks: make(map[string][]string),
		keyActiveTracks:    make(map[string][]string),
		stopCh:             make(chan struct{}),
		doneCh:             make(chan struct{}),
	}

	raw, err := os.ReadFile(m.filePath)
	if err == nil {
		var st persistedState
		if uErr := json.Unmarshal(raw, &st); uErr != nil {
			return nil, fmt.Errorf("parse %s: %w", m.filePath, uErr)
		}
		for _, c := range st.Clients {
			if c == nil || strings.TrimSpace(c.IP) == "" {
				continue
			}
			c.ActiveStreams = 0
			c.CurrentTrack = ""
			m.clients[c.IP] = c
		}
		for _, k := range st.Keys {
			if k == nil || strings.TrimSpace(k.ID) == "" || strings.TrimSpace(k.Key) == "" {
				continue
			}
			k.ActiveStreams = 0
			k.CurrentTrack = ""
			k.MaxStreams = clampDeviceStreams(k.MaxStreams)
			m.keys[k.ID] = k
		}
		_ = os.Chmod(m.filePath, 0o600)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", m.filePath, err)
	}

	go m.flushLoop()
	return m, nil
}

func (m *Manager) flushLoop() {
	defer close(m.doneCh)
	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			m.mu.Lock()
			if m.dirty {
				_ = m.saveLocked()
			}
			m.mu.Unlock()
			return
		case <-ticker.C:
			m.mu.Lock()
			if m.dirty {
				_ = m.saveLocked()
			}
			m.mu.Unlock()
		}
	}
}

// Close stops the background flusher and persists any pending changes.
func (m *Manager) Close() {
	m.once.Do(func() {
		close(m.stopCh)
		<-m.doneCh
	})
}

func (m *Manager) saveLocked() error {
	st := persistedState{
		Clients: make([]*ClientRecord, 0, len(m.clients)),
		Keys:    make([]*DeviceKey, 0, len(m.keys)),
	}
	for _, c := range m.clients {
		cp := *c
		cp.ActiveStreams = 0
		cp.CurrentTrack = ""
		st.Clients = append(st.Clients, &cp)
	}
	for _, k := range m.keys {
		cp := *k
		cp.ActiveStreams = 0
		cp.CurrentTrack = ""
		st.Keys = append(st.Keys, &cp)
	}
	sort.Slice(st.Clients, func(i, j int) bool { return st.Clients[i].IP < st.Clients[j].IP })
	sort.Slice(st.Keys, func(i, j int) bool { return st.Keys[i].CreatedAt < st.Keys[j].CreatedAt })

	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal devices: %w", err)
	}
	data = append(data, '\n')
	if err := config.WriteFileAtomic(m.filePath, data, 0o600); err != nil {
		return err
	}
	m.dirty = false
	return nil
}

// MatchKey checks candidate against all device keys using constant-time comparison
// without early exit so timing does not leak matching positions.
// It returns a copy of the matched key even when disabled so callers can report "device disabled".
func (m *Manager) MatchKey(candidate string) (*DeviceKey, bool) {
	if candidate == "" {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	candBytes := []byte(candidate)
	var matched *DeviceKey
	for _, dk := range m.keys {
		if subtle.ConstantTimeCompare(candBytes, []byte(dk.Key)) == 1 {
			cp := *dk
			matched = &cp
		}
	}
	if matched == nil {
		return nil, false
	}
	return matched, true
}

// GetKey returns a safe copy of a device key by ID.
func (m *Manager) GetKey(id string) (*DeviceKey, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	dk, ok := m.keys[id]
	if !ok {
		return nil, false
	}
	cp := *dk
	return &cp, true
}

// IsIPBlocked reports whether the given IP address is currently blocked.
func (m *Manager) IsIPBlocked(ip string) bool {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.clients[ip]
	return ok && c.Blocked
}

// IsIPApproved reports whether the given IP address has been explicitly approved and is not blocked.
func (m *Manager) IsIPApproved(ip string) bool {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.clients[ip]
	return ok && c.Approved && !c.Blocked
}

// RecordAttempt records a rejected or pending connection attempt so admins can inspect and approve/block the IP.
func (m *Manager) RecordAttempt(ip, ua, path, detail string, markPending bool) {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	ua = truncateStr(strings.TrimSpace(ua), maxUserAgentLen)
	action := truncateStr(strings.TrimSpace(path), 32)
	track := truncateStr(strings.TrimSpace(detail), maxTrackLen)

	m.mu.Lock()
	defer m.mu.Unlock()

	c := m.getOrCreateClientLocked(ip, now)
	if ua != "" {
		c.UserAgent = ua
	}
	c.LastSeen = now
	if action != "" {
		c.LastAction = action
	}
	if track != "" {
		c.LastTrack = track
	}
	if markPending && !c.Blocked && !c.Approved {
		c.Pending = true
	}
	m.evictExcessClientsLocked()
	m.dirty = true
}

// RecordActivity records lightweight non-stream requests (health, search, radio, voice).
func (m *Manager) RecordActivity(ip, ua, deviceID, action, track string) {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	ua = truncateStr(strings.TrimSpace(ua), maxUserAgentLen)
	track = truncateStr(strings.TrimSpace(track), maxTrackLen)
	action = truncateStr(strings.TrimSpace(action), 32)

	m.mu.Lock()
	defer m.mu.Unlock()

	c := m.getOrCreateClientLocked(ip, now)
	if ua != "" {
		c.UserAgent = ua
	}
	c.LastSeen = now
	if action != "" {
		c.LastAction = action
	}
	if track != "" {
		c.LastTrack = track
	}
	if deviceID != "" {
		if dk, ok := m.keys[deviceID]; ok {
			c.DeviceID = dk.ID
			c.DeviceName = dk.Name
			dk.LastIP = ip
			dk.LastSeen = now
			if track != "" {
				dk.LastTrack = track
			}
		}
	}
	m.evictExcessClientsLocked()
	m.dirty = true
}

// BeginStream validates block/key/concurrency rules, records play start, and returns an idempotent release function.
// When bypassBlock is true (e.g. authenticated admin preview), IP block and disabled key checks are skipped
// while active stream tracking still runs.
// status is 0 on success, 403 when blocked/disabled, or 429 when per-device MaxStreams is exceeded.
func (m *Manager) BeginStream(ip, ua, deviceID, action, track string, bypassBlock bool) (func(), int, string) {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		ip = "unknown"
	}
	now := time.Now().UTC().Format(time.RFC3339)
	ua = truncateStr(strings.TrimSpace(ua), maxUserAgentLen)
	track = truncateStr(strings.TrimSpace(track), maxTrackLen)
	action = truncateStr(strings.TrimSpace(action), 32)
	if track == "" {
		track = action
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !bypassBlock {
		if c, ok := m.clients[ip]; ok && c.Blocked {
			return func() {}, 403, "device blocked"
		}
	}

	var dk *DeviceKey
	if deviceID != "" {
		found, ok := m.keys[deviceID]
		if ok {
			dk = found
			if !bypassBlock && !dk.Enabled {
				return func() {}, 403, "device disabled"
			}
			if dk.MaxStreams > 0 && dk.ActiveStreams >= dk.MaxStreams {
				return func() {}, 429, "device stream limit reached"
			}
		}
	}

	c := m.getOrCreateClientLocked(ip, now)
	if ua != "" {
		c.UserAgent = ua
	}
	c.LastSeen = now
	c.LastAction = action
	c.LastTrack = track
	c.PlayCount++
	c.ActiveStreams++
	c.CurrentTrack = track
	m.clientActiveTracks[ip] = append(m.clientActiveTracks[ip], track)

	if dk != nil {
		c.DeviceID = dk.ID
		c.DeviceName = dk.Name
		dk.LastIP = ip
		dk.LastSeen = now
		dk.LastTrack = track
		dk.PlayCount++
		dk.ActiveStreams++
		dk.CurrentTrack = track
		m.keyActiveTracks[dk.ID] = append(m.keyActiveTracks[dk.ID], track)
	}

	m.evictExcessClientsLocked()
	m.dirty = true

	var relOnce sync.Once
	release := func() {
		relOnce.Do(func() {
			m.mu.Lock()
			defer m.mu.Unlock()

			if cl, ok := m.clients[ip]; ok {
				if cl.ActiveStreams > 0 {
					cl.ActiveStreams--
				}
				tracks := removeLastMatch(m.clientActiveTracks[ip], track)
				if len(tracks) == 0 {
					delete(m.clientActiveTracks, ip)
					cl.CurrentTrack = ""
				} else {
					m.clientActiveTracks[ip] = tracks
					cl.CurrentTrack = tracks[len(tracks)-1]
				}
			}
			if deviceID != "" {
				if k, ok := m.keys[deviceID]; ok {
					if k.ActiveStreams > 0 {
						k.ActiveStreams--
					}
					tracks := removeLastMatch(m.keyActiveTracks[deviceID], track)
					if len(tracks) == 0 {
						delete(m.keyActiveTracks, deviceID)
						k.CurrentTrack = ""
					} else {
						m.keyActiveTracks[deviceID] = tracks
						k.CurrentTrack = tracks[len(tracks)-1]
					}
				}
			}
		})
	}
	return release, 0, ""
}

// Snapshot returns copies of all clients and device keys sorted for display, plus summary counts.
func (m *Manager) Snapshot() ([]ClientRecord, []DeviceKey, int, int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()

	clients := make([]ClientRecord, 0, len(m.clients))
	activeClients := 0
	pendingCount := 0
	blockedCount := 0
	for _, c := range m.clients {
		cp := *c
		cp.IsR1 = IsPhicommR1UA(cp.UserAgent)
		clients = append(clients, cp)
		if c.ActiveStreams > 0 {
			activeClients++
		}
		if c.Pending && !c.Blocked && !c.Approved {
			pendingCount++
		}
		if c.Blocked {
			blockedCount++
		}
	}
	sort.Slice(clients, func(i, j int) bool {
		if (clients[i].ActiveStreams > 0) != (clients[j].ActiveStreams > 0) {
			return clients[i].ActiveStreams > 0
		}
		if (clients[i].Pending && !clients[i].Blocked) != (clients[j].Pending && !clients[j].Blocked) {
			return clients[i].Pending && !clients[i].Blocked
		}
		if clients[i].LastSeen != clients[j].LastSeen {
			return clients[i].LastSeen > clients[j].LastSeen
		}
		return clients[i].IP < clients[j].IP
	})

	keys := make([]DeviceKey, 0, len(m.keys))
	for _, k := range m.keys {
		cp := *k
		keys = append(keys, cp)
	}
	sort.Slice(keys, func(i, j int) bool {
		if (keys[i].ActiveStreams > 0) != (keys[j].ActiveStreams > 0) {
			return keys[i].ActiveStreams > 0
		}
		if keys[i].CreatedAt != keys[j].CreatedAt {
			return keys[i].CreatedAt > keys[j].CreatedAt
		}
		return keys[i].Name < keys[j].Name
	})

	return clients, keys, activeClients, pendingCount, blockedCount
}

// UpdateClient sets label, block status, and/or approval status for an IP (creates record if not seen yet).
func (m *Manager) UpdateClient(ip string, name *string, blocked *bool, approved *bool) (ClientRecord, error) {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return ClientRecord{}, errors.New("ip is required")
	}
	now := time.Now().UTC().Format(time.RFC3339)

	m.mu.Lock()
	defer m.mu.Unlock()

	c := m.getOrCreateClientLocked(ip, now)
	if name != nil {
		c.Name = truncateStr(strings.TrimSpace(*name), maxNameLen)
	}
	if approved != nil {
		if *approved {
			c.Approved = true
			c.Pending = false
			c.Blocked = false
		} else {
			c.Approved = false
		}
	}
	if blocked != nil {
		if *blocked {
			c.Blocked = true
			c.Pending = false
			c.Approved = false
		} else {
			c.Blocked = false
		}
	}
	if err := m.saveLocked(); err != nil {
		return ClientRecord{}, err
	}
	cp := *c
	cp.IsR1 = IsPhicommR1UA(cp.UserAgent)
	return cp, nil
}

// DeleteClient removes a client IP record.
func (m *Manager) DeleteClient(ip string) error {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return errors.New("ip is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.clients[ip]; !ok {
		return errors.New("client not found")
	}
	delete(m.clients, ip)
	delete(m.clientActiveTracks, ip)
	return m.saveLocked()
}

// CreateKey creates a new per-device access key and persists it immediately.
func (m *Manager) CreateKey(name string, maxStreams int) (DeviceKey, error) {
	name = truncateStr(strings.TrimSpace(name), maxNameLen)
	if name == "" {
		return DeviceKey{}, errors.New("device name is required")
	}
	idBytes := make([]byte, 8)
	if _, err := rand.Read(idBytes); err != nil {
		return DeviceKey{}, fmt.Errorf("generate device id: %w", err)
	}
	key, err := config.GenerateBridgeKey()
	if err != nil {
		return DeviceKey{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	dk := &DeviceKey{
		ID:         hex.EncodeToString(idBytes),
		Name:       name,
		Key:        key,
		Enabled:    true,
		MaxStreams: clampDeviceStreams(maxStreams),
		CreatedAt:  now,
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.keys[dk.ID] = dk
	if err := m.saveLocked(); err != nil {
		delete(m.keys, dk.ID)
		return DeviceKey{}, err
	}
	return *dk, nil
}

// UpdateKey updates a device key's name, enabled flag, stream limit, and optionally rotates the secret key.
func (m *Manager) UpdateKey(id string, name *string, enabled *bool, maxStreams *int, rotateKey bool) (DeviceKey, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return DeviceKey{}, errors.New("device id is required")
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	dk, ok := m.keys[id]
	if !ok {
		return DeviceKey{}, errors.New("device key not found")
	}
	if name != nil {
		trimmed := truncateStr(strings.TrimSpace(*name), maxNameLen)
		if trimmed == "" {
			return DeviceKey{}, errors.New("device name cannot be empty")
		}
		dk.Name = trimmed
		for _, c := range m.clients {
			if c.DeviceID == dk.ID {
				c.DeviceName = trimmed
			}
		}
	}
	if enabled != nil {
		dk.Enabled = *enabled
	}
	if maxStreams != nil {
		dk.MaxStreams = clampDeviceStreams(*maxStreams)
	}
	if rotateKey {
		newKey, err := config.GenerateBridgeKey()
		if err != nil {
			return DeviceKey{}, err
		}
		dk.Key = newKey
	}
	if err := m.saveLocked(); err != nil {
		return DeviceKey{}, err
	}
	return *dk, nil
}

// DeleteKey removes a device access key.
func (m *Manager) DeleteKey(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("device id is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.keys[id]; !ok {
		return errors.New("device key not found")
	}
	delete(m.keys, id)
	delete(m.keyActiveTracks, id)
	for _, c := range m.clients {
		if c.DeviceID == id {
			c.DeviceID = ""
			c.DeviceName = ""
		}
	}
	return m.saveLocked()
}

func (m *Manager) getOrCreateClientLocked(ip, now string) *ClientRecord {
	if c, ok := m.clients[ip]; ok {
		return c
	}
	c := &ClientRecord{
		IP:        ip,
		FirstSeen: now,
		LastSeen:  now,
	}
	m.clients[ip] = c
	return c
}

func (m *Manager) evictExcessClientsLocked() {
	if len(m.clients) <= maxPassiveClients {
		return
	}
	type candidate struct {
		ip       string
		lastSeen string
	}
	var evictable []candidate
	for _, c := range m.clients {
		if c.Name == "" && !c.Blocked && !c.Pending && !c.Approved && c.ActiveStreams == 0 {
			evictable = append(evictable, candidate{ip: c.IP, lastSeen: c.LastSeen})
		}
	}
	excess := len(m.clients) - maxPassiveClients
	if excess <= 0 || len(evictable) == 0 {
		return
	}
	sort.Slice(evictable, func(i, j int) bool {
		return evictable[i].lastSeen < evictable[j].lastSeen
	})
	if excess > len(evictable) {
		excess = len(evictable)
	}
	for i := 0; i < excess; i++ {
		delete(m.clients, evictable[i].ip)
		delete(m.clientActiveTracks, evictable[i].ip)
	}
}

func removeLastMatch(items []string, target string) []string {
	for i := len(items) - 1; i >= 0; i-- {
		if items[i] == target {
			return append(items[:i], items[i+1:]...)
		}
	}
	if len(items) > 0 {
		return items[:len(items)-1]
	}
	return nil
}

func clampDeviceStreams(n int) int {
	if n < 0 {
		return 0
	}
	if n > maxDeviceStreams {
		return maxDeviceStreams
	}
	return n
}

func truncateStr(s string, maxLen int) string {
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	return string(r[:maxLen])
}
