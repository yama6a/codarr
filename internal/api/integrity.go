package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/pontiki-ab/gokit/v3/fault"
	"github.com/pontiki-ab/gokit/v3/httpserver"
	gen "github.com/yama6a/codarr/api"
	"github.com/yama6a/codarr/internal/pkg/domain"
)

// Provenance is derived from the fingerprints and never set by a user, so these
// endpoints recompute rather than accept (plan.md 12).

// VerifyMediaIntegrity recomputes one file's fingerprint and compares it with
// what was recorded at promotion.
func (s *Server) VerifyMediaIntegrity(w http.ResponseWriter, r *http.Request, id gen.ID) {
	res, err := s.verifyOne(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, res)
}

// VerifyMediaIntegrityBulk is the same for a selection. One unreadable file does
// not fail the batch: its own result carries the message.
func (s *Server) VerifyMediaIntegrityBulk(w http.ResponseWriter, r *http.Request) {
	var body gen.VerifyIntegrityRequest
	if !httpserver.ReadJSON(w, r, s.log, &body, httpserver.Lenient) {
		return
	}

	if len(body.Ids) == 0 {
		httpserver.WriteJSON(w, r, s.log, http.StatusOK, gen.IntegrityBulkResult{Results: []gen.IntegrityResult{}})

		return
	}

	if len(body.Ids) > MaxSelectionSize {
		s.writeError(w, r, badRequest("at most %d ids", MaxSelectionSize))

		return
	}

	out := gen.IntegrityBulkResult{Results: make([]gen.IntegrityResult, 0, len(body.Ids))}

	for _, id := range body.Ids {
		res, err := s.verifyOne(r.Context(), id)
		if err != nil {
			// A bad request or a cancelled batch fails the whole call; a single
			// row that could not be loaded is reported in its own result.
			if errors.Is(err, fault.ErrMalformed) || r.Context().Err() != nil {
				s.writeError(w, r, err)

				return
			}

			res = gen.IntegrityResult{
				CheckedAt:   s.clk.Now(),
				MediaFileId: id,
				Message:     err.Error(),
				Ok:          false,
			}
		}

		out.Checked++

		if !res.Ok {
			out.Mismatched++
		}

		out.Results = append(out.Results, res)
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, out)
}

func (s *Server) verifyOne(ctx context.Context, id int64) (gen.IntegrityResult, error) {
	media, err := s.store.GetMediaFile(ctx, id)
	if err != nil {
		return gen.IntegrityResult{}, fmt.Errorf("get media file %d: %w", id, err)
	}

	if _, err := s.underRoots(ctx, media.Path); err != nil {
		return gen.IntegrityResult{}, err
	}

	now := s.clk.Now()
	res := gen.IntegrityResult{
		CheckedAt:           now,
		MediaFileId:         media.ID,
		Path:                media.Path,
		Provenance:          gen.Provenance(media.Provenance),
		RecordedFingerprint: strPtr(media.CodarrOutputFingerprint),
		RecordedFullHash:    strPtr(media.CodarrOutputFullHash),
		RecordedSizeBytes:   int64Ptr(media.CodarrOutputSize),
	}

	// A file that cannot be read is a result, not a request failure: the batch
	// form has to report the one bad file and carry on.
	info, err := s.fs.Stat(media.Path)
	if err != nil {
		res.Message = "the file could not be stat'ed: " + err.Error()

		return res, nil //nolint:nilerr // an unreadable file is reported, not raised
	}

	res.CurrentSizeBytes = new(info.Size)

	current, err := s.fp.Sparse(media.Path)
	if err != nil {
		res.Message = "the fingerprint could not be computed: " + err.Error()

		return res, nil //nolint:nilerr // an unreadable file is reported, not raised
	}

	res.CurrentFingerprint = new(current)

	// Only recomputed when one was recorded at promotion; a fresh one would have
	// nothing to compare against (plan.md 12.2).
	fullHash := ""

	if media.CodarrOutputFullHash != "" {
		fullHash, err = s.fp.Full(media.Path)
		if err != nil {
			res.Message = "the whole-file hash could not be computed: " + err.Error()

			return res, nil //nolint:nilerr // an unreadable file is reported, not raised
		}

		res.CurrentFullHash = new(fullHash)
		res.FullHashChecked = true
	}

	provenance := domain.DeriveProvenance(media.CodarrOutputFingerprint, current)
	res.Provenance = gen.Provenance(provenance)
	res.Ok = provenance != domain.ProvenanceModified

	if res.FullHashChecked && fullHash != media.CodarrOutputFullHash {
		res.Ok = false
		res.Provenance = gen.ProvenanceModifiedSinceTranscode
	}

	res.Message = integrityMessage(res.Ok, provenance)

	if err := s.store.SetMediaIntegrity(ctx, media.ID, current, fullHash, now); err != nil {
		return gen.IntegrityResult{}, fmt.Errorf("record the integrity check for media file %d: %w", media.ID, err)
	}

	return res, nil
}

func integrityMessage(ok bool, p domain.Provenance) string {
	switch {
	case !ok:
		return "something rewrote this file after Codarr produced it"
	case p == domain.ProvenanceUntouched:
		return "Codarr has never written this file"
	default:
		return "the file still matches what Codarr recorded at promotion"
	}
}
