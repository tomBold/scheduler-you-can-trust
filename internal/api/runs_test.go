package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"scheduler-you-can-trust/internal/store"
)

type runsPage struct {
	Runs       []store.Run `json:"runs"`
	NextCursor *string     `json:"next_cursor"`
}

func (a *testAPI) recordSuccessfulRuns(schedule store.Schedule, count int) {
	a.t.Helper()
	ctx := context.Background()
	exitCode := int64(0)
	duration := 1500 * time.Millisecond

	for i := range count {
		dueAt := schedule.NextDueAt.Add(time.Duration(i) * time.Minute)
		claim, err := a.store.Dispatch(ctx, schedule.ID, dueAt, func(store.Schedule, bool) (store.DispatchPlan, error) {
			return store.DispatchPlan{
				Runs:      []store.PlannedRun{{DueAt: dueAt, OccurrenceCount: 1, Status: store.StatusRunning}},
				NextDueAt: dueAt.Add(time.Minute),
			}, nil
		})
		require.NoError(a.t, err)
		require.NotNil(a.t, claim)
		require.NoError(a.t, a.store.MarkStarted(ctx, claim.RunID, dueAt))
		require.NoError(a.t, a.store.FinishRun(ctx, claim.RunID, store.Outcome{
			Status: store.StatusSucceeded, ExitCode: &exitCode, FinishedAt: dueAt.Add(duration), Duration: &duration,
		}))
	}
}

func (a *testAPI) runsPage(path string) runsPage {
	a.t.Helper()
	rec := a.do(http.MethodGet, path, "")
	require.Equal(a.t, http.StatusOK, rec.Code, rec.Body.String())
	return decode[runsPage](a.t, rec)
}

func runIDs(runs []store.Run) []int64 {
	ids := make([]int64, len(runs))
	for i, run := range runs {
		ids[i] = run.ID
	}
	return ids
}

func TestRunHistoryShowsDueTimeStartDurationExitCodeAndSuccess(t *testing.T) {
	a := newTestAPI(t)
	schedule := a.createSchedule(`{"interval": "1m", "command": "make test"}`)
	a.recordSuccessfulRuns(schedule, 1)

	page := a.runsPage("/schedules/" + schedule.ID + "/runs")

	require.Len(t, page.Runs, 1)
	run := page.Runs[0]
	assert.Equal(t, schedule.NextDueAt, run.DueAt)
	assert.Equal(t, schedule.NextDueAt, *run.StartedAt)
	assert.EqualValues(t, 1500, *run.DurationMS)
	assert.EqualValues(t, 0, *run.ExitCode)
	assert.Equal(t, store.StatusSucceeded, run.Status)
	assert.Equal(t, "make test", run.Command)
	assert.Nil(t, page.NextCursor)
}

func TestRunHistoryIsNewestFirstAndPagesWithoutGapsOrRepeats(t *testing.T) {
	a := newTestAPI(t)
	schedule := a.createSchedule(`{"interval": "1m", "command": "true"}`)
	a.recordSuccessfulRuns(schedule, 5)
	path := "/schedules/" + schedule.ID + "/runs?limit=2"

	first := a.runsPage(path)
	require.NotNil(t, first.NextCursor)
	second := a.runsPage(path + "&cursor=" + *first.NextCursor)
	require.NotNil(t, second.NextCursor)
	third := a.runsPage(path + "&cursor=" + *second.NextCursor)

	assert.Equal(t, []int64{5, 4}, runIDs(first.Runs))
	assert.Equal(t, []int64{3, 2}, runIDs(second.Runs))
	assert.Equal(t, []int64{1}, runIDs(third.Runs))
	assert.Nil(t, third.NextCursor)
	assert.True(t, first.Runs[0].DueAt.After(first.Runs[1].DueAt))
}

func TestRunHistoryOfAScheduleWithoutRunsIsAnEmptyList(t *testing.T) {
	a := newTestAPI(t)
	schedule := a.createSchedule(`{"interval": "1m", "command": "true"}`)

	rec := a.do(http.MethodGet, "/schedules/"+schedule.ID+"/runs", "")

	assert.JSONEq(t, `{"runs": [], "next_cursor": null}`, rec.Body.String())
}

func TestRunHistoryStaysReadableAfterTheScheduleIsDeleted(t *testing.T) {
	a := newTestAPI(t)
	schedule := a.createSchedule(`{"interval": "1m", "command": "true"}`)
	a.recordSuccessfulRuns(schedule, 1)
	require.Equal(t, http.StatusNoContent, a.do(http.MethodDelete, "/schedules/"+schedule.ID, "").Code)

	page := a.runsPage("/schedules/" + schedule.ID + "/runs")

	assert.Len(t, page.Runs, 1)
}

func TestRunHistoryRejectsUnknownSchedulesAndBadPaging(t *testing.T) {
	a := newTestAPI(t)
	schedule := a.createSchedule(`{"interval": "1m", "command": "true"}`)
	runs := "/schedules/" + schedule.ID + "/runs"

	assert.Equal(t, http.StatusNotFound, a.do(http.MethodGet, "/schedules/unknown/runs", "").Code)
	for _, query := range []string{"?limit=0", "?limit=201", "?limit=many", "?cursor=-1", "?cursor=abc"} {
		assert.Equal(t, http.StatusBadRequest, a.do(http.MethodGet, runs+query, "").Code, query)
	}
}

func TestRunWithUnknownFieldsReportsThemAsNull(t *testing.T) {
	a := newTestAPI(t)
	schedule := a.createSchedule(`{"interval": "1m", "command": "true"}`)
	_, err := a.store.Dispatch(context.Background(), schedule.ID, schedule.NextDueAt,
		func(store.Schedule, bool) (store.DispatchPlan, error) {
			return store.DispatchPlan{
				Runs:      []store.PlannedRun{{DueAt: schedule.NextDueAt, OccurrenceCount: 1, Status: store.StatusMissed, Reason: "too late"}},
				NextDueAt: schedule.NextDueAt.Add(time.Minute),
			}, nil
		})
	require.NoError(t, err)

	rec := a.do(http.MethodGet, "/schedules/"+schedule.ID+"/runs", "")

	var page struct {
		Runs []map[string]json.RawMessage `json:"runs"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
	require.Len(t, page.Runs, 1)
	for _, field := range []string{"claimed_at", "started_at", "finished_at", "duration_ms", "exit_code", "last_due_at"} {
		assert.Equal(t, "null", string(page.Runs[0][field]), field)
	}
	assert.JSONEq(t, `"missed"`, string(page.Runs[0]["status"]))
	assert.JSONEq(t, `"too late"`, string(page.Runs[0]["reason"]))
}
