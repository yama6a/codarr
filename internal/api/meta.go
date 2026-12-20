package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/pontiki-ab/gokit/v3/httpserver"
	gen "github.com/yama6a/codarr/api"
	"github.com/yama6a/codarr/internal/decide"
	"github.com/yama6a/codarr/internal/pkg/domain"
	"github.com/yama6a/codarr/internal/pkg/store"
)

// GetHealth is liveness. It answers as long as the process is serving; anything
// that needs a dependency belongs in GetReady.
func (s *Server) GetHealth(w http.ResponseWriter, r *http.Request) {
	httpserver.WriteJSON(w, r, s.log, http.StatusOK, gen.Health{Status: gen.HealthStatusOk})
}

// GetReady is readiness. The database is the only hard dependency: Plex and the
// *arrs are optional and their absence is a configuration state, not an outage.
func (s *Server) GetReady(w http.ResponseWriter, r *http.Request) {
	check := gen.ReadinessCheck{Name: "database", Ok: true}

	if s.db == nil {
		check.Ok = false
		check.Message = new("no database handle wired")
	} else if err := s.db.PingContext(r.Context()); err != nil {
		check.Ok = false
		check.Message = new(err.Error())
	}

	body := gen.Readiness{Checks: []gen.ReadinessCheck{check}, Ready: check.Ok}

	if !body.Ready {
		httpserver.WriteJSON(w, r, s.log, http.StatusServiceUnavailable, body)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, body)
}

// GetVersion is the build identity, including the policy hash: changing it
// makes every tagged file eligible again (plan.md 12).
func (s *Server) GetVersion(w http.ResponseWriter, r *http.Request) {
	httpserver.WriteJSON(w, r, s.log, http.StatusOK, gen.Version{
		BuiltAt:       s.build.BuiltAt,
		Commit:        s.build.Commit,
		FfmpegVersion: strPtr(s.ffmpeg),
		GoVersion:     s.build.GoVersion,
		PolicyHash:    decide.PolicyHash(),
		Version:       s.build.Version,
	})
}

// GetStats is the library and throughput totals of plan.md 18.1.
func (s *Server) GetStats(w http.ResponseWriter, r *http.Request) {
	out, err := s.stats(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, out)
}

func (s *Server) stats(ctx context.Context) (gen.Stats, error) {
	totals, err := s.store.Stats(ctx)
	if err != nil {
		return gen.Stats{}, fmt.Errorf("read throughput stats: %w", err)
	}

	byStatus, err := s.store.CountMediaByStatus(ctx)
	if err != nil {
		return gen.Stats{}, fmt.Errorf("count media by status: %w", err)
	}

	byJobState, err := s.store.CountJobsByState(ctx)
	if err != nil {
		return gen.Stats{}, fmt.Errorf("count jobs by state: %w", err)
	}

	filesTotal := 0
	for _, n := range byStatus {
		filesTotal += n
	}

	out := gen.Stats{
		BytesIn:       totals.BytesIn,
		BytesOut:      totals.BytesOut,
		BytesSaved:    totals.BytesSaved,
		EncodeSeconds: totals.EncodeSeconds,
		FilesDone:     byStatus[domain.MediaDone],
		FilesFailed:   byStatus[domain.MediaFailed],
		FilesIgnored:  byStatus[domain.MediaIgnored],
		FilesMissing:  byStatus[domain.MediaMissing],
		FilesPending: byStatus[domain.MediaNew] + byStatus[domain.MediaAnalyzed] +
			byStatus[domain.MediaQueued] + byStatus[domain.MediaProcessing],
		FilesSkipped: byStatus[domain.MediaSkipped],
		FilesTotal:   filesTotal,
		JobsDone:     byJobState[domain.JobDone],
		JobsFailed:   byJobState[domain.JobFailed],
	}

	if totals.BytesIn > 0 {
		out.AvgSavingPct = new(float64(totals.BytesSaved) / float64(totals.BytesIn) * 100)
	}

	return out, nil
}

// ListEvents is the log view of plan.md 18.5: newest first for the initial page
// and for history, ascending from since_id for the poll that prepends.
func (s *Server) ListEvents(w http.ResponseWriter, r *http.Request, params gen.ListEventsParams) {
	limit := DefaultEventLimit
	if params.Limit != nil && *params.Limit > 0 {
		limit = min(*params.Limit, MaxEventLimit)
	}

	filter := storeEventFilter(params, limit)

	// One row over the limit is what tells has_more from "exactly a full page".
	filter.Limit = limit + 1

	rows, err := s.store.ListEvents(r.Context(), filter)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}

	items := make([]gen.Event, 0, len(rows))
	for _, e := range rows {
		items = append(items, event(e))
	}

	next := int64(0)
	if params.SinceId != nil {
		next = *params.SinceId
	}

	for _, it := range items {
		next = max(next, it.Id)
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, gen.EventPage{HasMore: hasMore, Items: items, NextSinceId: next})
}

// atLeast expands "minimum level, inclusive" into an explicit list, because levels are
// stored as text and text has no ordering that means anything.
func atLeast(level gen.EventLevel) []string {
	order := []gen.EventLevel{gen.EventLevelDebug, gen.EventLevelInfo, gen.EventLevelWarn, gen.EventLevelError}

	for i, l := range order {
		if l == level {
			out := make([]string, 0, len(order)-i)
			for _, rest := range order[i:] {
				out = append(out, string(rest))
			}

			return out
		}
	}

	return nil
}

// GetPolicy renders the hard-coded policy for read-only display (plan.md 18.4).
func (s *Server) GetPolicy(w http.ResponseWriter, r *http.Request) {
	httpserver.WriteJSON(w, r, s.log, http.StatusOK, policy())
}

func storeEventFilter(p gen.ListEventsParams, limit int) store.EventFilter {
	f := store.EventFilter{Limit: limit}

	if p.Level != nil {
		f.Level = atLeast(*p.Level)
	}

	if p.Category != nil && *p.Category != "" {
		f.Category = []string{*p.Category}
	}

	if p.SinceId != nil {
		f.SinceID = *p.SinceId
	}

	if p.BeforeId != nil {
		f.BeforeID = *p.BeforeId
	}

	f.Descending = p.SinceId == nil

	return f
}
