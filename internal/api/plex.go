package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/pontiki-ab/gokit/v3/fault"
	"github.com/pontiki-ab/gokit/v3/httpserver"
	gen "github.com/yama6a/codarr/api"
	"github.com/yama6a/codarr/internal/pkg/domain"
	"github.com/yama6a/codarr/internal/pkg/pathmap"
	"github.com/yama6a/codarr/internal/pkg/store"
	"github.com/yama6a/codarr/internal/plex"
)

// GetPlex returns the single Plex server. The token is never in the response
// (plan.md 18.4).
func (s *Server) GetPlex(w http.ResponseWriter, r *http.Request) {
	cfg, mappings, err := s.plexState(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, plexConfig(cfg, mappings))
}

// UpdatePlex replaces the configuration and its whole mapping list. The token is
// only overwritten when the submitted value is not the mask (18.4).
func (s *Server) UpdatePlex(w http.ResponseWriter, r *http.Request) {
	var body gen.PlexConfigUpdate
	if !httpserver.ReadJSON(w, r, s.log, &body, httpserver.Lenient) {
		return
	}

	cfg, _, err := s.plexState(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	mappings, err := domainMappings(body.PathMappings)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	cfg.BaseURL = strings.TrimSpace(body.BaseUrl)
	cfg.Token = keepOrReplace(cfg.Token, body.Token)
	cfg.RefreshAfter = body.RefreshAfter
	cfg.AnalyzeAfter = body.AnalyzeAfter
	cfg.GuardActiveStreams = body.GuardActiveStreams

	if err := s.store.UpdatePlexConfig(r.Context(), cfg); err != nil {
		s.writeError(w, r, err)

		return
	}

	if err := s.store.ReplacePlexPathMappings(r.Context(), mappings); err != nil {
		s.writeError(w, r, err)

		return
	}

	stored, storedMappings, err := s.plexState(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, plexConfig(stored, storedMappings))
}

// TestPlex proves the token works and the libraries are visible; a reachable server
// rejecting the token is a successful test with ok false, not an error.
func (s *Server) TestPlex(w http.ResponseWriter, r *http.Request) {
	client, err := s.plexClient(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	res := client.Test(r.Context())
	now := s.clk.Now()

	if err := s.store.SetPlexTestResult(r.Context(), now, res.Message); err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, gen.TestResult{
		Message:       res.Message,
		Ok:            res.OK,
		ServerName:    strPtr(res.ServerName),
		ServerVersion: strPtr(res.ServerVersion),
		TestedAt:      now,
	})
}

// ListPlexLibraries is a live query of the server's sections.
func (s *Server) ListPlexLibraries(w http.ResponseWriter, r *http.Request) {
	client, err := s.plexClient(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	sections, err := client.Sections(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	out := make([]gen.PlexLibrary, 0, len(sections))
	for _, sec := range sections {
		out = append(out, gen.PlexLibrary{
			Key:       sec.Key,
			Locations: sec.Locations,
			Title:     sec.Title,
			Type:      sec.Type,
		})
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, out)
}

// ResolvePlexPath is the resolver of plan.md 18.4, answering from the stored mappings
// rather than the server so it works before a token is configured.
func (s *Server) ResolvePlexPath(w http.ResponseWriter, r *http.Request) {
	var body gen.ResolvePathRequest
	if !httpserver.ReadJSON(w, r, s.log, &body, httpserver.Lenient) {
		return
	}

	local, err := s.underRoots(r.Context(), body.Path)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	mappings, err := s.store.ListPlexPathMappings(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	remote, matched := pathmap.New(mappings).ToRemote(local)

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, gen.ResolvePathResult{
		LocalPath:  local,
		MappingId:  matchedMappingID(mappings, local),
		Matched:    matched,
		RemotePath: remote,
	})
}

// matchedMappingID names which rule fired, so the UI can highlight it. The rule
// is the longest local prefix, the same order pathmap applies.
func matchedMappingID(mappings []domain.PathMapping, local string) *int64 {
	var (
		best   *int64
		length int
	)

	for _, m := range mappings {
		prefix := pathmap.Normalise(m.Local)
		if prefix == "" || !pathmap.UnderPrefix(local, prefix) || len(prefix) <= length {
			continue
		}

		id := m.ID
		best, length = &id, len(prefix)
	}

	return best
}

// StartPlexAuth begins the PIN flow; the client identifier is persisted because plex.tv
// ties the token to it and a fresh one registers a new device (plan.md 16.1).
func (s *Server) StartPlexAuth(w http.ResponseWriter, r *http.Request) {
	cfg, _, err := s.plexState(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	if cfg.ClientIdentifier == "" {
		cfg.ClientIdentifier = plex.NewClientIdentifier()

		if err := s.store.UpdatePlexConfig(r.Context(), cfg); err != nil {
			s.writeError(w, r, err)

			return
		}
	}

	pin, err := s.plexAuth.CreatePin(r.Context(), cfg.ClientIdentifier)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, gen.PlexAuthStart{
		AuthUrl:          s.plexAuth.AuthURL(cfg.ClientIdentifier, pin.Code),
		ClientIdentifier: cfg.ClientIdentifier,
		Code:             pin.Code,
		ExpiresAt:        pin.ExpiresAt,
		PinId:            pin.ID,
	})
}

// PollPlexAuth stores the token once the PIN is claimed and never returns it, which
// would contradict 18.4.
func (s *Server) PollPlexAuth(w http.ResponseWriter, r *http.Request, pinID gen.PinID) {
	cfg, _, err := s.plexState(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	if cfg.ClientIdentifier == "" {
		s.writeError(w, r, fault.New(errNoPINFlow, faultPkg, "no PIN flow has been started"))

		return
	}

	pin, err := s.plexAuth.CheckPin(r.Context(), cfg.ClientIdentifier, pinID)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	if !pin.Authorized() {
		httpserver.WriteJSON(w, r, s.log, http.StatusOK, gen.PlexAuthPoll{
			Authorized:  false,
			Message:     "waiting for the PIN to be claimed at plex.tv",
			TokenStored: false,
		})

		return
	}

	cfg.Token = pin.AuthToken
	if err := s.store.UpdatePlexConfig(r.Context(), cfg); err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, gen.PlexAuthPoll{
		Authorized:  true,
		Message:     "token stored",
		TokenStored: true,
	})
}

// plexState tolerates a missing row: a fresh install has no Plex configured and
// the settings page has to render so the operator can add one (plan.md 21).
func (s *Server) plexState(ctx context.Context) (domain.PlexConfig, []domain.PathMapping, error) {
	cfg, err := s.store.GetPlexConfig(ctx)
	if errors.Is(err, store.ErrNotFound) {
		cfg = domain.PlexConfig{RefreshAfter: true, AnalyzeAfter: true, GuardActiveStreams: true}
	} else if err != nil {
		return domain.PlexConfig{}, nil, fmt.Errorf("read the plex configuration: %w", err)
	}

	mappings, err := s.store.ListPlexPathMappings(ctx)
	if err != nil {
		return domain.PlexConfig{}, nil, fmt.Errorf("list plex path mappings: %w", err)
	}

	return cfg, mappings, nil
}

func (s *Server) plexClient(ctx context.Context) (PlexClient, error) {
	if s.plex == nil {
		return nil, fmt.Errorf("%w: no plex client factory wired", plex.ErrNotConfigured)
	}

	return s.plex(ctx)
}
