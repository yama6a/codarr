package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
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
