package handler

import (
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/YannKr/downloadonce/internal/auth"
	"github.com/YannKr/downloadonce/internal/db"
)

func (h *Handler) CampaignSSE(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if _, err := uuid.Parse(id); err != nil {
		http.NotFound(w, r)
		return
	}

	// The events on this topic carry token IDs, and a token ID is the whole
	// download URL. Only the campaign's owner may subscribe.
	campaign, err := db.GetCampaign(h.DB, id)
	if err != nil || campaign == nil {
		http.NotFound(w, r)
		return
	}
	if campaign.AccountID != auth.AccountFromContext(r.Context()) && !auth.IsAdmin(r.Context()) {
		http.NotFound(w, r)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming not supported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch, unsub := h.SSE.Subscribe("campaign:" + id)
	defer unsub()

	// Send initial keepalive
	fmt.Fprintf(w, ": connected\n\n")
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case evt, ok := <-ch:
			if !ok {
				return
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evt.Type, evt.Data)
			flusher.Flush()
		}
	}
}

func (h *Handler) TokenSSE(w http.ResponseWriter, r *http.Request) {
	tokenStr := chi.URLParam(r, "token")
	if _, err := uuid.Parse(tokenStr); err != nil {
		http.NotFound(w, r)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming not supported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch, unsub := h.SSE.Subscribe("token:" + tokenStr)
	defer unsub()

	// Send initial keepalive
	fmt.Fprintf(w, ": connected\n\n")
	// The file may have become ready between loading the page and subscribing.
	// That event is gone, and without it the page would wait forever.
	if token, err := db.GetToken(h.DB, tokenStr); err == nil && token != nil && token.State != "PENDING" {
		fmt.Fprintf(w, "event: token_ready\ndata: {}\n\n")
	}
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case evt, ok := <-ch:
			if !ok {
				return
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evt.Type, evt.Data)
			flusher.Flush()
		}
	}
}
