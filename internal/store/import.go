package store

import (
	"context"
	"database/sql"
	"errors"
)

type ImportResult struct {
	Created int `json:"created"`
	Updated int `json:"updated"`
}

func (s *Store) ExportDefinitions(ctx context.Context) ([]Definition, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+scheduleColumns+` FROM schedules WHERE deleted_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row rowScanner) (Definition, error) {
		schedule, err := scanSchedule(row)
		return schedule.Definition, err
	})
}

func (s *Store) ImportSchedules(ctx context.Context, asIfCreatedNow []Schedule) (ImportResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ImportResult{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var result ImportResult
	for _, incoming := range asIfCreatedNow {
		created, err := upsertSchedule(ctx, tx, incoming)
		if err != nil {
			return ImportResult{}, err
		}
		if created {
			result.Created++
		} else {
			result.Updated++
		}
	}
	return result, tx.Commit()
}

func upsertSchedule(ctx context.Context, tx *sql.Tx, incoming Schedule) (created bool, err error) {
	env, err := encodeEnv(incoming.Env)
	if err != nil {
		return false, err
	}

	var (
		existing           Definition
		existingNextDueAt  int64
		existingWasDeleted bool
	)
	err = tx.QueryRowContext(ctx,
		`SELECT cron_spec, interval_spec, timezone, paused, next_due_at, deleted_at IS NOT NULL FROM schedules WHERE id = ?`,
		incoming.ID,
	).Scan(&existing.Cron, &existing.Interval, &existing.Timezone, &existing.Paused, &existingNextDueAt, &existingWasDeleted)

	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.ExecContext(ctx,
			`INSERT INTO schedules (`+scheduleColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			incoming.ID, incoming.Name, incoming.Cron, incoming.Interval, incoming.Timezone,
			incoming.Command, env, incoming.Workdir, incoming.Paused,
			toMillis(incoming.NextDueAt), toMillis(incoming.CreatedAt))
		return true, err
	}
	if err != nil {
		return false, err
	}

	timingChanged := existing.Cron != incoming.Cron ||
		existing.Interval != incoming.Interval ||
		existing.Timezone != incoming.Timezone
	becomesActive := (existing.Paused || existingWasDeleted) && !incoming.Paused

	nextDueAt := existingNextDueAt
	if timingChanged || becomesActive {
		nextDueAt = toMillis(incoming.NextDueAt)
	}

	_, err = tx.ExecContext(ctx,
		`UPDATE schedules
		 SET name = ?, cron_spec = ?, interval_spec = ?, timezone = ?, command = ?, env = ?, workdir = ?,
		     paused = ?, next_due_at = ?, deleted_at = NULL
		 WHERE id = ?`,
		incoming.Name, incoming.Cron, incoming.Interval, incoming.Timezone, incoming.Command, env, incoming.Workdir,
		incoming.Paused, nextDueAt, incoming.ID)
	return false, err
}
