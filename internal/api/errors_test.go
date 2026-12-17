package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	gen "github.com/yama6a/codarr/api"
	"github.com/yama6a/codarr/internal/arr"
	"github.com/yama6a/codarr/internal/ingest"
	"github.com/yama6a/codarr/internal/job"
	"github.com/yama6a/codarr/internal/pkg/domain"
	"github.com/yama6a/codarr/internal/pkg/store"
	"github.com/yama6a/codarr/internal/plex"
)

func requireProblem(t *testing.T, rec *httptest.ResponseRecorder, want gen.Problem) {
	t.Helper()

	want.Type = "about:blank"
	want.Title = http.StatusText(want.Status)

	require.Equal(t, want.Status, rec.Code, rec.Body.String())
	require.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))

	body, err := json.Marshal(want)
	require.NoError(t, err)
	require.JSONEq(t, string(body), rec.Body.String())
}

func TestErrors_AnswerAStatusACodeAndTheWholeErrorText(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{store.ErrNotFound, 404, "not_found"},
		{ingest.ErrUnknownWebhook, 404, "unknown_webhook"},
		{ingest.ErrOutsideRoots, 400, "path_outside_roots"},
		{ingest.ErrNotAFile, 400, "not_a_file"},
		{job.ErrConfirmationRequired, 400, "confirmation_required"},
		{job.ErrNotRunning, 409, "not_running"},
		{arr.ErrUnknownFlavour, 400, "bad_request"},
		{arr.ErrBadPayload, 400, "bad_request"},
		{arr.ErrNoPathMapping, 409, "missing_path_mapping"},
		{plex.ErrNotConfigured, 409, "not_configured"},
		{arr.ErrNotConfigured, 409, "not_configured"},
		{plex.ErrUnauthorized, 502, "upstream_unauthorized"},
		{arr.ErrUnauthorized, 502, "upstream_unauthorized"},
		{plex.ErrRequestFailed, 502, "upstream_error"},
		{plex.ErrUnreadable, 502, "upstream_error"},
		{arr.ErrRequestFailed, 502, "upstream_error"},
		{arr.ErrUnreadable, 502, "upstream_error"},
		{plex.ErrNoSection, 404, "not_found"},
		{plex.ErrNoRatingKey, 404, "not_found"},
		{context.DeadlineExceeded, 503, "cancelled"},
		{context.Canceled, 503, "cancelled"},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			cause := fmt.Errorf("%w: radarr-4k: /media/movies/a.mkv", tc.err)
			h.store.GetJobFunc = func(context.Context, int64) (domain.Job, error) { return domain.Job{}, cause }

			requireProblem(t, h.do(t, "GET", "/api/jobs/4", nil), gen.Problem{
				Status: tc.status, Code: &tc.code, Detail: new("get job 4: " + cause.Error()), Instance: new("/api/jobs/4"),
			})
		})
	}
}

func TestErrors_AStatusErrorNamesTheInstanceAndItsAnswer(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	instance := arrInstanceFixture()
	withArrInstance(h.store, &instance)
	h.arr.RootFoldersFunc = func(context.Context) ([]arr.RootFolder, error) {
		return nil, &arr.StatusError{
			Instance: "radarr-4k", Method: "GET", Path: "/api/v3/rootfolder", Status: 500, Body: "database is locked",
		}
	}

	requireProblem(t, h.do(t, "GET", "/api/arr/1/rootfolders", nil), gen.Problem{
		Status:   502,
		Code:     new("upstream_error"),
		Detail:   new("list root folders: radarr-4k: GET /api/v3/rootfolder: 500 Internal Server Error: database is locked"),
		Instance: new("/api/arr/1/rootfolders"),
	})
}

func TestErrors_AnUnknownErrorHidesItsText(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.store.GetJobFunc = func(context.Context, int64) (domain.Job, error) { return domain.Job{}, errUnreadable }

	requireProblem(t, h.do(t, "GET", "/api/jobs/4", nil), gen.Problem{Status: 500, Instance: new("/api/jobs/4")})
}

func TestErrors_OnlyAServerFaultIsLoggedAndCounted(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		err   error
		level zapcore.Level
		code  string
	}{
		"not found":    {err: store.ErrNotFound},
		"upstream":     {err: plex.ErrUnreadable, level: zap.WarnLevel, code: "upstream_error"},
		"deadline":     {err: context.DeadlineExceeded, level: zap.WarnLevel, code: "cancelled"},
		"server fault": {err: errUnreadable, level: zap.ErrorLevel, code: "internal_error"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			h.store.GetJobFunc = func(context.Context, int64) (domain.Job, error) { return domain.Job{}, tc.err }

			h.do(t, "GET", "/api/jobs/4", nil)

			if tc.code == "" {
				require.Empty(t, h.logs.All())
				require.Empty(t, h.metrics.ErrorCalls())

				return
			}

			logged := h.logs.FilterMessage("request failed").All()
			require.Len(t, logged, 1)
			require.Equal(t, tc.level, logged[0].Level)
			require.Contains(t, logged[0].ContextMap()["error"], "get job 4: "+tc.err.Error())
			require.Len(t, h.metrics.ErrorCalls(), 1)
			require.Equal(t, tc.code, h.metrics.ErrorCalls()[0].Category)
		})
	}
}

