package store

import (
	"context"
	"path/filepath"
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

func failWithOutput(t *testing.T, st *Store, runID int64, finishedAt time.Time, output string, truncated bool) {
	t.Helper()
	exitCode := int64(1)
	duration := time.Second
	require.NoError(t, st.FinishRun(context.Background(), runID, Outcome{
		Status: StatusFailed, ExitCode: &exitCode, FinishedAt: finishedAt, Duration: &duration,
		Output: output, OutputTruncated: truncated,
	}))
}

func TestFinishedRunKeepsTheOutputOfItsCommand(t *testing.T) {
	ctx := context.Background()
	st, dueAt := storeWithDueSchedule(t)
	claim, err := st.Dispatch(ctx, "s1", dueAt, claimTheDueOccurrence)
	require.NoError(t, err)
	assert.Empty(t, runsOf(t, st)[0].Output, "a run has no output before it finishes")

	failWithOutput(t, st, claim.RunID, dueAt.Add(time.Second), "disk full\n", true)

	finished := runsOf(t, st)[0]
	assert.Equal(t, "disk full\n", finished.Output)
	assert.True(t, finished.OutputTruncated)
}

func TestDatabaseFromBeforeOutputWasKeptGetsTheOutputColumnsWhenItIsOpened(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "scheduler.db")
	old, err := Open(path)
	require.NoError(t, err)
	schedule := everyMinuteSchedule("s1")
	require.NoError(t, old.CreateSchedule(ctx, schedule))
	fromBefore, err := old.Dispatch(ctx, "s1", schedule.NextDueAt, claimTheDueOccurrence)
	require.NoError(t, err)
	for _, column := range runColumnsAddedAfterTheFirstSchema {
		_, err := old.db.Exec(`ALTER TABLE runs DROP COLUMN ` + column.name)
		require.NoError(t, err)
	}
	require.NoError(t, old.Close())

	upgraded := openTestStore(t, path)

	failWithOutput(t, upgraded, fromBefore.RunID, schedule.NextDueAt.Add(time.Second), "disk full\n", false)
	assert.Equal(t, "disk full\n", runsOf(t, upgraded)[0].Output)
}

func claimTheDueOccurrenceUnlessThePreviousRunIsStillRunning(schedule Schedule, previousRunStillRunning bool) (DispatchPlan, error) {
	planned := PlannedRun{DueAt: schedule.NextDueAt, OccurrenceCount: 1, Status: StatusRunning}
	if previousRunStillRunning {
		planned.Status = StatusSkipped
		planned.Reason = "previous run still running"
	}
	return DispatchPlan{Runs: []PlannedRun{planned}, NextDueAt: schedule.NextDueAt.Add(time.Minute)}, nil
}

func TestOccurrencesSkippedInARowAreSavedAsOneRangeRow(t *testing.T) {
	ctx := context.Background()
	st, firstDueAt := storeWithDueSchedule(t)
	minute := func(n int) time.Time { return firstDueAt.Add(time.Duration(n) * time.Minute) }
	dispatchAt := func(dueAt time.Time) *Claim {
		claim, err := st.Dispatch(ctx, "s1", dueAt, claimTheDueOccurrenceUnlessThePreviousRunIsStillRunning)
		require.NoError(t, err)
		return claim
	}

	longRun := dispatchAt(minute(0))
	require.NotNil(t, longRun)
	for _, skippedMinute := range []int{1, 2, 3} {
		assert.Nil(t, dispatchAt(minute(skippedMinute)))
	}

	runs := runsOf(t, st)
	require.Len(t, runs, 2, "one running row and one skipped range row")
	lastSkipped := minute(3)
	assert.Equal(t, StatusSkipped, runs[1].Status)
	assert.Equal(t, minute(1), runs[1].DueAt)
	assert.Equal(t, &lastSkipped, runs[1].LastDueAt)
	assert.Equal(t, 3, runs[1].OccurrenceCount)

	succeed(t, st, longRun.RunID, minute(3))
	require.NotNil(t, dispatchAt(minute(4)))
	assert.Nil(t, dispatchAt(minute(5)))

	runs = runsOf(t, st)
	require.Len(t, runs, 4, "a skip after a newer run starts its own row")
	assert.Equal(t, 3, runs[1].OccurrenceCount)
	assert.Equal(t, StatusSkipped, runs[3].Status)
	assert.Equal(t, minute(5), runs[3].DueAt)
	assert.Nil(t, runs[3].LastDueAt)
	assert.Equal(t, 1, runs[3].OccurrenceCount)
}

func TestTrimmingHistoryRemovesOnlyFinishedRunsThatEndedBeforeTheCutoff(t *testing.T) {
	ctx := context.Background()
	st, firstDueAt := storeWithDueSchedule(t)
	minute := func(n int) time.Time { return firstDueAt.Add(time.Duration(n) * time.Minute) }
	longAfterEverything := minute(100)
	record := func(run PlannedRun) *Claim {
		claim, err := st.Dispatch(ctx, "s1", longAfterEverything, func(Schedule, bool) (DispatchPlan, error) {
			return DispatchPlan{Runs: []PlannedRun{run}, NextDueAt: run.DueAt.Add(time.Minute)}, nil
		})
		require.NoError(t, err)
		return claim
	}
	endOfMissedRange := minute(6)

	finishedLongAgo := record(PlannedRun{DueAt: minute(0), OccurrenceCount: 1, Status: StatusRunning})
	succeed(t, st, finishedLongAgo.RunID, minute(0))
	record(PlannedRun{DueAt: minute(1), OccurrenceCount: 1, Status: StatusMissed})
	record(PlannedRun{DueAt: minute(2), OccurrenceCount: 1, Status: StatusRunning})
	record(PlannedRun{DueAt: minute(3), LastDueAt: &endOfMissedRange, OccurrenceCount: 4, Status: StatusMissed})
	record(PlannedRun{DueAt: minute(7), OccurrenceCount: 1, Status: StatusSkipped})

	deleted, err := st.DeleteFinishedRunsDueBefore(ctx, minute(5))

	require.NoError(t, err)
	assert.EqualValues(t, 2, deleted)
	var keptDueTimes []time.Time
	for _, run := range runsOf(t, st) {
		keptDueTimes = append(keptDueTimes, run.DueAt)
	}
	assert.Equal(t, []time.Time{minute(2), minute(3), minute(7)}, keptDueTimes,
		"kept: the run still running, the range that ends after the cutoff, and the recent run")
}
