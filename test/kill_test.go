package test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"scheduler-you-can-trust/internal/scheduler"
	"scheduler-you-can-trust/internal/store"
)

const markerFile = "marker.txt"

type marker struct {
	dir string
}

func newMarker(t *testing.T) marker {
	t.Helper()
	return marker{dir: t.TempDir()}
}

func (m marker) everySecondSchedule(commandSeconds int) store.Definition {
	return store.Definition{
		Name:     "appends the start and the end of every run to a marker file",
		Interval: "1s",
		Workdir:  m.dir,
		Command: fmt.Sprintf(`echo "start $%[1]s" >> %[2]s; sleep %[3]d; echo "end $%[1]s" >> %[2]s`,
			scheduler.RunIDEnv, markerFile, commandSeconds),
	}
}

func (m marker) lines(t *testing.T) []string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(m.dir, markerFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)
	return strings.Split(strings.TrimSpace(string(content)), "\n")
}

func (m marker) startsPerRunID(t *testing.T) map[int64]int {
	t.Helper()
	starts := map[int64]int{}
	for _, line := range m.lines(t) {
		event, rawRunID, found := strings.Cut(line, " ")
		if !found || event != "start" {
			continue
		}
		runID, err := strconv.ParseInt(rawRunID, 10, 64)
		require.NoError(t, err, "marker line %q", line)
		starts[runID]++
	}
	return starts
}

func (m marker) assertNoOccurrenceWasStartedTwice(t *testing.T, runs []store.Run) {
	t.Helper()
	claimed := map[int64]bool{}
	runsPerDueTime := map[time.Time]int{}
	for _, run := range runs {
		claimed[run.ID] = run.ClaimedAt != nil
		runsPerDueTime[run.DueAt]++
	}
	for dueAt, count := range runsPerDueTime {
		assert.Equal(t, 1, count, "the occurrence due at %s has %d runs", dueAt, count)
	}
	for runID, starts := range m.startsPerRunID(t) {
		assert.Equal(t, 1, starts, "run %d was started %d times", runID, starts)
		assert.True(t, claimed[runID], "run %d was started without a saved claim", runID)
	}
}

func (s *service) waitForExit(t *testing.T, timeout time.Duration) (exitCode int) {
	t.Helper()
	select {
	case <-s.exited:
		return s.cmd.ProcessState.ExitCode()
	case <-time.After(timeout):
		require.FailNow(t, "service did not exit", "waited %s", timeout)
		return 0
	}
}

func waitForARunWhoseCommandHasStarted(t *testing.T, svc *service, scheduleID string, commands marker) store.Run {
	t.Helper()
	var started store.Run
	require.Eventually(t, func() bool {
		for _, run := range withStatus(svc.runsOldestFirst(t, scheduleID), store.StatusRunning) {
			if run.StartedAt != nil && commands.startsPerRunID(t)[run.ID] == 1 {
				started = run
				return true
			}
		}
		return false
	}, 30*time.Second, 50*time.Millisecond, "no command started")
	return started
}

func TestRunCutOffByKillingTheServiceIsInterruptedAndNeverStartedAgain(t *testing.T) {
	requireShell(t)
	t.Parallel()
	databasePath := newDatabasePath(t)
	commands := newMarker(t)
	beforeKill := startService(t, databasePath)
	schedule := beforeKill.createSchedule(t, commands.everySecondSchedule(2))
	midRun := waitForARunWhoseCommandHasStarted(t, beforeKill, schedule.ID, commands)

	beforeKill.kill()
	afterRestart := startService(t, databasePath)
	waitForRuns(t, afterRestart, schedule.ID, store.StatusSucceeded, 1)
	runs := afterRestart.pauseAndWaitUntilNothingIsRunning(t, schedule.ID)

	var cutOff store.Run
	for _, run := range runs {
		if run.ID == midRun.ID {
			cutOff = run
		}
	}
	assert.Equal(t, store.StatusInterrupted, cutOff.Status)
	assert.Contains(t, cutOff.Reason, "outcome is unknown")
	assert.Equal(t, midRun.StartedAt, cutOff.StartedAt)
	assert.Nil(t, cutOff.FinishedAt)
	assert.Nil(t, cutOff.DurationMS)
	assert.Nil(t, cutOff.ExitCode)

	assert.Equal(t, 1, commands.startsPerRunID(t)[cutOff.ID], "the interrupted run must not be started a second time")
	commands.assertNoOccurrenceWasStartedTwice(t, runs)
	assert.Greater(t, runs[len(runs)-1].ID, cutOff.ID, "the schedule kept running later occurrences after the restart")
}

