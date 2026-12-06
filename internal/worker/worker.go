// Package worker implements task scheduling and execution queues.
package worker

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// RunnableFunc defines the contract for executable worker functions.
type RunnableFunc func(ctx context.Context) error

// TimedWorkerConfig defines the configuration and dependencies for a timed worker.
type TimedWorkerConfig struct {
	Logger   *slog.Logger
	Interval time.Duration
	Task     RunnableFunc
}

// TimedWorker executes function on a regular interval similar to a cron job.
type TimedWorker struct {
	cfg TimedWorkerConfig
}

// NewTimedWorker contructs a timed worker with required dependencies.
func NewTimedWorker(cfg TimedWorkerConfig) *TimedWorker {
	return &TimedWorker{
		cfg: cfg,
	}
}

// Run coordinates execution of the timed worker first on startup and then on the defined interval.
func (w *TimedWorker) Run(ctx context.Context) {
	w.cfg.Logger.InfoContext(ctx, "starting timed worker execution loop")

	// Run initially
	timer := time.NewTimer(0)
	defer timer.Stop()

	nextWindow := time.Now()
	consecutiveErrors := 0

	for {
		select {
		case <-ctx.Done():
			w.cfg.Logger.InfoContext(ctx, "timed worker shutting down cleanly")
			return

		case <-timer.C:
			nextWindow = nextWindow.Add(w.cfg.Interval)

			cycleCtx, cancel := context.WithDeadline(ctx, nextWindow)
			err := w.cfg.Task(cycleCtx)
			cancel()

			if err != nil && !errors.Is(err, context.Canceled) {
				w.cfg.Logger.WarnContext(ctx, "timed worker cycle failed", slog.Any("error", err))
				consecutiveErrors++
			} else {
				// Reset counter on a successful run
				consecutiveErrors = 0
			}

			if consecutiveErrors >= 3 {
				w.cfg.Logger.ErrorContext(ctx, "timed worker exceeded consecutive error threshold")
				return
			}

			const minCooldown = 2 * time.Minute

			// Sleep for remainder of the baseline interval
			sleepDuration := time.Until(nextWindow)
			if sleepDuration <= 0 {
				w.cfg.Logger.WarnContext(ctx, "timed worker overran cycle executing next run after minimum cooldown",
					slog.Duration("min_cooldown", minCooldown),
				)
				nextWindow = time.Now().Add(w.cfg.Interval)
				sleepDuration = minCooldown
			}

			timer.Reset(sleepDuration)
		}
	}
}
