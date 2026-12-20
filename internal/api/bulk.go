package api

import (
	"net/http"
	"strings"

	"github.com/pontiki-ab/gokit/v3/httpserver"
	gen "github.com/yama6a/codarr/api"
	"github.com/yama6a/codarr/internal/job"
	"github.com/yama6a/codarr/internal/pkg/domain"
	"github.com/yama6a/codarr/internal/pkg/store"
)

// Every bulk operation is dry-run first (plan.md 19): promotion is irreversible (15.5),
// so nothing here queues anything without confirm.

// RecheckAllMedia re-probes every done file and re-plans it against the current
// policy. confirm false examines everything and queues nothing.
func (s *Server) RecheckAllMedia(w http.ResponseWriter, r *http.Request) {
	var body gen.RecheckAllRequest
	if !httpserver.ReadJSON(w, r, s.log, &body, httpserver.Lenient) {
		return
	}

	res, err := s.queue.RecheckAll(r.Context(), body.Confirm)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, recheckResult(res))
}

// RecheckSelectedMedia restricts the operation to a selection or filter; an empty body
// selects nothing, so a mis-sent request cannot queue the library.
func (s *Server) RecheckSelectedMedia(w http.ResponseWriter, r *http.Request) {
	var body gen.RecheckSelectedRequest
	if !httpserver.ReadJSON(w, r, s.log, &body, httpserver.Lenient) {
		return
	}

	request, err := recheckRequest(body)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	res, err := s.queue.Recheck(r.Context(), request)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, recheckResult(res))
}

// ids and filter are mutually exclusive: accepting both leaves it ambiguous whether the
// filter narrows the ids or adds to them.
func recheckRequest(in gen.RecheckSelectedRequest) (job.Recheck, error) {
	out := job.Recheck{Confirm: in.Confirm}

	hasIDs := in.Ids != nil && len(*in.Ids) > 0
	if hasIDs && in.Filter != nil {
		return job.Recheck{}, badRequest("send either ids or filter, not both")
	}

	if hasIDs {
		if len(*in.Ids) > MaxSelectionSize {
			return job.Recheck{}, badRequest(
				"at most %d ids; use filter for a larger selection", MaxSelectionSize)
		}

		out.IDs = *in.Ids

		return out, nil
	}

	if in.Filter != nil {
		filter := mediaFilter(*in.Filter)
		out.Filter = &filter
	}

	return out, nil
}

func mediaFilter(in gen.MediaFilter) store.MediaFilter {
	out := store.MediaFilter{
		Query:          strings.TrimSpace(deref(in.Q)),
		ArrInstanceID:  in.ArrInstanceId,
		IncludeIgnored: false,
	}

	if in.Status != nil {
		out.Status = []domain.MediaStatus{domain.MediaStatus(*in.Status)}
	}

	if in.PlanKind != nil {
		out.PlanKind = planKindFilter(*in.PlanKind)
	}

	if in.VideoCodec != nil && *in.VideoCodec != "" {
		out.VideoCodec = []string{*in.VideoCodec}
	}

	if in.Provenance != nil {
		out.Provenance = []domain.Provenance{domain.Provenance(*in.Provenance)}
	}

	return out
}

func recheckResult(r job.RecheckResult) gen.RecheckResult {
	return gen.RecheckResult{
		ByPlanKind:   planKindBreakdown(r.ByPlanKind),
		Count:        r.Count,
		DryRun:       r.DryRun,
		Examined:     r.Examined,
		MediaFileIds: nonNilInt64s(r.MediaFileIDs),
		QueuedJobIds: nonNilInt64s(r.QueuedJobIDs),
	}
}

// PreviewSpaceSweep is the dry run of plan.md 11. It queues nothing.
func (s *Server) PreviewSpaceSweep(w http.ResponseWriter, r *http.Request) {
	res, err := s.queue.SpaceSweepPreview(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, sweepPreview(res))
}

// RunSpaceSweep queues the sweep. confirm must be true; false is rejected with
// 400, because every file the sweep touches is replaced and there is no undo.
func (s *Server) RunSpaceSweep(w http.ResponseWriter, r *http.Request) {
	var body gen.SpaceSweepRunRequest
	if !httpserver.ReadJSON(w, r, s.log, &body, httpserver.Lenient) {
		return
	}

	if !body.Confirm {
		s.writeError(w, r, badRequest(
			"the space reclaim sweep replaces every file it touches and cannot be undone; "+
				"send confirm true to run it"))

		return
	}

	var ids []int64
	if body.MediaFileIds != nil {
		ids = *body.MediaFileIds
	}

	if len(ids) > MaxSelectionSize {
		s.writeError(w, r, badRequest("at most %d media_file_ids", MaxSelectionSize))

		return
	}

	res, err := s.queue.SpaceSweepRun(r.Context(), ids, true)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, gen.SpaceSweepRunResult{
		ByPlanKind:           planKindBreakdown(res.ByPlanKind),
		Count:                res.Count,
		ProjectedSavingBytes: res.ProjectedSavingBytes,
		QueuedJobIds:         nonNilInt64s(res.QueuedJobIDs),
	})
}

func sweepPreview(r job.SpaceSweepPreview) gen.SpaceSweepPreview {
	candidates := make([]gen.SpaceSweepCandidate, 0, len(r.Candidates))
	for _, c := range r.Candidates {
		candidates = append(candidates, gen.SpaceSweepCandidate{
			CurrentBytes:            c.CurrentBytes,
			CurrentVideoBitrateKbps: intPtr(c.CurrentVideoBitrateKbps),
			Filename:                c.Filename,
			MediaFileId:             c.MediaFileID,
			Path:                    c.Path,
			ProjectedBytes:          c.ProjectedBytes,
			ProjectedSavingBytes:    c.ProjectedSavingBytes,
			ProjectedSavingPct:      c.ProjectedSavingPct,
			TargetVideoBitrateKbps:  intPtr(c.TargetVideoBitrateKbps),
			VideoCodec:              strPtr(c.VideoCodec),
		})
	}

	return gen.SpaceSweepPreview{
		ByPlanKind:           planKindBreakdown(r.ByPlanKind),
		Candidates:           candidates,
		Count:                r.Count,
		CurrentBytes:         r.CurrentBytes,
		Examined:             r.Examined,
		Irreversible:         true,
		ProjectedBytes:       r.ProjectedBytes,
		ProjectedSavingBytes: r.ProjectedSavingBytes,
		ProjectedSavingPct:   r.ProjectedSavingPct,
	}
}

func nonNilInt64s(in []int64) []int64 {
	if in == nil {
		return []int64{}
	}

	return in
}
