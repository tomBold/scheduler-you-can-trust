package test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"scheduler-you-can-trust/internal/store"
)

func everySecond(command string) store.Definition {
	return store.Definition{Interval: "1s", Command: command}
}

func waitForRuns(t *testing.T, svc *service, scheduleID, status string, atLeast int) []store.Run {
	t.Helper()
	var matching []store.Run
	require.Eventually(t, func() bool {
		matching = withStatus(svc.runsOldestFirst(t, scheduleID), status)
		return len(matching) >= atLeast
	}, 30*time.Second, 100*time.Millisecond, "expected at least %d %s run(s)", atLeast, status)
	return matching
}

func TestDueScheduleRunsItsCommandAndSavesTheResult(t *testing.T) {
	requireShell(t)
	t.Parallel()
	svc := startService(t, newDatabasePath(t))
	schedule := svc.createSchedule(t, everySecond("exit 0"))

	run := waitForRuns(t, svc, schedule.ID, store.StatusSucceeded, 1)[0]

	assert.Equal(t, schedule.NextDueAt, run.DueAt)
	require.NotNil(t, run.ClaimedAt)
	require.NotNil(t, run.StartedAt)
	require.NotNil(t, run.FinishedAt)
	require.NotNil(t, run.DurationMS)
	require.NotNil(t, run.ExitCode)
	assert.False(t, run.ClaimedAt.Before(run.DueAt), "a run is never claimed before it is due")
	assert.False(t, run.StartedAt.Before(*run.ClaimedAt), "a command is never started before its run is claimed")
	assert.EqualValues(t, 0, *run.ExitCode)
	assert.Equal(t, "exit 0", run.Command)
}

func TestFailingCommandIsSavedAsFailedWithItsExitCode(t *testing.T) {
	requireShell(t)
	t.Parallel()
	svc := startService(t, newDatabasePath(t))
	schedule := svc.createSchedule(t, everySecond("exit 7"))

	run := waitForRuns(t, svc, schedule.ID, store.StatusFailed, 1)[0]

	require.NotNil(t, run.ExitCode)
	assert.EqualValues(t, 7, *run.ExitCode)
	assert.NotNil(t, run.DurationMS)
}

func TestOutputOfACommandRunInItsWorkdirWithItsEnvIsReadableInTheRunHistory(t *testing.T) {
	requireShell(t)
	t.Parallel()
	svc := startService(t, newDatabasePath(t))
	// The command reads a file by its relative name rather than printing $(pwd): a shell such as
	// Git Bash on Windows spells the same folder differently (/tmp/... instead of C:\...\Temp\...).
	workdir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workdir, "only-in-workdir.txt"), []byte("read from the workdir\n"), 0o644))

	printsEnvAndWorkdir := everySecond(`echo "region $REGION"; cat only-in-workdir.txt; echo "no licence" >&2; exit 4`)
	printsEnvAndWorkdir.Env = map[string]string{"REGION": "eu"}
	printsEnvAndWorkdir.Workdir = workdir
	schedule := svc.createSchedule(t, printsEnvAndWorkdir)

	run := waitForRuns(t, svc, schedule.ID, store.StatusFailed, 1)[0]

	assert.Equal(t, "region eu\nread from the workdir\nno licence\n", run.Output)
	assert.False(t, run.OutputTruncated)
}

func TestCommandThatCannotStartIsSavedAsFailedWithTheReason(t *testing.T) {
	requireShell(t)
	t.Parallel()
	svc := startService(t, newDatabasePath(t))
	inMissingWorkdir := everySecond("exit 0")
	inMissingWorkdir.Workdir = "/this/directory/does/not/exist"
	schedule := svc.createSchedule(t, inMissingWorkdir)

	run := waitForRuns(t, svc, schedule.ID, store.StatusFailed, 1)[0]

	assert.Contains(t, run.Reason, "could not start")
	assert.Nil(t, run.StartedAt)
	assert.Nil(t, run.ExitCode)
}

