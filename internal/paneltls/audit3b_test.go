package paneltls

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Toggle-off with a failing route removal must stay pending so Run
// retries it, instead of persisting "disabled" while the HTTPS
// redirect route stays live forever.
func TestRemovalPendingRetryState(t *testing.T) {
	dir := t.TempDir()
	m := &Manager{Dir: dir, Enabled: true}
	m.RemoveRoute = func(ctx context.Context) error { return errors.New("ssh down") }
	if err := m.SetEnabledPersist(context.Background(), false); err == nil {
		t.Fatal("expected removal error")
	}
	if !m.removalPending.Load() {
		t.Fatal("removal must stay pending after failure")
	}
	// Persisted-off across a restart also arms the retry.
	m2 := &Manager{Dir: dir, Enabled: true}
	m2.Load()
	if m2.IsEnabled() {
		t.Fatal("persisted toggle-off not loaded")
	}
	if !m2.removalPending.Load() {
		t.Fatal("load of persisted-off must arm removal retry")
	}
	// Successful removal clears pending.
	m.RemoveRoute = func(ctx context.Context) error { return nil }
	if err := m.SetEnabledPersist(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if m.removalPending.Load() {
		t.Fatal("pending must clear after successful removal")
	}
	if _, err := os.Stat(filepath.Join(dir, "tls", "enabled")); err != nil {
		t.Fatal(err)
	}
}

// Status must not hide a pending route removal behind plain "disabled".
func TestStatusSurfacesPendingRemoval(t *testing.T) {
	m := &Manager{Dir: t.TempDir(), Enabled: false, Identifier: "203.0.113.10"}
	m.removalPending.Store(true)
	st := m.Status()
	if st.LastError == "" {
		t.Fatalf("pending removal hidden: %+v", st)
	}
	m.setStatus(func(s *Status) { s.State = "failed"; s.LastError = "ssh down" })
	if st := m.Status(); st.State != "failed" || st.LastError != "ssh down" {
		t.Fatalf("failed removal hidden: %+v", st)
	}
	m.removalPending.Store(false)
	if st := m.Status(); st.State != "disabled" {
		t.Fatalf("clean disabled state: %+v", st)
	}
}
