package storetests

import (
	"errors"
	"testing"
	"time"

	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
)

// Scheduler minute claims are atomic: a second claim for the same
// task/backup minute (another replica or overlapping tick) loses.
func TestSchedulerMinuteClaimSingleWinner(t *testing.T) {
	w := newWorld(t, "sched-claim@example.com", "sched-claim")
	ctx := t.Context()
	st := w.st
	app := w.app(t, "claimed-task", "dockerfile")
	task, err := st.CreateScheduledTask(ctx, w.team.ID, "application", app.ID, "job", "echo hi", "* * * * *", "")
	if err != nil {
		t.Fatal(err)
	}
	minute := time.Now().Truncate(time.Minute)
	if _, claimed, err := st.ClaimTaskExecution(ctx, w.team.ID, task.ID, minute); err != nil || !claimed {
		t.Fatalf("first task claim: claimed=%v err=%v", claimed, err)
	}
	if _, claimed, err := st.ClaimTaskExecution(ctx, w.team.ID, task.ID, minute); err != nil || claimed {
		t.Fatalf("second task claim must lose: claimed=%v err=%v", claimed, err)
	}

	db := w.database(t, "claimed-backup")
	backup, err := st.CreateScheduledBackup(ctx, w.team.ID, "database", db.ID, nil, nil, "* * * * *", 7)
	if err != nil {
		t.Fatal(err)
	}
	if _, claimed, err := st.ClaimBackupExecutionScheduled(ctx, w.team.ID, backup.ID, "database", db.ID, "x.dump", minute); err != nil || !claimed {
		t.Fatalf("first backup claim: claimed=%v err=%v", claimed, err)
	}
	if _, claimed, err := st.ClaimBackupExecutionScheduled(ctx, w.team.ID, backup.ID, "database", db.ID, "x.dump", minute); err != nil || claimed {
		t.Fatalf("second backup claim must lose: claimed=%v err=%v", claimed, err)
	}
}

// Job finish/fail are fenced by attempt: a stale worker cannot terminate
// the attempt that replaced it after lease expiry.
func TestJobAttemptFencing(t *testing.T) {
	w := newWorld(t, "job-fence@example.com", "job-fence")
	ctx := t.Context()
	st := w.st
	job, err := st.EnqueueJob(ctx, w.team.ID, "resource_power", []byte(`{"resource_type":"application","resource_id":"`+uuid.NewString()+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := st.ClaimJob(ctx)
	if err != nil || claimed == nil || claimed.ID != job.ID {
		t.Fatalf("claim: %+v %v", claimed, err)
	}
	// Stale attempt numbers must not finish or fail the running job.
	if err := st.FinishJob(ctx, job.ID, claimed.Attempts+1, []byte(`{"ok":true}`)); err != nil {
		t.Fatal(err)
	}
	if err := st.FailJob(ctx, job.ID, claimed.Attempts+1, claimed.MaxAttempts, "stale"); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetJob(ctx, w.team.ID, job.ID)
	if err != nil || got.Status != "running" {
		t.Fatalf("stale worker changed job state: %+v %v", got, err)
	}
	if err := st.FinishJob(ctx, job.ID, claimed.Attempts, []byte(`{"ok":true}`)); err != nil {
		t.Fatal(err)
	}
	got, err = st.GetJob(ctx, w.team.ID, job.ID)
	if err != nil || got.Status != "succeeded" {
		t.Fatalf("owning attempt could not finish: %+v %v", got, err)
	}
}

// Terminal deployment states are immutable; tombstoned resources reject
// status writes and new attachments.
func TestDeploymentTerminalAndTombstoneGuards(t *testing.T) {
	w := newWorld(t, "deploy-guard@example.com", "deploy-guard")
	ctx := t.Context()
	st := w.st
	app := w.app(t, "guarded", "dockerfile")
	dep, err := st.CreateDeployment(ctx, w.team.ID, app.ID, nil, "abc", "msg", false, false, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetDeploymentStatus(ctx, dep.ID, "finished", ""); err != nil {
		t.Fatal(err)
	}
	if err := st.SetDeploymentStatus(ctx, dep.ID, "failed", "late failure"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetDeploymentStatus(ctx, dep.ID, "queued", "resurrect"); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetDeployment(ctx, w.team.ID, dep.ID)
	if err != nil || got.Status != "finished" {
		t.Fatalf("terminal deployment overwritten: %+v %v", got, err)
	}

	payload := store.MarshalDeletionPayload(store.DeletionPayload{ResourceType: "application", ResourceID: app.ID.String()})
	if _, err := st.MarkDeleting(ctx, w.team.ID, "application", app.ID, payload); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateApplicationStatus(ctx, app.ID, "running"); err != nil {
		t.Fatal(err)
	}
	anyApp, err := st.GetApplicationAny(ctx, w.team.ID, app.ID)
	if err != nil || anyApp.Status == "running" {
		t.Fatalf("tombstone status overwritten: %+v %v", anyApp, err)
	}
	if _, err := st.UpsertEnvVar(ctx, w.team.ID, "application", app.ID, store.UpsertEnvVarInput{Key: "X", Value: "1"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("env var attached to tombstone: %v", err)
	}
	if err := st.ClaimDomains(ctx, w.team.ID, "application", app.ID, []string{"dead.example.com"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("domain claimed for tombstone: %v", err)
	}
	// Mismatched deletion payload is rejected before tombstoning.
	app2 := w.app(t, "guarded-2", "dockerfile")
	bad := store.MarshalDeletionPayload(store.DeletionPayload{ResourceType: "application", ResourceID: app.ID.String()})
	if _, err := st.MarkDeleting(ctx, w.team.ID, "application", app2.ID, bad); err == nil {
		t.Fatal("mismatched deletion payload accepted")
	}
	if _, err := st.GetApplication(ctx, w.team.ID, app2.ID); err != nil {
		t.Fatalf("app2 tombstoned by mismatched payload: %v", err)
	}
}

// Store-level delete removes polymorphic orphans (domain claims etc.).
func TestDeleteApplicationCleansOrphans(t *testing.T) {
	w := newWorld(t, "orphans@example.com", "orphans")
	ctx := t.Context()
	st := w.st
	app := w.app(t, "orphan-app", "dockerfile")
	if err := st.ClaimDomains(ctx, w.team.ID, "application", app.ID, []string{"orphan.example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteApplication(ctx, w.team.ID, app.ID); err != nil {
		t.Fatal(err)
	}
	other := w.app(t, "orphan-other", "dockerfile")
	if err := st.ClaimDomains(ctx, w.team.ID, "application", other.ID, []string{"orphan.example.com"}); err != nil {
		t.Fatalf("domain still claimed after owner delete: %v", err)
	}
}
