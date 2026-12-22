package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
	"github.com/Napam/beaverdream/web/pages"
)

// autoRepairOrigin marks a turn the server started from repeated browser
// alerts, not an admin click. It is stored as the run's origin and keeps the
// turn off the player budget.
const autoRepairOrigin = "alert"

// autoRepairAuthor is the turn author for an alert repair. It keeps the room
// and the panel from reading the turn as something an admin sent. The origin,
// not this name, marks the turn as a repair: a person can choose the name.
const autoRepairAuthor = "browser alert"

// autoRepairDailyCap is how many automatic repairs one world may start in a
// UTC day. They cost no player budget, so this is the server's spend limit.
const autoRepairDailyCap = 3

// alertBeforeInsert runs after a beacon has chosen the page its report belongs
// to and before it stores the report. Tests pause here to start a reset;
// production leaves it nil.
var alertBeforeInsert func()

// alertKey is one visitor's repeat window for one message. Visitors are
// counted apart, so two people who hit the same error both reach the room.
type alertKey struct {
	identity string
	message  string
}

// alertRepair is a repair the beacon found and handed to the worker. The
// worker checks the page again under the changeset lock before running it.
type alertRepair struct {
	Version     int64
	CreatedAt   string
	Reset       int64
	Instruction string
}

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
	if h.storeAlert(r, message, in.Version) {
		// The lobby card shows the open alert count, so a recorded alert
		// moves the cached row too. The registry write stays outside the
		// reset boundary: a failed or slow cache write must not hold a reset,
		// and it never costs the alert.
		h.bumpLobbyAlerts(r.Context())
	}
	w.WriteHeader(http.StatusNoContent)
}

// storeAlert binds a report to its page and stores it under the boundary
// reset uses, so the page it names cannot be reset between the read and the
// insert. It reports whether the alert was stored.
func (h *Handlers) storeAlert(r *http.Request, message string, reported int64) bool {
	h.resetMu.RLock()
	defer h.resetMu.RUnlock()

	// An error from a page that has since been replaced is about code nobody
	// is served any more. Writing it into the room would send the webmaster
	// to fix a page that is already gone, and it would spend the alert cap
	// that real errors need. The stamp travels with the report: an id alone
	// is reused after a reset.
	stamp, err := h.queries.CurrentVersionStamp(r.Context())
	if err != nil {
		h.logger.Error("Failed to read the page a browser error names", slog.Any("error", err))
		return false
	}
	version := sql.NullInt64{}
	if reported > 0 {
		if reported != stamp.ID {
			return false
		}
		version = sql.NullInt64{Int64: reported, Valid: true}
	}
	identity := ""
	if p := principalFrom(r); p != nil {
		identity = p.IdentityID
	}
	if !h.allowAlert(identity, message) {
		return false
	}

	countVersion(
		r.Context(),
		h.logger,
		h.queries,
		stamp.ID,
		statAlert,
		truncate(message, maxAlertStatLen),
	)
	// The report keeps the version the page declared and the stamp that page
	// had when this request read it, not the current page at insert time.
	reportedAt := ""
	if version.Valid {
		reportedAt = stamp.CreatedAt
	}
	if alertBeforeInsert != nil {
		alertBeforeInsert()
	}
	if _, err := h.queries.CreateAlert(r.Context(), sqlc.CreateAlertParams{
		Body:              message,
		IdentityID:        identity,
		ReportedVersionID: version,
		ReportedVersionAt: reportedAt,
	}); err != nil {
		h.logger.Error("Failed to record a browser error", slog.Any("error", err))
		return false
	}
	if version.Valid && !h.cfg.DisableAlertRepairs {
		h.repairFromAlerts(r.Context(), version.Int64, reportedAt, message)
	}
	return true
}

// bumpLobbyAlerts counts a stored alert on the world's lobby card. A failed
// cache write keeps the alert.
func (h *Handlers) bumpLobbyAlerts(ctx context.Context) {
	if h.reg == nil {
		return
	}
	if err := h.reg.BumpWorldAlerts(ctx, h.worldInfo().ID); err != nil {
		h.logger.Warn("Failed to record a world alert",
			slog.String("world_id", h.worldInfo().ID),
			slog.Any("error", err),
		)
	}
}

