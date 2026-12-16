// Package worker implements task scheduling and execution queues.
package worker

import (
	"context"
	"log/slog"
	"time"
)

const (
	defaultMinCooldown   = 2 * time.Minute
	maxConsecutiveErrors = 3
)

// RunnableFunc defines the contract for executable worker functions.
type RunnableFunc func(ctx context.Context) error

// TimedWorkerConfig defines the configuration and dependencies for a timed worker.
type TimedWorkerConfig struct {
	Logger   *slog.Logger
	Interval time.Duration
	// MinCooldown is the minimum wait applied when a cycle overruns Interval.
	// Values <= 0 default to 2 minutes.
	MinCooldown time.Duration
	Task        RunnableFunc
}

// TimedWorker executes function on a regular interval similar to a cron job.
type TimedWorker struct {
	cfg TimedWorkerConfig
}

// NewTimedWorker constructs a timed worker with required dependencies.
func NewTimedWorker(cfg TimedWorkerConfig) *TimedWorker {
	if cfg.MinCooldown <= 0 {
		cfg.MinCooldown = defaultMinCooldown
	}

	return &TimedWorker{
		cfg: cfg,
	}
}

// Run coordinates execution of the timed worker first on startup and then on the defined interval.
func (w *TimedWorker) Run(ctx context.Context) {
	w.cfg.Logger.InfoContext(ctx, "starting timed worker execution loop")

	// Fail fast if context is already canceled before startup.
	if err := ctx.Err(); err != nil {
		w.cfg.Logger.InfoContext(ctx, "timed worker aborted before startup", slog.Any("error", err))
		return
	}

	// Run once on startup and exit immediately on failure so deployment issues surface right away.
	nextWindow := time.Now().Add(w.cfg.Interval)
	if err := w.runCycle(ctx, nextWindow); err != nil {
		if ctx.Err() != nil {
			w.cfg.Logger.InfoContext(ctx, "timed worker shutting down cleanly")
			return
		}

		w.cfg.Logger.ErrorContext(ctx, "timed worker failed on startup", slog.Any("error", err))
		return
	}

	if ctx.Err() != nil {
		w.cfg.Logger.InfoContext(ctx, "timed worker shutting down cleanly")
		return
	}

	sleepDuration, nextWindow := w.nextSleep(ctx, nextWindow)
	timer := time.NewTimer(sleepDuration)
	defer timer.Stop()

	consecutiveErrors := 0

	for {
		select {
		case <-ctx.Done():
			w.cfg.Logger.InfoContext(ctx, "timed worker shutting down cleanly")
			return

		case <-timer.C:
			nextWindow = nextWindow.Add(w.cfg.Interval)
			err := w.runCycle(ctx, nextWindow)

			if ctx.Err() != nil {
				w.cfg.Logger.InfoContext(ctx, "timed worker shutting down cleanly")
				return
			}

			if err != nil {
				w.cfg.Logger.WarnContext(ctx, "timed worker cycle failed", slog.Any("error", err))
				consecutiveErrors++
			} else {
				// Reset counter on a successful run.
				consecutiveErrors = 0
			}

			if consecutiveErrors >= maxConsecutiveErrors {
				w.cfg.Logger.ErrorContext(ctx, "timed worker exceeded consecutive error threshold")
				return
			}

			sleepDuration, nextWindow = w.nextSleep(ctx, nextWindow)
			timer.Reset(sleepDuration)
		}
	}
}

func (w *TimedWorker) runCycle(ctx context.Context, deadline time.Time) error {
	cycleCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	return w.cfg.Task(cycleCtx)
}

func (w *TimedWorker) nextSleep(ctx context.Context, nextWindow time.Time) (time.Duration, time.Time) {
	if sleepDuration := time.Until(nextWindow); sleepDuration > 0 {
		return sleepDuration, nextWindow
	}

	w.cfg.Logger.WarnContext(ctx, "timed worker overran cycle; executing next run after minimum cooldown",
		slog.Duration("min_cooldown", w.cfg.MinCooldown),
	)
	return w.cfg.MinCooldown, time.Now().Add(w.cfg.MinCooldown)
}
