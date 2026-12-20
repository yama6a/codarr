package ingest

import (
	"context"
	"errors"
	"time"

	"github.com/pontiki-ab/gokit/v3/jobmetrics"
	"github.com/yama6a/codarr/internal/pkg/clock"
	"go.uber.org/zap"
)

// RecheckInterval bounds how long a settings change takes to be noticed when the
// schedule is off or unreadable.
const RecheckInterval = time.Minute

// Scheduler fires the daily scan of plan.md 13.2, re-reading settings.scan_cron every
// tick so a change in the UI takes effect at the next wake, not the next restart.
type Scheduler struct {
	store   ScanStore
	scanner *Scanner
	clock   clock.Clock
	logger  *zap.Logger
	job     *jobmetrics.Job
}

// NewScheduler returns a Scheduler.
func NewScheduler(st ScanStore, scanner *Scanner, clk clock.Clock, logger *zap.Logger, job *jobmetrics.Job) *Scheduler {
	return &Scheduler{
		store:   st,
		scanner: scanner,
		clock:   clk,
		logger:  logger.With(zap.String("component", "ingest.scheduler")),
		job:     job,
	}
}

// Run blocks until ctx is cancelled.
func (s *Scheduler) Run(ctx context.Context) error {
	for {
		// Checked here rather than only in the select, so the loop stays deterministic
		// when the scan itself was what got cancelled.
		if ctx.Err() != nil {
			return nil //nolint:nilerr // cancellation is how Run is meant to end
		}

		wait, fire := s.nextWait(ctx)

		select {
		case <-ctx.Done():
			return nil
		case <-s.clock.After(wait):
		}

		if !fire {
			continue
		}

		started := time.Now()

		_, err := s.scanner.ScanAll(ctx)
		if errors.Is(err, context.Canceled) {
			return nil
		}

		s.job.Observe(started, err)

		if err != nil {
			s.logger.Error("scheduled scan failed", zap.Error(err))
		}
	}
}

// A disabled or unparseable schedule sleeps a short interval instead, so fixing it in
// the UI does not need a restart.
func (s *Scheduler) nextWait(ctx context.Context) (time.Duration, bool) {
	settings, err := s.store.GetSettings(ctx)
	if err != nil {
		s.logger.Error("could not read settings, retrying", zap.Error(err))

		return RecheckInterval, false
	}

	if !settings.ScanEnabled {
		return RecheckInterval, false
	}

	schedule, err := ParseCron(settings.ScanCron)
	if err != nil {
		s.logger.Error("scan_cron is not a schedule Codarr can read, so no scan is running",
			zap.String("scan_cron", settings.ScanCron), zap.Error(err))

		return RecheckInterval, false
	}

	now := s.clock.Now()

	next := schedule.Next(now)
	if next.IsZero() {
		s.logger.Error("scan_cron matches no time in the next few years",
			zap.String("scan_cron", settings.ScanCron))

		return RecheckInterval, false
	}

	// Never sleep past the recheck interval in one go: a settings change made
	// at 04:05 should not wait until tomorrow to be noticed.
	if d := next.Sub(now); d > RecheckInterval {
		return RecheckInterval, false
	}

	return next.Sub(now), true
}
