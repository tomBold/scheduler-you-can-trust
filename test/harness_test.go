package test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"scheduler-you-can-trust/internal/store"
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
	exited  chan struct{}
	output  bytes.Buffer
}

func newDatabasePath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "scheduler.db")
}

func startService(t *testing.T, databasePath string, extraEnv ...string) *service {
	t.Helper()
	addr := freeLoopbackAddr(t)

	cmd := exec.Command(buildBinaryOnce(t))
	cmd.Env = append(os.Environ(), "SCHEDULER_ADDR="+addr, "SCHEDULER_DB="+databasePath)
	cmd.Env = append(cmd.Env, extraEnv...)

	svc := &service{cmd: cmd, baseURL: "http://" + addr, exited: make(chan struct{})}
	cmd.Stdout = &svc.output
	cmd.Stderr = &svc.output
	require.NoError(t, cmd.Start())

	go func() {
		_ = cmd.Wait()
		close(svc.exited)
	}()
	t.Cleanup(func() {
		svc.kill()
		if t.Failed() && svc.output.Len() > 0 {
			t.Logf("service log:\n%s", svc.output.String())
		}
	})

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
	<-s.exited
}

func (s *service) call(t *testing.T, method, path string, requestBody any) (status int, responseBody []byte) {
	t.Helper()
	var encoded []byte
	if requestBody != nil {
		var err error
		encoded, err = json.Marshal(requestBody)
		require.NoError(t, err)
	}
	req, err := http.NewRequest(method, s.baseURL+path, bytes.NewReader(encoded))
	require.NoError(t, err)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	responseBody, readErr := io.ReadAll(resp.Body)
	require.NoError(t, errors.Join(readErr, resp.Body.Close()))
	return resp.StatusCode, responseBody
}

func callForJSON[T any](t *testing.T, s *service, method, path string, requestBody any, wantStatus int) T {
	t.Helper()
	status, responseBody := s.call(t, method, path, requestBody)
	require.Equal(t, wantStatus, status, "%s %s: %s", method, path, responseBody)
	var value T
	require.NoError(t, json.Unmarshal(responseBody, &value), string(responseBody))
	return value
}

func (s *service) createSchedule(t *testing.T, definition store.Definition) store.Schedule {
	t.Helper()
	return callForJSON[store.Schedule](t, s, http.MethodPost, "/schedules", definition, http.StatusCreated)
}

func (s *service) pause(t *testing.T, scheduleID string) {
	t.Helper()
	callForJSON[store.Schedule](t, s, http.MethodPost, "/schedules/"+scheduleID+"/pause", nil, http.StatusOK)
}

func (s *service) runsOldestFirst(t *testing.T, scheduleID string) []store.Run {
	t.Helper()
	var runs []store.Run
	olderPage := ""
	for {
		page := callForJSON[struct {
			Runs       []store.Run `json:"runs"`
			NextCursor *string     `json:"next_cursor"`
		}](t, s, http.MethodGet, "/schedules/"+scheduleID+"/runs?limit=200"+olderPage, nil, http.StatusOK)
		runs = append(runs, page.Runs...)
		if page.NextCursor == nil {
			break
		}
		olderPage = "&cursor=" + *page.NextCursor
	}
	slices.Reverse(runs)
	return runs
}

func (s *service) pauseAndWaitUntilNothingIsRunning(t *testing.T, scheduleID string) []store.Run {
	t.Helper()
	s.pause(t, scheduleID)
	var runs []store.Run
	require.Eventually(t, func() bool {
		runs = s.runsOldestFirst(t, scheduleID)
		return len(withStatus(runs, store.StatusRunning)) == 0
	}, 30*time.Second, 100*time.Millisecond, "a run was left running")
	return runs
}

func withStatus(runs []store.Run, status string) []store.Run {
	var matching []store.Run
	for _, run := range runs {
		if run.Status == status {
			matching = append(matching, run)
		}
	}
	return matching
}

func requireShell(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh is not installed; these tests run in Docker")
	}
}

func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())
	return addr
}
