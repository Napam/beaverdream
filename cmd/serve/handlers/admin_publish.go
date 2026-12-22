package handlers

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

// maxPublishBody caps a publish request before it is parsed. A page is at most
// the configured page cap, and the two schemas are small next to it.
const maxPublishBody = 8 << 20

// publishRequest is a whole page a hand-written worker ships. The schemas are
// the same key lists the model writes, so a publish runs the same cleaners.
type publishRequest struct {
	HTML          string          `json:"html"`
	CSS           string          `json:"css"`
	StateSchema   json.RawMessage `json:"state_schema"`
	JournalSchema json.RawMessage `json:"journal_schema"`
	Reason        string          `json:"reason"`
	Notes         *string         `json:"notes"`
	DryRun        bool            `json:"dry_run"`
	Force         bool            `json:"force"`
}

// publishResponse names the version the publish appended and its state schema.
type publishResponse struct {
	Version     int64           `json:"version,omitempty"`
	StateSchema json.RawMessage `json:"state_schema,omitempty"`
	Reason      string          `json:"reason"`
	DryRun      bool            `json:"dry_run,omitempty"`
	Warnings    []string        `json:"warnings"`
}

// publishFailure lists every check a publish failed, so a worker can fix them
// in one pass.
type publishFailure struct {
	Errors   []string `json:"errors"`
	Warnings []string `json:"warnings,omitempty"`
}

// PublishPage ships a hand-written page as a normal new version. It runs the
// checks a turn runs on the page it stores, records a publish turn, and
// appends the version in one transaction, so undo and restore see it like any
// other change.
func (h *Handlers) PublishPage(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxPublishBody)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var in publishRequest
	err := decoder.Decode(&in)
	if err == nil {
		err = decoder.Decode(new(json.RawMessage))
		if errors.Is(err, io.EOF) {
			err = nil
		} else if err == nil {
			err = errors.New("expected a single JSON object")
		}
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writePublishJSON(w, http.StatusRequestEntityTooLarge, publishFailure{
				Errors: []string{fmt.Sprintf("body is over %d bytes", maxPublishBody)},
			})
			return
		}
		writePublishJSON(w, http.StatusBadRequest, publishFailure{
			Errors: []string{"invalid publish JSON: " + err.Error()},
		})
		return
	}

	// A queued post or a running turn owns the page. Refuse instead of
	// waiting, so a worker hears about the conflict now.
	if h.hasWork() {
		writePublishJSON(w, http.StatusConflict, publishFailure{
			Errors: []string{"a turn is running or queued; publish when the world is idle"},
		})
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	// The lock is free, but a turn could have queued while this waited.
	if h.hasWork() {
		writePublishJSON(w, http.StatusConflict, publishFailure{
			Errors: []string{"a turn is running or queued; publish when the world is idle"},
		})
		return
	}

	ctx := r.Context()
	row, err := h.queries.CurrentSite(ctx)
	if err != nil {
		h.logger.Error("Failed to load current site for a publish", slog.Any("error", err))
		http.Error(w, "Could not publish", http.StatusInternalServerError)
		return
	}
	limits, _ := effectiveLimits(ctx, h.reg, h.cfg, h.logger)

	// A journal append must not stamp a rules number between the schema
	// merge and the version write.
	h.stateMu.Lock()
	defer h.stateMu.Unlock()
	stored, err := readJournalStored(ctx, h.queries)
	if err != nil {
		h.logger.Error("Failed to read stored journal rows for a publish", slog.Any("error", err))
		http.Error(w, "Could not publish", http.StatusInternalServerError)
		return
	}

	current := siteFromRow(row)
	next, failed, warnings := checkPublish(in, current, limits, stored)
	problems, findings := webmaster.ShipProblems(ctx, current, next)
	for _, problem := range problems {
		if in.Force {
			warnings = append(warnings, problem.Message)
		} else {
			failed = append(failed, problem.Message)
		}
	}
	reason := strings.TrimSpace(in.Reason)
	if utf8.RuneCountInString(reason) > webmaster.MaxReasonLen {
		failed = append(failed, fmt.Sprintf("reason is over %d characters", webmaster.MaxReasonLen))
	}
	if in.Notes != nil &&
		utf8.RuneCountInString(strings.TrimSpace(*in.Notes)) > webmaster.MaxNotesLen {
		failed = append(failed, fmt.Sprintf("notes are over %d characters", webmaster.MaxNotesLen))
	}
	if len(failed) > 0 {
		writePublishJSON(w, http.StatusBadRequest, publishFailure{
			Errors: failed, Warnings: warnings,
		})
		return
	}

	out := publishResponse{Reason: reason, DryRun: in.DryRun, Warnings: warnings}
	if in.DryRun {
		writePublishJSON(w, http.StatusOK, out)
		return
	}

	body := "published a new page"
	if reason != "" {
		body += ": " + reason
	}

	var version sqlc.SiteVersion
	err = h.inTx(ctx, func(q *sqlc.Queries) error {
		var notes string
		if in.Notes != nil {
			notes = truncate(strings.TrimSpace(*in.Notes), webmaster.MaxNotesLen)
		} else {
			inherited, err := q.LatestNotes(ctx)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("read notes for publish: %w", err)
			}
			notes = inherited
		}
		turnID, err := q.CreatePublishTurn(ctx, sqlc.CreatePublishTurnParams{
			Author: adminAuthor(ctx),
			Body:   body,
			Notes:  notes,
		})
		if err != nil {
			return fmt.Errorf("record publish turn: %w", err)
		}
		created, err := insertVersion(ctx, q, sqlc.CreateSiteVersionParams{
			Css:           next.CSS,
			Html:          next.HTML,
			StateSchema:   webmaster.NormalizeSchema(next.StateSchema),
			JournalSchema: webmaster.NormalizeSchema(next.JournalSchema),
			TurnID:        sql.NullInt64{Int64: turnID, Valid: true},
			Reason:        reason,
		})
		version = created
		return err
	})
	if err != nil {
		h.logger.Error("Failed to publish a page", slog.Any("error", err))
		http.Error(w, "Could not publish", http.StatusInternalServerError)
		return
	}

	h.setVersion(version.ID)
	pageBytes := len(next.CSS) + len(next.HTML)
	h.recordWorldHealth(ctx, "changed", pageBytes, true)
	webmaster.LogScopeFindings(ctx, h.logger, findings)
	h.logger.Info("Page published",
		slog.Int64("version_id", version.ID),
		slog.Int("page_bytes", pageBytes),
		slog.String("reason", reason),
	)
	out.Version = version.ID
	out.StateSchema = json.RawMessage(version.StateSchema)
	writePublishJSON(w, http.StatusOK, out)
}

