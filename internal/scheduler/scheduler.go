package scheduler

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"strconv"
	"sync"
	"time"

	"scheduler-you-can-trust/internal/executor"
	"scheduler-you-can-trust/internal/store"
)

const (
	PollInterval        = time.Second
	HistoryTrimInterval = time.Hour

	RunIDEnv = "SCHEDULER_RUN_ID"

	FailpointCrashAfterClaim   = "crash-after-claim"
	FailpointCrashAfterLaunch  = "crash-after-launch"
	FailpointCrashBeforeResult = "crash-before-result"
	FailpointExitCode          = 70
)

var Failpoints = []string{FailpointCrashAfterClaim, FailpointCrashAfterLaunch, FailpointCrashBeforeResult}

type Config struct {
	Grace            time.Duration
	MaxRuntime       time.Duration
	DrainTimeout     time.Duration
	HistoryRetention time.Duration
	Failpoint        string
}

type Scheduler struct {
	store    *store.Store
	logger   *slog.Logger
	config   Config
	inFlight sync.WaitGroup
}

func New(st *store.Store, logger *slog.Logger, config Config) *Scheduler {
	return &Scheduler{store: st, logger: logger, config: config}
}

func (s *Scheduler) RecoverInterruptedRuns(ctx context.Context) error {
	interrupted, err := s.store.InterruptRunning(ctx)
	if err != nil {
		return fmt.Errorf("mark runs left running by the previous process as interrupted: %w", err)
	}
	for _, run := range interrupted {
		s.logger.Warn("run was interrupted by a service stop and will not be dispatched again",
			"run_id", run.ID, "schedule_id", run.ScheduleID, "due_at", run.DueAt, "reason", run.Reason)
	}
	return nil
}

func (s *Scheduler) Run(ctx context.Context) {
	commandsMayRun, killCommands := context.WithCancel(context.Background())
	defer killCommands()

	ticker := time.NewTicker(PollInterval)
	defer ticker.Stop()
	trimTicker := time.NewTicker(HistoryTrimInterval)
	defer trimTicker.Stop()

	s.trimHistory()
	for ctx.Err() == nil {
		s.dispatchDue(ctx, commandsMayRun)
		select {
		case <-ctx.Done():
		case <-ticker.C:
		case <-trimTicker.C:
			s.trimHistory()
		}
	}
	s.drain(killCommands)
}

func (s *Scheduler) trimHistory() {
	cutoff := Now().Add(-s.config.HistoryRetention)
	deleted, err := s.store.DeleteFinishedRunsDueBefore(context.Background(), cutoff)
	if err != nil {
		s.logger.Error("could not remove old runs from the history", "error", err)
		return
	}
	if deleted > 0 {
		s.logger.Info("removed runs older than the history retention", "runs", deleted, "retention", s.config.HistoryRetention.String())
	}
}

func (s *Scheduler) dispatchDue(ctx, commandsMayRun context.Context) {
	now := Now()

	// Database calls here must not be cancelled by shutdown: a cancelled commit could leave it unknown whether a claim was written.
	uncancellable := context.Background()

	dueIDs, err := s.store.DueScheduleIDs(uncancellable, now)
	if err != nil {
		s.logger.Error("could not look up due schedules", "error", err)
		return
	}
	for _, scheduleID := range dueIDs {
		if ctx.Err() != nil {
			return
		}
		var plan store.DispatchPlan
		planAtThisTick := func(schedule store.Schedule, previousRunStillRunning bool) (store.DispatchPlan, error) {
			var err error
			plan, err = PlanDispatch(schedule, previousRunStillRunning, now, s.config.Grace)
			return plan, err
		}
		claim, err := s.store.Dispatch(uncancellable, scheduleID, now, planAtThisTick)
		if err != nil {
			s.logger.Error("could not dispatch schedule", "schedule_id", scheduleID, "error", err)
			continue
		}
		s.warnAboutOccurrencesNotStarted(scheduleID, plan)
		if claim == nil {
			continue
		}
		s.crashIfFailpointIs(FailpointCrashAfterClaim, claim.RunID)
		s.inFlight.Add(1)
		go s.execute(commandsMayRun, *claim)
	}
}

