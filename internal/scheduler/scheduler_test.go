package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"scheduler-you-can-trust/internal/store"
)

func schedulerWithCapturedLog(t *testing.T) (*Scheduler, *store.Store, *bytes.Buffer) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "scheduler.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })

	log := &bytes.Buffer{}
	return New(st, slog.New(slog.NewJSONHandler(log, nil)), Config{Grace: oneMinuteGrace}), st, log
}

func createScheduleDueAt(t *testing.T, st *store.Store, id, interval string, dueAt time.Time) {
	t.Helper()
	require.NoError(t, st.CreateSchedule(context.Background(), store.Schedule{
		Definition: store.Definition{ID: id, Interval: interval, Timezone: "UTC", Command: "true"},
		NextDueAt:  dueAt,
		CreatedAt:  dueAt,
	}))
}

func theOnlyLoggedLine(t *testing.T, log *bytes.Buffer) map[string]any {
	t.Helper()
	var line map[string]any
	require.NoError(t, json.Unmarshal(log.Bytes(), &line), "expected exactly one log line, got:\n%s", log.String())
	return line
}

func claimAndBeDueAgainAMillisecondLater(schedule store.Schedule, _ bool) (store.DispatchPlan, error) {
	return store.DispatchPlan{
		Runs:      []store.PlannedRun{{DueAt: schedule.NextDueAt, OccurrenceCount: 1, Status: store.StatusRunning}},
		NextDueAt: schedule.NextDueAt.Add(time.Millisecond),
	}, nil
}

func TestOccurrenceMissedWhileTheServiceWasDownIsLoggedAsAWarning(t *testing.T) {
	ctx := context.Background()
	sched, st, log := schedulerWithCapturedLog(t)
	createScheduleDueAt(t, st, "nightly", "24h", Now().Add(-time.Hour))

	sched.dispatchDue(ctx, ctx)

	line := theOnlyLoggedLine(t, log)
	assert.Equal(t, "WARN", line["level"])
	assert.Equal(t, "nightly", line["schedule_id"])
	assert.Equal(t, store.StatusMissed, line["status"])
	assert.EqualValues(t, 1, line["occurrences"])
	assert.Equal(t, reasonPastGrace(oneMinuteGrace), line["reason"])
}

func TestOccurrenceSkippedWhileThePreviousRunIsStillRunningIsLoggedAsAWarning(t *testing.T) {
	ctx := context.Background()
	sched, st, log := schedulerWithCapturedLog(t)
	justDue := Now().Add(-time.Second)
	createScheduleDueAt(t, st, "slow", "1h", justDue)
	stillRunning, err := st.Dispatch(ctx, "slow", justDue, claimAndBeDueAgainAMillisecondLater)
	require.NoError(t, err)
	require.NotNil(t, stillRunning)

	sched.dispatchDue(ctx, ctx)

	line := theOnlyLoggedLine(t, log)
	assert.Equal(t, "WARN", line["level"])
	assert.Equal(t, "slow", line["schedule_id"])
	assert.Equal(t, store.StatusSkipped, line["status"])
	assert.Equal(t, reasonPreviousRunStillRunning, line["reason"])
}
