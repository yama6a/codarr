package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/pontiki-ab/gokit/v3/httpserver"
	gen "github.com/yama6a/codarr/api"
	"github.com/yama6a/codarr/internal/pkg/domain"
	"github.com/yama6a/codarr/internal/pkg/store"
)

// DashboardListSize bounds each list the dashboard shows. The queue is ordered,
// so the first page is the part anyone looks at.
const DashboardListSize = 25

// ListJobs is the job history: terminal states newest finished first, the queue
// in execution order.
func (s *Server) ListJobs(w http.ResponseWriter, r *http.Request, params gen.ListJobsParams) {
	limit, offset, pageNo, pageSize := page(params.Page, params.PageSize)

	filter := store.JobFilter{MediaFileID: params.MediaFileId, Limit: limit, Offset: offset}
	if params.State != nil {
		filter.State = []domain.JobState{domain.JobState(*params.State)}
	}

	jobs, total, err := s.store.ListJobs(r.Context(), filter)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	items, err := s.jobSummaries(r.Context(), jobs)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, gen.JobPage{Items: items, Page: pageNo, PageSize: pageSize, Total: total})
}

// GetJob is one job including its transform record, which is what the detail
// modal renders for queued and completed items alike (plan.md 18.3).
func (s *Server) GetJob(w http.ResponseWriter, r *http.Request, id gen.ID) {
	out, err := s.jobView(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, out)
}

// CancelJob cancels a queued or running job. The staging file is cleaned by the
// queue; the job stays visible at the top of the list.
func (s *Server) CancelJob(w http.ResponseWriter, r *http.Request, id gen.ID) {
	if err := s.queue.Cancel(r.Context(), id); err != nil {
		s.writeError(w, r, err)

		return
	}

	out, err := s.jobView(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, out)
}

