package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"

	"github.com/pontiki-ab/gokit/v3/httpserver"
	gen "github.com/yama6a/codarr/api"
	"github.com/yama6a/codarr/internal/arr"
	"github.com/yama6a/codarr/internal/pkg/domain"
	"github.com/yama6a/codarr/internal/pkg/pathmap"
)

// webhookIDBytes is all that stands between an unauthenticated POST and Codarr ingesting
// somebody else's payload, so the id is generated server-side and never chosen.
const webhookIDBytes = 16

// ListArrInstances returns every configured instance, API keys masked (18.4).
func (s *Server) ListArrInstances(w http.ResponseWriter, r *http.Request) {
	instances, err := s.store.ListArrInstances(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	out := make([]gen.ArrInstance, 0, len(instances))

	for _, in := range instances {
		mappings, err := s.store.ListArrPathMappings(r.Context(), in.ID)
		if err != nil {
			s.writeError(w, r, err)

			return
		}

		out = append(out, arrInstance(in, mappings))
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, out)
}

// GetArrInstance returns one instance.
func (s *Server) GetArrInstance(w http.ResponseWriter, r *http.Request, id gen.ID) {
	out, err := s.arrView(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, out)
}

// CreateArrInstance adds an instance. The webhook id is generated here rather
// than accepted from the request, so it cannot be guessed or chosen.
func (s *Server) CreateArrInstance(w http.ResponseWriter, r *http.Request) {
	var body gen.ArrInstanceCreate
	if !httpserver.ReadJSON(w, r, s.log, &body, httpserver.Lenient) {
		return
	}

	instance, mappings, err := newArrInstance(body)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	created, err := s.store.CreateArrInstance(r.Context(), instance)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	if err := s.store.ReplaceArrPathMappings(r.Context(), created.ID, mappings); err != nil {
		s.writeError(w, r, err)

		return
	}

	out, err := s.arrView(r.Context(), created.ID)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusCreated, out)
}