// repairFromAlerts asks the model to fix a page that keeps throwing the same
// script error. Two different visitors on the current page are enough, and the
// database holds the once-per-page and daily rules. The turn carries the
// instruction the admin fix button sends and runs as an alert turn, so it
// costs no player budget.
func (h *Handlers) repairFromAlerts(
	ctx context.Context,
	version int64,
	reportedAt, message string,
) {
	if version <= 0 || reportedAt == "" {
		return
	}
	site, err := h.queries.GetSiteVersion(ctx, version)
	if err != nil {
		// A version that is already gone is not one to repair.
		return
	}
	if site.CreatedAt != reportedAt {
		// The page was replaced, or a reset reused the id, while this report
		// waited. It belongs to the page that is gone.
		return
	}
	senders, err := h.queries.CountAlertSenders(ctx, sqlc.CountAlertSendersParams{
		ReportedVersionID: sql.NullInt64{Int64: version, Valid: true},
		ReportedVersionAt: reportedAt,
		Body:              message,
	})
	if err != nil {
		h.logger.Error("Failed to count browser alerts", slog.Any("error", err))
		return
	}
	if senders < 2 || !h.alertRepairAllowed(ctx, site) {
		return
	}
	h.queueAlertRepair(alertRepair{
		Version:   site.ID,
		CreatedAt: site.CreatedAt,
		Reset:     h.resetGen.Load(),
		Instruction: pages.AlertGroup{
			Message: message,
			Count:   int(senders),
		}.FixInstruction(site.ID),
	})
}

// alertRepairAllowed reports whether a page may still get its one repair. A
// repair that already ran after the page was written rules it out, and so does
// a page a repair wrote. The daily cap bounds the server's unmetered spend for
// the whole world.
func (h *Handlers) alertRepairAllowed(ctx context.Context, site sqlc.SiteVersion) bool {
	origin, err := h.queries.VersionTurnOrigin(ctx, site.ID)
	if err != nil {
		h.logger.Error("Failed to read the alert's version origin", slog.Any("error", err))
		return false
	}
	if origin == autoRepairOrigin {
		return false
	}
	repairs, err := h.queries.CountRepairsSince(ctx, site.CreatedAt)
	if err != nil {
		h.logger.Error("Failed to count alert repairs", slog.Any("error", err))
		return false
	}
	if repairs > 0 {
		return false
	}
	now := h.now().UTC()
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	today, err := h.queries.CountRepairsSince(ctx, dayStart.Format(sqliteTime))
	if err != nil {
		h.logger.Error("Failed to count the day's alert repairs", slog.Any("error", err))
		return false
	}
	return today < autoRepairDailyCap
}

// queueAlertRepair hands a repair to the worker. Only the newest request is
// kept: the worker rechecks it against the page before it runs.
func (h *Handlers) queueAlertRepair(repair alertRepair) {
	h.liveMu.Lock()
	h.pendingRepair = &repair
	h.liveMu.Unlock()
	h.hub.publish(topicBusy)
	h.wakeWorker()
}

// runQueuedRepair runs the queued repair with the changeset lock held. It
// reports false when there is nothing to run or the page it named is no longer
// current, so a replacement that landed while the worker waited is left alone.
func (h *Handlers) runQueuedRepair() bool {
	h.liveMu.Lock()
	repair := h.pendingRepair
	// Admin work owns the next turn. Leave the repair queued and let
	// endRun wake the worker once the instruction has run.
	if repair == nil || h.running != nil || len(h.waiting) > 0 {
		h.liveMu.Unlock()
		return false
	}
	h.pendingRepair = nil
	// Keep the world busy from here to beginRun, which counts the run itself.
	// The window between startRun and beginRun would otherwise read idle and
	// let an unload close the database under the repair.
	h.draining++
	h.liveMu.Unlock()
	defer h.clearDraining()

	if repair.Reset != h.resetGen.Load() {
		return false
	}
	ctx := context.Background()
	current, err := h.queries.CurrentSite(ctx)
	if err != nil {
		h.logger.Error("Failed to read the page an alert repair named", slog.Any("error", err))
		return false
	}
	if current.ID != repair.Version || current.CreatedAt != repair.CreatedAt {
		return false
	}
	if !h.alertRepairAllowed(ctx, current) {
		return false
	}
	h.logger.Info("Browser alerts started a repair",
		slog.Int64("version_id", current.ID),
		slog.String("instruction", repair.Instruction),
	)
	if _, err := h.runChangesetLocked(
		ctx, autoRepairOrigin, autoRepairAuthor, repair.Instruction, nil,
	); err != nil {
		h.logger.Error("Alert repair failed", slog.Any("error", err))
	}
	return true
}

// allowAlert collapses a burst of identical script errors from one visitor
// into one event and caps the total, so a render loop cannot fill the room
// with its own noise. Two visitors reporting the same error both get through.
func (h *Handlers) allowAlert(identity, message string) bool {
	now := time.Now()
	key := alertKey{identity: identity, message: message}
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	if h.alertSeen == nil {
		h.alertSeen = make(map[alertKey]time.Time)
	}
	if at, ok := h.alertSeen[key]; ok && now.Sub(at) < alertRepeatWindow {
		return false
	}
	recent := 0
	for seen, at := range h.alertSeen {
		if now.Sub(at) > alertBurstWindow {
			delete(h.alertSeen, seen)
			continue
		}
		recent++
	}
	if recent >= maxAlertsPerBurst {
		return false
	}
	h.alertSeen[key] = now
	return true
}
