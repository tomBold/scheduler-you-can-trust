package executor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const longerThanAnyTestShouldTake = time.Minute

func requireShell(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh is not installed; these tests run in Docker")
	}
}

func shell(script string) Command {
	return Command{Shell: script, MaxRuntime: longerThanAnyTestShouldTake}
}

func ignoreStart(time.Time) {}

func TestSuccessfulCommandReportsExitCodeZeroAndWhenItStarted(t *testing.T) {
	requireShell(t)
	var reportedStart time.Time
	before := time.Now()

	result := Run(context.Background(), shell("exit 0"), func(startedAt time.Time) { reportedStart = startedAt })

	require.NoError(t, result.StartErr)
	require.NotNil(t, result.ExitCode)
	assert.EqualValues(t, 0, *result.ExitCode)
	assert.Equal(t, result.StartedAt, reportedStart)
	assert.False(t, result.StartedAt.Before(before))
	assert.False(t, result.TimedOut)
	assert.False(t, result.KilledAtShutdown)
}

func TestFailingCommandReportsItsExitCode(t *testing.T) {
	requireShell(t)

	result := Run(context.Background(), shell("exit 3"), ignoreStart)

	require.NoError(t, result.StartErr)
	require.NotNil(t, result.ExitCode)
	assert.EqualValues(t, 3, *result.ExitCode)
}

func TestCommandRunsInItsWorkdirWithItsEnv(t *testing.T) {
	requireShell(t)
	workdir := t.TempDir()
	command := shell(`printf %s "$GREETING" > greeting.txt`)
	command.Dir = workdir
	command.Env = map[string]string{"GREETING": "hello from the schedule"}

	result := Run(context.Background(), command, ignoreStart)

	require.NoError(t, result.StartErr)
	written, err := os.ReadFile(filepath.Join(workdir, "greeting.txt"))
	require.NoError(t, err)
	assert.Equal(t, "hello from the schedule", string(written))
}

func TestCommandThatCannotStartReportsTheErrorAndNeverCallsOnStarted(t *testing.T) {
	requireShell(t)
	command := shell("exit 0")
	command.Dir = filepath.Join(t.TempDir(), "does-not-exist")
	started := false

	result := Run(context.Background(), command, func(time.Time) { started = true })

	require.Error(t, result.StartErr)
	assert.Nil(t, result.ExitCode)
	assert.False(t, started)
}

func TestCommandLongerThanMaxRuntimeIsKilled(t *testing.T) {
	requireShell(t)
	command := shell("sleep 30")
	command.MaxRuntime = 200 * time.Millisecond

	result := Run(context.Background(), command, ignoreStart)

	require.NoError(t, result.StartErr)
	assert.True(t, result.TimedOut)
	assert.Less(t, result.Duration, 10*time.Second)
}

func TestCommandIsKilledWhenTheServiceGivesUpWaitingAtShutdown(t *testing.T) {
	requireShell(t)
	ctx, shutDown := context.WithCancel(context.Background())

	result := Run(ctx, shell("sleep 30"), func(time.Time) { shutDown() })

	require.NoError(t, result.StartErr)
	assert.True(t, result.KilledAtShutdown)
	assert.False(t, result.TimedOut)
	assert.Less(t, result.Duration, 10*time.Second)
}
