package api_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	gen "github.com/yama6a/codarr/api"
	"github.com/yama6a/codarr/internal/arr"
	"github.com/yama6a/codarr/internal/hardware"
	"github.com/yama6a/codarr/internal/ingest"
	"github.com/yama6a/codarr/internal/job"
	"github.com/yama6a/codarr/internal/pkg/domain"
	"github.com/yama6a/codarr/internal/pkg/fsx"
	"github.com/yama6a/codarr/internal/pkg/pathmap"
	"github.com/yama6a/codarr/internal/pkg/store"
	"github.com/yama6a/codarr/internal/plex"
)

type route struct {
	operation string
	target    string
	body      any
	status    int
}

func everyRoute() []route {
	mappings := []gen.PathMappingInput{{Local: "/media", Remote: "/data"}}

	return []route{
		{"GET /api/health", "/api/health", nil, 200},
		{"GET /api/ready", "/api/ready", nil, 200},
		{"GET /api/version", "/api/version", nil, 200},
		{"GET /api/policy", "/api/policy", nil, 200},
		{"GET /api/settings", "/api/settings", nil, 200},
		{"PUT /api/settings", "/api/settings", gen.SettingsUpdate{TempDir: "/tmp", QsvDevice: "/dev/dri/renderD128"}, 200},
		{"GET /api/plex", "/api/plex", nil, 200},
		{"PUT /api/plex", "/api/plex", gen.PlexConfigUpdate{PathMappings: mappings}, 200},
		{"POST /api/plex/test", "/api/plex/test", nil, 200},
		{"GET /api/plex/libraries", "/api/plex/libraries", nil, 200},
		{"POST /api/plex/resolve-path", "/api/plex/resolve-path", gen.ResolvePathRequest{Path: "/media/movies/a.mkv"}, 200},
		{"POST /api/plex/auth/start", "/api/plex/auth/start", nil, 200},
		{"GET /api/plex/auth/poll/{pin_id}", "/api/plex/auth/poll/99", nil, 200},
		{"GET /api/arr", "/api/arr", nil, 200},
		{"POST /api/arr", "/api/arr", gen.ArrInstanceCreate{Name: "radarr", Flavour: gen.FlavourRadarr, ApiKey: "key"}, 201},
		{"GET /api/arr/{id}", "/api/arr/1", nil, 200},
		{"PUT /api/arr/{id}", "/api/arr/1", gen.ArrInstanceUpdate{Name: "radarr", Flavour: gen.FlavourRadarr, PathMappings: mappings}, 200},
		{"DELETE /api/arr/{id}", "/api/arr/1", nil, 204},
		{"POST /api/arr/{id}/test", "/api/arr/1/test", nil, 200},
		{"GET /api/arr/{id}/rootfolders", "/api/arr/1/rootfolders", nil, 200},
		{"POST /api/arr/{id}/import-roots", "/api/arr/1/import-roots", nil, 200},
		{"GET /api/roots", "/api/roots", nil, 200},
		{"POST /api/roots", "/api/roots", gen.RootCreate{Path: "/media/tv"}, 201},
		{"DELETE /api/roots/{id}", "/api/roots/1", nil, 204},
		{"POST /api/roots/{id}/scan", "/api/roots/1/scan", nil, 202},
		{"GET /api/media", "/api/media?page=1&sort=-status", nil, 200},
		{"GET /api/media/{id}", "/api/media/7", nil, 200},
		{"POST /api/media/{id}/analyze", "/api/media/7/analyze", nil, 200},
		{"POST /api/media/{id}/queue", "/api/media/7/queue", nil, 200},
		{"POST /api/media/{id}/ignore", "/api/media/7/ignore", nil, 200},
		{"DELETE /api/media/{id}/ignore", "/api/media/7/ignore", nil, 200},
		{"POST /api/media/recheck-all", "/api/media/recheck-all", gen.RecheckAllRequest{}, 200},
		{"POST /api/media/recheck-selected", "/api/media/recheck-selected", gen.RecheckSelectedRequest{}, 200},
		{"POST /api/media/{id}/verify-integrity", "/api/media/7/verify-integrity", nil, 200},
		{"POST /api/media/verify-integrity", "/api/media/verify-integrity", gen.VerifyIntegrityRequest{Ids: []int64{7}}, 200},
		{"POST /api/space-sweep/preview", "/api/space-sweep/preview", nil, 200},
		{"POST /api/space-sweep/run", "/api/space-sweep/run", gen.SpaceSweepRunRequest{Confirm: true}, 200},
		{"GET /api/jobs", "/api/jobs", nil, 200},
		{"GET /api/jobs/{id}", "/api/jobs/4", nil, 200},
		{"POST /api/jobs/{id}/cancel", "/api/jobs/4/cancel", nil, 200},
		{"POST /api/jobs/{id}/restart", "/api/jobs/4/restart", nil, 200},
		{"GET /api/queue", "/api/queue", nil, 200},
		{"POST /api/queue/pause", "/api/queue/pause", nil, 200},
		{"POST /api/queue/resume", "/api/queue/resume", nil, 200},
		{"GET /api/hardware", "/api/hardware", nil, 200},
		{"POST /api/hardware/probe", "/api/hardware/probe", nil, 200},
		{"POST /api/webhook/{webhook_id}", "/api/webhook/hook-1", map[string]any{"eventType": "Test"}, 200},
		{"GET /api/stats", "/api/stats", nil, 200},
		{"GET /api/events", "/api/events", nil, 200},
		{"GET /api/completions", "/api/completions", nil, 200},
		{"GET /api/dashboard", "/api/dashboard", nil, 200},
	}
}

