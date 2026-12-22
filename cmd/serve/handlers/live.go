package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
	"github.com/starfederation/datastar-go/datastar"
)

const (
	// liveKeepalive keeps an idle stream open behind proxies that close
	// quiet connections. Datastar ignores events it does not know.
	liveKeepalive = 20 * time.Second
	// liveHostRenew is how often a host page hears its grant again. The
	// runtime drops the grant after three missed renewals, so a stream that
	// dies without a visible disconnect stops simulating on its own.
	liveHostRenew = 5 * time.Second
	// liveWriteTimeout releases the grant when a stream stops draining.
	liveWriteTimeout = 10 * time.Second
	// livePostBatch is how many posts one push may prepend. A page further
	// behind than that gets the whole page again, the same 200 the page shows.
	livePostBatch = 200
	// liveJournalBatch is how many rows one push may carry. A page further
	// behind reads its feeds again instead.
	liveJournalBatch = 500
	// liveJournalBytes is how much payload one push may carry. Rows of an
	// items key are large, so a few of them fill a push the way a crowd of
	// small rows does.
	liveJournalBytes = 2 * 1024 * 1024
)

// liveView is one stream's projection: the cursor the page holds, plus the
// parts the page does not echo back.
type liveView struct {
	cursor webmaster.LiveCursor
	busy   bool
	// failed is true when the button last showed the cross.
	failed bool
	state  string
	// visitor is the raw cookie id this stream's page belongs to, or empty.
	// mine and tops are the last $mine and $tops pushed.
	visitor string
	mine    string
	rates   string
	tops    string
	// clears is the journal clear count this stream has told its page about.
	clears int64
	// stream is this page's presence stream id, the handle the host grant
	// compares against.
	stream int
	// here is the presence list this stream last pushed, as JSON.
	here string
	// host is the grant this stream last pushed, true or false.
	host string
}

// liveWriter bounds writes and flushes without timing out an idle stream.
type liveWriter struct {
	http.ResponseWriter
	controller *http.ResponseController
}

func (w liveWriter) Write(data []byte) (int, error) {
	_ = w.controller.SetWriteDeadline(time.Now().Add(liveWriteTimeout))
	return w.ResponseWriter.Write(data)
}

func (w liveWriter) FlushError() error {
	_ = w.controller.SetWriteDeadline(time.Now().Add(liveWriteTimeout))
	err := w.controller.Flush()
	if err == nil {
		_ = w.controller.SetWriteDeadline(time.Time{})
	}
	return err
}

// Live is the read side of the world: one Datastar stream per open page.
// Commands never answer with page content. They write, then publish a topic;
// every stream reads the database again for that topic and pushes only what
// its page lacks. GET never calls the model.
func (h *Handlers) Live(w http.ResponseWriter, r *http.Request) {
	// 204 is Datastar's signal to stop retrying.
	p := principalFrom(r)
	if p == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var signals struct {
		BD webmaster.LiveCursor `json:"_bd"`
	}
	if err := datastar.ReadSignals(r, &signals); err != nil {
		h.logger.Debug("Live stream sent unreadable signals", slog.Any("error", err))
	}

	// Subscribe before the first sync, so a change that lands during it is
	// pushed after it instead of lost.
	sub, cancel := h.hub.subscribeAs(topicAll, p.IdentityID, p.SessionHash)
	defer cancel()
	select {
	case <-sub.closed:
		w.WriteHeader(http.StatusNoContent)
		return
	default:
	}
	if !h.streamSessionValid(r, p) {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// A play page joins presence while its stream is open. Several tabs of
	// one visitor keep one place, and the page's first sync carries the list
	// and the host grant.
	visitor := publicVisitor(p.IdentityID)
	stream, arrived := h.presence.join(visitor)
	if arrived {
		h.hub.publish(topicPresence)
	}
	defer func() {
		// The oldest stream holds the host grant, so a leave can move it
		// even while the visitor stays present on another tab.
		h.presence.leave(stream, func() { h.hub.publish(topicPresence) })
		h.hub.publish(topicPresence)
	}()

	sse := datastar.NewSSE(liveWriter{w, http.NewResponseController(w)}, r)
	ctx := sse.Context()
	view := liveView{
		cursor:  signals.BD,
		clears:  h.journalClears.Load(),
		visitor: p.IdentityID,
		stream:  stream,
	}
	if err := h.syncLive(ctx, sse, &view, topicAll); err != nil {
		return
	}

	keepalive := time.NewTicker(liveKeepalive)
	defer keepalive.Stop()
	renew := time.NewTicker(liveHostRenew)
	defer renew.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-sub.closed:
			return
		case <-h.stop:
			return
		case <-keepalive.C:
			if err := sse.Send("keepalive", nil); err != nil {
				return
			}
		case <-renew.C:
			// The grant is a lease. Repeating it keeps the host page's lease
			// alive; every other page hears nothing and stays a viewer.
			if h.presence.host() != view.stream {
				continue
			}
			if err := sse.ExecuteScript(
				"window.bd && bd._host && bd._host(true)",
			); err != nil {
				return
			}
		case <-sub.wake:
			if err := h.syncLive(ctx, sse, &view, sub.take()); err != nil {
				return
			}
		}
	}
}

