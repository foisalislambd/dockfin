package paneltls

import (
	"context"
	"testing"
	"time"
)

func TestValidPublicIP(t *testing.T) {
	for ip, want := range map[string]bool{
		"178.18.243.148":       true,
		"8.8.8.8":              true,
		"2001:4860:4860::8888": true,
		"10.0.0.5":             false,
		"192.168.1.1":          false,
		"172.16.0.1":           false,
		"127.0.0.1":            false,
		"169.254.1.1":          false,
		"100.64.0.1":           false,
		"::1":                  false,
		"fe80::1":              false,
		"not-an-ip":            false,
		"":                     false,
	} {
		if got := ValidPublicIP(ip); got != want {
			t.Errorf("ValidPublicIP(%q) = %v, want %v", ip, got, want)
		}
	}
}

func TestEnsureRejectsPrivateIP(t *testing.T) {
	m := &Manager{Dir: t.TempDir(), Identifier: "192.168.1.10", Enabled: true}
	if err := m.Ensure(context.Background(), false); err == nil {
		t.Fatal("expected error for private IP")
	}
	if st := m.Status(); st.State != "invalid_ip" || st.LastError == "" {
		t.Fatalf("status = %+v", st)
	}
}

func TestTogglePersist(t *testing.T) {
	dir := t.TempDir()
	m := &Manager{Dir: dir, Identifier: "178.18.243.148", Enabled: true}
	if err := m.SetEnabledPersist(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	m2 := &Manager{Dir: dir, Identifier: "178.18.243.148", Enabled: true}
	m2.Load()
	if m2.IsEnabled() || m2.Status().State != "disabled" {
		t.Fatalf("persisted disable not honored: %+v", m2.Status())
	}
}

func TestSyncDelayFastUntilActive(t *testing.T) {
	// Fresh install: certificate issuing must retry in seconds, not
	// quarter-hours, so https://<ip>/ is warning-free soon after
	// install — before first register.
	for _, state := range []string{"waiting", "issuing", "failed", ""} {
		if d := syncDelay(state, nil); d > time.Minute {
			t.Errorf("syncDelay(%q) = %v, want fast retry", state, d)
		}
	}
	if d := syncDelay("active", nil); d < 10*time.Minute {
		t.Errorf("syncDelay(active) = %v, want slow cadence", d)
	}
	if d := syncDelay("issuing", context.DeadlineExceeded); d > 5*time.Minute {
		t.Errorf("syncDelay with error = %v, want bounded retry", d)
	}
}