func historyAfterTheServiceDiesAtTheFailpointInItsFirstRunAndIsRestarted(t *testing.T, failpoint string, commands marker) []store.Run {
	t.Helper()
	databasePath := newDatabasePath(t)
	diesAtFailpoint := startService(t, databasePath, "SCHEDULER_FAILPOINT="+failpoint)
	schedule := diesAtFailpoint.createSchedule(t, commands.everySecondSchedule(0))
	require.Equal(t, scheduler.FailpointExitCode, diesAtFailpoint.waitForExit(t, 15*time.Second))

	afterRestart := startService(t, databasePath)
	waitForRuns(t, afterRestart, schedule.ID, store.StatusSucceeded, 1)
	return afterRestart.pauseAndWaitUntilNothingIsRunning(t, schedule.ID)
}

func TestRunClaimedButNotYetLaunchedWhenTheServiceDiesIsInterruptedAndNeverStarted(t *testing.T) {
	requireShell(t)
	t.Parallel()
	commands := newMarker(t)

	runs := historyAfterTheServiceDiesAtTheFailpointInItsFirstRunAndIsRestarted(t, scheduler.FailpointCrashAfterClaim, commands)

	claimedOnly := runs[0]
	assert.Equal(t, store.StatusInterrupted, claimedOnly.Status)
	assert.Contains(t, claimedOnly.Reason, "may never have started")
	assert.NotNil(t, claimedOnly.ClaimedAt)
	assert.Nil(t, claimedOnly.StartedAt)
	assert.Nil(t, claimedOnly.ExitCode)

	assert.Zero(t, commands.startsPerRunID(t)[claimedOnly.ID], "a run that was claimed before the crash must never be started")
	commands.assertNoOccurrenceWasStartedTwice(t, runs)
}

func TestRunLaunchedButNotYetSavedAsStartedWhenTheServiceDiesIsInterruptedAndNeverStartedAgain(t *testing.T) {
	requireShell(t)
	t.Parallel()
	commands := newMarker(t)

	runs := historyAfterTheServiceDiesAtTheFailpointInItsFirstRunAndIsRestarted(t, scheduler.FailpointCrashAfterLaunch, commands)

	launchedOnly := runs[0]
	assert.Equal(t, store.StatusInterrupted, launchedOnly.Status)
	assert.Contains(t, launchedOnly.Reason, "may never have started")
	assert.NotNil(t, launchedOnly.ClaimedAt)
	assert.Nil(t, launchedOnly.StartedAt, "the service died before it could save the start time")
	assert.Nil(t, launchedOnly.ExitCode)

	assert.Equal(t, 1, commands.startsPerRunID(t)[launchedOnly.ID], "the command did start, and it was started exactly once")
	commands.assertNoOccurrenceWasStartedTwice(t, runs)
}

func TestRunWhoseCommandEndedButWhoseResultWasNotSavedWhenTheServiceDiesIsInterruptedAndNeverStartedAgain(t *testing.T) {
	requireShell(t)
	t.Parallel()
	commands := newMarker(t)

	runs := historyAfterTheServiceDiesAtTheFailpointInItsFirstRunAndIsRestarted(t, scheduler.FailpointCrashBeforeResult, commands)

	endedUnsaved := runs[0]
	assert.Equal(t, store.StatusInterrupted, endedUnsaved.Status)
	assert.Contains(t, endedUnsaved.Reason, "outcome is unknown")
	assert.NotNil(t, endedUnsaved.StartedAt)
	assert.Nil(t, endedUnsaved.FinishedAt, "the service died before it could save the result")
	assert.Nil(t, endedUnsaved.ExitCode)

	assert.Contains(t, commands.lines(t), fmt.Sprintf("end %d", endedUnsaved.ID), "the command ran to its end before the service died")
	assert.Equal(t, 1, commands.startsPerRunID(t)[endedUnsaved.ID], "work that was completed must not be started a second time")
	commands.assertNoOccurrenceWasStartedTwice(t, runs)
}