// syncLive brings one page up to date on the topics that changed. A failed
// read is logged and skipped, so the next change to that part retries it; only
// a failed write ends the stream, and the page reconnects with its cursor.
func (h *Handlers) syncLive(
	ctx context.Context,
	sse *datastar.ServerSentEventGenerator,
	view *liveView,
	t topic,
) error {
	before := view.cursor
	// The site goes first: a markup change reloads the page, and nothing
	// pushed after it matters.
	steps := []struct {
		topic topic
		sync  func(context.Context, *datastar.ServerSentEventGenerator, *liveView) error
	}{
		{topicSite, h.syncSite},
		{topicPosts, h.syncPosts},
		{topicState, h.syncState},
		{topicJournal, h.syncJournal},
		{topicBusy, h.syncBusy},
		{topicPresence, h.syncPresence},
	}
	for _, step := range steps {
		if t&step.topic == 0 {
			continue
		}
		if err := step.sync(ctx, sse, view); err != nil {
			return err
		}
	}
	if view.cursor != before {
		return sse.MarshalAndPatchSignals(map[string]webmaster.LiveCursor{"_bd": view.cursor})
	}
	return nil
}

// syncSite applies a new version. A stylesheet-only change is patched in
// place; anything else asks the live script to reload, which waits for the
// visitor to stop typing.
func (h *Handlers) syncSite(
	ctx context.Context,
	sse *datastar.ServerSentEventGenerator,
	view *liveView,
) error {
	current, err := h.queries.CurrentSite(ctx)
	if err != nil {
		h.logRead("Live stream could not load the site", err)
		return nil
	}
	if current.ID == view.cursor.Version {
		return nil
	}
	// A page that sent no cursor adopts the current version. Reloading it
	// would come back without a cursor and reload forever.
	if view.cursor.Version == 0 {
		view.cursor.Version = current.ID
		return nil
	}

	swap := "reload"
	if previous, err := h.queries.GetSiteVersion(ctx, view.cursor.Version); err == nil {
		swap = swapKind(previous, current)
	}
	if swap == "css" {
		// The page takes the new stylesheet immediately, so it can move its
		// cursor. A reload is deferred while the visitor types and becomes
		// real only on the next navigation; leaving the cursor old makes a
		// reconnect ask for the reload again if this stream dies first.
		view.cursor.Version = current.ID
		if err := sse.PatchElements(
			`<style id="bd-css">` + current.Css + `</style>`,
		); err != nil {
			return err
		}
		return sse.ExecuteScript(fmt.Sprintf("window.bdLive && bdLive.css(%d)", current.ID))
	}
	return sse.ExecuteScript(fmt.Sprintf(
		"window.bdLive ? bdLive.reload(%d) : location.reload()",
		current.ID,
	))
}

// syncPosts puts new posts at the top of the page. A page that is far
// behind, or holds posts a reset deleted, gets the whole page again.
func (h *Handlers) syncPosts(
	ctx context.Context,
	sse *datastar.ServerSentEventGenerator,
	view *liveView,
) error {
	latest, err := h.queries.LatestPostID(ctx)
	if err != nil {
		h.logRead("Live stream could not load the newest post", err)
		return nil
	}
	if latest == view.cursor.Post {
		return nil
	}

	var rows []sqlc.Post
	mode, modeName := datastar.WithModeInner(), "replace"
	if view.cursor.Post > 0 && latest > view.cursor.Post {
		rows, err = h.queries.ListPostsAfter(ctx, sqlc.ListPostsAfterParams{
			ID:    view.cursor.Post,
			Limit: livePostBatch,
		})
		if err != nil {
			h.logRead("Live stream could not load new posts", err)
			return nil
		}
		mode, modeName = datastar.WithModePrepend(), "prepend"
	}
	if len(rows) == 0 || len(rows) == livePostBatch {
		rows, err = h.queries.ListRecentPosts(ctx, livePostBatch)
		if err != nil {
			h.logRead("Live stream could not load posts", err)
			return nil
		}
		mode, modeName = datastar.WithModeInner(), "replace"
	}

	// Both queries return newest first, the order the page reads.
	posts := make([]webmaster.Post, len(rows))
	ids := make([]int64, len(rows))
	for i, row := range rows {
		posts[i] = h.postFromRow(ctx, row)
		ids[i] = row.ID
	}
	// A post can land between the id read above and the rows read, so the
	// cursor follows what the page was handed, not the older id. Otherwise
	// the next sync would prepend that post a second time.
	newest := latest
	if len(rows) > 0 {
		newest = rows[0].ID
	}
	view.cursor.Post = newest
	if err := sse.PatchElements(
		webmaster.RenderPosts(posts),
		datastar.WithSelectorID("bd-posts"),
		mode,
	); err != nil {
		return err
	}
	idList, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	return sse.ExecuteScript(fmt.Sprintf(
		"window.bdLive && bdLive.posts(%d, %q, %s)", newest, modeName, idList,
	))
}

