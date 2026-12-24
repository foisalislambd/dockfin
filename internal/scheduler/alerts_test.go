package scheduler

import (
	"testing"
	"time"

	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
)

func f64(v float64) *float64 { return &v }

func TestObserveAlertThresholds(t *testing.T) {
	now := time.Now().UTC()
	srv := uuid.New()
	metrics := []store.ServerMetricSnapshot{
		{ServerID: srv, ServerName: "vps1", CPUPercent: 92, MemoryUsedBytes: 7, MemoryTotalBytes: 8, RecordedAt: now},
	}
	cpu := store.AlertRule{Kind: "cpu", ThresholdPercent: f64(90)}
	if obs := observeAlert(cpu, metrics, nil, now); !obs.HasData || !obs.Breaching {
		t.Fatalf("cpu obs=%+v", obs)
	}
	mem := store.AlertRule{Kind: "memory", ThresholdPercent: f64(90)}
	if obs := observeAlert(mem, metrics, nil, now); !obs.HasData || obs.Breaching {
		t.Fatalf("memory 87.5%% should not breach 90: %+v", obs)
	}
	// Server filter + stale sample = no data, never fires.
	other := uuid.New()
	cpu.ServerID = &other
	if obs := observeAlert(cpu, metrics, nil, now); obs.HasData {
		t.Fatalf("other-server obs=%+v", obs)
	}
	cpu.ServerID = nil
	metrics[0].RecordedAt = now.Add(-time.Hour)
	if obs := observeAlert(cpu, metrics, nil, now); obs.HasData {
		t.Fatalf("stale obs=%+v", obs)
	}
}

func TestObserveAlertContainers(t *testing.T) {
	now := time.Now().UTC()
	appID := uuid.New()
	resources := []store.ResourceStatus{
		{ResourceType: "application", ResourceID: appID, Name: "web", Status: "exited"},
		{ResourceType: "database", ResourceID: uuid.New(), Name: "pg", Status: "running"},
		{ResourceType: "service", ResourceID: uuid.New(), Name: "redis", Status: "unhealthy"},
		{ResourceType: "application", ResourceID: uuid.New(), Name: "old", Status: "stopped"},
	}
	down := store.AlertRule{Kind: "container_down"}
	if obs := observeAlert(down, nil, resources, now); !obs.Breaching {
		t.Fatalf("down obs=%+v", obs)
	}
	// Intentionally stopped does not count as down.
	down.ResourceType, down.ResourceID = "application", &resources[3].ResourceID
	if obs := observeAlert(down, nil, resources, now); obs.Breaching {
		t.Fatalf("stopped counted as down: %+v", obs)
	}
	unhealthy := store.AlertRule{Kind: "container_unhealthy"}
	if obs := observeAlert(unhealthy, nil, resources, now); !obs.Breaching {
		t.Fatalf("unhealthy obs=%+v", obs)
	}
	// Unknown resource = no data.
	missing := uuid.New()
	unhealthy.ResourceType, unhealthy.ResourceID = "application", &missing
	if obs := observeAlert(unhealthy, nil, resources, now); obs.HasData {
		t.Fatalf("missing obs=%+v", obs)
	}
}

func TestNextAlertActionCooldown(t *testing.T) {
	now := time.Now().UTC()
	rule := store.AlertRule{Kind: "cpu", CooldownMinutes: 60}
	breach := alertObservation{HasData: true, Breaching: true}
	clear := alertObservation{HasData: true, Breaching: false}
	if got := nextAlertAction(rule, breach, now); got != alertFire {
		t.Fatalf("first breach=%v", got)
	}
	rule.Firing = true
	fired := now.Add(-10 * time.Minute)
	rule.LastFiredAt = &fired
	if got := nextAlertAction(rule, breach, now); got != alertNone {
		t.Fatalf("within cooldown=%v", got)
	}
	fired = now.Add(-61 * time.Minute)
	if got := nextAlertAction(rule, breach, now); got != alertFire {
		t.Fatalf("after cooldown=%v", got)
	}
	if got := nextAlertAction(rule, clear, now); got != alertResolve {
		t.Fatalf("resolve=%v", got)
	}
	rule.Firing = false
	if got := nextAlertAction(rule, clear, now); got != alertNone {
		t.Fatalf("clear not firing=%v", got)
	}
	if got := nextAlertAction(rule, alertObservation{}, now); got != alertNone {
		t.Fatalf("no data=%v", got)
	}
}
