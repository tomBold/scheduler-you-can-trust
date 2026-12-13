package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const (
	StatusRunning     = "running"
	StatusSucceeded   = "succeeded"
	StatusFailed      = "failed"
	StatusInterrupted = "interrupted"
	StatusMissed      = "missed"
	StatusSkipped     = "skipped"
)

var Statuses = []string{StatusRunning, StatusSucceeded, StatusFailed, StatusInterrupted, StatusMissed, StatusSkipped}

type Run struct {
	ID              int64      `json:"id"`
	ScheduleID      string     `json:"schedule_id"`
	DueAt           time.Time  `json:"due_at"`
	LastDueAt       *time.Time `json:"last_due_at"`
	OccurrenceCount int        `json:"occurrence_count"`
	Status          string     `json:"status"`
	Reason          string     `json:"reason"`
	Command         string     `json:"command"`
	ClaimedAt       *time.Time `json:"claimed_at"`
	StartedAt       *time.Time `json:"started_at"`
	FinishedAt      *time.Time `json:"finished_at"`
	DurationMS      *int64     `json:"duration_ms"`
	ExitCode        *int64     `json:"exit_code"`
	Output          string     `json:"output"`
	OutputTruncated bool       `json:"output_truncated"`
}

type PlannedRun struct {
	DueAt           time.Time
	LastDueAt       *time.Time
	OccurrenceCount int
	Status          string
	Reason          string
}

type DispatchPlan struct {
	Runs      []PlannedRun
	NextDueAt time.Time
}

type Planner func(schedule Schedule, previousRunStillRunning bool) (DispatchPlan, error)

type Claim struct {
	RunID    int64
	Schedule Schedule
}

type Outcome struct {
	Status     string
	Reason     string
	ExitCode   *int64
	FinishedAt time.Time
	Duration   *time.Duration

	Output          string
	OutputTruncated bool
}

const runColumns = "id, schedule_id, due_at, last_due_at, occurrence_count, status, reason, command, claimed_at, started_at, finished_at, duration_ms, exit_code, output, output_truncated"

func scanRun(row rowScanner) (Run, error) {
	var (
		run                                         Run
		dueAt                                       int64
		lastDueAt, claimedAt, startedAt, finishedAt sql.NullInt64
		durationMS, exitCode                        sql.NullInt64
	)
	err := row.Scan(
		&run.ID, &run.ScheduleID, &dueAt, &lastDueAt, &run.OccurrenceCount, &run.Status, &run.Reason,
		&run.Command, &claimedAt, &startedAt, &finishedAt, &durationMS, &exitCode,
		&run.Output, &run.OutputTruncated,
	)
	if err != nil {
		return Run{}, err
	}
	run.DueAt = fromMillis(dueAt)
	run.LastDueAt = optionalTime(lastDueAt)
	run.ClaimedAt = optionalTime(claimedAt)
	run.StartedAt = optionalTime(startedAt)
	run.FinishedAt = optionalTime(finishedAt)
	run.DurationMS = optionalInt(durationMS)
	run.ExitCode = optionalInt(exitCode)
	return run, nil
}

func optionalTime(millis sql.NullInt64) *time.Time {
	if !millis.Valid {
		return nil
	}
	t := fromMillis(millis.Int64)
	return &t
}

func optionalInt(value sql.NullInt64) *int64 {
	if !value.Valid {
		return nil
	}
	return &value.Int64
}

func (s *Store) ScheduleEverExisted(ctx context.Context, id string) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM schedules WHERE id = ?)`, id).Scan(&exists)
	return exists, err
}

func (s *Store) ListRunsNewestFirst(ctx context.Context, scheduleID string, olderThanRunID int64, limit int) ([]Run, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+runColumns+` FROM runs
		 WHERE schedule_id = ? AND (? = 0 OR id < ?)
		 ORDER BY id DESC LIMIT ?`,
		scheduleID, olderThanRunID, olderThanRunID, limit)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanRun)
}

func (s *Store) DeleteFinishedRunsDueBefore(ctx context.Context, cutoff time.Time) (deleted int64, err error) {
	result, err := s.db.ExecContext(ctx,
		`DELETE FROM runs WHERE status <> ? AND COALESCE(last_due_at, due_at) < ?`,
		StatusRunning, toMillis(cutoff))
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func (s *Store) DueScheduleIDs(ctx context.Context, now time.Time) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id FROM schedules WHERE paused = 0 AND deleted_at IS NULL AND next_due_at <= ? ORDER BY next_due_at, id`,
		toMillis(now))
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row rowScanner) (string, error) {
		var id string
		return id, row.Scan(&id)
	})
}

