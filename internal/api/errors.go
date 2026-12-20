package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5/middleware"
	"github.com/pontiki-ab/gokit/v3/fault"
	"github.com/pontiki-ab/gokit/v3/httpserver"
	"github.com/yama6a/codarr/internal/arr"
	"github.com/yama6a/codarr/internal/ingest"
	"github.com/yama6a/codarr/internal/job"
	"github.com/yama6a/codarr/internal/plex"
	"go.uber.org/zap"
)

// The classes of failure this package finds itself. Each has a problem code of its own.
var (
	errPathTraversal    = fmt.Errorf("path traversal: %w", fault.ErrMalformed)
	errPathOutsideRoots = fmt.Errorf("path outside the roots: %w", fault.ErrMalformed)
	errRootExists       = fmt.Errorf("root exists: %w", fault.ErrConflict)
	errRootOverlaps     = fmt.Errorf("root overlaps: %w", fault.ErrConflict)
	errNoPINFlow        = fmt.Errorf("no PIN flow: %w", fault.ErrConflict)
)

// faultPkg is what fault puts before the text of an error of this package.
const faultPkg = "api"

func badRequest(format string, args ...any) error {
	return fault.Newf(fault.ErrMalformed, faultPkg, format, args...)
}

// The codes of a 5xx. Every other code is a failure of the request.
const (
	codeUpstreamUnauthorized = "upstream_unauthorized"
	codeUpstreamError        = "upstream_error"
	codeCancelled            = "cancelled"
	codeInternal             = "internal_error"
)

func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	code := codeOf(err)

	switch code {
	case codeUpstreamUnauthorized, codeUpstreamError:
		s.writeBadGateway(w, r, err, code)
	case codeCancelled:
		httpserver.WriteError(w, r, s.log, fault.Newf(fault.ErrUnavailable, faultPkg, "%w", err), code)
	case codeInternal:
		httpserver.WriteError(w, r, s.log, err, code)
	default:
		// The operator acts on the path, the instance and the cause, so the client gets the whole text.
		detail := strings.TrimPrefix(err.Error(), faultPkg+": ")
		httpserver.WriteError(w, r, s.log, fault.New(err, faultPkg, detail), code)

		return
	}

	if s.metrics != nil {
		s.metrics.Error(code)
	}
}

// fault has no class for the failure of another service, so the 502 is written here.
func (s *Server) writeBadGateway(w http.ResponseWriter, r *http.Request, err error, code string) {
	s.log.Warn("request failed",
		zap.String("method", r.Method),
		zap.String("path", r.URL.Path),
		zap.String("request_id", middleware.GetReqID(r.Context())),
		zap.Error(err))

	httpserver.WriteProblem(w, httpserver.Problem{
		Status:   http.StatusBadGateway,
		Detail:   err.Error(),
		Code:     code,
		Instance: r.URL.Path,
	})
}

//nolint:cyclop // one flat table of codes; splitting it would only hide it
func codeOf(err error) string {
	switch {
	case errors.Is(err, errPathTraversal):
		return "path_traversal"
	case errors.Is(err, errPathOutsideRoots), errors.Is(err, ingest.ErrOutsideRoots):
		return "path_outside_roots"
	case errors.Is(err, errRootExists):
		return "root_exists"
	case errors.Is(err, errRootOverlaps):
		return "root_overlaps"
	case errors.Is(err, errNoPINFlow):
		return "no_pin_flow"
	case errors.Is(err, ingest.ErrUnknownWebhook):
		return "unknown_webhook"
	case errors.Is(err, ingest.ErrNotAFile):
		return "not_a_file"
	case errors.Is(err, job.ErrConfirmationRequired):
		return "confirmation_required"
	case errors.Is(err, job.ErrNotRunning):
		return "not_running"
	case errors.Is(err, arr.ErrNoPathMapping):
		return "missing_path_mapping"
	case errors.Is(err, plex.ErrNotConfigured), errors.Is(err, arr.ErrNotConfigured):
		return "not_configured"
	case errors.Is(err, fault.ErrMalformed):
		return "bad_request"
	case errors.Is(err, fault.ErrNotFound):
		return "not_found"
	case errors.Is(err, plex.ErrUnauthorized), errors.Is(err, arr.ErrUnauthorized):
		return codeUpstreamUnauthorized
	case errors.Is(err, plex.ErrRequestFailed), errors.Is(err, plex.ErrUnreadable),
		errors.Is(err, arr.ErrRequestFailed), errors.Is(err, arr.ErrUnreadable):
		return codeUpstreamError
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return codeCancelled
	default:
		return codeInternal
	}
}
