package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Atomic per-minute scheduler claims.
//
// The scheduler previously did check-then-insert (RanThisMinute, then
// Create*Execution), so two replicas — or two overlapping ticks — could
// both observe "not ran" and double-run a task, backup, instance backup,
// or docker cleanup. Each claim below takes a transaction-scoped advisory
// lock keyed by (kind, owner id, minute), re-checks for an execution in
// that minute under the lock, and inserts only if none exists. Manual
// triggers keep using the plain Create*Execution paths and are unaffected.

func claimLock(ctx context.Context, tx pgx.Tx, kind string, id uuid.UUID, minute time.Time) error {
	key := fmt.Sprintf("dockfin-sched:%s:%s:%d", kind, id, minute.Unix())
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key)
	return err
}

func existsInMinute(ctx context.Context, tx pgx.Tx, query string, args ...any) (bool, error) {
	var n int
	if err := tx.QueryRow(ctx, query, args...).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// ClaimTaskExecution claims (task, minute); claimed=false means another
// replica/tick already owns this minute.
func (s *Store) ClaimTaskExecution(ctx context.Context, teamID, taskID uuid.UUID, minute time.Time) (uuid.UUID, bool, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return uuid.Nil, false, err
	}
	defer tx.Rollback(ctx)
	if err := claimLock(ctx, tx, "task", taskID, minute); err != nil {
		return uuid.Nil, false, err
	}
	ran, err := existsInMinute(ctx, tx, `
		SELECT COUNT(*) FROM scheduled_task_executions
		WHERE scheduled_task_id=$1 AND started_at >= $2 AND started_at < $3
	`, taskID, minute, minute.Add(time.Minute))
	if err != nil {
		return uuid.Nil, false, err
	}
	if ran {
		return uuid.Nil, false, tx.Commit(ctx)
	}
	var id uuid.UUID
	err = tx.QueryRow(ctx, `
		INSERT INTO scheduled_task_executions (team_id, scheduled_task_id, status)
		SELECT $1, id, 'running' FROM scheduled_tasks WHERE id=$2 AND team_id=$1
		RETURNING id
	`, teamID, taskID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, ErrNotFound
	}
	if err != nil {
		return uuid.Nil, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return uuid.Nil, false, err
	}
	return id, true, nil
}

// ClaimBackupExecutionScheduled claims (scheduled backup, minute).
func (s *Store) ClaimBackupExecutionScheduled(ctx context.Context, teamID uuid.UUID, scheduledID uuid.UUID, resourceType string, resourceID uuid.UUID, filename string, minute time.Time) (*BackupExecution, bool, error) {
	if err := verifyResourceOwned(ctx, s.Pool, teamID, resourceType, resourceID); err != nil {
		return nil, false, err
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(ctx)
	if err := claimLock(ctx, tx, "backup", scheduledID, minute); err != nil {
		return nil, false, err
	}
	var n int
	err = tx.QueryRow(ctx, `SELECT 1 FROM scheduled_backups WHERE id=$1 AND team_id=$2`, scheduledID, teamID).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, ErrNotFound
	}
	if err != nil {
		return nil, false, err
	}
	ran, err := existsInMinute(ctx, tx, `
		SELECT COUNT(*) FROM backup_executions
		WHERE scheduled_backup_id=$1 AND started_at >= $2 AND started_at < $3
	`, scheduledID, minute, minute.Add(time.Minute))
	if err != nil {
		return nil, false, err
	}
	if ran {
		return nil, false, tx.Commit(ctx)
	}
	var b BackupExecution
	err = tx.QueryRow(ctx, `
		INSERT INTO backup_executions (team_id, scheduled_backup_id, resource_type, resource_id, status, filename)
		VALUES ($1,$2,$3,$4,'running',$5)
		RETURNING id, team_id, scheduled_backup_id, resource_type, resource_id, status, size_bytes, filename, s3_uploaded, s3_key, error_message, started_at, finished_at
	`, teamID, scheduledID, resourceType, resourceID, filename).Scan(
		&b.ID, &b.TeamID, &b.ScheduledBackupID, &b.ResourceType, &b.ResourceID, &b.Status, &b.SizeBytes, &b.Filename, &b.S3Uploaded, &b.S3Key, &b.ErrorMessage, &b.StartedAt, &b.FinishedAt,
	)
	if err != nil {
		return nil, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, err
	}
	return &b, true, nil
}

// ClaimInstanceBackupExecution claims the instance-backup minute globally.
func (s *Store) ClaimInstanceBackupExecution(ctx context.Context, teamID uuid.UUID, filename string, minute time.Time) (*BackupExecution, bool, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(ctx)
	if err := claimLock(ctx, tx, "instance-backup", InstanceBackupResourceID, minute); err != nil {
		return nil, false, err
	}
	ran, err := existsInMinute(ctx, tx, `
		SELECT COUNT(*) FROM backup_executions
		WHERE resource_type=$1 AND resource_id=$2
			AND started_at >= $3 AND started_at < $4
			AND status IN ('running','finished','success')
	`, InstanceBackupResourceType, InstanceBackupResourceID, minute, minute.Add(time.Minute))
	if err != nil {
		return nil, false, err
	}
	if ran {
		return nil, false, tx.Commit(ctx)
	}
	var b BackupExecution
	err = tx.QueryRow(ctx, `
		INSERT INTO backup_executions (team_id, resource_type, resource_id, status, filename)
		VALUES ($1,$2,$3,'running',$4)
		RETURNING id, team_id, scheduled_backup_id, resource_type, resource_id, status, size_bytes, filename, s3_uploaded, s3_key, error_message, started_at, finished_at
	`, teamID, InstanceBackupResourceType, InstanceBackupResourceID, filename).Scan(
		&b.ID, &b.TeamID, &b.ScheduledBackupID, &b.ResourceType, &b.ResourceID, &b.Status, &b.SizeBytes, &b.Filename, &b.S3Uploaded, &b.S3Key, &b.ErrorMessage, &b.StartedAt, &b.FinishedAt,
	)
	if err != nil {
		return nil, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, err
	}
	return &b, true, nil
}

// ClaimDockerCleanupExecution claims (server, minute) for docker cleanup.
func (s *Store) ClaimDockerCleanupExecution(ctx context.Context, teamID, serverID uuid.UUID, minute time.Time) (*DockerCleanupExecution, bool, error) {
	if err := verifyOwned(ctx, s.Pool, "servers", teamID, serverID); err != nil {
		return nil, false, err
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(ctx)
	if err := claimLock(ctx, tx, "docker-cleanup", serverID, minute); err != nil {
		return nil, false, err
	}
	ran, err := existsInMinute(ctx, tx, `
		SELECT COUNT(*) FROM docker_cleanup_executions
		WHERE server_id=$1 AND started_at >= $2 AND started_at < $3
	`, serverID, minute, minute.Add(time.Minute))
	if err != nil {
		return nil, false, err
	}
	if ran {
		return nil, false, tx.Commit(ctx)
	}
	var e DockerCleanupExecution
	err = tx.QueryRow(ctx, `
		INSERT INTO docker_cleanup_executions (team_id, server_id, status)
		VALUES ($1,$2,'running')
		RETURNING id, team_id, server_id, status, message, started_at, finished_at, created_at
	`, teamID, serverID).Scan(
		&e.ID, &e.TeamID, &e.ServerID, &e.Status, &e.Message, &e.StartedAt, &e.FinishedAt, &e.CreatedAt,
	)
	if err != nil {
		return nil, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, err
	}
	return &e, true, nil
}