func newWorkingHarness(t *testing.T) *harness {
	t.Helper()

	h := newHarness(t).withRoots("/media/movies")
	dashboardStore(h)
	withWebhookInstance(h, domain.FlavourRadarr)

	instance := arrInstanceFixture()
	withArrInstance(h.store, &instance)
	withPlexConfig(h.store, &domain.PlexConfig{ClientIdentifier: "client-id"})

	h.store.GetMediaFileFunc = func(context.Context, int64) (domain.MediaFile, error) { return mediaFixture(), nil }
	h.store.GetJobFunc = func(context.Context, int64) (domain.Job, error) { return domain.Job{ID: 4, MediaFileID: 7}, nil }
	h.store.GetSettingsFunc = func(context.Context) (domain.Settings, error) { return domain.Settings{}, nil }
	h.store.UpdateSettingsFunc = func(context.Context, domain.Settings) error { return nil }
	h.store.SetPlexTestResultFunc = func(context.Context, time.Time, string) error { return nil }
	h.store.CreateArrInstanceFunc = func(_ context.Context, a domain.ArrInstance) (domain.ArrInstance, error) { return a, nil }
	h.store.DeleteArrInstanceFunc = func(context.Context, int64) error { return nil }
	h.store.SetArrTestResultFunc = func(context.Context, int64, time.Time, string) error { return nil }
	h.store.CreateRootFunc = func(_ context.Context, r domain.Root) (domain.Root, error) { return r, nil }
	h.store.DeleteRootFunc = func(context.Context, int64) error { return nil }
	h.store.GetRootFunc = func(context.Context, int64) (domain.Root, error) { return domain.Root{}, nil }
	h.store.SetMediaIgnoredFunc = func(context.Context, int64, bool) error { return nil }
	h.store.SetMediaIntegrityFunc = func(context.Context, int64, string, string, time.Time) error { return nil }
	h.store.ListEventsFunc = func(context.Context, store.EventFilter) ([]domain.Event, error) { return nil, nil }

	h.queue.EnqueueFunc = func(context.Context, int64, domain.JobOrigin) (job.EnqueueResult, error) {
		return job.EnqueueResult{}, nil
	}
	h.queue.CancelFunc = func(context.Context, int64) error { return nil }
	h.queue.RestartFunc = func(context.Context, int64) (domain.Job, error) { return domain.Job{}, nil }
	h.queue.PauseFunc = func(context.Context) error { return nil }
	h.queue.ResumeFunc = func(context.Context) error { return nil }
	h.queue.RecheckAllFunc = func(context.Context, bool) (job.RecheckResult, error) { return job.RecheckResult{}, nil }
	h.queue.RecheckFunc = func(context.Context, job.Recheck) (job.RecheckResult, error) { return job.RecheckResult{}, nil }
	h.queue.SpaceSweepPreviewFunc = func(context.Context) (job.SpaceSweepPreview, error) { return job.SpaceSweepPreview{}, nil }
	h.queue.SpaceSweepRunFunc = func(context.Context, []int64, bool) (job.SpaceSweepPreview, error) {
		return job.SpaceSweepPreview{}, nil
	}

	h.analyzer.AnalyzeFunc = func(context.Context, string, domain.JobOrigin) (ingest.Result, error) {
		return ingest.Result{}, nil
	}
	h.scanner.ScanRootFunc = func(context.Context, int64) (ingestReport, error) { return ingestReport{}, nil }
	h.webhooks.HandleFunc = func(context.Context, string, ingest.Event) (ingest.Ack, error) {
		return ingest.Ack{Received: true, Message: "ok"}, nil
	}
	h.hardware.CapabilitiesFunc = func(context.Context) (hardware.Capabilities, error) { return hardware.Capabilities{}, nil }
	h.hardware.ProbeFunc = h.hardware.CapabilitiesFunc
	h.fs.StatFunc = func(string) (fsx.FileInfo, error) { return fsx.FileInfo{Size: 1}, nil }
	h.fp.SparseFunc = func(string) (string, error) { return "xxh3-128:abc", nil }

	h.plexAuth.CreatePinFunc = func(context.Context, string) (plexPin, error) { return plexPin{ID: 99, Code: "ABCD"}, nil }
	h.plexAuth.CheckPinFunc = func(context.Context, string, int64) (plexPin, error) { return plexPin{ID: 99}, nil }
	h.plexAuth.AuthURLFunc = func(_, code string) string { return "https://app.plex.tv/auth#?code=" + code }
	h.plex.TestFunc = func(context.Context) plex.TestResult { return plex.TestResult{OK: true} }
	h.plex.SectionsFunc = func(context.Context) ([]plex.Section, error) { return []plex.Section{{Key: "1"}}, nil }
	h.arr.TestFunc = func(context.Context) arr.TestResult { return arr.TestResult{OK: true} }
	h.arr.RootFoldersFunc = func(context.Context) ([]arr.RootFolder, error) {
		return []arr.RootFolder{{ID: 1, Imported: pathmap.ImportedRoot{ArrInstanceID: 1, Path: "/media/4k", Mapped: true}}}, nil
	}

	return h
}

