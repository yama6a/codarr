package arr_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pontiki-ab/gokit/v3/fakehttp"
	"github.com/stretchr/testify/require"
	"github.com/yama6a/codarr/internal/arr"
	"github.com/yama6a/codarr/internal/pkg/clock"
	"github.com/yama6a/codarr/internal/pkg/domain"
	"github.com/yama6a/codarr/internal/pkg/pathmap"
	"go.uber.org/zap"
)

const testAPIKey = "PLACEHOLDER0API0KEY0000000000000"

type route struct {
	status  int
	fixture string
	body    string
}

func (rt route) reply() fakehttp.Reply {
	body := rt.body
	if rt.fixture != "" {
		body = string(fixture(rt.fixture))
	}

	return fakehttp.Reply{Status: rt.status, Header: http.Header{"Content-Type": {"application/json"}}, Body: body}
}

type recorded struct {
	Method string
	Path   string
	APIKey string
	Accept string
	Body   string
}

func newRoutes(routes map[string]route) *fakehttp.Routes {
	rs := &fakehttp.Routes{}
	for key, rt := range routes {
		method, path, _ := strings.Cut(key, " ")
		rs.On(method, path, rt.reply())
	}

	return rs
}

func newServer(t *testing.T, routes map[string]route) *fakehttp.Server {
	t.Helper()

	return fakehttp.New(t, newRoutes(routes))
}

func seen(s *fakehttp.Server) []recorded {
	reqs := s.Requests()
	out := make([]recorded, 0, len(reqs))

	for _, r := range reqs {
		out = append(out, recorded{
			Method: r.Method,
			Path:   r.Path,
			APIKey: r.Header.Get("X-Api-Key"),
			Accept: r.Header.Get("Accept"),
			Body:   string(r.Body),
		})
	}

	return out
}

func fixture(name string) []byte {
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		panic(err)
	}

	return b
}

// radarrYama mirrors the live instance: it reports the literal "/media" and
// only its own mapping says which slice of the library that really is.
func radarrYama() domain.ArrInstance {
	return domain.ArrInstance{
		ID:      1,
		Name:    "radarr-yama",
		Flavour: domain.FlavourRadarr,
		APIKey:  testAPIKey,
		Enabled: true,
	}
}

func sonarrYama() domain.ArrInstance {
	return domain.ArrInstance{
		ID:      3,
		Name:    "sonarr-yama",
		Flavour: domain.FlavourSonarr,
		APIKey:  testAPIKey,
		Enabled: true,
	}
}

func radarrMapper() *pathmap.Mapper {
	return pathmap.New([]domain.PathMapping{{Local: "/media/yama/movies", Remote: "/media"}})
}

func sonarrMapper() *pathmap.Mapper {
	return pathmap.New([]domain.PathMapping{{Local: "/media/yama/tv", Remote: "/media"}})
}

func newClient(t *testing.T, s *fakehttp.Server, instance domain.ArrInstance, mapper *pathmap.Mapper) *arr.API {
	t.Helper()

	instance.BaseURL = s.URL

	c, err := arr.New(arr.Config{
		Instance: instance,
		Mapper:   mapper,
		Clock:    clock.NewFake(time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)),
		Retry:    arr.Retry{Attempts: 3, Base: time.Millisecond, Max: time.Millisecond},
		Logger:   zap.NewNop(),
	})
	require.NoError(t, err)

	return c
}
