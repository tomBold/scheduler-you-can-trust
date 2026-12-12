package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type Definition struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	Cron     string            `json:"cron,omitempty"`
	Interval string            `json:"interval,omitempty"`
	Timezone string            `json:"timezone"`
	Command  string            `json:"command"`
	Env      map[string]string `json:"env,omitempty"`
	Workdir  string            `json:"workdir,omitempty"`
	Paused   bool              `json:"paused"`
}

type Schedule struct {
	Definition
	NextDueAt time.Time `json:"next_due_at"`
	CreatedAt time.Time `json:"created_at"`
}

const scheduleColumns = "id, name, cron_spec, interval_spec, timezone, command, env, workdir, paused, next_due_at, created_at"

func scanSchedule(row rowScanner) (Schedule, error) {
	var (
		schedule  Schedule
		env       string
		nextDueAt int64
		createdAt int64
	)
	err := row.Scan(
		&schedule.ID, &schedule.Name, &schedule.Cron, &schedule.Interval, &schedule.Timezone,
		&schedule.Command, &env, &schedule.Workdir, &schedule.Paused, &nextDueAt, &createdAt,
	)
	if err != nil {
		return Schedule{}, err
	}
	if err := json.Unmarshal([]byte(env), &schedule.Env); err != nil {
		return Schedule{}, fmt.Errorf("decode env of schedule %s: %w", schedule.ID, err)
	}
	schedule.NextDueAt = fromMillis(nextDueAt)
	schedule.CreatedAt = fromMillis(createdAt)
	return schedule, nil
}

func encodeEnv(env map[string]string) (string, error) {
	if env == nil {
		return "{}", nil
	}
	encoded, err := json.Marshal(env)
	return string(encoded), err
}

func (s *Store) CreateSchedule(ctx context.Context, schedule Schedule) error {
	env, err := encodeEnv(schedule.Env)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO schedules (`+scheduleColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		schedule.ID, schedule.Name, schedule.Cron, schedule.Interval, schedule.Timezone,
		schedule.Command, env, schedule.Workdir, schedule.Paused,
		toMillis(schedule.NextDueAt), toMillis(schedule.CreatedAt),
	)
	return err
}

func (s *Store) GetSchedule(ctx context.Context, id string) (Schedule, error) {
	schedule, err := scanSchedule(s.db.QueryRowContext(ctx,
		`SELECT `+scheduleColumns+` FROM schedules WHERE id = ? AND deleted_at IS NULL`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Schedule{}, ErrNotFound
	}
	return schedule, err
}

func (s *Store) ListSchedules(ctx context.Context) ([]Schedule, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+scheduleColumns+` FROM schedules WHERE deleted_at IS NULL ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanSchedule)
}

func (s *Store) DeleteSchedule(ctx context.Context, id string, now time.Time) error {
	return requireOneRowAffected(s.db.ExecContext(ctx,
		`UPDATE schedules SET deleted_at = ? WHERE id = ? AND deleted_at IS NULL`, toMillis(now), id))
}

func (s *Store) PauseSchedule(ctx context.Context, id string) error {
	return requireOneRowAffected(s.db.ExecContext(ctx,
		`UPDATE schedules SET paused = 1 WHERE id = ? AND deleted_at IS NULL`, id))
}

func (s *Store) ResumeSchedule(ctx context.Context, id string, nextDueAt time.Time) error {
	return requireOneRowAffected(s.db.ExecContext(ctx,
		`UPDATE schedules SET paused = 0, next_due_at = ? WHERE id = ? AND paused = 1 AND deleted_at IS NULL`,
		toMillis(nextDueAt), id))
}
