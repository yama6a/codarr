package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/pontiki-ab/gokit/v3/httpserver"
	gen "github.com/yama6a/codarr/api"
	"github.com/yama6a/codarr/internal/pkg/domain"
	"github.com/yama6a/codarr/internal/pkg/store"
)

// MaxSelectionSize bounds an explicit id list. Beyond it the UI is expected to
// send a filter instead, which is exactly why RecheckSelectedRequest takes one.
const MaxSelectionSize = 5000

// ListMedia is the library table of plan.md 18.2: filtered, sorted and
// paginated server-side.
func (s *Server) ListMedia(w http.ResponseWriter, r *http.Request, params gen.ListMediaParams) {
	limit, offset, pageNo, pageSize := page(params.Page, params.PageSize)

	filter := store.MediaFilter{
		Query:          strings.TrimSpace(deref(params.Q)),
		ArrInstanceID:  params.ArrInstanceId,
		IncludeIgnored: true,
		Sort:           sortColumn(params.Sort),
		Descending:     descending(params.Sort),
		Limit:          limit,
		Offset:         offset,
	}

	if params.Status != nil {
		filter.Status = []domain.MediaStatus{domain.MediaStatus(*params.Status)}
	}

	if params.PlanKind != nil {
		filter.PlanKind = planKindFilter(*params.PlanKind)
	}

	if params.VideoCodec != nil && *params.VideoCodec != "" {
		filter.VideoCodec = []string{*params.VideoCodec}
	}

	if params.Provenance != nil {
		filter.Provenance = []domain.Provenance{domain.Provenance(*params.Provenance)}
	}

	rows, total, err := s.store.ListMediaFiles(r.Context(), filter)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	names, err := s.instanceNames(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	items := make([]gen.MediaListItem, 0, len(rows))
	for _, m := range rows {
		items = append(items, mediaListItem(m, instanceName(names, m.ArrInstanceID)))
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, gen.MediaPage{Items: items, Page: pageNo, PageSize: pageSize, Total: total})
}

// GetMediaFile is one file with its plan and probe output, which is what the
// detail modal renders (18.3).
func (s *Server) GetMediaFile(w http.ResponseWriter, r *http.Request, id gen.ID) {
	out, err := s.mediaView(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, out)
}

// AnalyzeMediaFile re-probes and re-plans one file against the current policy.
func (s *Server) AnalyzeMediaFile(w http.ResponseWriter, r *http.Request, id gen.ID) {
	media, err := s.store.GetMediaFile(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	if _, err := s.underRoots(r.Context(), media.Path); err != nil {
		s.writeError(w, r, err)

		return
	}

	if _, err := s.analyzer.Analyze(r.Context(), media.Path, domain.OriginManual); err != nil {
		s.writeError(w, r, err)

		return
	}

	out, err := s.mediaView(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, out)
}

// QueueMediaFile enqueues one file. The queue decides whether there is work to
// do; a file that plans to skip is a no-op with a reason, not an error.
func (s *Server) QueueMediaFile(w http.ResponseWriter, r *http.Request, id gen.ID) {
	res, err := s.queue.Enqueue(r.Context(), id, domain.OriginManual)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, gen.EnqueueResult{
		Enqueued:    res.Enqueued,
		JobId:       res.JobID,
		MediaFileId: res.MediaFileID,
		PlanKind:    planKindPtr(res.Planned, res.PlanKind),
		Reason:      res.Reason,
	})
}

// IgnoreMediaFile adds the file to the ignore list.
func (s *Server) IgnoreMediaFile(w http.ResponseWriter, r *http.Request, id gen.ID) {
	out, err := s.setIgnored(r.Context(), id, true)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, out)
}

// UnignoreMediaFile removes the file from the ignore list.
func (s *Server) UnignoreMediaFile(w http.ResponseWriter, r *http.Request, id gen.ID) {
	out, err := s.setIgnored(r.Context(), id, false)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, out)
}

func (s *Server) setIgnored(ctx context.Context, id int64, ignored bool) (gen.MediaDetail, error) {
	if err := s.store.SetMediaIgnored(ctx, id, ignored); err != nil {
		return gen.MediaDetail{}, fmt.Errorf("set ignored on media file %d: %w", id, err)
	}

	return s.mediaView(ctx, id)
}

func (s *Server) mediaView(ctx context.Context, id int64) (gen.MediaDetail, error) {
	media, err := s.store.GetMediaFile(ctx, id)
	if err != nil {
		return gen.MediaDetail{}, fmt.Errorf("get media file %d: %w", id, err)
	}

	names, err := s.instanceNames(ctx)
	if err != nil {
		return gen.MediaDetail{}, err
	}

	latest, err := s.latestJobID(ctx, id)
	if err != nil {
		return gen.MediaDetail{}, err
	}

	return mediaDetail(media, instanceName(names, media.ArrInstanceID), latest), nil
}

func (s *Server) latestJobID(ctx context.Context, mediaFileID int64) (*int64, error) {
	jobs, _, err := s.store.ListJobs(ctx, store.JobFilter{MediaFileID: &mediaFileID, Order: store.OrderNewest, Limit: 1})
	if err != nil {
		return nil, fmt.Errorf("list jobs for media file %d: %w", mediaFileID, err)
	}

	if len(jobs) == 0 {
		return nil, nil //nolint:nilnil // no job yet is not an error
	}

	return &jobs[0].ID, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}

	return *s
}

// sortColumn maps the spec's sort keys onto the store's whitelist. Anything
// unrecognised falls back to path rather than reaching the query.
func sortColumn(sort *gen.MediaSort) store.MediaSort {
	if sort == nil {
		return store.SortPath
	}

	switch strings.TrimPrefix(string(*sort), "-") {
	case "plan_kind":
		return store.SortPlanKind
	case "size_bytes":
		return store.SortSize
	case "status":
		return store.SortStatus
	case "updated_at":
		return store.SortUpdatedAt
	case "video_bitrate":
		return store.SortBitrate
	case "provenance":
		return store.SortProvenance
	case "codarr_processed_at":
		return store.SortProcessedAt
	default:
		return store.SortPath
	}
}

func descending(sort *gen.MediaSort) bool {
	return sort != nil && strings.HasPrefix(string(*sort), "-")
}