func TestErrors_KeepTheMessageAHandlerWrites(t *testing.T) {
	t.Parallel()

	resolve := func(path string) (string, string, any) {
		return "POST", "/api/plex/resolve-path", gen.ResolvePathRequest{Path: path}
	}
	createRoot := func(path string) (string, string, any) {
		return "POST", "/api/roots", gen.RootCreate{Path: path}
	}
	updatePlex := func(local string) (string, string, any) {
		return "PUT", "/api/plex", gen.PlexConfigUpdate{PathMappings: []gen.PathMappingInput{{Local: local, Remote: "/data"}}}
	}
	updateSettings := func(tempDir string) (string, string, any) {
		return "PUT", "/api/settings", gen.SettingsUpdate{TempDir: tempDir}
	}

	for name, tc := range map[string]struct {
		request func(string) (string, string, any)
		path    string
		status  int
		code    string
		message string
	}{
		"relative path": {
			resolve, "media/a.mkv", 400, "bad_request", `path "media/a.mkv" must be absolute`,
		},
		"traversal": {
			resolve, "/media/../etc", 400, "path_traversal", "path /media/../etc contains a .. segment",
		},
		"outside the roots": {
			resolve, "/etc/passwd", 400, "path_outside_roots", "path /etc/passwd is not under any configured root",
		},
		"existing root": {
			createRoot, "/media/movies", 409, "root_exists", "root /media/movies already exists",
		},
		"overlapping root": {
			createRoot, "/media", 409, "root_overlaps", "root /media overlaps the existing root /media/movies",
		},
		"mapping path": {
			updatePlex, "media", 400, "bad_request",
			`local path mapping: bad_request: path "media" must be absolute`,
		},
		"mapping traversal": {
			updatePlex, "/media/../etc", 400, "bad_request",
			"local path mapping: path_traversal: path /media/../etc contains a .. segment",
		},
		"settings path": {
			updateSettings, "tmp", 400, "bad_request", `temp_dir: bad_request: path "tmp" must be absolute`,
		},
		"settings path missing": {
			updateSettings, "", 400, "bad_request", "temp_dir is required",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t).withRoots("/media/movies")
			withPlexConfig(h.store, &domain.PlexConfig{})
			h.store.GetSettingsFunc = func(context.Context) (domain.Settings, error) { return domain.Settings{}, nil }

			method, target, body := tc.request(tc.path)

			requireProblem(t, h.do(t, method, target, body), gen.Problem{
				Status: tc.status, Code: &tc.code, Detail: &tc.message, Instance: &target,
			})
		})
	}
}

func TestErrors_PollWithoutAPINFlowIsAConflict(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	withPlexConfig(h.store, &domain.PlexConfig{})

	requireProblem(t, h.do(t, "GET", "/api/plex/auth/poll/99", nil), gen.Problem{
		Status:   409,
		Code:     new("no_pin_flow"),
		Detail:   new("no PIN flow has been started"),
		Instance: new("/api/plex/auth/poll/99"),
	})
}

func TestErrors_AParameterThatDoesNotBindIs400(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"/api/jobs/four", "/api/media?page=two"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			rec := newHarness(t).do(t, "GET", path, nil)

			require.Equal(t, 400, rec.Code, rec.Body.String())
			require.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
		})
	}
}

func TestErrors_AMissingOrBrokenBodyIs400(t *testing.T) {
	t.Parallel()

	for _, route := range []string{
		"PUT /api/settings",
		"PUT /api/plex",
		"POST /api/plex/resolve-path",
		"POST /api/arr",
		"PUT /api/arr/1",
		"POST /api/roots",
		"POST /api/media/recheck-all",
		"POST /api/media/recheck-selected",
		"POST /api/media/verify-integrity",
		"POST /api/space-sweep/run",
		"POST /api/webhook/hook-1",
		"POST /api/webhook/nope",
	} {
		for name, body := range map[string]string{"missing": "", "broken": `{"confirm":`} {
			t.Run(name+" "+route, func(t *testing.T) {
				t.Parallel()

				h := newHarness(t)
				withWebhookInstance(h, domain.FlavourRadarr)

				method, path, _ := strings.Cut(route, " ")
				rec := httptest.NewRecorder()
				h.handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body)))

				require.Equal(t, 400, rec.Code, rec.Body.String())
				require.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
			})
		}
	}
}

func TestErrors_AnUnknownBodyFieldIsIgnored(t *testing.T) {
	t.Parallel()

	h := newHarness(t).withRoots("/media/movies")
	h.store.ListPlexPathMappingsFunc = func(context.Context) ([]domain.PathMapping, error) { return nil, nil }

	rec := h.do(t, "POST", "/api/plex/resolve-path", map[string]any{"path": "/media/movies/a.mkv", "later": true})

	require.Equal(t, 200, rec.Code, rec.Body.String())
}

func TestVerifyMediaIntegrityBulk_AMissingRowIsReportedAndAPathOutsideTheRootsFails(t *testing.T) {
	t.Parallel()

	h := newHarness(t).withRoots("/media/movies")
	h.store.GetMediaFileFunc = func(_ context.Context, id int64) (domain.MediaFile, error) {
		if id == 1 {
			return domain.MediaFile{}, store.ErrNotFound
		}

		return domain.MediaFile{ID: id, Path: "/etc/passwd"}, nil
	}

	got := decodeInto[gen.IntegrityBulkResult](t, h.do(t, "POST", "/api/media/verify-integrity",
		gen.VerifyIntegrityRequest{Ids: []int64{1}}), 200)
	require.Equal(t, gen.IntegrityBulkResult{Checked: 1, Mismatched: 1, Results: []gen.IntegrityResult{{
		CheckedAt: testNow, MediaFileId: 1, Message: "get media file 1: store: not found",
	}}}, got)

	rec := h.do(t, "POST", "/api/media/verify-integrity", gen.VerifyIntegrityRequest{Ids: []int64{1, 2}})
	requireProblem(t, rec, gen.Problem{
		Status:   400,
		Code:     new("path_outside_roots"),
		Detail:   new("path /etc/passwd is not under any configured root"),
		Instance: new("/api/media/verify-integrity"),
	})
}