func (s *Store) Dispatch(ctx context.Context, scheduleID string, now time.Time, plan Planner) (*Claim, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	schedule, err := scanSchedule(tx.QueryRowContext(ctx,
		`SELECT `+scheduleColumns+` FROM schedules
		 WHERE id = ? AND paused = 0 AND deleted_at IS NULL AND next_due_at <= ?`,
		scheduleID, toMillis(now)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var previousRunStillRunning bool
	err = tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM runs WHERE schedule_id = ? AND status = ?)`,
		scheduleID, StatusRunning).Scan(&previousRunStillRunning)
	if err != nil {
		return nil, err
	}

	planned, err := plan(schedule, previousRunStillRunning)
	if err != nil {
		return nil, err
	}

	var claim *Claim
	for _, run := range planned.Runs {
		runID, insertedByThisTransaction, err := insertRun(ctx, tx, schedule, run, now)
		if err != nil {
			return nil, err
		}
		if insertedByThisTransaction && run.Status == StatusRunning {
			claim = &Claim{RunID: runID, Schedule: schedule}
		}
	}

	_, err = tx.ExecContext(ctx, `UPDATE schedules SET next_due_at = ? WHERE id = ?`,
		toMillis(planned.NextDueAt), scheduleID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return claim, nil
}

func extendSkippedRangeIfItIsTheNewestRun(ctx context.Context, tx *sql.Tx, scheduleID string, skipped PlannedRun) (extended bool, err error) {
	result, err := tx.ExecContext(ctx,
		`UPDATE runs SET last_due_at = ?, occurrence_count = occurrence_count + ?
		 WHERE status = ? AND id = (SELECT MAX(id) FROM runs WHERE schedule_id = ?)`,
		toMillis(skipped.DueAt), skipped.OccurrenceCount, StatusSkipped, scheduleID)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	return affected == 1, err
}

func insertRun(ctx context.Context, tx *sql.Tx, schedule Schedule, run PlannedRun, now time.Time) (runID int64, inserted bool, err error) {
	if run.Status == StatusSkipped {
		extended, err := extendSkippedRangeIfItIsTheNewestRun(ctx, tx, schedule.ID, run)
		if err != nil || extended {
			return 0, false, err
		}
	}

	var lastDueAt, claimedAt sql.NullInt64
	if run.LastDueAt != nil {
		lastDueAt = sql.NullInt64{Int64: toMillis(*run.LastDueAt), Valid: true}
	}
	if run.Status == StatusRunning {
		claimedAt = sql.NullInt64{Int64: toMillis(now), Valid: true}
	}

	result, err := tx.ExecContext(ctx,
		`INSERT INTO runs (schedule_id, due_at, last_due_at, occurrence_count, status, reason, command, claimed_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (schedule_id, due_at) DO NOTHING`,
		schedule.ID, toMillis(run.DueAt), lastDueAt, run.OccurrenceCount, run.Status, run.Reason,
		schedule.Command, claimedAt)
	if err != nil {
		return 0, false, err
	}
	affected, err := result.RowsAffected()
	if err != nil || affected == 0 {
		return 0, false, err
	}
	runID, err = result.LastInsertId()
	return runID, true, err
}

func (s *Store) MarkStarted(ctx context.Context, runID int64, startedAt time.Time) error {
	return requireOneRowAffected(s.db.ExecContext(ctx,
		`UPDATE runs SET started_at = ? WHERE id = ? AND status = ?`,
		toMillis(startedAt), runID, StatusRunning))
}

func (s *Store) FinishRun(ctx context.Context, runID int64, outcome Outcome) error {
	var durationMS sql.NullInt64
	if outcome.Duration != nil {
		durationMS = sql.NullInt64{Int64: outcome.Duration.Milliseconds(), Valid: true}
	}
	var exitCode sql.NullInt64
	if outcome.ExitCode != nil {
		exitCode = sql.NullInt64{Int64: *outcome.ExitCode, Valid: true}
	}
	return requireOneRowAffected(s.db.ExecContext(ctx,
		`UPDATE runs SET status = ?, reason = ?, exit_code = ?, finished_at = ?, duration_ms = ?,
		        output = ?, output_truncated = ?
		 WHERE id = ? AND status = ?`,
		outcome.Status, outcome.Reason, exitCode, toMillis(outcome.FinishedAt), durationMS,
		outcome.Output, outcome.OutputTruncated,
		runID, StatusRunning))
}

const (
	reasonInterruptedBeforeLaunchWasRecorded = "the service stopped after claiming this run and before recording a launch: the command may never have started"
	reasonInterruptedAfterLaunch             = "the service stopped while the command was running: the outcome is unknown"
)

func (s *Store) InterruptRunning(ctx context.Context) ([]Run, error) {
	rows, err := s.db.QueryContext(ctx,
		`UPDATE runs
		 SET status = ?, reason = CASE WHEN started_at IS NULL THEN ? ELSE ? END
		 WHERE status = ?
		 RETURNING `+runColumns,
		StatusInterrupted, reasonInterruptedBeforeLaunchWasRecorded, reasonInterruptedAfterLaunch, StatusRunning)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanRun)
}