// syncState pushes the shared values as the $shared signal, this visitor's
// holdings as $mine and the top holders as $tops, which model markup binds
// to, and hands all three to page scripts. Only the parts that changed are
// patched.
func (h *Handlers) syncState(
	ctx context.Context,
	sse *datastar.ServerSentEventGenerator,
	view *liveView,
) error {
	site, err := h.queries.CurrentSite(ctx)
	if err != nil {
		h.logRead("Live stream could not load the site", err)
		return nil
	}
	rows, err := h.queries.ListSharedState(ctx)
	if err != nil {
		h.logRead("Live stream could not load shared state", err)
		return nil
	}
	schema := parseStateSchema(site.StateSchema)
	values, err := json.Marshal(stateValues(schema, rows))
	if err != nil {
		h.logger.Error("Live stream could not encode shared state", slog.Any("error", err))
		return nil
	}
	// A failed holdings read keeps what the page shows; zeros would be a lie
	// the next push might not correct.
	now := h.now().UTC()
	mine, rates, tops := []byte(view.mine), []byte(view.rates), []byte(view.tops)
	if held, err := visitorHoldings(ctx, h.queries, schema, view.visitor, now); err != nil {
		h.logRead("Live stream could not load holdings", err)
	} else {
		if mine, err = json.Marshal(held.mine); err != nil {
			return fmt.Errorf("encode holdings: %w", err)
		}
		if rates, err = json.Marshal(held.rates); err != nil {
			return fmt.Errorf("encode rates: %w", err)
		}
	}
	if top, err := h.topHoldings(ctx, schema, now); err != nil {
		h.logRead("Live stream could not load the top holders", err)
	} else if tops, err = json.Marshal(top); err != nil {
		return fmt.Errorf("encode top holders: %w", err)
	}

	patch := map[string]json.RawMessage{}
	for _, part := range []struct {
		name      string
		last, now string
	}{
		{"shared", view.state, string(values)},
		{"mine", view.mine, string(mine)},
		{"rates", view.rates, string(rates)},
		{"tops", view.tops, string(tops)},
	} {
		if part.now != "" && part.now != part.last {
			patch[part.name] = mergePatch(part.last, []byte(part.now))
		}
	}
	// $mineAt dates $mine and $rates, so it only travels with a change to
	// either: a page that has both keeps extrapolating from the same moment.
	mineAt := "0"
	_, minePatched := patch["mine"]
	if _, ratesPatched := patch["rates"]; minePatched || ratesPatched {
		mineAt = strconv.FormatInt(now.UnixMilli(), 10)
		patch["mineAt"] = json.RawMessage(mineAt)
	}
	if len(patch) == 0 {
		return nil
	}
	view.state, view.mine, view.rates, view.tops = string(
		values,
	), string(
		mine,
	), string(
		rates,
	), string(
		tops,
	)
	signals, err := json.Marshal(patch)
	if err != nil {
		return fmt.Errorf("encode state signals: %w", err)
	}
	if err := sse.PatchSignals(signals); err != nil {
		return err
	}
	return sse.ExecuteScript(fmt.Sprintf(
		"window.bdLive && bdLive.state(%s, %s, %s, %s, %s)",
		values, orEmpty(mine), orEmpty(tops), orEmpty(rates), mineAt,
	))
}

// mergePatch is next as a signal patch over last. Datastar merges a patch
// into the signal, so a key that is gone must be sent as null to be removed.
func mergePatch(last string, next []byte) json.RawMessage {
	var before, after map[string]json.RawMessage
	if json.Unmarshal([]byte(last), &before) != nil || len(before) == 0 ||
		json.Unmarshal(next, &after) != nil {
		return next
	}
	removed := false
	for key := range before {
		if _, ok := after[key]; !ok {
			after[key] = json.RawMessage("null")
			removed = true
		}
	}
	if !removed {
		return next
	}
	data, err := json.Marshal(after)
	if err != nil {
		return next
	}
	return data
}

func orEmpty(data []byte) []byte {
	if len(data) == 0 {
		return []byte("{}")
	}
	return data
}