// checkPublish runs the checks a turn runs on a page before it ships. Every
// failure is collected so one response names them all.
func checkPublish(
	in publishRequest,
	current webmaster.Site,
	limits webmaster.Limits,
	stored map[string]webmaster.JournalStored,
) (next webmaster.Site, failed, warnings []string) {
	next = webmaster.Site{
		HTML:          strings.TrimSpace(in.HTML),
		CSS:           strings.TrimSpace(in.CSS),
		StateSchema:   current.StateSchema,
		JournalSchema: current.JournalSchema,
	}
	warnings = []string{}
	html, err := webmaster.CleanHTML(in.HTML)
	if err != nil {
		failed = append(failed, err.Error())
	} else {
		next.HTML = html
	}
	if err := webmaster.CheckPageSize(next.CSS, next.HTML, limits.PageBytes); err != nil {
		failed = append(failed, err.Error())
	}

	stateSchema, err := publishStateSchema(in.StateSchema)
	if err != nil {
		failed = append(failed, err.Error())
	} else {
		next.StateSchema = stateSchema
	}
	journalSchema, raised, err := publishJournalSchema(
		in.JournalSchema,
		current.JournalSchema,
		stored,
	)
	if err != nil {
		failed = append(failed, err.Error())
	} else {
		next.JournalSchema = journalSchema
		warnings = append(warnings, raised...)
		if warning := webmaster.DroppedJournalWarning(current, next); warning != "" {
			warnings = append(warnings, warning)
		}
	}
	return next, failed, warnings
}

// publishStateSchema decodes the declared state keys and cleans them.
func publishStateSchema(raw json.RawMessage) (string, error) {
	var keys []webmaster.StateKeyInput
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &keys); err != nil {
			return "", fmt.Errorf("state_schema is not a list of keys: %w", err)
		}
	}
	return webmaster.CleanStateSchema(keys)
}

// publishJournalSchema decodes the declared journal keys and cleans them
// against the schema they replace and what stored rows carry.
func publishJournalSchema(
	raw json.RawMessage,
	current string,
	stored map[string]webmaster.JournalStored,
) (string, []string, error) {
	var keys []webmaster.JournalKeyInput
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &keys); err != nil {
			return "", nil, fmt.Errorf("journal_schema is not a list of keys: %w", err)
		}
	}
	return webmaster.CleanJournalSchema(
		keys,
		webmaster.ParseJournalSchema(current),
		stored,
	)
}

func writePublishJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
