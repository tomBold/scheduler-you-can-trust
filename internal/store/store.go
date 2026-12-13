package store

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("not found")

const schema = `
CREATE TABLE IF NOT EXISTS schedules (
	id            TEXT PRIMARY KEY,
	name          TEXT NOT NULL,
	cron_spec     TEXT NOT NULL,
	interval_spec TEXT NOT NULL,
	timezone      TEXT NOT NULL,
	command       TEXT NOT NULL,
	env           TEXT NOT NULL,
	workdir       TEXT NOT NULL,
	paused        INTEGER NOT NULL,
	next_due_at   INTEGER NOT NULL,
	created_at    INTEGER NOT NULL,
	deleted_at    INTEGER
);

CREATE TABLE IF NOT EXISTS runs (
	id               INTEGER PRIMARY KEY AUTOINCREMENT,
	schedule_id      TEXT NOT NULL REFERENCES schedules (id),
	due_at           INTEGER NOT NULL,
	last_due_at      INTEGER,
	occurrence_count INTEGER NOT NULL,
	status           TEXT NOT NULL,
	reason           TEXT NOT NULL,
	command          TEXT NOT NULL,
	claimed_at       INTEGER,
	started_at       INTEGER,
	finished_at      INTEGER,
	duration_ms      INTEGER,
	exit_code        INTEGER,
	output           TEXT NOT NULL DEFAULT '',
	output_truncated INTEGER NOT NULL DEFAULT 0,
	UNIQUE (schedule_id, due_at)
);

CREATE UNIQUE INDEX IF NOT EXISTS one_running_run_per_schedule
	ON runs (schedule_id) WHERE status = 'running';

CREATE INDEX IF NOT EXISTS runs_newest_first
	ON runs (schedule_id, id DESC);
`

var runColumnsAddedAfterTheFirstSchema = []struct{ name, definition string }{
	{"output", "TEXT NOT NULL DEFAULT ''"},
	{"output_truncated", "INTEGER NOT NULL DEFAULT 0"},
}

const durableSingleWriterPragmas = "_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"

type Store struct {
	db *sql.DB
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?"+durableSingleWriterPragmas)
	if err != nil {
		return nil, fmt.Errorf("open database %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)

	if _, err := db.Exec(schema); err != nil {
		return nil, errors.Join(fmt.Errorf("apply schema to %s: %w", path, err), db.Close())
	}
	if err := addRunColumnsMissingFromAnOlderDatabase(db); err != nil {
		return nil, errors.Join(fmt.Errorf("upgrade schema of %s: %w", path, err), db.Close())
	}
	return &Store{db: db}, nil
}

func addRunColumnsMissingFromAnOlderDatabase(db *sql.DB) error {
	for _, column := range runColumnsAddedAfterTheFirstSchema {
		var exists bool
		err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('runs') WHERE name = ?)`, column.name).Scan(&exists)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE runs ADD COLUMN ` + column.name + ` ` + column.definition); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func collect[T any](rows *sql.Rows, scan func(rowScanner) (T, error)) ([]T, error) {
	defer func() { _ = rows.Close() }()

	items := []T{}
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func requireOneRowAffected(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func toMillis(t time.Time) int64 {
	return t.UnixMilli()
}

func fromMillis(millis int64) time.Time {
	return time.UnixMilli(millis).UTC()
}
