package handlers

import (
	"errors"
	"strconv"
	"sync"
	"time"
)

var (
	// errPendingNotFound signals that a pending confirmation id is unknown, expired, or already used.
	errPendingNotFound = errors.New("pending restart not found or expired")
	// errPendingUnauthorized signals that a pending confirmation belongs to a different chat.
	errPendingUnauthorized = errors.New("pending restart belongs to another chat")
)

// pendingRestart binds a short callback id to a specific chat and resolved Deployment until expiresAt.
type pendingRestart struct {
	id        string
	chatID    string
	namespace string
	name      string
	expiresAt time.Time
}

// pendingStore holds in-flight restart confirmations in memory. Each entry is single-use,
// bound to the chat that created it, and expires after ttl.
type pendingStore struct {
	mu      sync.Mutex
	ttl     time.Duration
	nextID  uint64
	entries map[string]pendingRestart
}

func newPendingStore(ttl time.Duration) *pendingStore {
	return &pendingStore{
		ttl:     ttl,
		entries: make(map[string]pendingRestart),
	}
}

// Add sweeps expired entries, creates a new single-use confirmation entry for chatID and
// namespace/name, and returns its short counter id.
func (s *pendingStore) Add(chatID, namespace, name string, now time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()

	for k, e := range s.entries {
		if !now.Before(e.expiresAt) {
			delete(s.entries, k)
		}
	}

	s.nextID++
	id := strconv.FormatUint(s.nextID, 10)
	s.entries[id] = pendingRestart{
		id:        id,
		chatID:    chatID,
		namespace: namespace,
		name:      name,
		expiresAt: now.Add(s.ttl),
	}
	return id
}

// Take removes and returns the pending confirmation for id when it exists, is not expired,
// and belongs to chatID. A cross-chat attempt returns errPendingUnauthorized without removing
// the entry so the owning chat can still use it.
func (s *pendingStore) Take(id, chatID string, now time.Time) (pendingRestart, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	entry, ok := s.entries[id]
	if !ok {
		return pendingRestart{}, errPendingNotFound
	}
	if !now.Before(entry.expiresAt) {
		delete(s.entries, id)
		return pendingRestart{}, errPendingNotFound
	}
	if entry.chatID != chatID {
		return pendingRestart{}, errPendingUnauthorized
	}
	delete(s.entries, id)
	return entry, nil
}
