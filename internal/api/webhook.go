package api

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/pontiki-ab/gokit/v3/httpserver"
	gen "github.com/yama6a/codarr/api"
	"github.com/yama6a/codarr/internal/arr"
	"github.com/yama6a/codarr/internal/ingest"
	"github.com/yama6a/codarr/internal/pkg/domain"
)

// ReceiveArrWebhook is the receiver for one instance's Connect webhook.
//
// A Test event must return 200 with a body, because that is the only thing the
// operator sees when they paste the URL and press Test; it succeeds even for an
// instance not yet enabled in Codarr.
func (s *Server) ReceiveArrWebhook(w http.ResponseWriter, r *http.Request, webhookID string) {
	body, err := httpserver.ReadBody(r)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	if !json.Valid(body) {
		s.writeError(w, r, badRequest("the event body must be JSON"))

		return
	}

	instance, err := s.store.GetArrInstanceByWebhookID(r.Context(), webhookID)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	ev, err := parseWebhook(instance.Flavour, body)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	ack, err := s.webhooks.Handle(r.Context(), webhookID, ev)
	if err != nil {
		s.writeError(w, r, err)

		return
	}

	httpserver.WriteJSON(w, r, s.log, http.StatusOK, webhookAck(ack))
}

// internal/arr owns the Radarr and Sonarr differences, including the Rename shape that
// plan.md 13.1 gets wrong.
func parseWebhook(flavour domain.Flavour, body []byte) (ingest.Event, error) {
	parsed, err := arr.ParseWebhook(flavour, body)
	if err != nil {
		return ingest.Event{}, fmt.Errorf("parse %s webhook: %w", flavour, err)
	}

	ev := ingest.Event{
		Type:       ingest.EventType(parsed.Type),
		EntityID:   entityID(parsed),
		Title:      parsed.Title,
		FolderPath: parsed.FolderPath,
		IsUpgrade:  parsed.IsUpgrade,
	}

	for _, f := range parsed.Files {
		if f.RemotePath != "" {
			ev.Paths = append(ev.Paths, f.RemotePath)
		}

		// A Rename names both sides. The old path has to be retired too, or the
		// stored row keeps pointing at a file that no longer exists (13.1).
		if f.PreviousRemotePath != "" {
			ev.Paths = append(ev.Paths, f.PreviousRemotePath)
		}
	}

	return ev, nil
}

func entityID(e arr.Event) *int64 {
	switch {
	case e.Item.MovieID != 0:
		return new(e.Item.MovieID)
	case e.Item.SeriesID != 0:
		return new(e.Item.SeriesID)
	default:
		return nil
	}
}

func webhookAck(a ingest.Ack) gen.WebhookAck {
	out := gen.WebhookAck{Message: a.Message, Received: a.Received}

	for _, r := range a.Results {
		if r.MediaFileID != 0 {
			out.MediaFileId = new(r.MediaFileID)
		}

		if r.JobID != 0 {
			out.JobId = new(r.JobID)
		}
	}

	return out
}
