package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/webmaster"
	"github.com/go-chi/chi/v5"
)

const (
	// maxJournalBody is the longest request body read: the largest row of an
	// items key plus the envelope around it.
	maxJournalBody = 128*1024 + 4096
	// maxJournalRead matches the largest key the model can declare, so a
	// first load gets the whole feed instead of its oldest page.
	maxJournalRead    = 1000
	maxAlertsPerBurst = 5
	alertBurstWindow  = 10 * time.Minute
	alertRepeatWindow = 2 * time.Minute
	// maxAlertStatLen is how much of an alert message the play report keeps.
	// It leaves room for the stack frame names the beacon appends.
	maxAlertStatLen = 160
)

// The reasons a journal append can be refused. They are written into the play
// report next to the key, so the model sees which refusal its own page keeps
// hitting.
const (
	journalRefusedUnknown = "unknown"
	journalRefusedRules   = "rules"
	journalRefusedPayload = "payload"
	journalRefusedSlow    = "slow"
	journalRefusedGone    = "gone"
	journalRefusedClosed  = "closed"
	journalRefusedFailed  = "failed"
	journalRefusedFull    = "full"
)

// journalRefusal is why an append was turned down: the answer the page gets
// and the reason the play report counts.
type journalRefusal struct {
	status  int
	reason  string
	message string
}

func (r *journalRefusal) Error() string { return r.message }

const (
	// journalNameTTL is how long a resolved display name is reused, so a
	// stream pushing many rows does not read the registry for each. A renamed
	// player shows the old name for at most this long.
	journalNameTTL = time.Minute
	// journalNameFallback is shown for a writer with no usable name.
	journalNameFallback = "someone"
)

type journalNameEntry struct {
	name  string
	until time.Time
}

// journalBucket is one visitor's short-term write allowance for one key.
type journalBucket struct {
	tokens float64
	at     time.Time
}

// journalRow is one event as the page sees it. The payload stays raw JSON: the
// server never interprets it.
type journalRow struct {
	ID      int64           `json:"id"`
	Key     string          `json:"key"`
	Visitor string          `json:"visitor"`
	Name    string          `json:"name"`
	Item    string          `json:"item,omitempty"`
	Payload json.RawMessage `json:"payload"`
	Match   int64           `json:"match"`
	Rules   int64           `json:"rules"`
	At      string          `json:"at"`
}

// JournalReadResponse is what a page gets when it asks for events. Rows carry
// raw payloads the server never interprets.
type JournalReadResponse struct {
	Key   string       `json:"key"`
	Match int64        `json:"match"`
	Rules int64        `json:"rules"`
	Rows  []journalRow `json:"rows"`
}

func journalRowFrom(row sqlc.Journal) journalRow {
	payload := json.RawMessage(row.Payload)
	if !json.Valid(payload) {
		payload = json.RawMessage("{}")
	}
	return journalRow{
		ID:      row.ID,
		Key:     row.Key,
		Visitor: row.Visitor,
		Item:    row.Item,
		Payload: payload,
		Match:   row.Match,
		Rules:   row.Rules,
		At:      row.CreatedAt,
	}
}

// namedJournalRows is rows as a page gets them, each with its writer's current
// display name.
func (h *Handlers) namedJournalRows(ctx context.Context, rows []sqlc.Journal) []journalRow {
	out := make([]journalRow, len(rows))
	for i, row := range rows {
		out[i] = journalRowFrom(row)
		out[i].Name = h.journalName(ctx, row.Visitor)
	}
	return out
}

// journalName is the display name a page shows for a writer. Unlike
// authorName it never falls back to the id.
func (h *Handlers) journalName(ctx context.Context, id string) string {
	now := h.now()
	h.journalNamesMu.Lock()
	entry, ok := h.journalNames[id]
	h.journalNamesMu.Unlock()
	if ok && now.Before(entry.until) {
		return entry.name
	}
	name := journalNameFallback
	if h.reg != nil && id != "" {
		identity, err := h.reg.GetIdentity(ctx, id)
		switch {
		case err == nil:
			if !identity.Disabled() && identity.DisplayName != "" {
				name = identity.DisplayName
			}
		case !errors.Is(err, registry.ErrNotFound):
			// A failed read is not remembered.
			return name
		}
	}
	h.journalNamesMu.Lock()
	defer h.journalNamesMu.Unlock()
	if h.journalNames == nil {
		h.journalNames = make(map[string]journalNameEntry)
	}
	h.journalNames[id] = journalNameEntry{name: name, until: now.Add(journalNameTTL)}
	return name
}

