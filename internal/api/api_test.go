package api_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"scheduler-you-can-trust/internal/api"
	"scheduler-you-can-trust/internal/store"
)

type testAPI struct {
	t       *testing.T
	handler http.Handler
	store   *store.Store
}

func newTestAPI(t *testing.T) *testAPI {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "scheduler.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })

	silent := slog.New(slog.NewTextHandler(io.Discard, nil))
	return &testAPI{t: t, handler: api.NewHandler(st, silent), store: st}
}

func (a *testAPI) do(method, path, body string) *httptest.ResponseRecorder {
	a.t.Helper()
	rec := httptest.NewRecorder()
	a.handler.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rec
}

func (a *testAPI) createSchedule(body string) store.Schedule {
	a.t.Helper()
	rec := a.do(http.MethodPost, "/schedules", body)
	require.Equal(a.t, http.StatusCreated, rec.Code, rec.Body.String())
	return decode[store.Schedule](a.t, rec)
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &value), rec.Body.String())
	return value
}

func TestHealthzReportsOK(t *testing.T) {
	rec := newTestAPI(t).do(http.MethodGet, "/healthz", "")

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.JSONEq(t, `{"status":"ok"}`, rec.Body.String())
}

func TestUnknownPathIsNotFound(t *testing.T) {
	rec := newTestAPI(t).do(http.MethodGet, "/does-not-exist", "")

	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestCreateScheduleStoresItWithAFutureDueTime(t *testing.T) {
	a := newTestAPI(t)
	before := time.Now()

	created := a.createSchedule(`{
		"name": "nightly tests",
		"cron": "0 2 * * *",
		"timezone": "Europe/Berlin",
		"command": "make test",
		"env": {"CI": "1"},
		"workdir": "/srv/app"
	}`)

	assert.NotEmpty(t, created.ID)
	assert.Equal(t, "Europe/Berlin", created.Timezone)
	assert.Equal(t, map[string]string{"CI": "1"}, created.Env)
	assert.Equal(t, "/srv/app", created.Workdir)
	assert.True(t, created.NextDueAt.After(before))

	fetched := decode[store.Schedule](t, a.do(http.MethodGet, "/schedules/"+created.ID, ""))
	assert.Equal(t, created, fetched)
}

func TestCreateScheduleDefaultsTheTimezoneToUTC(t *testing.T) {
	created := newTestAPI(t).createSchedule(`{"interval": "5m", "command": "true"}`)

	assert.Equal(t, "UTC", created.Timezone)
}

func TestCreateScheduleRejectsInvalidInput(t *testing.T) {
	invalidBodies := map[string]string{
		"not JSON":          `{`,
		"unknown field":     `{"interval": "5m", "command": "true", "crom": "* * * * *"}`,
		"own id":            `{"id": "nightly", "interval": "5m", "command": "true"}`,
		"no command":        `{"interval": "5m"}`,
		"cron and interval": `{"cron": "* * * * *", "interval": "5m", "command": "true"}`,
		"malformed cron":    `{"cron": "every day", "command": "true"}`,
		"unknown timezone":  `{"cron": "* * * * *", "timezone": "Mars/Olympus", "command": "true"}`,
	}
	for name, body := range invalidBodies {
		t.Run(name, func(t *testing.T) {
			a := newTestAPI(t)

			rec := a.do(http.MethodPost, "/schedules", body)

			assert.Equal(t, http.StatusBadRequest, rec.Code)
			assert.NotEmpty(t, decode[map[string]string](t, rec)["error"])
			assert.JSONEq(t, `[]`, a.do(http.MethodGet, "/schedules", "").Body.String())
		})
	}
}

func TestListReturnsEveryScheduleThatIsNotDeleted(t *testing.T) {
	a := newTestAPI(t)
	nightly := a.createSchedule(`{"name": "nightly", "cron": "0 2 * * *", "timezone": "Europe/Berlin", "command": "make test"}`)
	licences := a.createSchedule(`{"name": "licences", "interval": "5m", "command": "true", "env": {"CI": "1"}}`)

	listed := decode[[]store.Schedule](t, a.do(http.MethodGet, "/schedules", ""))
	assert.ElementsMatch(t, []store.Schedule{nightly, licences}, listed)

	require.Equal(t, http.StatusNoContent, a.do(http.MethodDelete, "/schedules/"+nightly.ID, "").Code)
	afterDelete := decode[[]store.Schedule](t, a.do(http.MethodGet, "/schedules", ""))
	assert.Equal(t, []store.Schedule{licences}, afterDelete)
}

func TestUnknownScheduleIsNotFoundOnEveryEndpointThatTakesAnID(t *testing.T) {
	requests := map[string]struct{ method, path string }{
		"read":        {http.MethodGet, "/schedules/unknown"},
		"delete":      {http.MethodDelete, "/schedules/unknown"},
		"pause":       {http.MethodPost, "/schedules/unknown/pause"},
		"resume":      {http.MethodPost, "/schedules/unknown/resume"},
		"run history": {http.MethodGet, "/schedules/unknown/runs"},
	}
	for name, request := range requests {
		t.Run(name, func(t *testing.T) {
			rec := newTestAPI(t).do(request.method, request.path, "")

			assert.Equal(t, http.StatusNotFound, rec.Code)
			assert.NotEmpty(t, decode[map[string]string](t, rec)["error"])
		})
	}
}

func TestPauseResumeAndDeleteASchedule(t *testing.T) {
	a := newTestAPI(t)
	created := a.createSchedule(`{"interval": "5m", "command": "true"}`)
	path := "/schedules/" + created.ID

	paused := decode[store.Schedule](t, a.do(http.MethodPost, path+"/pause", ""))
	assert.True(t, paused.Paused)

	resumed := decode[store.Schedule](t, a.do(http.MethodPost, path+"/resume", ""))
	assert.False(t, resumed.Paused)
	assert.False(t, resumed.NextDueAt.Before(created.NextDueAt))

	assert.Equal(t, http.StatusNoContent, a.do(http.MethodDelete, path, "").Code)
	assert.Equal(t, http.StatusNotFound, a.do(http.MethodGet, path, "").Code)
	assert.Equal(t, http.StatusNotFound, a.do(http.MethodPost, path+"/pause", "").Code)
	assert.JSONEq(t, `[]`, a.do(http.MethodGet, "/schedules", "").Body.String())
}

func TestResumingAnActiveScheduleKeepsItsDueTime(t *testing.T) {
	a := newTestAPI(t)
	created := a.createSchedule(`{"interval": "1h", "command": "true"}`)

	rec := a.do(http.MethodPost, "/schedules/"+created.ID+"/resume", "")

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, created, decode[store.Schedule](t, rec))
}

func TestResumesSentAtTheSameTimeAllSucceed(t *testing.T) {
	a := newTestAPI(t)
	created := a.createSchedule(`{"interval": "1h", "command": "true"}`)
	path := "/schedules/" + created.ID

	for round := 0; round < 20; round++ {
		require.Equal(t, http.StatusOK, a.do(http.MethodPost, path+"/pause", "").Code)

		const resumes = 8
		codes := make(chan int, resumes)
		var wg sync.WaitGroup
		for range resumes {
			wg.Add(1)
			go func() {
				defer wg.Done()
				rec := httptest.NewRecorder()
				a.handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path+"/resume", nil))
				codes <- rec.Code
			}()
		}
		wg.Wait()
		close(codes)

		for code := range codes {
			assert.Equal(t, http.StatusOK, code, "round %d", round)
		}
	}
}
