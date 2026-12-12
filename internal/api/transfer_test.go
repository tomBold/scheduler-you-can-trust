package api_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"scheduler-you-can-trust/internal/store"
)

const longEnoughForTheClockToMove = 5 * time.Millisecond

func (a *testAPI) export() string {
	a.t.Helper()
	rec := a.do(http.MethodGet, "/schedules/export", "")
	require.Equal(a.t, http.StatusOK, rec.Code, rec.Body.String())
	return rec.Body.String()
}

func (a *testAPI) importFile(file string) store.ImportResult {
	a.t.Helper()
	rec := a.do(http.MethodPost, "/schedules/import", file)
	require.Equal(a.t, http.StatusOK, rec.Code, rec.Body.String())
	return decode[store.ImportResult](a.t, rec)
}

func (a *testAPI) schedule(id string) store.Schedule {
	a.t.Helper()
	rec := a.do(http.MethodGet, "/schedules/"+id, "")
	require.Equal(a.t, http.StatusOK, rec.Code, rec.Body.String())
	return decode[store.Schedule](a.t, rec)
}

func TestExportedSchedulesCanBeImportedIntoAnEmptyService(t *testing.T) {
	source := newTestAPI(t)
	source.createSchedule(`{"name": "nightly", "cron": "0 2 * * *", "timezone": "Asia/Tokyo", "command": "make test",
		"env": {"CI": "1"}, "workdir": "/srv/app"}`)
	paused := source.createSchedule(`{"name": "poll", "interval": "30s", "command": "true"}`)
	source.do(http.MethodPost, "/schedules/"+paused.ID+"/pause", "")
	exported := source.export()

	target := newTestAPI(t)
	result := target.importFile(exported)

	assert.Equal(t, store.ImportResult{Created: 2}, result)
	assert.JSONEq(t, exported, target.export())
	assert.True(t, target.schedule(paused.ID).Paused)
}

func TestImportingTheSameFileTwiceChangesNothing(t *testing.T) {
	a := newTestAPI(t)
	a.createSchedule(`{"cron": "*/5 * * * *", "command": "true"}`)
	a.createSchedule(`{"interval": "5m", "command": "true"}`)
	file := a.export()
	before := a.do(http.MethodGet, "/schedules", "").Body.String()

	time.Sleep(longEnoughForTheClockToMove)
	first := a.importFile(file)
	time.Sleep(longEnoughForTheClockToMove)
	second := a.importFile(file)

	assert.Equal(t, store.ImportResult{Updated: 2}, first)
	assert.Equal(t, first, second)
	assert.JSONEq(t, before, a.do(http.MethodGet, "/schedules", "").Body.String())
}

func TestImportReplacesTheDefinitionButKeepsTheDueTimeAndTheRunHistory(t *testing.T) {
	a := newTestAPI(t)
	created := a.createSchedule(`{"interval": "5m", "command": "old command"}`)
	a.recordSuccessfulRuns(created, 1)
	dueBeforeImport := a.schedule(created.ID).NextDueAt

	time.Sleep(longEnoughForTheClockToMove)
	a.importFile(`[{"id": "` + created.ID + `", "name": "renamed", "interval": "5m", "command": "new command"}]`)

	imported := a.schedule(created.ID)
	assert.Equal(t, "new command", imported.Command)
	assert.Equal(t, "renamed", imported.Name)
	assert.Equal(t, dueBeforeImport, imported.NextDueAt)

	history := a.runsPage("/schedules/" + created.ID + "/runs")
	require.Len(t, history.Runs, 1)
	assert.Equal(t, "old command", history.Runs[0].Command, "history keeps the command that actually ran")
}

func TestImportWithChangedTimingSchedulesFromNow(t *testing.T) {
	a := newTestAPI(t)
	created := a.createSchedule(`{"interval": "5m", "command": "true"}`)

	a.importFile(`[{"id": "` + created.ID + `", "interval": "1h", "command": "true"}]`)

	imported := a.schedule(created.ID)
	assert.Equal(t, "1h", imported.Interval)
	assert.True(t, imported.NextDueAt.After(created.NextDueAt.Add(50*time.Minute)))
}

func TestImportRestoresADeletedScheduleAndSchedulesItFromNow(t *testing.T) {
	a := newTestAPI(t)
	created := a.createSchedule(`{"interval": "5m", "command": "true"}`)
	file := a.export()
	require.Equal(t, http.StatusNoContent, a.do(http.MethodDelete, "/schedules/"+created.ID, "").Code)

	time.Sleep(longEnoughForTheClockToMove)
	result := a.importFile(file)

	assert.Equal(t, store.ImportResult{Updated: 1}, result)
	assert.True(t, a.schedule(created.ID).NextDueAt.After(created.NextDueAt))
}

func TestImportDoesNotRemoveSchedulesMissingFromTheFile(t *testing.T) {
	a := newTestAPI(t)
	existing := a.createSchedule(`{"interval": "5m", "command": "true"}`)

	result := a.importFile(`[{"id": "from-file", "interval": "1m", "command": "true"}]`)

	assert.Equal(t, store.ImportResult{Created: 1}, result)
	assert.Equal(t, existing, a.schedule(existing.ID))
	assert.Equal(t, "UTC", a.schedule("from-file").Timezone)
}

func TestImportWithOneInvalidScheduleImportsNothing(t *testing.T) {
	valid := `{"id": "valid", "interval": "1m", "command": "true"}`
	invalidFiles := map[string]string{
		"not an array":          valid,
		"missing id":            `[` + valid + `, {"interval": "1m", "command": "true"}]`,
		"unsafe id":             `[` + valid + `, {"id": "a/b", "interval": "1m", "command": "true"}]`,
		"repeated id":           `[` + valid + `, ` + valid + `]`,
		"id of the export path": `[` + valid + `, {"id": "export", "interval": "1m", "command": "true"}]`,
		"malformed cron":        `[` + valid + `, {"id": "bad", "cron": "every day", "command": "true"}]`,
		"unknown timezone":      `[` + valid + `, {"id": "bad", "cron": "* * * * *", "timezone": "Mars/Olympus", "command": "true"}]`,
		"unknown field":         `[` + valid + `, {"id": "bad", "interval": "1m", "command": "true", "next_due_at": "2026-01-01T00:00:00Z"}]`,
	}
	for name, file := range invalidFiles {
		t.Run(name, func(t *testing.T) {
			a := newTestAPI(t)

			rec := a.do(http.MethodPost, "/schedules/import", file)

			assert.Equal(t, http.StatusBadRequest, rec.Code)
			assert.NotEmpty(t, decode[map[string]string](t, rec)["error"])
			assert.JSONEq(t, `[]`, a.export())
		})
	}
}
