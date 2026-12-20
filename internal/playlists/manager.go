package playlists

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	maxPlaylists = 100
	maxTracks    = 500
)

// Track represents a single audio or video item inside a persistent playlist.
type Track struct {
	UID      string `json:"uid"`
	Type     string `json:"type"` // "youtube" | "library_audio" | "library_video"
	Mode     string `json:"mode"` // "audio" | "video"
	ID       string `json:"id"`
	Title    string `json:"title"`
	Channel  string `json:"channel"`
	Duration int    `json:"duration"`
	Thumb    string `json:"thumb"`
}

// Playlist represents a named collection of audio/video tracks persisted as JSON.
type Playlist struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Kind      string  `json:"kind"` // "mixed" | "audio" | "video"
	Tracks    []Track `json:"tracks"`
	CreatedAt string  `json:"created_at"`
	UpdatedAt string  `json:"updated_at"`
}

// Manager provides thread-safe atomic persistence for user playlists.
type Manager struct {
	filePath string
	mu       sync.RWMutex
	items    []Playlist
}

// NewManager loads existing playlists from filePath or starts with an empty list.
func NewManager(filePath string) (*Manager, error) {
	m := &Manager{
		filePath: filePath,
		items:    []Playlist{},
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return m, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return m, nil
	}
	var loaded []Playlist
	if err := json.Unmarshal(raw, &loaded); err != nil {
		return nil, err
	}
	if loaded == nil {
		loaded = []Playlist{}
	}
	for i := range loaded {
		if loaded[i].Tracks == nil {
			loaded[i].Tracks = []Track{}
		}
	}
	m.items = loaded
	return m, nil
}

// List returns deep copies of all playlists.
func (m *Manager) List() []Playlist {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Playlist, len(m.items))
	for i, pl := range m.items {
		out[i] = clonePlaylist(pl)
	}
	return out
}

// Create adds a new playlist and persists it atomically.
func (m *Manager) Create(name, kind string, tracks []Track) (Playlist, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Playlist{}, errors.New("playlist name cannot be empty")
	}
	kind = normalizeKind(kind)
	normTracks := normalizeTracks(tracks)

	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.items) >= maxPlaylists {
		return Playlist{}, errors.New("maximum number of playlists reached")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	pl := Playlist{
		ID:        newID(),
		Name:      name,
		Kind:      kind,
		Tracks:    normTracks,
		CreatedAt: now,
		UpdatedAt: now,
	}
	m.items = append(m.items, pl)
	if err := m.saveLocked(); err != nil {
		m.items = m.items[:len(m.items)-1]
		return Playlist{}, err
	}
	return clonePlaylist(pl), nil
}

// Update updates name, kind, and optionally replaces/reorders tracks.
func (m *Manager) Update(id, name, kind string, tracks []Track, replaceTracks bool) (Playlist, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	idx := m.findLocked(id)
	if idx < 0 {
		return Playlist{}, errors.New("playlist not found")
	}
	prev := clonePlaylist(m.items[idx])
	if trimmed := strings.TrimSpace(name); trimmed != "" {
		m.items[idx].Name = trimmed
	}
	if strings.TrimSpace(kind) != "" {
		m.items[idx].Kind = normalizeKind(kind)
	}
	if replaceTracks {
		m.items[idx].Tracks = normalizeTracks(tracks)
	}
	m.items[idx].UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := m.saveLocked(); err != nil {
		m.items[idx] = prev
		return Playlist{}, err
	}
	return clonePlaylist(m.items[idx]), nil
}