func TestCommandLongerThanTheMaxRuntimeIsKilledAndSavedAsTimeout(t *testing.T) {
	requireShell(t)
	t.Parallel()
	svc := startService(t, newDatabasePath(t), "SCHEDULER_MAX_RUNTIME=500ms")
	schedule := svc.createSchedule(t, everySecond("sleep 30"))

	run := waitForRuns(t, svc, schedule.ID, store.StatusFailed, 1)[0]

	assert.Contains(t, run.Reason, "timeout")
	assert.NotNil(t, run.StartedAt)
}

func TestPausedScheduleIsNotDispatched(t *testing.T) {
	requireShell(t)
	t.Parallel()
	svc := startService(t, newDatabasePath(t))
	schedule := svc.createSchedule(t, everySecond("exit 0"))
	svc.pause(t, schedule.ID)

	time.Sleep(2500 * time.Millisecond)

	assert.Empty(t, svc.runsOldestFirst(t, schedule.ID))
}

func TestOccurrenceIsSkippedWhileThePreviousRunIsStillRunning(t *testing.T) {
	requireShell(t)
	t.Parallel()
	svc := startService(t, newDatabasePath(t))
	schedule := svc.createSchedule(t, everySecond("sleep 3"))

	skipped := waitForRuns(t, svc, schedule.ID, store.StatusSkipped, 1)[0]

	assert.Contains(t, skipped.Reason, "previous run")
	assert.Nil(t, skipped.ClaimedAt)
	assert.Nil(t, skipped.StartedAt)

	runs := svc.runsOldestFirst(t, schedule.ID)
	assert.Equal(t, store.StatusRunning, runs[0].Status, "the first run is the one still running")
	assert.Len(t, withStatus(runs, store.StatusRunning), 1)

	var skippedRows []store.Run
	require.Eventually(t, func() bool {
		skippedRows = withStatus(svc.runsOldestFirst(t, schedule.ID), store.StatusSkipped)
		return skippedRows[0].OccurrenceCount >= 2
	}, 10*time.Second, 100*time.Millisecond, "the second skipped occurrence was not added to the first skipped row")
	skippedInARow := skippedRows[0]
	require.NotNil(t, skippedInARow.LastDueAt)
	assert.Equal(t, skippedInARow.DueAt.Add(time.Duration(skippedInARow.OccurrenceCount-1)*time.Second), *skippedInARow.LastDueAt)
}

func TestOccurrencesDueWhileTheServiceWasDownAreSavedAsOneMissedRange(t *testing.T) {
	requireShell(t)
	t.Parallel()
	databasePath := newDatabasePath(t)
	beforeDowntime := startService(t, databasePath)
	schedule := beforeDowntime.createSchedule(t, everySecond("exit 0"))
	waitForRuns(t, beforeDowntime, schedule.ID, store.StatusSucceeded, 1)

	beforeDowntime.kill()
	time.Sleep(4 * time.Second)
	afterDowntime := startService(t, databasePath)

	missed := waitForRuns(t, afterDowntime, schedule.ID, store.StatusMissed, 1)[0]
	runs := afterDowntime.pauseAndWaitUntilNothingIsRunning(t, schedule.ID)

	assert.GreaterOrEqual(t, missed.OccurrenceCount, 2)
	require.NotNil(t, missed.LastDueAt)
	assert.Equal(t, missed.DueAt.Add(time.Duration(missed.OccurrenceCount-1)*time.Second), *missed.LastDueAt)
	assert.Contains(t, missed.Reason, "a later occurrence")
	assert.Nil(t, missed.StartedAt)

	assert.Len(t, withStatus(runs, store.StatusMissed), 1, "one range row, not one row per missed second")
	for i := 1; i < len(runs); i++ {
		assert.True(t, runs[i].DueAt.After(runs[i-1].DueAt), "every row covers a later due time than the row before it")
	}
}
