package api_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"scheduler-you-can-trust/internal/store"
)

func (a *testAPI) recordMissedRange(schedule store.Schedule, occurrences int) {
	a.t.Helper()
	firstDue := schedule.NextDueAt.Add(time.Hour)
	lastDue := firstDue.Add(time.Duration(occurrences-1) * time.Minute)
	_, err := a.store.Dispatch(context.Background(), schedule.ID, lastDue, func(store.Schedule, bool) (store.DispatchPlan, error) {
		return store.DispatchPlan{
			Runs:      []store.PlannedRun{{DueAt: firstDue, LastDueAt: &lastDue, OccurrenceCount: occurrences, Status: store.StatusMissed}},
			NextDueAt: lastDue.Add(time.Minute),
		}, nil
	})
	require.NoError(a.t, err)
}

func TestMetricsCountOccurrencesPerStatusAndSchedulesPerState(t *testing.T) {
	a := newTestAPI(t)
	active := a.createSchedule(`{"interval": "1m", "command": "true"}`)
	a.createSchedule(`{"interval": "1m", "command": "true", "paused": true}`)
	deleted := a.createSchedule(`{"interval": "1m", "command": "true"}`)
	require.Equal(t, http.StatusNoContent, a.do(http.MethodDelete, "/schedules/"+deleted.ID, "").Code)
	a.recordSuccessfulRuns(active, 2)
	a.recordMissedRange(active, 4)

	rec := a.do(http.MethodGet, "/metrics", "")

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "text/plain; version=0.0.4; charset=utf-8", rec.Header().Get("Content-Type"))
	assert.Equal(t, `# HELP scheduler_occurrences Due occurrences in the run history, by the status of their run.
# TYPE scheduler_occurrences gauge
scheduler_occurrences{status="running"} 0
scheduler_occurrences{status="succeeded"} 2
scheduler_occurrences{status="failed"} 0
scheduler_occurrences{status="interrupted"} 0
scheduler_occurrences{status="missed"} 4
scheduler_occurrences{status="skipped"} 0
# HELP scheduler_schedules Schedules that are not deleted, by state.
# TYPE scheduler_schedules gauge
scheduler_schedules{state="active"} 1
scheduler_schedules{state="paused"} 1
`, rec.Body.String())
}
