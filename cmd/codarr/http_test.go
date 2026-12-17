package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
	"github.com/yama6a/codarr/internal/api"
	"github.com/yama6a/codarr/internal/web"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestPanicStillLogsRequest(t *testing.T) {
	t.Parallel()

	core, logs := observer.New(zap.DebugLevel)
	a := &app{logger: zap.New(core)}

	r := chi.NewRouter()
	a.useMiddleware(r)
	r.Get("/boom", func(http.ResponseWriter, *http.Request) { panic("boom") })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/boom", nil))

	require.Equal(t, http.StatusInternalServerError, rec.Code)

	entries := logs.FilterMessage("request").All()
	require.Len(t, entries, 1)
	require.Equal(t, zap.DebugLevel, entries[0].Level)
	require.EqualValues(t, http.StatusInternalServerError, entries[0].ContextMap()["status"])
}

func TestRouter_OnlyAnUnknownAPIPathIsAnError(t *testing.T) {
	t.Parallel()

	a := &app{logger: zap.NewNop(), api: api.New(api.Deps{Logger: zap.NewNop()})}
	router := a.router()

	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))

		return rec
	}

	unknown := get("/api/nope")
	require.Equal(t, http.StatusNotFound, unknown.Code)
	require.Equal(t, "application/problem+json", unknown.Header().Get("Content-Type"))
	require.JSONEq(t, `{
		"type": "about:blank",
		"title": "Not Found",
		"status": 404,
		"detail": "no such endpoint: GET /api/nope",
		"instance": "/api/nope",
		"code": "not_found"
	}`, unknown.Body.String())

	// The embedded UI exists only after a frontend build, so the test compares with its handler.
	ui := httptest.NewRecorder()
	web.Handler().ServeHTTP(ui, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/library", nil))

	for _, path := range []string{"/", "/library", "/api"} {
		page := get(path)
		require.Equal(t, ui.Code, page.Code, path)
		require.Equal(t, ui.Header(), page.Header(), path)
		require.Equal(t, ui.Body.String(), page.Body.String(), path)
	}
}

func TestRunTasksFailureCancelsOthers(t *testing.T) {
	t.Parallel()

	boom := errors.New("boom")
	cancelled := make(chan struct{})

	err := runTasks(context.Background(), []task{
		{"failing", func(context.Context) error { return boom }},
		{"waiting", func(ctx context.Context) error {
			<-ctx.Done()
			close(cancelled)

			return ctx.Err()
		}},
	})

	require.ErrorIs(t, err, boom)
	<-cancelled
}

func TestRunTasksCancelIsClean(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := runTasks(ctx, []task{{"waiting", func(ctx context.Context) error {
		<-ctx.Done()

		return ctx.Err()
	}}})

	require.NoError(t, err)
}
