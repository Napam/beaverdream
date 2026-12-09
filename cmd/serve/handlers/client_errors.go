package handlers

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

// ClientError is the page reporting its own failure. The model cannot read a
// browser console, so a thrown script is written into the room as an event the
// webmaster sees on its next turn.
func (h *Handlers) ClientError(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 2048)
	var in struct {
		Message string `json:"message"`
		Version int64  `json:"version"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	message := webmaster.CleanStateValue(in.Message)
	if message == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// An error from a page that has since been replaced is about code nobody
	// is served any more. Writing it into the room would send the webmaster
	// to fix a page that is already gone, and it would spend the alert cap
	// that real errors need.
	currentVersion := h.currentVersionID(r.Context())
	if in.Version > 0 && currentVersion > 0 && currentVersion != in.Version {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !h.allowAlert(message) {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	countVersion(
		r.Context(),
		h.logger,
		h.queries,
		currentVersion,
		statAlert,
		truncate(message, maxAlertStatLen),
	)
	if _, err := h.queries.CreateTurn(r.Context(), sqlc.CreateTurnParams{
		Kind:   webmaster.TurnAlert,
		Author: "browser",
		Body:   message,
	}); err != nil {
		h.logger.Error("Failed to record a browser error", slog.Any("error", err))
	} else if h.reg != nil {
		// The lobby card shows the open alert count, so a recorded alert
		// moves the cached row too. A failed cache write keeps the alert.
		if err := h.reg.BumpWorldAlerts(r.Context(), h.worldInfo().ID); err != nil {
			h.logger.Warn("Failed to record a world alert",
				slog.String("world_id", h.worldInfo().ID),
				slog.Any("error", err),
			)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// allowAlert collapses a burst of identical script errors into one event and
// caps the total, so a render loop cannot fill the room with its own noise.
func (h *Handlers) allowAlert(message string) bool {
	now := time.Now()
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	if h.alertSeen == nil {
		h.alertSeen = make(map[string]time.Time)
	}
	if at, ok := h.alertSeen[message]; ok && now.Sub(at) < alertRepeatWindow {
		return false
	}
	recent := 0
	for text, at := range h.alertSeen {
		if now.Sub(at) > alertBurstWindow {
			delete(h.alertSeen, text)
			continue
		}
		recent++
	}
	if recent >= maxAlertsPerBurst {
		return false
	}
	h.alertSeen[message] = now
	return true
}