// AddTracks appends tracks to an existing playlist.
func (m *Manager) AddTracks(id string, tracks []Track) (Playlist, error) {
	if len(tracks) == 0 {
		return Playlist{}, errors.New("no tracks provided")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	idx := m.findLocked(id)
	if idx < 0 {
		return Playlist{}, errors.New("playlist not found")
	}
	prev := clonePlaylist(m.items[idx])
	incoming := normalizeTracks(tracks)
	if len(incoming) == 0 {
		return Playlist{}, errors.New("no valid tracks provided")
	}
	if len(m.items[idx].Tracks)+len(incoming) > maxTracks {
		remain := maxTracks - len(m.items[idx].Tracks)
		if remain <= 0 {
			return Playlist{}, errors.New("playlist track limit reached")
		}
		incoming = incoming[:remain]
	}
	m.items[idx].Tracks = append(m.items[idx].Tracks, incoming...)
	m.items[idx].UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := m.saveLocked(); err != nil {
		m.items[idx] = prev
		return Playlist{}, err
	}
	return clonePlaylist(m.items[idx]), nil
}

// RemoveTrack removes a track by UID from a playlist.
func (m *Manager) RemoveTrack(id, uid string) (Playlist, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	idx := m.findLocked(id)
	if idx < 0 {
		return Playlist{}, errors.New("playlist not found")
	}
	prev := clonePlaylist(m.items[idx])
	filtered := make([]Track, 0, len(m.items[idx].Tracks))
	removed := false
	for _, tr := range m.items[idx].Tracks {
		if tr.UID == uid {
			removed = true
			continue
		}
		filtered = append(filtered, tr)
	}
	if !removed {
		return Playlist{}, errors.New("track not found")
	}
	m.items[idx].Tracks = filtered
	m.items[idx].UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := m.saveLocked(); err != nil {
		m.items[idx] = prev
		return Playlist{}, err
	}
	return clonePlaylist(m.items[idx]), nil
}

// Delete removes a playlist by ID.
func (m *Manager) Delete(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	idx := m.findLocked(id)
	if idx < 0 {
		return errors.New("playlist not found")
	}
	prev := append([]Playlist(nil), m.items...)
	m.items = append(m.items[:idx], m.items[idx+1:]...)
	if err := m.saveLocked(); err != nil {
		m.items = prev
		return err
	}
	return nil
}

func (m *Manager) findLocked(id string) int {
	for i := range m.items {
		if m.items[i].ID == id {
			return i
		}
	}
	return -1
}

func (m *Manager) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(m.filePath), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m.items, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.filePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.filePath)
}

func normalizeKind(k string) string {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "audio":
		return "audio"
	case "video":
		return "video"
	default:
		return "mixed"
	}
}

func normalizeTracks(in []Track) []Track {
	out := make([]Track, 0, len(in))
	for _, tr := range in {
		id := strings.TrimSpace(tr.ID)
		if id == "" {
			continue
		}
		typ := strings.ToLower(strings.TrimSpace(tr.Type))
		if typ != "youtube" && typ != "library_audio" && typ != "library_video" {
			continue
		}
		mode := strings.ToLower(strings.TrimSpace(tr.Mode))
		if typ == "library_audio" {
			mode = "audio"
		} else if typ == "library_video" {
			mode = "video"
		} else if mode != "audio" && mode != "video" {
			mode = "audio"
		}
		uid := strings.TrimSpace(tr.UID)
		if uid == "" {
			uid = newID()
		}
		title := strings.TrimSpace(tr.Title)
		if title == "" {
			title = id
		}
		dur := tr.Duration
		if dur < 0 {
			dur = 0
		}
		out = append(out, Track{
			UID:      uid,
			Type:     typ,
			Mode:     mode,
			ID:       id,
			Title:    title,
			Channel:  strings.TrimSpace(tr.Channel),
			Duration: dur,
			Thumb:    strings.TrimSpace(tr.Thumb),
		})
		if len(out) >= maxTracks {
			break
		}
	}
	return out
}

func clonePlaylist(pl Playlist) Playlist {
	cp := pl
	cp.Tracks = make([]Track, len(pl.Tracks))
	copy(cp.Tracks, pl.Tracks)
	return cp
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
