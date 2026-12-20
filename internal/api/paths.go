package api

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pontiki-ab/gokit/v3/fault"
	"github.com/yama6a/codarr/internal/pkg/pathmap"
)

// Path validation is input validation, not authorisation: plan.md 21 forbids an auth
// layer, and these checks only stop a request naming a file outside the library.

// A relative path or a traversal segment is rejected before cleaning, so
// "/media/../etc/passwd" cannot arrive as an innocent-looking "/etc/passwd".
func cleanPath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", badRequest("path is required")
	}

	if !strings.HasPrefix(p, "/") {
		return "", badRequest("path %q must be absolute", raw)
	}

	if slices.Contains(strings.Split(p, "/"), "..") {
		return "", fault.Newf(errPathTraversal, faultPkg, "path %s contains a .. segment", raw)
	}

	cleaned := pathmap.Normalise(p)
	if cleaned == "" {
		return "", badRequest("path %q is not a usable absolute path", raw)
	}

	return cleaned, nil
}

// badPath says which field of the request holds the path that err rejects.
func badPath(field string, err error) error {
	return badRequest("%s: %s: %s", field, codeOf(err), fault.Detail(err))
}

// Every path a request supplies is checked, because the roots are the whole of the
// filesystem this process has any business touching.
func (s *Server) underRoots(ctx context.Context, raw string) (string, error) {
	cleaned, err := cleanPath(raw)
	if err != nil {
		return "", err
	}

	roots, err := s.store.ListRoots(ctx)
	if err != nil {
		return "", fmt.Errorf("list roots: %w", err)
	}

	if _, ok := pathmap.Attribute(roots, cleaned); !ok {
		return "", fault.Newf(errPathOutsideRoots, faultPkg, "path %s is not under any configured root", cleaned)
	}

	return cleaned, nil
}

// A root cannot be checked against the roots, so only its shape is enforced plus a
// refusal to nest: two roots over one file make attribution ambiguous (plan.md 16.2).
func (s *Server) rootPath(ctx context.Context, raw string) (string, error) {
	cleaned, err := cleanPath(raw)
	if err != nil {
		return "", err
	}

	roots, err := s.store.ListRoots(ctx)
	if err != nil {
		return "", fmt.Errorf("list roots: %w", err)
	}

	for _, r := range roots {
		existing := pathmap.Normalise(r.Path)
		if existing == cleaned {
			return "", fault.Newf(errRootExists, faultPkg, "root %s already exists", cleaned)
		}

		if contains(existing, cleaned) || contains(cleaned, existing) {
			return "", fault.Newf(errRootOverlaps, faultPkg, "root %s overlaps the existing root %s", cleaned, existing)
		}
	}

	return cleaned, nil
}

func contains(parent, child string) bool {
	return parent != "" && strings.HasPrefix(child, parent+"/")
}

// The remote side of a mapping belongs to another service's filesystem, so it is not
// checked against the roots and only has to be absolute.
func mappingPath(raw, side string) (string, error) {
	cleaned, err := cleanPath(raw)
	if err != nil {
		return "", badPath(side+" path mapping", err)
	}

	return cleaned, nil
}

// settingsDir validates a configured directory such as the temp dir. It is not
// under a root by design: plan.md 15.1 puts it on a different filesystem.
func settingsDir(raw, name string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", badRequest("%s is required", name)
	}

	cleaned, err := cleanPath(raw)
	if err != nil {
		return "", badPath(name, err)
	}

	return filepath.Clean(cleaned), nil
}
