//go:build unix

package test

import (
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"scheduler-you-can-trust/internal/store"
)

func (s *service) stopGracefully(t *testing.T) {
	t.Helper()
	require.NoError(t, s.cmd.Process.Signal(syscall.SIGTERM))
	require.Zero(t, s.waitForExit(t, 20*time.Second), "a graceful stop must exit cleanly")
}

func runWithID(t *testing.T, runs []store.Run, runID int64) store.Run {
	t.Helper()
	for _, run := range runs {
		if run.ID == runID {
			return run
		}
	}
	require.FailNow(t, "run not found", "run %d", runID)
	return store.Run{}
}

func TestStopSignalLetsARunningCommandFinishAndSavesItsResult(t *testing.T) {
	requireShell(t)
	t.Parallel()
	databasePath := newDatabasePath(t)
	commands := newMarker(t)
	beforeStop := startService(t, databasePath)
	schedule := beforeStop.createSchedule(t, commands.everySecondSchedule(2))
	midRun := waitForARunWhoseCommandHasStarted(t, beforeStop, schedule.ID, commands)

	beforeStop.stopGracefully(t)
	afterRestart := startService(t, databasePath)
	runs := afterRestart.pauseAndWaitUntilNothingIsRunning(t, schedule.ID)

	finished := runWithID(t, runs, midRun.ID)
	assert.Equal(t, store.StatusSucceeded, finished.Status)
	require.NotNil(t, finished.DurationMS)
	assert.GreaterOrEqual(t, *finished.DurationMS, int64(2000))
	assert.Empty(t, withStatus(runs, store.StatusInterrupted), "a graceful stop interrupts nothing")
}

func TestStopSignalKillsACommandStillRunningAfterTheDrainTimeoutAndSavesThat(t *testing.T) {
	requireShell(t)
	t.Parallel()
	databasePath := newDatabasePath(t)
	commands := newMarker(t)
	beforeStop := startService(t, databasePath, "SCHEDULER_DRAIN_TIMEOUT=500ms")
	schedule := beforeStop.createSchedule(t, commands.everySecondSchedule(30))
	midRun := waitForARunWhoseCommandHasStarted(t, beforeStop, schedule.ID, commands)

	beforeStop.stopGracefully(t)
	afterRestart := startService(t, databasePath)
	afterRestart.pause(t, schedule.ID)

	killed := runWithID(t, afterRestart.runsOldestFirst(t, schedule.ID), midRun.ID)
	assert.Equal(t, store.StatusFailed, killed.Status)
	assert.Contains(t, killed.Reason, "killed at service shutdown")
	assert.NotNil(t, killed.FinishedAt)
	assert.Nil(t, killed.ExitCode)
}