// publicVisitor is what a world row carries: the identity id itself. One
// stable id across every browser session and every world is what lets the same
// person keep their seat, holdings and journal rows.
func publicVisitor(identityID string) string {
	return identityID
}

// JournalAppend stores one event. The page owns the meaning; the server owns
// order, identity, the match boundary and the rules stamp.
func (h *Handlers) JournalAppend(w http.ResponseWriter, r *http.Request) {
	key := chi.URLParam(r, "key")
	p := principalFrom(r)
	if p == nil {
		// No play session: the page is not served a version at all. Count it
		// under the current version so a page that lost its session shows up.
		h.countJournalRefusal(r.Context(), h.currentVersionID(r.Context()), key, journalRefusedGone)
		writeStateError(w, http.StatusUnauthorized, "sign in to play")
		return
	}
	visitor := p.IdentityID

	r.Body = http.MaxBytesReader(w, r.Body, maxJournalBody)
	var in struct {
		Payload json.RawMessage `json:"payload"`
		Match   int64           `json:"match"`
		Rules   int64           `json:"rules"`
		Item    string          `json:"item"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		h.countJournalRefusal(
			r.Context(),
			h.currentVersionID(r.Context()),
			key,
			journalRefusedPayload,
		)
		writeStateError(w, http.StatusBadRequest, "bad event")
		return
	}

	// The schema is read in the transaction that writes, so a new version
	// cannot land between the checks and the row. The mutex makes reading the
	// newest match and appending one step, so two visitors cannot open the
	// same next match at once.
	var (
		row       sqlc.Journal
		def       webmaster.JournalKey
		versionID int64
	)
	visitorID := publicVisitor(visitor)
	h.stateMu.Lock()
	err := h.inTx(r.Context(), func(q *sqlc.Queries) error {
		site, err := q.CurrentSite(r.Context())
		if err != nil {
			return fmt.Errorf("load the world: %w", err)
		}
		versionID = site.ID
		var ok bool
		def, ok = webmaster.ParseJournalSchema(site.JournalSchema)[key]
		if !ok {
			return &journalRefusal{
				http.StatusNotFound, journalRefusedUnknown, "unknown journal key",
			}
		}
		// The page says which rules its code was written for. A different
		// number is a tab still running a replaced reducer: its payload would
		// land under rules it does not follow, so it is refused and the page
		// reloads.
		rules := int64(def.Rules)
		if in.Rules != rules {
			return &journalRefusal{
				http.StatusConflict, journalRefusedRules, "the page is out of date",
			}
		}
		payload, payloadErr := webmaster.CleanJournalPayload(in.Payload, def.Items)
		var bad string
		switch {
		case payloadErr != nil:
			bad = payloadErr.Error()
		case def.Items && !webmaster.ValidJournalItem(in.Item):
			bad = "an items key needs an item: 1 to 64 letters, digits or _ . / : -"
		case !def.Items && in.Item != "":
			bad = "only an items key takes an item"
		}
		if bad != "" {
			return &journalRefusal{http.StatusBadRequest, journalRefusedPayload, bad}
		}
		if !h.allowJournalWrite(visitor, key) {
			return &journalRefusal{http.StatusTooManyRequests, journalRefusedSlow, "slow down"}
		}

		latest, err := q.JournalLatest(r.Context(), key)
		if err != nil {
			return err
		}
		current := max(latest.CurrentMatch, 1)
		match := in.Match
		if match <= 0 {
			match = current
		}
		// An items key has no matches, so nobody can hide everyone's work.
		if def.Items && match > current {
			return &journalRefusal{
				http.StatusBadRequest, journalRefusedPayload, "an items key has no matches",
			}
		}
		if match < current || match > current+1 {
			return &journalRefusal{
				http.StatusBadRequest, journalRefusedClosed, webmaster.JournalMatchClosed,
			}
		}

		// A latest key keeps one row per visitor per match, so this append
		// replaces the earlier one in the same transaction. A failed insert
		// rolls the delete back, so a refusal never drops a row.
		if def.Latest {
			if err := q.DeleteJournalVisitorMatch(r.Context(), sqlc.DeleteJournalVisitorMatchParams{
				Key:     key,
				Visitor: visitorID,
				Match:   match,
			}); err != nil {
				return err
			}
		}
		if def.Items {
			held, err := q.JournalItemBytes(r.Context(), sqlc.JournalItemBytesParams{
				Key: key, Item: in.Item,
			})
			if err != nil {
				return err
			}
			// A row that does not grow always fits, even in a key already
			// past the total.
			grown := int64(len(payload)) - held.ItemBytes
			if grown > 0 && held.Total+grown > webmaster.MaxItemsBytes {
				return &journalRefusal{
					http.StatusUnprocessableEntity, journalRefusedFull,
					"this key is full: no more data fits",
				}
			}
			replaced, err := q.DeleteJournalItem(r.Context(), sqlc.DeleteJournalItemParams{
				Key:  key,
				Item: in.Item,
			})
			if err != nil {
				return err
			}
			if replaced == 0 && latest.RowCount >= int64(def.Max) {
				return &journalRefusal{
					http.StatusUnprocessableEntity, journalRefusedFull,
					"this key is full: no new items fit",
				}
			}
		}
		row, err = q.AppendJournal(r.Context(), sqlc.AppendJournalParams{
			Key:     key,
			Visitor: visitorID,
			Payload: payload,
			Match:   match,
			Rules:   rules,
			Item:    in.Item,
		})
		return err
	})
	appended := err == nil
	if appended && !def.Items {
		err = h.queries.TrimJournal(r.Context(), sqlc.TrimJournalParams{
			Key:    key,
			Offset: int64(def.Max),
		})
	}
	h.stateMu.Unlock()
	if appended {
		// The row is committed even if the trim failed, so the page still has
		// to hear about it.
		h.hub.publish(topicJournal)
		countVersion(r.Context(), h.logger, h.queries, versionID, statJournal, key)
	}
	var refused *journalRefusal
	if errors.As(err, &refused) {
		h.countJournalRefusal(r.Context(), versionID, key, refused.reason)
		writeStateError(w, refused.status, refused.message)
		return
	}
	if err != nil {
		if !appended {
			h.countJournalRefusal(r.Context(), versionID, key, journalRefusedFailed)
		}
		h.logger.Error("Failed to write the journal", slog.Any("error", err))
		writeStateError(w, http.StatusInternalServerError, "could not store that")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(h.namedJournalRows(r.Context(), []sqlc.Journal{row})[0])
}

// JournalRead returns the newest events when since is 0, or the events after a
// cursor. A latest key returns one row per visitor, so its first read shows
// where everyone is now instead of their history. The page filters by match
// and rules; the server reports the newest match so a page can notice a
// rematch.
func (h *Handlers) JournalRead(w http.ResponseWriter, r *http.Request) {
	key := chi.URLParam(r, "key")

	site, err := h.queries.CurrentSite(r.Context())
	if err != nil {
		writeStateError(w, http.StatusInternalServerError, "could not load the world")
		return
	}
	schema := webmaster.ParseJournalSchema(site.JournalSchema)
	def, ok := schema[key]
	if !ok {
		writeStateError(w, http.StatusNotFound, "unknown journal key")
		return
	}

	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	if since < 0 {
		since = 0
	}
	latest, err := h.queries.JournalLatest(r.Context(), key)
	if err != nil {
		h.logRead("Failed to read journal state", err)
		writeStateError(w, http.StatusInternalServerError, "could not read that")
		return
	}
	match := latest.CurrentMatch
	if match <= 0 {
		match = 1
	}
	rules := int64(def.Rules)

	// A first load reads newest-first and reverses the page, so a read that lands
	// between an append and its trim keeps the new row. An ascending read would
	// return the oldest 1000 of 1001 and drop it. A cursor read stays ascending,
	// because the page needs the rows right after its cursor. A latest key's
	// first read is one row per visitor of the newest match, already ascending.
	var rows []sqlc.Journal
	switch {
	case since == 0 && def.Latest:
		rows, err = h.queries.JournalNewestPerVisitor(
			r.Context(),
			sqlc.JournalNewestPerVisitorParams{
				Key:      key,
				Match:    match,
				PageSize: maxJournalRead,
			},
		)
	case since == 0:
		rows, err = h.queries.JournalPage(r.Context(), sqlc.JournalPageParams{
			Key:      key,
			PageSize: maxJournalRead,
		})
		slices.Reverse(rows)
	default:
		rows, err = h.queries.ListJournalSince(r.Context(), sqlc.ListJournalSinceParams{
			Key:   key,
			ID:    since,
			Limit: maxJournalRead,
		})
	}
	if err != nil {
		h.logRead("Failed to read the journal", err)
		writeStateError(w, http.StatusInternalServerError, "could not read that")
		return
	}

	out := h.namedJournalRows(r.Context(), rows)

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(JournalReadResponse{
		Key:   key,
		Match: match,
		Rules: rules,
		Rows:  out,
	})
}

// allowJournalWrite keeps one visitor from flooding one feed without stalling
// a game: a burst is allowed, then it refills at the journal rate.
func (h *Handlers) allowJournalWrite(visitor, key string) bool {
	now := time.Now()
	slot := visitor + "\x00" + key
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	if h.journalBucket == nil {
		h.journalBucket = make(map[string]*journalBucket)
	}
	if len(h.journalBucket) > 256 {
		for slot, old := range h.journalBucket {
			if now.Sub(old.at) > time.Minute {
				delete(h.journalBucket, slot)
			}
		}
	}
	bucket, ok := h.journalBucket[slot]
	if !ok {
		bucket = &journalBucket{tokens: webmaster.JournalBurst, at: now}
		h.journalBucket[slot] = bucket
	}
	return takeJournalToken(bucket, now)
}

// takeJournalToken refills a bucket and spends one token when it has one.
func takeJournalToken(bucket *journalBucket, now time.Time) bool {
	bucket.tokens += now.Sub(bucket.at).Seconds() * webmaster.JournalRate
	bucket.at = now
	if bucket.tokens > webmaster.JournalBurst {
		bucket.tokens = webmaster.JournalBurst
	}
	if bucket.tokens < 1 {
		return false
	}
	bucket.tokens--
	return true
}

// journalState fills the declared keys with what the page and the prompt need:
// the newest match, its rules number, how many rows exist, and the last few
// rows of the match being played under the current rules.
func (h *Handlers) journalState(
	ctx context.Context,
	schemaRaw string,
) map[string]webmaster.JournalState {
	schema := webmaster.ParseJournalSchema(schemaRaw)
	if len(schema) == 0 {
		return nil
	}
	state := make(map[string]webmaster.JournalState, len(schema))
	for key, def := range schema {
		site := webmaster.JournalState{Match: 1, Rules: def.Rules, Max: def.Max}
		if latest, err := h.queries.JournalLatest(ctx, key); err == nil {
			if latest.CurrentMatch > 0 {
				site.Match = int(latest.CurrentMatch)
			}
			site.Rows = int(latest.RowCount)
		}
		if tail, err := h.queries.JournalTail(ctx, sqlc.JournalTailParams{
			Key:   key,
			Match: int64(site.Match),
			Rules: int64(site.Rules),
			Limit: 3,
		}); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				row := journalRowFrom(tail[i])
				site.Last = append(site.Last, webmaster.JournalTailRow{
					ID:      row.ID,
					Visitor: row.Visitor,
					Match:   int(row.Match),
					Item:    row.Item,
					Payload: row.Payload,
				})
			}
		}
		state[key] = site
	}
	return state
}

// journalStored describes the stored rows of every key that has any, declared
// or not. The schema tool reads it so a schema write never hides them.
func (h *Handlers) journalStored(ctx context.Context) map[string]webmaster.JournalStored {
	stored, err := readJournalStored(ctx, h.queries)
	if err != nil {
		h.logger.Error("Failed to read stored journal rows", slog.Any("error", err))
	}
	return stored
}

func readJournalStored(
	ctx context.Context,
	q *sqlc.Queries,
) (map[string]webmaster.JournalStored, error) {
	rows, err := q.JournalStored(ctx)
	if err != nil {
		return nil, err
	}
	stored := make(map[string]webmaster.JournalStored, len(rows))
	for _, row := range rows {
		stored[row.Key] = webmaster.JournalStored{
			Rules: int(row.Rules),
			Rows:  int(row.RowCount),
			Items: row.HasItems != 0,
		}
	}
	return stored, nil
}
