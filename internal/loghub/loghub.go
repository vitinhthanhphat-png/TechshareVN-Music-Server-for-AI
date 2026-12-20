package loghub

import (
	"fmt"
	"os"
	"sync"
	"time"
)

const defaultCapacity = 500

// Entry represents a single structured log message.
type Entry struct {
	TS    string `json:"ts"`
	Level string `json:"level"`
	Msg   string `json:"msg"`
}

// Hub keeps a ring buffer of recent logs and broadcasts new entries to SSE subscribers.
type Hub struct {
	mu      sync.RWMutex
	ring    []Entry
	head    int
	count   int
	cap     int
	nextSub uint64
	subs    map[uint64]chan Entry
}

// New creates a new log hub with the default ring capacity.
func New() *Hub {
	return &Hub{
		ring: make([]Entry, defaultCapacity),
		cap:  defaultCapacity,
		subs: make(map[uint64]chan Entry),
	}
}

func (h *Hub) log(level, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	entry := Entry{
		TS:    time.Now().Format("15:04:05"),
		Level: level,
		Msg:   msg,
	}

	fmt.Fprintf(os.Stderr, "%s [%s] %s\n", entry.TS, entry.Level, entry.Msg)

	h.mu.Lock()
	h.ring[h.head] = entry
	h.head = (h.head + 1) % h.cap
	if h.count < h.cap {
		h.count++
	}
	for _, ch := range h.subs {
		select {
		case ch <- entry:
		default:
		}
	}
	h.mu.Unlock()
}

// Info logs an informational message.
func (h *Hub) Info(format string, args ...any) {
	h.log("INFO", format, args...)
}

// Warn logs a warning message.
func (h *Hub) Warn(format string, args ...any) {
	h.log("WARN", format, args...)
}

// Error logs an error message.
func (h *Hub) Error(format string, args ...any) {
	h.log("ERROR", format, args...)
}

// Recent returns a copy of buffered log entries in chronological order.
func (h *Hub) Recent() []Entry {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.count == 0 {
		return nil
	}
	out := make([]Entry, h.count)
	start := (h.head - h.count + h.cap) % h.cap
	for i := 0; i < h.count; i++ {
		out[i] = h.ring[(start+i)%h.cap]
	}
	return out
}

// Subscribe returns a channel receiving live log entries and an unsubscribe function.
func (h *Hub) Subscribe() (<-chan Entry, func()) {
	ch := make(chan Entry, 64)
	h.mu.Lock()
	id := h.nextSub
	h.nextSub++
	h.subs[id] = ch
	h.mu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			h.mu.Lock()
			if c, ok := h.subs[id]; ok {
				delete(h.subs, id)
				close(c)
			}
			h.mu.Unlock()
		})
	}
	return ch, cancel
}
