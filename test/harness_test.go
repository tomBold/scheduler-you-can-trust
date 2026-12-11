package test

import (
	"errors"
	"io"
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

const moduleRoot = ".."

var (
	buildOnce sync.Once
	binPath   string
	buildErr  error
	buildOut  []byte
)

func TestMain(m *testing.M) {
	code := m.Run()
	removeBuiltBinary()
	os.Exit(code)
}

func removeBuiltBinary() {
	if binPath != "" {
		_ = os.RemoveAll(filepath.Dir(binPath))
	}
}

func buildBinaryOnce(t *testing.T) string {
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
		cmd.Dir = moduleRoot
		buildOut, buildErr = cmd.CombinedOutput()
	})
	require.NoError(t, buildErr, "building the service binary failed:\n%s", buildOut)
	return binPath
}

type service struct {
	cmd     *exec.Cmd
	baseURL string
}

func startService(t *testing.T) *service {
	t.Helper()
	addr := freeLoopbackAddr(t)

	cmd := exec.Command(buildBinaryOnce(t))
	cmd.Env = append(os.Environ(), "SCHEDULER_ADDR="+addr)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	require.NoError(t, cmd.Start())

	svc := &service{cmd: cmd, baseURL: "http://" + addr}
	t.Cleanup(svc.kill)

	require.Eventually(t, svc.isHealthy, 10*time.Second, 50*time.Millisecond, "service did not become healthy")
	return svc
}

func (s *service) healthz() (status int, body string, err error) {
	resp, err := http.Get(s.baseURL + "/healthz")
	if err != nil {
		return 0, "", err
	}
	raw, readErr := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw), errors.Join(readErr, resp.Body.Close())
}

func (s *service) isHealthy() bool {
	status, _, err := s.healthz()
	return err == nil && status == http.StatusOK
}

func (s *service) kill() {
	_ = s.cmd.Process.Kill()
	_ = s.cmd.Wait()
}

func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())
	return addr
}
