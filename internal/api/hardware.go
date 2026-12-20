package api

import (
	"net/http"

	"github.com/pontiki-ab/gokit/v3/httpserver"
	gen "github.com/yama6a/codarr/api"
	"github.com/yama6a/codarr/internal/decide"
	"github.com/yama6a/codarr/internal/hardware"
)

// GetHardware is cache-first: re-probing on every read burns the whole ffmpeg matrix for
// an answer already in SQLite, so only the button forces a fresh run (plan.md 10.1).
func (s *Server) GetHardware(w http.ResponseWriter, r *http.Request) {
	caps, err := s.hardware.Capabilities(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, hardwareView(caps))
}

// ProbeHardware re-runs the whole matrix now, replacing the cache.
func (s *Server) ProbeHardware(w http.ResponseWriter, r *http.Request) {
	caps, err := s.hardware.Probe(r.Context())
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, hardwareView(caps))
}

func hardwareView(caps hardware.Capabilities) gen.Hardware {
	entries := make([]gen.HWCapability, 0, len(caps.Entries))
	for _, c := range caps.Entries {
		entries = append(entries, hwCapability(c))
	}

	out := gen.Hardware{
		Capabilities:         entries,
		FfmpegVersion:        strPtr(caps.FfmpegVersion),
		HardwareDecodeCodecs: decide.HardwareDecodeCodecs(),
		QsvDevice:            strPtr(caps.Device),
		Remediation:          strPtr(caps.Remediation()),
	}

	if !caps.ProbedAt.IsZero() {
		out.ProbedAt = new(caps.ProbedAt)
	}

	if caps.Probed() {
		out.SelectedEncoder = new(gen.Encoder(caps.Select(false).Encoder))
	}

	return out
}
