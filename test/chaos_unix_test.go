//go:build unix

package test

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"scheduler-you-can-trust/internal/scheduler"
	"scheduler-you-can-trust/internal/store"
)

const (
	chaosRestartsEnv     = "CHAOS_RESTARTS"
	defaultChaosRestarts = 5
	chaosSchedules       = 3
	chaosInterval        = time.Second
	longestChaosCommand  = 2 * time.Second
	shortestUptime       = 500 * time.Millisecond
	longestUptime        = 2500 * time.Millisecond
	longestDowntime      = 3 * time.Second
)

var chaosServiceEnv = []string{"SCHEDULER_GRACE=2s", "SCHEDULER_DRAIN_TIMEOUT=500ms"}

type chaosJob struct {
	commands marker
	created  store.Schedule
}

func (m marker) scheduleThatRunsUpToTwoSecondsAndFailsAtRandom() store.Definition {
	return store.Definition{
		Name:     "appends its start, then sleeps 0 to 2 seconds and exits 0 or 1 at random, appending the exit code",
		Interval: chaosInterval.String(),
		Workdir:  m.dir,
		Command: fmt.Sprintf(`echo "start $%[1]s" >> %[2]s
roll=$(( $(od -An -N1 -tu1 /dev/urandom) ))
sleep $(( roll %% 3 ))
exit_code=$(( roll %% 2 ))
echo "end $%[1]s $exit_code" >> %[2]s
exit $exit_code`, scheduler.RunIDEnv, markerFile),
	}
}

func (m marker) exitCodePerEndedRunID(t *testing.T) map[int64]int64 {
	t.Helper()
	exitCodes := map[int64]int64{}
	for _, line := range m.lines(t) {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != "end" {
			continue
		}
		runID, err := strconv.ParseInt(fields[1], 10, 64)
		require.NoError(t, err, "marker line %q", line)
		exitCode, err := strconv.ParseInt(fields[2], 10, 64)
		require.NoError(t, err, "marker line %q", line)
		exitCodes[runID] = exitCode
	}
	return exitCodes
}

func chaosRestarts(t *testing.T) int {
	t.Helper()
	raw := os.Getenv(chaosRestartsEnv)
	if raw == "" {
		return defaultChaosRestarts
	}
	restarts, err := strconv.Atoi(raw)
	require.NoError(t, err, "%s must be a whole number", chaosRestartsEnv)
	return restarts
}

func randomDuration(shortest, longest time.Duration) time.Duration {
	return shortest + rand.N(longest-shortest)
}

func letCommandsOrphanedByTheLastKillEnd() {
	time.Sleep(longestChaosCommand)
}

func lastDueTimeOf(run store.Run) time.Time {
	if run.LastDueAt != nil {
		return *run.LastDueAt
	}
	return run.DueAt
}

func assertEveryDueOccurrenceHasExactlyOneRow(t *testing.T, created, afterChaos store.Schedule, runs []store.Run) {
	t.Helper()
	nextDue := created.NextDueAt
	for _, run := range runs {
		if !assert.Equal(t, nextDue, run.DueAt, "run %d does not cover the occurrence that follows the row before it", run.ID) {
			return
		}
		lastDue := lastDueTimeOf(run)
		assert.Equal(t, run.DueAt.Add(time.Duration(run.OccurrenceCount-1)*chaosInterval), lastDue,
			"run %d: its count and its range of due times disagree", run.ID)
		nextDue = lastDue.Add(chaosInterval)
	}
	assert.Equal(t, nextDue, afterChaos.NextDueAt, "the schedule's next due time must follow the last occurrence that has a row")
}

func (m marker) assertSavedResultsAreWhatTheCommandsDid(t *testing.T, runs []store.Run) {
	t.Helper()
	starts := m.startsPerRunID(t)
	exitCodes := m.exitCodePerEndedRunID(t)
	for _, run := range runs {
		assert.NotEqual(t, store.StatusRunning, run.Status, "run %d was left running", run.ID)
		if run.ExitCode == nil {
			assert.NotEqual(t, store.StatusSucceeded, run.Status, "run %d succeeded without an exit code", run.ID)
			continue
		}
		commandExitCode, commandEnded := exitCodes[run.ID]
		assert.Equal(t, 1, starts[run.ID], "run %d has a saved exit code, so its command ran exactly once", run.ID)
		assert.True(t, commandEnded, "run %d has a saved exit code but its command never reached its end", run.ID)
		assert.Equal(t, commandExitCode, *run.ExitCode, "run %d: saved exit code differs from the one the command exited with", run.ID)
		assert.Equal(t, commandExitCode == 0, run.Status == store.StatusSucceeded, "run %d: only exit code 0 is a success", run.ID)
	}
}

func runsPerStatus(runs []store.Run) map[string]int {
	counts := map[string]int{}
	for _, run := range runs {
		counts[run.Status]++
	}
	return counts
}

func TestChaosOfRandomRestartsAndFailingCommandsLosesNoOccurrenceAndStartsNoneTwice(t *testing.T) {
	requireShell(t)
	t.Parallel()
	databasePath := newDatabasePath(t)
	svc := startService(t, databasePath, chaosServiceEnv...)

	jobs := make([]chaosJob, chaosSchedules)
	for i := range jobs {
		commands := newMarker(t)
		jobs[i] = chaosJob{
			commands: commands,
			created:  svc.createSchedule(t, commands.scheduleThatRunsUpToTwoSecondsAndFailsAtRandom()),
		}
	}

	for restart := range chaosRestarts(t) {
		uptime := randomDuration(shortestUptime, longestUptime)
		downtime := rand.N(longestDowntime)
		killWithoutWarning := rand.IntN(2) == 0
		t.Logf("restart %d: up %s, kill without warning: %t, down %s", restart+1, uptime, killWithoutWarning, downtime)

		time.Sleep(uptime)
		if killWithoutWarning {
			svc.kill()
		} else {
			svc.stopGracefully(t)
		}
		time.Sleep(downtime)
		svc = startService(t, databasePath, chaosServiceEnv...)
	}
	letCommandsOrphanedByTheLastKillEnd()

	for _, job := range jobs {
		runs := svc.pauseAndWaitUntilNothingIsRunning(t, job.created.ID)
		afterChaos := callForJSON[store.Schedule](t, svc, http.MethodGet, "/schedules/"+job.created.ID, nil, http.StatusOK)
		t.Logf("schedule %s: %d rows, by status: %v", job.created.ID, len(runs), runsPerStatus(runs))

		job.commands.assertNoOccurrenceWasStartedTwice(t, runs)
		job.commands.assertSavedResultsAreWhatTheCommandsDid(t, runs)
		assertEveryDueOccurrenceHasExactlyOneRow(t, job.created, afterChaos, runs)
	}
}
