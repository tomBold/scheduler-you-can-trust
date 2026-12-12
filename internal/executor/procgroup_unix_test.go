//go:build unix

package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func processIsGone(pid int) bool {
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

func TestTimeoutKillsTheProcessesTheCommandStartedToo(t *testing.T) {
	requireShell(t)
	workdir := t.TempDir()
	command := shell("sleep 30 & echo $! > child.pid; wait")
	command.Dir = workdir
	command.MaxRuntime = 500 * time.Millisecond

	result := Run(context.Background(), command, ignoreStart)

	require.True(t, result.TimedOut)
	assert.Nil(t, result.ExitCode)
	assert.Equal(t, "killed", result.TerminationSignal)

	written, err := os.ReadFile(filepath.Join(workdir, "child.pid"))
	require.NoError(t, err)
	childPID, err := strconv.Atoi(strings.TrimSpace(string(written)))
	require.NoError(t, err)
	assert.Eventually(t, func() bool { return processIsGone(childPID) }, 5*time.Second, 50*time.Millisecond,
		"the background sleep must die with the command's process group")
}
