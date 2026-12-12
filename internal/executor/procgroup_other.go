//go:build !unix

package executor

import (
	"os"
	"os/exec"
)

func runInOwnProcessGroup(*exec.Cmd) {}

func killProcessGroup(cmd *exec.Cmd) {
	_ = cmd.Process.Kill()
}

func terminationSignal(*os.ProcessState) string {
	return ""
}
