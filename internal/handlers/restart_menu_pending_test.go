package handlers

import (
	"errors"
	"testing"
	"time"

	"automation-hub/internal/services/telegram"
)

type pendingCase struct {
	name string
	run  func(t *testing.T, s *pendingStore, base time.Time)
}

func TestPendingStore(t *testing.T) {
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	ttl := 2 * time.Minute

	tests := []pendingCase{
		{name: "valid take returns entry and second take is rejected", run: checkPendingValidTake},
		{name: "expired id is rejected", run: checkPendingExpired},
		{name: "other chat is rejected without deleting entry", run: checkPendingOtherChat},
		{name: "unknown id is rejected", run: checkPendingUnknown},
		{name: "add sweeps expired entries and keeps ids under 64 bytes", run: checkPendingSweep},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.run(t, newPendingStore(ttl), base)
		})
	}
}

func checkPendingValidTake(t *testing.T, s *pendingStore, base time.Time) {
	id := s.Add("123456789", "infrastructure", "github-runner", base)
	if len(callbackPrefixConfirm+id) > telegram.MaxCallbackDataBytes {
		t.Fatalf("callback data %q exceeds %d bytes", callbackPrefixConfirm+id, telegram.MaxCallbackDataBytes)
	}
	entry, err := s.Take(id, "123456789", base.Add(time.Minute))
	if err != nil {
		t.Fatalf("first Take() error = %v, want nil", err)
	}
	if entry.namespace != "infrastructure" || entry.name != "github-runner" {
		t.Errorf("entry = %+v, want infrastructure/github-runner", entry)
	}
	if _, err := s.Take(id, "123456789", base.Add(time.Minute)); !errors.Is(err, errPendingNotFound) {
		t.Errorf("second Take() error = %v, want errPendingNotFound", err)
	}
}

func checkPendingExpired(t *testing.T, s *pendingStore, base time.Time) {
	id := s.Add("123456789", "infrastructure", "github-runner", base)
	if _, err := s.Take(id, "123456789", base.Add(3*time.Minute)); !errors.Is(err, errPendingNotFound) {
		t.Errorf("Take() after expiry error = %v, want errPendingNotFound", err)
	}
}

func checkPendingOtherChat(t *testing.T, s *pendingStore, base time.Time) {
	id := s.Add("123456789", "infrastructure", "github-runner", base)
	if _, err := s.Take(id, "555000111", base.Add(time.Second)); !errors.Is(err, errPendingUnauthorized) {
		t.Errorf("cross-chat Take() error = %v, want errPendingUnauthorized", err)
	}
	if _, err := s.Take(id, "123456789", base.Add(2*time.Second)); err != nil {
		t.Errorf("owner Take() after cross-chat rejection error = %v, want nil", err)
	}
}

func checkPendingUnknown(t *testing.T, s *pendingStore, base time.Time) {
	if _, err := s.Take("999", "123456789", base); !errors.Is(err, errPendingNotFound) {
		t.Errorf("unknown Take() error = %v, want errPendingNotFound", err)
	}
}

func checkPendingSweep(t *testing.T, s *pendingStore, base time.Time) {
	expiredID := s.Add("123456789", "internal-apps", "app-a", base)
	freshID := s.Add("123456789", "internal-apps", "app-b", base.Add(3*time.Minute))
	if expiredID == freshID {
		t.Fatalf("expected distinct counter ids, got %q", freshID)
	}
	if len(callbackPrefixConfirm+freshID) > telegram.MaxCallbackDataBytes || len(callbackPrefixCancel+freshID) > telegram.MaxCallbackDataBytes {
		t.Errorf("callback data for id %q exceeds %d bytes", freshID, telegram.MaxCallbackDataBytes)
	}
	s.mu.Lock()
	_, stillPresent := s.entries[expiredID]
	s.mu.Unlock()
	if stillPresent {
		t.Errorf("expired id %q was not swept on Add", expiredID)
	}
}
