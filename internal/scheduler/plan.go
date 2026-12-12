package scheduler

import (
	"fmt"
	"time"

	"scheduler-you-can-trust/internal/store"
)

const (
	maxOccurrencesPerDispatch = 10_000

	reasonPreviousRunStillRunning = "the previous run of this schedule was still running"
	reasonLaterOccurrenceWasDue   = "a later occurrence of this schedule was already due, and only the latest due occurrence is started"
)

func reasonPastGrace(grace time.Duration) string {
	return fmt.Sprintf("not dispatched within the grace period of %s after its due time", grace)
}

func PlanDispatch(schedule store.Schedule, previousRunStillRunning bool, now time.Time, grace time.Duration) (store.DispatchPlan, error) {
	firstDue := schedule.NextDueAt
	latestDue := firstDue
	dueBeforeLatest := firstDue
	dueCount := 1

	nextDue, err := NextDue(schedule.Definition, latestDue)
	for err == nil && !nextDue.After(now) && dueCount < maxOccurrencesPerDispatch {
		dueBeforeLatest = latestDue
		latestDue = nextDue
		dueCount++
		nextDue, err = NextDue(schedule.Definition, latestDue)
	}
	if err != nil {
		return store.DispatchPlan{}, err
	}

	plan := store.DispatchPlan{NextDueAt: nextDue}
	latestIsTooLate := now.Sub(latestDue) > grace
	moreAreDueAfterThisBatch := !nextDue.After(now)

	if latestIsTooLate {
		plan.Runs = append(plan.Runs, missedRange(firstDue, latestDue, dueCount, reasonPastGrace(grace)))
		return plan, nil
	}
	if moreAreDueAfterThisBatch {
		plan.Runs = append(plan.Runs, missedRange(firstDue, latestDue, dueCount, reasonLaterOccurrenceWasDue))
		return plan, nil
	}
	if dueCount > 1 {
		plan.Runs = append(plan.Runs, missedRange(firstDue, dueBeforeLatest, dueCount-1, reasonLaterOccurrenceWasDue))
	}
	if previousRunStillRunning {
		plan.Runs = append(plan.Runs, store.PlannedRun{
			DueAt: latestDue, OccurrenceCount: 1, Status: store.StatusSkipped, Reason: reasonPreviousRunStillRunning,
		})
		return plan, nil
	}
	plan.Runs = append(plan.Runs, store.PlannedRun{DueAt: latestDue, OccurrenceCount: 1, Status: store.StatusRunning})
	return plan, nil
}

func missedRange(firstDue, lastDue time.Time, count int, reason string) store.PlannedRun {
	missed := store.PlannedRun{
		DueAt:           firstDue,
		OccurrenceCount: count,
		Status:          store.StatusMissed,
		Reason:          reason,
	}
	if count > 1 {
		missed.LastDueAt = &lastDue
	}
	return missed
}
