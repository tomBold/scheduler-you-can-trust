package store

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func claimTheDueOccurrence(schedule Schedule, _ bool) (DispatchPlan, error) {
	return DispatchPlan{
		Runs:      []PlannedRun{{DueAt: schedule.NextDueAt, OccurrenceCount: 1, Status: StatusRunning}},
		NextDueAt: schedule.NextDueAt.Add(time.Minute),
	}, nil
}

func storeWithDueSchedule(t *testing.T) (st *Store, firstDueAt time.Time) {
	t.Helper()
	st = newTestStore(t)
	schedule := everyMinuteSchedule("s1")
	require.NoError(t, st.CreateSchedule(context.Background(), schedule))
	return st, schedule.NextDueAt
}

func rewindNextDueAt(t *testing.T, st *Store, dueAt time.Time) {
	t.Helper()
	_, err := st.db.Exec(`UPDATE schedules SET next_due_at = ? WHERE id = 's1'`, toMillis(dueAt))
	require.NoError(t, err)
}

func runsOf(t *testing.T, st *Store) []Run {
	t.Helper()
	rows, err := st.db.Query(`SELECT ` + runColumns + ` FROM runs ORDER BY id`)
	require.NoError(t, err)
	runs, err := collect(rows, scanRun)
	require.NoError(t, err)
	return runs
}

func succeed(t *testing.T, st *Store, runID int64, finishedAt time.Time) {
	t.Helper()
	exitCode := int64(0)
	duration := time.Second
	require.NoError(t, st.FinishRun(context.Background(), runID, Outcome{
		Status: StatusSucceeded, ExitCode: &exitCode, FinishedAt: finishedAt, Duration: &duration,
	}))
}

func TestDispatchClaimsTheOccurrenceAndAdvancesTheScheduleTogether(t *testing.T) {
	ctx := context.Background()
	st, dueAt := storeWithDueSchedule(t)

	claim, err := st.Dispatch(ctx, "s1", dueAt, claimTheDueOccurrence)

	require.NoError(t, err)
	require.NotNil(t, claim)
	runs := runsOf(t, st)
	require.Len(t, runs, 1)
	assert.Equal(t, claim.RunID, runs[0].ID)
	assert.Equal(t, StatusRunning, runs[0].Status)
	assert.Equal(t, dueAt, runs[0].DueAt)
	assert.Equal(t, dueAt, *runs[0].ClaimedAt)
	assert.Nil(t, runs[0].StartedAt)
	assert.Equal(t, "true", runs[0].Command)

	schedule, err := st.GetSchedule(ctx, "s1")
	require.NoError(t, err)
	assert.Equal(t, dueAt.Add(time.Minute), schedule.NextDueAt)
}

func TestDispatchDoesNothingBeforeTheDueTime(t *testing.T) {
	st, dueAt := storeWithDueSchedule(t)

	claim, err := st.Dispatch(context.Background(), "s1", dueAt.Add(-time.Second), claimTheDueOccurrence)

	require.NoError(t, err)
	assert.Nil(t, claim)
	assert.Empty(t, runsOf(t, st))
}

func TestDispatchSkipsPausedAndDeletedSchedules(t *testing.T) {
	ctx := context.Background()

	paused, dueAt := storeWithDueSchedule(t)
	require.NoError(t, paused.PauseSchedule(ctx, "s1"))
	claim, err := paused.Dispatch(ctx, "s1", dueAt, claimTheDueOccurrence)
	require.NoError(t, err)
	assert.Nil(t, claim)

	deleted, dueAt := storeWithDueSchedule(t)
	require.NoError(t, deleted.DeleteSchedule(ctx, "s1", dueAt))
	claim, err = deleted.Dispatch(ctx, "s1", dueAt, claimTheDueOccurrence)
	require.NoError(t, err)
	assert.Nil(t, claim)

	due, err := deleted.DueScheduleIDs(ctx, dueAt)
	require.NoError(t, err)
	assert.Empty(t, due)
}

func TestAnOccurrenceThatAlreadyHasARunIsNeverClaimedAgain(t *testing.T) {
	ctx := context.Background()
	st, dueAt := storeWithDueSchedule(t)
	first, err := st.Dispatch(ctx, "s1", dueAt, claimTheDueOccurrence)
	require.NoError(t, err)
	require.NotNil(t, first)
	succeed(t, st, first.RunID, dueAt.Add(time.Second))

	rewindNextDueAt(t, st, dueAt)
	second, err := st.Dispatch(ctx, "s1", dueAt, claimTheDueOccurrence)

	require.NoError(t, err)
	assert.Nil(t, second, "the same occurrence must not be handed out for execution twice")
	runs := runsOf(t, st)
	require.Len(t, runs, 1)
	assert.Equal(t, StatusSucceeded, runs[0].Status)
}

func TestDatabaseRefusesASecondRunningRunForTheSameSchedule(t *testing.T) {
	ctx := context.Background()
	st, dueAt := storeWithDueSchedule(t)
	first, err := st.Dispatch(ctx, "s1", dueAt, claimTheDueOccurrence)
	require.NoError(t, err)
	require.NotNil(t, first)

	second, err := st.Dispatch(ctx, "s1", dueAt.Add(time.Minute), claimTheDueOccurrence)

	require.Error(t, err)
	assert.Nil(t, second)
	assert.Len(t, runsOf(t, st), 1)
	schedule, err := st.GetSchedule(ctx, "s1")
	require.NoError(t, err)
	assert.Equal(t, dueAt.Add(time.Minute), schedule.NextDueAt, "a failed dispatch must not advance the schedule")
}

func TestInterruptRunningTurnsEveryClaimedRunIntoATerminalInterruptedRun(t *testing.T) {
	ctx := context.Background()
	st, dueAt := storeWithDueSchedule(t)
	launched, err := st.Dispatch(ctx, "s1", dueAt, claimTheDueOccurrence)
	require.NoError(t, err)
	launchedAt := dueAt.Add(5 * time.Millisecond)
	require.NoError(t, st.MarkStarted(ctx, launched.RunID, launchedAt))

	interrupted, err := st.InterruptRunning(ctx)

	require.NoError(t, err)
	require.Len(t, interrupted, 1)
	assert.Equal(t, StatusInterrupted, interrupted[0].Status)
	assert.Equal(t, launchedAt, *interrupted[0].StartedAt)
	assert.Equal(t, reasonInterruptedAfterLaunch, interrupted[0].Reason)
	assert.Nil(t, interrupted[0].FinishedAt)
	assert.Nil(t, interrupted[0].ExitCode)

	again, err := st.InterruptRunning(ctx)
	require.NoError(t, err)
	assert.Empty(t, again)

	assert.ErrorIs(t, st.FinishRun(ctx, launched.RunID, Outcome{Status: StatusSucceeded, FinishedAt: dueAt}), ErrNotFound,
		"an interrupted run is terminal")
}

func TestInterruptedRunWithoutARecordedLaunchSaysItMayNeverHaveStarted(t *testing.T) {
	ctx := context.Background()
	st, dueAt := storeWithDueSchedule(t)
	_, err := st.Dispatch(ctx, "s1", dueAt, claimTheDueOccurrence)
	require.NoError(t, err)

	interrupted, err := st.InterruptRunning(ctx)

	require.NoError(t, err)
	require.Len(t, interrupted, 1)
	assert.Nil(t, interrupted[0].StartedAt)
	assert.Equal(t, reasonInterruptedBeforeLaunchWasRecorded, interrupted[0].Reason)
}
