package metrics

import (
	"context"
	"errors"
	"time"

	"github.com/pontiki-ab/gokit/v3/jobmetrics"
	"github.com/yama6a/codarr/internal/pkg/clock"
	"github.com/yama6a/codarr/internal/pkg/domain"
	"github.com/yama6a/codarr/internal/pkg/store"
	"go.uber.org/zap"
)

// RefreshInterval is how often the state-derived series are re-read; it only has to
// beat the scrape, which is far less frequent than the UI's 10s poll (plan.md 18.6).
const RefreshInterval = 15 * time.Second

// Source is the state the gauges are read back out of, because a restart must not
// reset a total SQLite already knows. Counters are incremented at their own seams.
type Source interface {
	CountJobsByState(ctx context.Context) (map[domain.JobState]int, error)
	CountMediaByPlanKind(ctx context.Context) (map[domain.Kind]int, error)
	Stats(ctx context.Context) (store.Stats, error)
}

// Probe is an extra refresh step, for the series that need a live dependency
// rather than the database: plex_up, plex_active_sessions and arr_up.
type Probe func(ctx context.Context, m *Metrics)

// Refresher keeps the gauges current.
type Refresher struct {
	metrics  *Metrics
	source   Source
	clk      clock.Clock
	log      *zap.Logger
	job      *jobmetrics.Job
	interval time.Duration
	probes   []Probe
}

// NewRefresher returns a Refresher. A zero interval means RefreshInterval.
func NewRefresher(m *Metrics, src Source, clk clock.Clock, log *zap.Logger, job *jobmetrics.Job,
	interval time.Duration, probes ...Probe,
) *Refresher {
	if interval <= 0 {
		interval = RefreshInterval
	}

	return &Refresher{
		metrics:  m,
		source:   src,
		clk:      clk,
		log:      log.With(zap.String("component", "metrics")),
		job:      job,
		interval: interval,
		probes:   probes,
	}
}

// Run refreshes once, then on every tick, and blocks until ctx ends.
func (r *Refresher) Run(ctx context.Context) error {
	r.Refresh(ctx)

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-r.clk.After(r.interval):
			r.Refresh(ctx)
		}
	}
}

// Refresh reads the state-derived series once. A failure is logged and the
// previous values are kept; a scrape gap is not worth an error return. A probe
// reports a down dependency as a gauge, so it never fails the run.
func (r *Refresher) Refresh(ctx context.Context) {
	started := time.Now()

	states, statesErr := r.source.CountJobsByState(ctx)
	if statesErr != nil {
		r.warn(ctx, "counting jobs by state failed", statesErr)
	} else {
		r.metrics.SetQueueDepth(states[domain.JobQueued])
		r.metrics.SetAwaitingStreamEnd(states[domain.JobAwaitingStreamEnd])
	}

	kinds, kindsErr := r.source.CountMediaByPlanKind(ctx)
	if kindsErr != nil {
		r.warn(ctx, "counting media by plan kind failed", kindsErr)
	} else {
		r.metrics.SetFilesByPlanKind(kinds)
	}

	stats, statsErr := r.source.Stats(ctx)
	if statsErr != nil {
		r.warn(ctx, "reading throughput stats failed", statsErr)
	} else {
		r.metrics.SetBytes(stats.BytesIn, stats.BytesOut, stats.BytesSaved)
	}

	for _, p := range r.probes {
		p(ctx, r.metrics)
	}

	if ctx.Err() == nil {
		r.job.Observe(started, errors.Join(statesErr, kindsErr, statsErr))
	}
}

func (r *Refresher) warn(ctx context.Context, msg string, err error) {
	if ctx.Err() != nil {
		return
	}

	r.log.Warn(msg, zap.Error(err))
}