func (s *Scheduler) crashIfFailpointIs(failpoint string, runID int64) {
	if s.config.Failpoint != failpoint {
		return
	}
	s.logger.Error("failpoint reached: the service exits here on purpose", "failpoint", failpoint, "run_id", runID)
	os.Exit(FailpointExitCode)
}

func (s *Scheduler) warnAboutOccurrencesNotStarted(scheduleID string, plan store.DispatchPlan) {
	for _, run := range plan.Runs {
		if run.Status == store.StatusRunning {
			continue
		}
		s.logger.Warn("occurrences were recorded in the run history and not started",
			"schedule_id", scheduleID, "status", run.Status, "occurrences", run.OccurrenceCount,
			"due_at", run.DueAt, "reason", run.Reason)
	}
}

func (s *Scheduler) execute(commandsMayRun context.Context, claim store.Claim) {
	defer s.inFlight.Done()
	ctx := context.Background()
	log := s.logger.With("run_id", claim.RunID, "schedule_id", claim.Schedule.ID)

	env := maps.Clone(claim.Schedule.Env)
	if env == nil {
		env = map[string]string{}
	}
	env[RunIDEnv] = strconv.FormatInt(claim.RunID, 10)

	result := executor.Run(commandsMayRun, executor.Command{
		Shell:      claim.Schedule.Command,
		Env:        env,
		Dir:        claim.Schedule.Workdir,
		MaxRuntime: s.config.MaxRuntime,
	}, func(startedAt time.Time) {
		s.crashIfFailpointIs(FailpointCrashAfterLaunch, claim.RunID)
		if err := s.store.MarkStarted(ctx, claim.RunID, startedAt); err != nil {
			log.Error("command started but the start time could not be saved", "error", err)
		}
	})

	s.crashIfFailpointIs(FailpointCrashBeforeResult, claim.RunID)
	outcome := s.outcomeOf(result)
	if err := s.store.FinishRun(ctx, claim.RunID, outcome); err != nil {
		log.Error("command ended but the result could not be saved; the run stays running until the next restart marks it interrupted",
			"status", outcome.Status, "error", err)
		return
	}
	log.Info("run finished", "status", outcome.Status, "reason", outcome.Reason)
}

func (s *Scheduler) outcomeOf(result executor.Result) store.Outcome {
	if result.StartErr != nil {
		return store.Outcome{
			Status:     store.StatusFailed,
			Reason:     "could not start: " + result.StartErr.Error(),
			FinishedAt: Now(),
		}
	}

	outcome := store.Outcome{
		Status:     store.StatusFailed,
		ExitCode:   result.ExitCode,
		FinishedAt: result.StartedAt.Add(result.Duration),
		Duration:   &result.Duration,

		Output:          result.Output,
		OutputTruncated: result.OutputTruncated,
	}
	switch {
	case result.TimedOut:
		outcome.Reason = fmt.Sprintf("timeout: killed after the maximum runtime of %s", s.config.MaxRuntime)
	case result.KilledAtShutdown:
		outcome.Reason = fmt.Sprintf("killed at service shutdown: still running %s after the stop signal", s.config.DrainTimeout)
	case result.ExitCode == nil:
		outcome.Reason = "terminated by signal: " + result.TerminationSignal
	case *result.ExitCode == 0:
		outcome.Status = store.StatusSucceeded
	}
	return outcome
}

func (s *Scheduler) drain(killCommands context.CancelFunc) {
	drained := make(chan struct{})
	go func() {
		s.inFlight.Wait()
		close(drained)
	}()

	select {
	case <-drained:
		return
	case <-time.After(s.config.DrainTimeout):
	}
	s.logger.Warn("commands still running after the drain timeout are being killed", "drain_timeout", s.config.DrainTimeout)
	killCommands()
	<-drained
}
