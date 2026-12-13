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
	return New(st, slog.New(slog.NewJSONHandler(log, nil)), Config{MaxRuntime: time.Minute}), st, log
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

func TestDueCronScheduleIsClaimedAndIsDueNextAtItsWallClockTimeInItsTimezone(t *testing.T) {
	ctx := context.Background()
	sched, st, _ := schedulerWithCapturedLog(t)
	sched.config.MaxRuntime = time.Minute
	justDue := Now().Add(-time.Second)
	require.NoError(t, st.CreateSchedule(ctx, store.Schedule{
		Definition: store.Definition{ID: "noon", Cron: "0 12 * * *", Timezone: "Europe/Berlin", Command: "true"},
		NextDueAt:  justDue,
		CreatedAt:  justDue,
	}))

	sched.dispatchDue(ctx, ctx)
	sched.inFlight.Wait()

	runs, err := st.ListRunsNewestFirst(ctx, "noon", 0, 10)
	require.NoError(t, err)
	require.NotEmpty(t, runs)
	newest := runs[0]
	assert.NotNil(t, newest.ClaimedAt)
	assert.NotEqual(t, store.StatusRunning, newest.Status, "the command has ended and its result is saved")

	berlin, err := time.LoadLocation("Europe/Berlin")
	require.NoError(t, err)
	schedule, err := st.GetSchedule(ctx, "noon")
	require.NoError(t, err)
	nextInBerlin := schedule.NextDueAt.In(berlin)
	assert.Equal(t, "12:00:00", nextInBerlin.Format(time.TimeOnly))
	assert.True(t, schedule.NextDueAt.After(justDue))
	assert.Less(t, schedule.NextDueAt.Sub(justDue), 25*time.Hour)
}

func TestOccurrenceMissedWhileTheServiceWasDownIsLoggedAsAWarning(t *testing.T) {
	ctx := context.Background()
	sched, st, log := schedulerWithCapturedLog(t)
	createScheduleDueAt(t, st, "nightly", "1m", Now().Add(-3*time.Minute))

	sched.dispatchDue(ctx, ctx)
	sched.inFlight.Wait()

	firstLine, _, _ := bytes.Cut(log.Bytes(), []byte("\n"))
	var line map[string]any
	require.NoError(t, json.Unmarshal(firstLine, &line))
	assert.Equal(t, "WARN", line["level"])
	assert.Equal(t, "nightly", line["schedule_id"])
	assert.Equal(t, store.StatusMissed, line["status"])
	assert.EqualValues(t, 3, line["occurrences"])
	assert.Equal(t, reasonLaterOccurrenceWasDue, line["reason"])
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
