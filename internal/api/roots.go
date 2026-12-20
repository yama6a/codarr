package api

import (
	"context"
	"net/http"

	"github.com/pontiki-ab/gokit/v3/httpserver"
	gen "github.com/yama6a/codarr/api"
	"github.com/yama6a/codarr/internal/pkg/domain"
	"github.com/yama6a/codarr/internal/pkg/pathmap"
	"go.uber.org/zap"
)

// ListRoots carries the contested roots too, because plan.md 18.4 wants a conflict shown
// as a standing error rather than only after an import, and it is the same rows.
func (s *Server) ListRoots(w http.ResponseWriter, r *http.Request) {
	roots, err := s.store.ListRoots(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	names, err := s.instanceNames(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	out := make([]gen.Root, 0, len(roots))
	for _, stored := range roots {
		out = append(out, root(stored, instanceName(names, stored.ArrInstanceID)))
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, gen.RootList{Roots: out, Conflicts: contestedRoots(roots, names)})
}

// Only enabled roots owned by an instance count, which is the same rule attribution
// uses (plan.md 16.2).
func contestedRoots(roots []domain.Root, names map[int64]string) []gen.ContestedRoot {
	conflicts := pathmap.Conflicts(roots)

	out := make([]gen.ContestedRoot, 0, len(conflicts))

	for _, c := range conflicts {
		instances := make([]gen.ArrInstanceRef, 0, len(c.InstanceIDs))
		for _, id := range c.InstanceIDs {
			instances = append(instances, gen.ArrInstanceRef{Id: id, Name: names[id]})
		}

		out = append(out, gen.ContestedRoot{Path: c.Path, Instances: instances})
	}

	return out
}

// CreateRoot refuses a root nesting inside an existing one, because two roots over one
// file make attribution ambiguous and plan.md 16.2 says never to guess an owner.
func (s *Server) CreateRoot(w http.ResponseWriter, r *http.Request) {
	var body gen.RootCreate
	if !httpserver.ReadJSON(w, r, s.log, &body, httpserver.Lenient) {
		return
	}

	path, err := s.rootPath(r.Context(), body.Path)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	if body.ArrInstanceId != nil {
		if _, err := s.store.GetArrInstance(r.Context(), *body.ArrInstanceId); err != nil {
			s.writeError(w, r, err)

			return
		}
	}

	created, err := s.store.CreateRoot(r.Context(), domain.Root{
		Path:          path,
		ArrInstanceID: body.ArrInstanceId,
		Enabled:       boolOr(body.Enabled, true),
	})
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	names, err := s.instanceNames(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusCreated, root(created, instanceName(names, created.ArrInstanceID)))
}

// DeleteRoot removes a root. The media rows under it are kept: they carry the
// job history, and plan.md 13.2 retires files by status rather than deletion.
func (s *Server) DeleteRoot(w http.ResponseWriter, r *http.Request, id gen.ID) {
	if err := s.store.DeleteRoot(r.Context(), id); err != nil {
		s.writeError(w, r, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// ScanRoot answers 202 and walks in the background, because a full root takes minutes
// and the request would time out long before it finished.
func (s *Server) ScanRoot(w http.ResponseWriter, r *http.Request, id gen.ID) {
	if _, err := s.store.GetRoot(r.Context(), id); err != nil {
		s.writeError(w, r, err)

		return
	}

	started := s.clk.Now()

	// Detaching is the point: the request context is cancelled the moment the
	// 202 is written, and a full root walk takes minutes.
	//nolint:gosec,contextcheck // G118: the request context must not bound the walk
	go s.scanInBackground(id)

	httpserver.WriteJSON(w, r, s.log, http.StatusAccepted, gen.ScanStarted{RootId: id, StartedAt: started})
}

// scanInBackground detaches from the request context, which is cancelled the
// moment the 202 is written.
func (s *Server) scanInBackground(rootID int64) {
	ctx := context.Background()

	report, err := s.scanner.ScanRoot(ctx, rootID)
	if err != nil {
		s.log.Error("manual root scan failed", zap.Int64("root_id", rootID), zap.Error(err))

		return
	}

	s.log.Info("manual root scan finished",
		zap.Int64("root_id", rootID),
		zap.Int("walked", report.Walked),
		zap.Int("analyzed", report.Analyzed),
		zap.Int("queued", report.Queued),
		zap.Int("missing", report.Missing))
}

func instanceName(names map[int64]string, id *int64) string {
	if id == nil {
		return ""
	}

	return names[*id]
}
