package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var startOfTest = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

func openTestStore(t *testing.T, path string) *Store {
	t.Helper()
	st, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	return openTestStore(t, filepath.Join(t.TempDir(), "scheduler.db"))
}

func everyMinuteSchedule(id string) Schedule {
	return Schedule{
		Definition: Definition{
			ID:       id,
			Name:     "report",
			Interval: "1m",
			Timezone: "UTC",
			Command:  "true",
			Env:      map[string]string{"REGION": "eu"},
		},
		NextDueAt: startOfTest.Add(time.Minute),
		CreatedAt: startOfTest,
	}
}

func TestDatabaseSyncsEveryCommitToDisk(t *testing.T) {
	st := newTestStore(t)

	var journalMode string
	require.NoError(t, st.db.QueryRow(`PRAGMA journal_mode`).Scan(&journalMode))
	assert.Equal(t, "wal", journalMode)

	const synchronousFull = 2
	var synchronous int
	require.NoError(t, st.db.QueryRow(`PRAGMA synchronous`).Scan(&synchronous))
	assert.Equal(t, synchronousFull, synchronous)
}

func TestSchedulesSurviveClosingAndReopeningTheDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "scheduler.db")
	want := everyMinuteSchedule("s1")

	first, err := Open(path)
	require.NoError(t, err)
	require.NoError(t, first.CreateSchedule(ctx, want))
	require.NoError(t, first.Close())

	reopened := openTestStore(t, path)
	got, err := reopened.GetSchedule(ctx, "s1")
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

func TestDeletedScheduleIsHiddenButNotRemoved(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	require.NoError(t, st.CreateSchedule(ctx, everyMinuteSchedule("s1")))

	require.NoError(t, st.DeleteSchedule(ctx, "s1", startOfTest))

	_, err := st.GetSchedule(ctx, "s1")
	assert.ErrorIs(t, err, ErrNotFound)
	listed, err := st.ListSchedules(ctx)
	require.NoError(t, err)
	assert.Empty(t, listed)
	assert.ErrorIs(t, st.DeleteSchedule(ctx, "s1", startOfTest), ErrNotFound)

	var stillStored int
	require.NoError(t, st.db.QueryRow(`SELECT COUNT(*) FROM schedules WHERE id = 's1'`).Scan(&stillStored))
	assert.Equal(t, 1, stillStored)
}

func TestResumeMovesTheNextDueTimeAndOnlyAppliesToPausedSchedules(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	require.NoError(t, st.CreateSchedule(ctx, everyMinuteSchedule("s1")))
	afterThePause := startOfTest.Add(time.Hour)

	assert.ErrorIs(t, st.ResumeSchedule(ctx, "s1", afterThePause), ErrNotFound)

	require.NoError(t, st.PauseSchedule(ctx, "s1"))
	require.NoError(t, st.ResumeSchedule(ctx, "s1", afterThePause))

	got, err := st.GetSchedule(ctx, "s1")
	require.NoError(t, err)
	assert.False(t, got.Paused)
	assert.Equal(t, afterThePause, got.NextDueAt)
}
