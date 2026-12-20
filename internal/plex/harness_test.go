package plex_test

import (
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pontiki-ab/gokit/v3/fakehttp"
	"github.com/stretchr/testify/require"
	"github.com/yama6a/codarr/internal/pkg/clock"
	"github.com/yama6a/codarr/internal/pkg/domain"
	"github.com/yama6a/codarr/internal/pkg/pathmap"
	"github.com/yama6a/codarr/internal/plex"
	"go.uber.org/zap"
)

const testToken = "PLACEHOLDER-PLEX-TOKEN"

type route struct {
	status  int
	fixture string
	body    string
}

func (rt route) reply() fakehttp.Reply {
	body := rt.body
	if rt.fixture != "" {
		body = string(readFixture(rt.fixture))
	}

	return fakehttp.Reply{Status: rt.status, Header: http.Header{"Content-Type": {"application/json"}}, Body: body}
}

// recorded is one request the server saw, minus anything secret.
type recorded struct {
	Method string
	Path   string
	Query  string
	Token  string
	Accept string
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
			Query:  r.RawQuery,
			Token:  r.Header.Get("X-Plex-Token"),
			Accept: r.Header.Get("Accept"),
		})
	}

	return out
}

func readFixture(name string) []byte {
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		panic(err)
	}

	return b
}

// sectionRoutes is the live section list, which every path-resolving test needs.
func sectionRoutes() map[string]route {
	return map[string]route{
		"GET /library/sections": {fixture: "sections.json"},
	}
}

func merge(dst map[string]route, src map[string]route) map[string]route {
	maps.Copy(dst, src)

	return dst
}

func newClient(t *testing.T, s *fakehttp.Server, mutate func(*plex.Config)) *plex.Client {
	t.Helper()

	cfg := plex.Config{
		BaseURL:      s.URL,
		Token:        testToken,
		Mapper:       pathmap.New(nil),
		Clock:        clock.NewFake(time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)),
		RefreshAfter: true,
		AnalyzeAfter: true,
		Retry:        plex.Retry{Attempts: 3, Base: time.Millisecond, Max: time.Millisecond},
		Logger:       zap.NewNop(),
	}

	if mutate != nil {
		mutate(&cfg)
	}

	c, err := plex.New(cfg)
	require.NoError(t, err)

	return c
}

// The mapping this cluster does not need: Plex sees the same paths Codarr does
// (VERIFY.md), and the tests exercise it because that is one mount change from mattering.
func mappedMapper() *pathmap.Mapper {
	return pathmap.New([]domain.PathMapping{
		{Local: "/mnt/pool/media", Remote: "/media"},
	})
}
