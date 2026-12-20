package events

import (
	"context"
	"time"

	"github.com/pontiki-ab/gokit/v3/jobmetrics"
	"github.com/yama6a/codarr/internal/pkg/clock"
	"go.uber.org/zap"
)

// PruneInterval is how often the retention bounds of plan.md 24 are applied; the
// bounds themselves live in internal/pkg/store, which owns the statements.
const PruneInterval = time.Hour

// PruneStore is the retention half of the events table.
type PruneStore interface {
	PruneEvents(ctx context.Context, now time.Time) (int64, error)
}

// Pruner applies the retention bounds on a schedule.
type Pruner struct {
	store    PruneStore
	clk      clock.Clock
	log      *zap.Logger
	interval time.Duration
	job      *jobmetrics.Job
}

// NewPruner returns a Pruner. A zero interval means PruneInterval.
func NewPruner(st PruneStore, clk clock.Clock, log *zap.Logger, job *jobmetrics.Job, interval time.Duration) *Pruner {
	if interval <= 0 {
		interval = PruneInterval
	}

	return &Pruner{
		store:    st,
		clk:      clk,
		log:      log.With(zap.String("component", "events.prune")),
		interval: interval,
		job:      job,
	}
}

// Run prunes once immediately, then on every tick, and blocks until ctx ends.
func (p *Pruner) Run(ctx context.Context) error {
	p.once(ctx)

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-p.clk.After(p.interval):
			p.once(ctx)
		}
	}
}

func (p *Pruner) once(ctx context.Context) {
	started := time.Now()

	deleted, err := p.store.PruneEvents(ctx, p.clk.Now())
	if err != nil && ctx.Err() != nil {
		return
	}

	p.job.Observe(started, err)

	if err != nil {
		p.log.Error("pruning the events table failed", zap.Error(err))

		return
	}

	if deleted > 0 {
		p.log.Info("pruned the events table", zap.Int64("deleted", deleted))
	}
}