// syncJournal pushes the rows written since the page's journal cursor. The
// runtime folds them into the feeds the page started.
func (h *Handlers) syncJournal(
	ctx context.Context,
	sse *datastar.ServerSentEventGenerator,
	view *liveView,
) error {
	newest, err := h.queries.MaxJournalID(ctx)
	if err != nil {
		h.logRead("Live stream could not read the journal", err)
		return nil
	}
	// An admin cleared a key. The page's rows are gone, so it reads again,
	// even when the newest row id did not move.
	if clears := h.journalClears.Load(); clears != view.clears {
		view.clears = clears
		view.cursor.Journal = newest
		return sse.ExecuteScript("window.bd && bd._resync()")
	}
	if newest == view.cursor.Journal {
		return nil
	}
	// A reset rewinds the ids. The page's rows are gone, so it reads again.
	if newest < view.cursor.Journal {
		view.cursor.Journal = newest
		return sse.ExecuteScript("window.bd && bd._resync()")
	}

	rows, err := h.queries.ListJournalAfter(ctx, sqlc.ListJournalAfterParams{
		ID:    view.cursor.Journal,
		Limit: liveJournalBatch,
	})
	if err != nil {
		h.logRead("Live stream could not read journal rows", err)
		return nil
	}
	size := 0
	for _, row := range rows {
		size += len(row.Payload)
	}
	if len(rows) == liveJournalBatch || size > liveJournalBytes {
		view.cursor.Journal = newest
		return sse.ExecuteScript("window.bd && bd._resync()")
	}
	out := h.namedJournalRows(ctx, rows)
	if len(rows) > 0 {
		view.cursor.Journal = rows[len(rows)-1].ID
	}
	// json.Marshal escapes <, > and &, so a payload cannot close the script.
	data, err := json.Marshal(out)
	if err != nil {
		h.logger.Error("Live stream could not encode journal rows", slog.Any("error", err))
		return nil
	}
	return sse.ExecuteScript("window.bd && bd._rows(" + string(data) + ")")
}

// syncBusy shows the spinner while a rewrite is queued or running, and the
// progress button swaps the spinner for a checkmark when idle. It only flips
// between idle and busy; the progress panel has its own stream.
func (h *Handlers) syncBusy(
	ctx context.Context,
	sse *datastar.ServerSentEventGenerator,
	view *liveView,
) error {
	_, pending, running, _ := h.liveSnapshot()
	busy := running != nil || pending > 0
	// Only an idle button shows how the last turn went.
	failed := !busy && h.lastTurnFailed(ctx)
	if busy == view.busy && failed == view.failed {
		return nil
	}
	view.busy, view.failed = busy, failed
	state := webmaster.ProgressIdle
	switch {
	case busy:
		state = webmaster.ProgressBusy
	case failed:
		state = webmaster.ProgressFailed
	}
	return sse.PatchElements(
		webmaster.BusyIndicator(busy) + webmaster.ProgressButton(h.basePath(), state),
	)
}

// syncPresence hands the page the visitors present now, oldest join first,
// and whether this stream holds the host grant. The page already knows its
// own visitor, so an unchanged list costs nothing; the grant is pushed on
// every change so only one page simulates the shared actors.
func (h *Handlers) syncPresence(
	ctx context.Context,
	sse *datastar.ServerSentEventGenerator,
	view *liveView,
) error {
	data, err := json.Marshal(h.presence.list())
	if err != nil {
		return err
	}
	if string(data) != view.here {
		view.here = string(data)
		if err := sse.ExecuteScript(
			"window.bd && bd._here && bd._here(" + string(data) + ")",
		); err != nil {
			return err
		}
	}
	host := "false"
	if h.presence.host() == view.stream {
		host = "true"
	}
	if host != view.host {
		view.host = host
		return sse.ExecuteScript("window.bd && bd._host && bd._host(" + host + ")")
	}
	return nil
}

// setVersion records the current version. A new one is published, so open
// pages restyle or reload. Its schema may declare other keys, so the state
// signals are pushed again too: a stylesheet-only change does not reload.
func (h *Handlers) setVersion(version int64) {
	h.liveMu.Lock()
	changed := h.version != version
	h.version = version
	h.liveMu.Unlock()
	if changed {
		h.hub.publish(topicSite | topicState)
	}
}

// resetLive points the live view at the seed. The queue is left alone: a post
// that landed during the reset is still owed a turn, and stopWork already
// dropped everything older.
func (h *Handlers) resetLive(version int64) {
	h.liveMu.Lock()
	h.version = version
	h.running = nil
	h.lastError = ""
	h.liveMu.Unlock()
	h.resetGen.Add(1)
	h.hub.publish(topicAll)
}

func (h *Handlers) liveSnapshot() (int64, int, *runState, string) {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	var running *runState
	if h.running != nil {
		copied := *h.running
		running = &copied
	}
	return h.version, len(h.pending) + h.draining + len(h.waiting), running, h.lastError
}