func TestRoutes_EachAnswersItsSuccessStatus(t *testing.T) {
	t.Parallel()

	for _, tc := range everyRoute() {
		t.Run(tc.operation, func(t *testing.T) {
			t.Parallel()

			method, _, _ := strings.Cut(tc.operation, " ")
			rec := newWorkingHarness(t).do(t, method, tc.target, tc.body)

			require.Equal(t, tc.status, rec.Code, rec.Body.String())

			if tc.status == 204 {
				require.Empty(t, rec.Body.String())

				return
			}

			require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
		})
	}
}

func TestRoutes_CoverEveryOperationOfTheSpec(t *testing.T) {
	t.Parallel()

	spec, err := gen.GetSpec()
	require.NoError(t, err)

	var want []string

	for path, item := range spec.Paths.Map() {
		for method := range item.Operations() {
			want = append(want, method+" "+path)
		}
	}

	got := make([]string, 0, len(want))
	for _, r := range everyRoute() {
		got = append(got, r.operation)
	}

	require.ElementsMatch(t, want, got)
}

func TestListPlexLibraries_KeepsANilListAsNull(t *testing.T) {
	t.Parallel()

	rec := newWorkingHarness(t).do(t, "GET", "/api/plex/libraries", nil)

	require.JSONEq(t, `[{"key":"1","locations":null,"title":"","type":""}]`, rec.Body.String())
}
