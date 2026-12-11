// Package test holds black-box tests that run the real service binary as a
// separate process. The kill test will be built on this harness.
package test

import (
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

var (
	buildOnce sync.Once
	binPath   string
	buildErr  error
	buildOut  []byte
)

// TestMain removes the binary that buildBinary may have created.
func TestMain(m *testing.M) {
	code := m.Run()
	if binPath != "" {
		_ = os.RemoveAll(filepath.Dir(binPath))
	}
	os.Exit(code)
}

// buildBinary compiles cmd/scheduler once per test run and returns its path.
func buildBinary(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "scheduler-bin-")
		if err != nil {
			buildErr = err
			return
		}
		binPath = filepath.Join(dir, "scheduler")
		if runtime.GOOS == "windows" {
			binPath += ".exe"
		}
		cmd := exec.Command("go", "build", "-o", binPath, "./cmd/scheduler")
		cmd.Dir = ".." // module root; tests run in the package directory
		buildOut, buildErr = cmd.CombinedOutput()
	})
	require.NoError(t, buildErr, "building the service binary failed:\n%s", buildOut)
	return binPath
}

// service is one running instance of the scheduler binary.
type service struct {
	cmd     *exec.Cmd
	baseURL string
}

// startService starts the binary on a free local port and waits until
// /healthz answers. The process is killed when the test ends.
func startService(t *testing.T) *service {
	t.Helper()
	addr := freeAddr(t)

	cmd := exec.Command(buildBinary(t))
	cmd.Env = append(os.Environ(), "SCHEDULER_ADDR="+addr)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	require.NoError(t, cmd.Start())

	svc := &service{cmd: cmd, baseURL: "http://" + addr}
	t.Cleanup(svc.kill)

	require.Eventually(t, func() bool {
		resp, err := http.Get(svc.baseURL + "/healthz")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 10*time.Second, 50*time.Millisecond, "service did not become healthy")
	return svc
}

// kill stops the process immediately, with no chance to clean up. On Linux
// this is SIGKILL. It is safe to call more than once.
func (s *service) kill() {
	_ = s.cmd.Process.Kill()
	_ = s.cmd.Wait()
}

// freeAddr returns a loopback address with a port that was free a moment ago.
func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())
	return addr
}