// UpdateArrInstance replaces an instance and its whole mapping list. The API key
// is only overwritten when the submitted value is not the mask (18.4).
func (s *Server) UpdateArrInstance(w http.ResponseWriter, r *http.Request, id gen.ID) {
	var body gen.ArrInstanceUpdate
	if !httpserver.ReadJSON(w, r, s.log, &body, httpserver.Lenient) {
		return
	}

	current, err := s.store.GetArrInstance(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	updated, mappings, err := applyArrInstance(current, body)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	if err := s.store.UpdateArrInstance(r.Context(), updated); err != nil {
		s.writeError(w, r, err)

		return
	}

	if err := s.store.ReplaceArrPathMappings(r.Context(), id, mappings); err != nil {
		s.writeError(w, r, err)

		return
	}

	out, err := s.arrView(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, out)
}

// DeleteArrInstance removes an instance. Its roots keep their rows; the files
// under them are still processed, nothing is notified afterwards.
func (s *Server) DeleteArrInstance(w http.ResponseWriter, r *http.Request, id gen.ID) {
	if err := s.store.DeleteArrInstance(r.Context(), id); err != nil {
		s.writeError(w, r, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// TestArrInstance reads the instance's system status, which proves both that it
// answers and that the API key is accepted.
func (s *Server) TestArrInstance(w http.ResponseWriter, r *http.Request, id gen.ID) {
	client, err := s.arrClient(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	res := client.Test(r.Context())
	now := s.clk.Now()

	if err := s.store.SetArrTestResult(r.Context(), id, now, res.Message); err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, gen.TestResult{
		Message:       res.Message,
		Ok:            res.OK,
		ServerName:    strPtr(res.AppName),
		ServerVersion: strPtr(res.Version),
		TestedAt:      now,
	})
}

// ListArrRootFolders is a live query, mapped into Codarr's view because every live
// instance reports the literal "/media" (VERIFY.md).
func (s *Server) ListArrRootFolders(w http.ResponseWriter, r *http.Request, id gen.ID) {
	folders, existing, err := s.arrRootFolders(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	out := make([]gen.ArrRootFolder, 0, len(folders))
	for _, f := range folders {
		out = append(out, gen.ArrRootFolder{
			Accessible:      f.Accessible,
			AlreadyImported: existing[pathmap.Normalise(f.Imported.Path)],
			FreeSpace:       f.FreeSpace,
			Id:              f.ID,
			LocalPath:       f.Imported.Path,
			Path:            f.Imported.ReportedPath,
		})
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, out)
}

// ImportArrRoots creates roots from the instance's root folders, skipping and surfacing
// a path another enabled instance already claims (plan.md 16.2).
func (s *Server) ImportArrRoots(w http.ResponseWriter, r *http.Request, id gen.ID) {
	folders, _, err := s.arrRootFolders(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	roots, err := s.store.ListRoots(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	instances, err := s.instanceNames(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	result := gen.ImportRootsResult{Conflicts: []gen.RootConflict{}, Roots: []gen.Root{}}

	for _, f := range folders {
		if !f.Imported.Mapped {
			s.writeError(w, r, fmt.Errorf(
				"%w: %s reports %s, which no mapping rewrites",
				arr.ErrNoPathMapping, instances[id], f.Imported.ReportedPath))

			return
		}

		created, err := s.importRoot(r.Context(), f, id, roots, instances, &result)
		if err != nil {
			s.writeError(w, r, err)

			return
		}

		if created != nil {
			roots = append(roots, *created)
		}
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, result)
}

// Returns the root it created, if any, so the caller can keep the ownership view
// current within the loop.
func (s *Server) importRoot(
	ctx context.Context, f arr.RootFolder, instanceID int64,
	roots []domain.Root, instances map[int64]string, result *gen.ImportRootsResult,
) (*domain.Root, error) {
	owner, taken := ownerOf(roots, f.Imported.Path)

	if taken {
		if owner == instanceID {
			result.Skipped++

			return nil, nil //nolint:nilnil // already ours, nothing created
		}

		result.Conflicts = append(result.Conflicts, gen.RootConflict{
			OwningArrInstanceId:   owner,
			OwningArrInstanceName: instances[owner],
			Path:                  f.Imported.Path,
		})

		return nil, nil //nolint:nilnil // surfaced rather than guessed at (plan.md 16.2)
	}

	created, err := s.store.CreateRoot(ctx, f.Imported.Root())
	if err != nil {
		return nil, fmt.Errorf("create root %s: %w", f.Imported.Path, err)
	}

	result.Imported++
	result.Roots = append(result.Roots, root(created, instances[instanceID]))

	return &created, nil
}

func ownerOf(roots []domain.Root, path string) (int64, bool) {
	norm := pathmap.Normalise(path)

	for _, r := range roots {
		if pathmap.Normalise(r.Path) != norm {
			continue
		}

		if r.ArrInstanceID == nil {
			return 0, true
		}

		return *r.ArrInstanceID, true
	}

	return 0, false
}

func (s *Server) arrRootFolders(ctx context.Context, id int64) ([]arr.RootFolder, map[string]bool, error) {
	client, err := s.arrClient(ctx, id)
	if err != nil {
		return nil, nil, err
	}

	folders, err := client.RootFolders(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("list root folders: %w", err)
	}

	roots, err := s.store.ListRoots(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("list roots: %w", err)
	}

	existing := make(map[string]bool, len(roots))
	for _, r := range roots {
		existing[pathmap.Normalise(r.Path)] = true
	}

	return folders, existing, nil
}

func (s *Server) arrView(ctx context.Context, id int64) (gen.ArrInstance, error) {
	instance, err := s.store.GetArrInstance(ctx, id)
	if err != nil {
		return gen.ArrInstance{}, fmt.Errorf("get arr instance %d: %w", id, err)
	}

	mappings, err := s.store.ListArrPathMappings(ctx, id)
	if err != nil {
		return gen.ArrInstance{}, fmt.Errorf("list path mappings for arr instance %d: %w", id, err)
	}

	return arrInstance(instance, mappings), nil
}

func (s *Server) arrClient(ctx context.Context, id int64) (ArrClient, error) {
	if s.arr == nil {
		return nil, fmt.Errorf("%w: no *arr client factory wired", arr.ErrNotConfigured)
	}

	instance, err := s.store.GetArrInstance(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("get arr instance %d: %w", id, err)
	}

	client, err := s.arr(ctx, instance)
	if err != nil {
		return nil, fmt.Errorf("build client for arr instance %d: %w", id, err)
	}

	return client, nil
}

func (s *Server) instanceNames(ctx context.Context) (map[int64]string, error) {
	instances, err := s.store.ListArrInstances(ctx)
	if err != nil {
		return nil, fmt.Errorf("list arr instances: %w", err)
	}

	out := make(map[int64]string, len(instances))
	for _, in := range instances {
		out[in.ID] = in.Name
	}

	return out, nil
}

func newArrInstance(in gen.ArrInstanceCreate) (domain.ArrInstance, []domain.PathMapping, error) {
	flavour, err := flavourOf(in.Flavour)
	if err != nil {
		return domain.ArrInstance{}, nil, err
	}

	name := strings.TrimSpace(in.Name)
	if name == "" {
		return domain.ArrInstance{}, nil, badRequest("name is required")
	}

	if strings.TrimSpace(in.ApiKey) == "" || in.ApiKey == domain.MaskedSecret {
		return domain.ArrInstance{}, nil, badRequest("api_key is required when creating an instance")
	}

	var mappings []domain.PathMapping

	if in.PathMappings != nil {
		mappings, err = domainMappings(*in.PathMappings)
		if err != nil {
			return domain.ArrInstance{}, nil, err
		}
	}

	webhookID := newWebhookID()

	return domain.ArrInstance{
		Name:           name,
		Flavour:        flavour,
		BaseURL:        strings.TrimSpace(in.BaseUrl),
		APIKey:         strings.TrimSpace(in.ApiKey),
		WebhookID:      webhookID,
		RescanAfter:    boolOr(in.RescanAfter, true),
		UnmonitorAfter: boolOr(in.UnmonitorAfter, false),
		Enabled:        boolOr(in.Enabled, true),
	}, mappings, nil
}

func applyArrInstance(
	current domain.ArrInstance, in gen.ArrInstanceUpdate,
) (domain.ArrInstance, []domain.PathMapping, error) {
	flavour, err := flavourOf(in.Flavour)
	if err != nil {
		return domain.ArrInstance{}, nil, err
	}

	name := strings.TrimSpace(in.Name)
	if name == "" {
		return domain.ArrInstance{}, nil, badRequest("name is required")
	}

	mappings, err := domainMappings(in.PathMappings)
	if err != nil {
		return domain.ArrInstance{}, nil, err
	}

	current.Name = name
	current.Flavour = flavour
	current.BaseURL = strings.TrimSpace(in.BaseUrl)
	current.APIKey = keepOrReplace(current.APIKey, in.ApiKey)
	current.RescanAfter = in.RescanAfter
	current.UnmonitorAfter = in.UnmonitorAfter
	current.Enabled = in.Enabled

	return current, mappings, nil
}

func flavourOf(f gen.Flavour) (domain.Flavour, error) {
	switch f {
	case gen.FlavourRadarr:
		return domain.FlavourRadarr, nil
	case gen.FlavourSonarr:
		return domain.FlavourSonarr, nil
	default:
		return "", badRequest("flavour must be radarr or sonarr, got %q", string(f))
	}
}

func boolOr(v *bool, fallback bool) bool {
	if v == nil {
		return fallback
	}

	return *v
}

func newWebhookID() string {
	var b [webhookIDBytes]byte

	rand.Read(b[:])

	return hex.EncodeToString(b[:])
}
