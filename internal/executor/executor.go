package executor

import (
	"context"
	"os"
	"os/exec"
	"sort"
	"time"
)

type Command struct {
	Shell      string
	Env        map[string]string
	Dir        string
	MaxRuntime time.Duration
}

type Result struct {
	StartErr          error
	StartedAt         time.Time
	Duration          time.Duration
	ExitCode          *int64
	TimedOut          bool
	KilledAtShutdown  bool
	TerminationSignal string
}

func Run(ctx context.Context, command Command, onStarted func(startedAt time.Time)) Result {
	cmd := exec.Command("sh", "-c", command.Shell)
	cmd.Dir = command.Dir
	cmd.Env = append(os.Environ(), envPairs(command.Env)...)
	runInOwnProcessGroup(cmd)

	if err := cmd.Start(); err != nil {
		return Result{StartErr: err}
	}
	result := Result{StartedAt: time.Now()}
	onStarted(result.StartedAt)

	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()

	maxRuntime := time.NewTimer(command.MaxRuntime)
	defer maxRuntime.Stop()

	select {
	case <-exited:
	case <-maxRuntime.C:
		result.TimedOut = true
		killProcessGroup(cmd)
		<-exited
	case <-ctx.Done():
		result.KilledAtShutdown = true
		killProcessGroup(cmd)
		<-exited
	}

	result.Duration = time.Since(result.StartedAt)
	if cmd.ProcessState.Exited() {
		exitCode := int64(cmd.ProcessState.ExitCode())
		result.ExitCode = &exitCode
	} else {
		result.TerminationSignal = terminationSignal(cmd.ProcessState)
	}
	return result
}

func envPairs(env map[string]string) []string {
	pairs := make([]string, 0, len(env))
	for name, value := range env {
		pairs = append(pairs, name+"="+value)
	}
	sort.Strings(pairs)
	return pairs
}