// RestartJob re-queues a cancelled or failed job ahead of everything already
// queued, and resets the interruption counter (plan.md 19.2).
func (s *Server) RestartJob(w http.ResponseWriter, r *http.Request, id gen.ID) {
	_, err := s.queue.Restart(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	out, err := s.jobView(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, out)
}

// GetQueue is the queue as the worker sees it.
func (s *Server) GetQueue(w http.ResponseWriter, r *http.Request) {
	out, err := s.queueState(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, out)
}

// PauseQueue stops new jobs starting. A running job continues (plan.md 19).
func (s *Server) PauseQueue(w http.ResponseWriter, r *http.Request) {
	if err := s.queue.Pause(r.Context()); err != nil {
		s.writeError(w, r, err)

		return
	}

	out, err := s.queueState(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, out)
}

// ResumeQueue starts consuming the queue again.
func (s *Server) ResumeQueue(w http.ResponseWriter, r *http.Request) {
	if err := s.queue.Resume(r.Context()); err != nil {
		s.writeError(w, r, err)

		return
	}

	out, err := s.queueState(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, out)
}

func (s *Server) queueState(ctx context.Context) (gen.QueueState, error) {
	paused, err := s.queue.Paused(ctx)
	if err != nil {
		return gen.QueueState{}, fmt.Errorf("read the queue pause flag: %w", err)
	}

	counts, err := s.store.CountJobsByState(ctx)
	if err != nil {
		return gen.QueueState{}, fmt.Errorf("count jobs by state: %w", err)
	}

	names := newMediaCache(s.store)

	queued, _, err := s.listState(ctx, names, DashboardListSize, domain.JobQueued)
	if err != nil {
		return gen.QueueState{}, err
	}

	awaiting, err := s.awaitingStreamEnd(ctx, names)
	if err != nil {
		return gen.QueueState{}, err
	}

	running, err := s.currentJob(ctx, names)
	if err != nil {
		return gen.QueueState{}, err
	}

	return gen.QueueState{
		AwaitingStreamEnd: awaiting,
		Depth:             counts[domain.JobQueued],
		Paused:            paused,
		Queued:            queued,
		Running:           running,
	}, nil
}

// currentJob is the one job in flight. There is exactly one worker, so at most
// one job is ever in a running state (plan.md 19).
func (s *Server) currentJob(ctx context.Context, cache *mediaCache) (*gen.JobSummary, error) {
	for _, state := range []domain.JobState{domain.JobRunning, domain.JobVerifying, domain.JobPromoting} {
		found, _, err := s.listState(ctx, cache, 1, state)
		if err != nil {
			return nil, err
		}

		if len(found) > 0 {
			return &found[0], nil
		}
	}

	return nil, nil //nolint:nilnil // an idle queue has no current job, which is not an error
}

// listState returns the first page in the state's natural order plus how many
// rows the state holds, so a capped list can say "25 of 231".
func (s *Server) listState(
	ctx context.Context, cache *mediaCache, limit int, states ...domain.JobState,
) ([]gen.JobSummary, int, error) {
	jobs, total, err := s.store.ListJobs(ctx, store.JobFilter{State: states, Limit: limit})
	if err != nil {
		return nil, 0, fmt.Errorf("list jobs: %w", err)
	}

	items, err := s.summariesWith(ctx, cache, jobs)
	if err != nil {
		return nil, 0, err
	}

	return items, total, nil
}

func (s *Server) awaitingStreamEnd(ctx context.Context, cache *mediaCache) ([]gen.AwaitingStreamEnd, error) {
	jobs, _, err := s.store.ListJobs(ctx, store.JobFilter{
		State: []domain.JobState{domain.JobAwaitingStreamEnd},
		Limit: DashboardListSize,
	})
	if err != nil {
		return nil, fmt.Errorf("list deferred jobs: %w", err)
	}

	out := make([]gen.AwaitingStreamEnd, 0, len(jobs))

	for _, j := range jobs {
		media, err := cache.get(ctx, j.MediaFileID)
		if err != nil {
			return nil, err
		}

		since := j.QueuedAt
		if j.StartedAt != nil {
			since = *j.StartedAt
		}

		out = append(out, gen.AwaitingStreamEnd{
			Filename:       filename(media.Path),
			JobId:          j.ID,
			MediaFileId:    j.MediaFileID,
			Path:           media.Path,
			SessionUser:    strPtr(j.BlockedBy),
			WaitingSeconds: int(s.clk.Now().Sub(since).Seconds()),
			WaitingSince:   since,
		})
	}

	return out, nil
}

func (s *Server) jobSummaries(ctx context.Context, jobs []domain.Job) ([]gen.JobSummary, error) {
	return s.summariesWith(ctx, newMediaCache(s.store), jobs)
}

func (s *Server) summariesWith(
	ctx context.Context, cache *mediaCache, jobs []domain.Job,
) ([]gen.JobSummary, error) {
	out := make([]gen.JobSummary, 0, len(jobs))

	for _, j := range jobs {
		media, err := cache.get(ctx, j.MediaFileID)
		if err != nil {
			return nil, err
		}

		out = append(out, jobSummary(j, media.Path))
	}

	return out, nil
}

func (s *Server) jobView(ctx context.Context, id int64) (gen.Job, error) {
	j, err := s.store.GetJob(ctx, id)
	if err != nil {
		return gen.Job{}, fmt.Errorf("get job %d: %w", id, err)
	}

	media, err := s.store.GetMediaFile(ctx, j.MediaFileID)
	if err != nil {
		return gen.Job{}, fmt.Errorf("get media file %d: %w", j.MediaFileID, err)
	}

	names, err := s.instanceNames(ctx)
	if err != nil {
		return gen.Job{}, err
	}

	return jobDetail(j, media, instanceName(names, media.ArrInstanceID)), nil
}

// mediaCache stops a list of jobs turning into one media query per row when
// several jobs point at the same file.
type mediaCache struct {
	store MediaStore
	rows  map[int64]domain.MediaFile
}

func newMediaCache(st MediaStore) *mediaCache {
	return &mediaCache{store: st, rows: map[int64]domain.MediaFile{}}
}

func (c *mediaCache) get(ctx context.Context, id int64) (domain.MediaFile, error) {
	if m, ok := c.rows[id]; ok {
		return m, nil
	}

	m, err := c.store.GetMediaFile(ctx, id)
	if err != nil {
		return domain.MediaFile{}, fmt.Errorf("get media file %d: %w", id, err)
	}

	c.rows[id] = m

	return m, nil
}

func jobSummary(j domain.Job, path string) gen.JobSummary {
	return gen.JobSummary{
		ActualSeconds:    intPtr(j.ActualSeconds),
		Attempt:          j.Attempt,
		BlockedBy:        strPtr(j.BlockedBy),
		DecodePath:       decodePathPtr(j.DecodePath),
		EncoderUsed:      encoderPtr(j.EncoderUsed),
		EstimatedSeconds: intPtr(j.EstimatedSeconds),
		FailureCode:      failureCodePtr(j.FailureCode),
		FailureMessage:   strPtr(j.FailureMessage),
		FallbackReason:   strPtr(j.FallbackReason),
		FellBack:         j.FellBack,
		FinishedAt:       j.FinishedAt,
		Id:               j.ID,
		Kind:             planKind(j.Kind),
		MediaFileId:      j.MediaFileID,
		MediaFilename:    filename(path),
		MediaPath:        path,
		Origin:           gen.JobOrigin(j.Origin),
		OutputSize:       int64Ptr(j.OutputSize),
		Priority:         j.Priority,
		ProgressFps:      floatPtr(j.ProgressFPS),
		ProgressPct:      progressPct(j),
		ProgressSpeed:    floatPtr(j.ProgressSpeed),
		QueuedAt:         j.QueuedAt,
		SourceSize:       int64Ptr(j.SourceSize),
		StartedAt:        j.StartedAt,
		State:            gen.JobState(j.State),
	}
}

func jobDetail(j domain.Job, media domain.MediaFile, instance string) gen.Job {
	return gen.Job{
		ActualSeconds:     intPtr(j.ActualSeconds),
		ArrInstanceId:     media.ArrInstanceID,
		ArrInstanceName:   strPtr(instance),
		Attempt:           j.Attempt,
		BlockedBy:         strPtr(j.BlockedBy),
		DecodePath:        decodePathPtr(j.DecodePath),
		EncoderUsed:       encoderPtr(j.EncoderUsed),
		EstimatedSeconds:  intPtr(j.EstimatedSeconds),
		FailureCode:       failureCodePtr(j.FailureCode),
		FailureMessage:    strPtr(j.FailureMessage),
		FallbackReason:    strPtr(j.FallbackReason),
		FellBack:          j.FellBack,
		FfmpegArgv:        nonNilStrings(j.FfmpegArgv),
		FinishedAt:        j.FinishedAt,
		Id:                j.ID,
		Kind:              planKind(j.Kind),
		MediaFileId:       j.MediaFileID,
		MediaFilename:     filename(media.Path),
		MediaPath:         media.Path,
		Origin:            gen.JobOrigin(j.Origin),
		OutputFingerprint: strPtr(j.OutputFingerprint),
		OutputFullHash:    strPtr(j.OutputFullHash),
		OutputSize:        int64Ptr(j.OutputSize),
		Priority:          j.Priority,
		ProbeResult:       strPtr(media.ProbeJSON),
		ProgressFps:       floatPtr(j.ProgressFPS),
		ProgressPct:       progressPct(j),
		ProgressSpeed:     floatPtr(j.ProgressSpeed),
		QueuedAt:          j.QueuedAt,
		SourceSize:        int64Ptr(j.SourceSize),
		StagingPath:       strPtr(j.StagingPath),
		StartedAt:         j.StartedAt,
		State:             gen.JobState(j.State),
		StderrTail:        strPtr(j.StderrTail),
		Transform:         transformRecord(j.Transform),
		UsedTempDir:       j.UsedTempDir,
	}
}

// progressPct is nil until the job starts, so a real 0 % stays visible.
func progressPct(j domain.Job) *float64 {
	if j.StartedAt == nil {
		return nil
	}

	return &j.ProgressPct
}

func decodePathPtr(d domain.DecodePath) *gen.DecodePath {
	if d == "" {
		return nil
	}

	return new(gen.DecodePath(d))
}

func encoderPtr(e domain.Encoder) *gen.Encoder {
	if e == "" {
		return nil
	}

	return new(gen.Encoder(e))
}

func failureCodePtr(c domain.FailureCode) *gen.FailureCode {
	if c == "" {
		return nil
	}

	return new(gen.FailureCode(c))
}
