package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"scheduler-you-can-trust/internal/api"
	"scheduler-you-can-trust/internal/scheduler"
	"scheduler-you-can-trust/internal/store"
)

const (
	defaultAddr         = ":8080"
	defaultDatabasePath = "scheduler.db"
	defaultGrace        = time.Minute
	defaultMaxRuntime   = time.Hour
	defaultDrainTimeout = 30 * time.Second
	defaultRetention    = 30 * 24 * time.Hour
	httpShutdownTimeout = 10 * time.Second

	failpointCrashAfterClaim = "crash-after-claim"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	if err := run(logger); err != nil {
		logger.Error("scheduler stopped with an error", "error", err)
		os.Exit(1)
	}
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func durationFromEnv(name string, fallback time.Duration) (time.Duration, error) {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration such as 30s or 5m, got %q", name, raw)
	}
	return value, nil
}

func schedulerConfigFromEnv() (scheduler.Config, error) {
	grace, graceErr := durationFromEnv("SCHEDULER_GRACE", defaultGrace)
	maxRuntime, maxRuntimeErr := durationFromEnv("SCHEDULER_MAX_RUNTIME", defaultMaxRuntime)
	drainTimeout, drainErr := durationFromEnv("SCHEDULER_DRAIN_TIMEOUT", defaultDrainTimeout)
	retention, retentionErr := durationFromEnv("SCHEDULER_HISTORY_RETENTION", defaultRetention)

	var failpointErr error
	failpoint := os.Getenv("SCHEDULER_FAILPOINT")
	if failpoint != "" && failpoint != failpointCrashAfterClaim {
		failpointErr = fmt.Errorf("SCHEDULER_FAILPOINT must be empty or %q, got %q", failpointCrashAfterClaim, failpoint)
	}

	return scheduler.Config{
		Grace:            grace,
		MaxRuntime:       maxRuntime,
		DrainTimeout:     drainTimeout,
		HistoryRetention: retention,
		CrashAfterClaim:  failpoint == failpointCrashAfterClaim,
	}, errors.Join(graceErr, maxRuntimeErr, drainErr, retentionErr, failpointErr)
}

func run(logger *slog.Logger) error {
	addr := envOr("SCHEDULER_ADDR", defaultAddr)
	databasePath := envOr("SCHEDULER_DB", defaultDatabasePath)
	config, err := schedulerConfigFromEnv()
	if err != nil {
		return err
	}

	st, err := store.Open(databasePath)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()

	sched := scheduler.New(st, logger, config)
	if err := sched.RecoverInterruptedRuns(context.Background()); err != nil {
		return err
	}

	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	schedulerDrained := make(chan struct{})
	go func() {
		defer close(schedulerDrained)
		sched.Run(ctx)
	}()

	srv := &http.Server{
		Handler:           api.NewHandler(st, logger),
		ReadHeaderTimeout: 5 * time.Second,
	}
	serveErr := make(chan error, 1)
	go func() {
		logger.Info("scheduler started", "addr", addr, "database", databasePath,
			"grace", config.Grace.String(), "max_runtime", config.MaxRuntime.String(), "drain_timeout", config.DrainTimeout.String(),
			"history_retention", config.HistoryRetention.String())
		serveErr <- srv.Serve(listener)
	}()

	select {
	case err := <-serveErr:
		stop()
		<-schedulerDrained
		return err
	case <-ctx.Done():
		logger.Info("shutdown signal received: no new runs are dispatched, waiting for running commands")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), httpShutdownTimeout)
	defer cancel()
	shutdownErr := srv.Shutdown(shutdownCtx)
	<-schedulerDrained
	if shutdownErr != nil {
		return shutdownErr
	}
	if err := <-serveErr; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	logger.Info("stopped cleanly")
	return nil
}
