package scheduler

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"scheduler-you-can-trust/internal/store"
)

const oneMinuteGrace = time.Minute

var firstDue = utc(2026, time.July, 1, 12, 0)

func everyTenSecondsDueAt(dueAt time.Time) store.Schedule {
	return store.Schedule{Definition: every("10s"), NextDueAt: dueAt}
}

func planAt(t *testing.T, now time.Time, previousRunStillRunning bool) store.DispatchPlan {
	t.Helper()
	plan, err := PlanDispatch(everyTenSecondsDueAt(firstDue), previousRunStillRunning, now, oneMinuteGrace)
	require.NoError(t, err)
	return plan
}

func TestOccurrenceDueNowIsClaimed(t *testing.T) {
	plan := planAt(t, firstDue, false)

	assert.Equal(t, []store.PlannedRun{
		{DueAt: firstDue, OccurrenceCount: 1, Status: store.StatusRunning},
	}, plan.Runs)
	assert.Equal(t, firstDue.Add(10*time.Second), plan.NextDueAt)
}

func TestOccurrenceIsSkippedWhileThePreviousRunIsStillRunning(t *testing.T) {
	plan := planAt(t, firstDue, true)

	require.Len(t, plan.Runs, 1)
	assert.Equal(t, store.StatusSkipped, plan.Runs[0].Status)
	assert.Equal(t, reasonPreviousRunStillRunning, plan.Runs[0].Reason)
	assert.Equal(t, firstDue.Add(10*time.Second), plan.NextDueAt)
}

func TestOccurrenceOlderThanTheGracePeriodIsMissedNotRun(t *testing.T) {
	justPastTheGracePeriod := firstDue.Add(oneMinuteGrace + time.Second)
	onlyOneWasDue := store.Schedule{Definition: every("1h"), NextDueAt: firstDue}

	plan, err := PlanDispatch(onlyOneWasDue, false, justPastTheGracePeriod, oneMinuteGrace)

	require.NoError(t, err)
	assert.Equal(t, []store.PlannedRun{
		{DueAt: firstDue, OccurrenceCount: 1, Status: store.StatusMissed, Reason: reasonPastGrace(oneMinuteGrace)},
	}, plan.Runs)
	assert.Equal(t, firstDue.Add(time.Hour), plan.NextDueAt)
}

func TestAfterDowntimeOnlyTheLatestOccurrenceRunsAndTheEarlierOnesAreOneMissedRange(t *testing.T) {
	afterThirtyFiveSecondsDown := firstDue.Add(35 * time.Second)
	lastMissed := firstDue.Add(20 * time.Second)
	latest := firstDue.Add(30 * time.Second)

	plan := planAt(t, afterThirtyFiveSecondsDown, false)

	assert.Equal(t, []store.PlannedRun{
		{DueAt: firstDue, LastDueAt: &lastMissed, OccurrenceCount: 3, Status: store.StatusMissed, Reason: reasonLaterOccurrenceWasDue},
		{DueAt: latest, OccurrenceCount: 1, Status: store.StatusRunning},
	}, plan.Runs)
	assert.Equal(t, firstDue.Add(40*time.Second), plan.NextDueAt)
}

func TestAfterLongDowntimeEveryOccurrenceIsCountedInOneMissedRange(t *testing.T) {
	twoHoursDown := firstDue.Add(2 * time.Hour)
	everyHalfHour := store.Schedule{Definition: every("30m"), NextDueAt: firstDue}
	lastMissed := firstDue.Add(2 * time.Hour)

	plan, err := PlanDispatch(everyHalfHour, false, twoHoursDown.Add(oneMinuteGrace+time.Second), oneMinuteGrace)

	require.NoError(t, err)
	assert.Equal(t, []store.PlannedRun{
		{DueAt: firstDue, LastDueAt: &lastMissed, OccurrenceCount: 5, Status: store.StatusMissed, Reason: reasonPastGrace(oneMinuteGrace)},
	}, plan.Runs)
	assert.Equal(t, firstDue.Add(150*time.Minute), plan.NextDueAt)
}

func TestVeryLongBacklogIsWorkedOffInBoundedBatchesWithoutLosingCount(t *testing.T) {
	everySecond := store.Schedule{Definition: every("1s"), NextDueAt: firstDue}
	oneDayDown := firstDue.Add(24 * time.Hour)

	plan, err := PlanDispatch(everySecond, false, oneDayDown, oneMinuteGrace)

	require.NoError(t, err)
	require.Len(t, plan.Runs, 1)
	assert.Equal(t, store.StatusMissed, plan.Runs[0].Status)
	assert.Equal(t, maxOccurrencesPerDispatch, plan.Runs[0].OccurrenceCount)
	assert.Equal(t, firstDue.Add(maxOccurrencesPerDispatch*time.Second), plan.NextDueAt,
		"the next dispatch continues exactly where this batch stopped")
}

func TestBatchThatDoesNotReachTheLatestDueOccurrenceStartsNothing(t *testing.T) {
	everySecond := store.Schedule{Definition: every("1s"), NextDueAt: firstDue}
	startOfSecondBatch := firstDue.Add(maxOccurrencesPerDispatch * time.Second)
	lastOfFirstBatch := startOfSecondBatch.Add(-time.Second)
	thirtySecondsIntoTheSecondBatch := startOfSecondBatch.Add(30 * time.Second)

	firstBatch, err := PlanDispatch(everySecond, false, thirtySecondsIntoTheSecondBatch, oneMinuteGrace)

	require.NoError(t, err)
	assert.Equal(t, []store.PlannedRun{
		{DueAt: firstDue, LastDueAt: &lastOfFirstBatch, OccurrenceCount: maxOccurrencesPerDispatch, Status: store.StatusMissed, Reason: reasonLaterOccurrenceWasDue},
	}, firstBatch.Runs, "the last occurrence of the batch is inside the grace period, but it is not the latest one that is due")
	assert.Equal(t, startOfSecondBatch, firstBatch.NextDueAt)

	everySecond.NextDueAt = firstBatch.NextDueAt
	secondBatch, err := PlanDispatch(everySecond, false, thirtySecondsIntoTheSecondBatch, oneMinuteGrace)

	require.NoError(t, err)
	lastMissed := thirtySecondsIntoTheSecondBatch.Add(-time.Second)
	assert.Equal(t, []store.PlannedRun{
		{DueAt: startOfSecondBatch, LastDueAt: &lastMissed, OccurrenceCount: 30, Status: store.StatusMissed, Reason: reasonLaterOccurrenceWasDue},
		{DueAt: thirtySecondsIntoTheSecondBatch, OccurrenceCount: 1, Status: store.StatusRunning},
	}, secondBatch.Runs)
}
