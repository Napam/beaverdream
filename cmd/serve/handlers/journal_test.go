package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

const (
	visitorA = "aaaaaaaaaaaaaaaa"
	visitorB = "bbbbbbbbbbbbbbbb"
)

// publicID is the identity id a world row carries.
func publicID(raw string) string { return raw }

func declareJournal(t *testing.T, queries *sqlc.Queries, schema string) {
	t.Helper()
	ctx := context.Background()
	site, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if _, err := queries.CreateSiteVersion(ctx, sqlc.CreateSiteVersionParams{
		Css:           site.Css,
		Html:          site.Html,
		StateSchema:   site.StateSchema,
		JournalSchema: schema,
		Reason:        "test declares a journal",
	}); err != nil {
		t.Fatalf("declare journal: %v", err)
	}
}

// appendJournal writes as a page built for rules 1, which is what every test
// schema declares unless it says otherwise.
func appendJournal(
	t *testing.T,
	h http.HandlerFunc,
	key string,
	payload string,
	match int64,
	visitor string,
) *httptest.ResponseRecorder {
	t.Helper()
	return appendJournalRules(t, h, key, payload, match, 1, visitor)
}

func appendJournalRules(
	t *testing.T,
	h http.HandlerFunc,
	key string,
	payload string,
	match int64,
	rules int64,
	visitor string,
	item ...string,
) *httptest.ResponseRecorder {
	t.Helper()
	event := map[string]any{
		"payload": json.RawMessage(payload),
		"match":   match,
		"rules":   rules,
	}
	if len(item) > 0 {
		event["item"] = item[0]
	}
	body, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/journal/"+key, strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req = handlers.WithTestPrincipal(req, visitor, "dave", false, true)
	req = withURLParam(req, "key", key)
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func readJournal(
	t *testing.T,
	h http.HandlerFunc,
	key string,
	since int64,
) (handlers.JournalReadResponse, *httptest.ResponseRecorder) {
	t.Helper()
	req := httptest.NewRequest(
		http.MethodGet,
		"/journal/"+key+"?since="+strconv.FormatInt(since, 10),
		nil,
	)
	req = withURLParam(req, "key", key)
	rec := httptest.NewRecorder()
	h(rec, req)
	var out handlers.JournalReadResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v (%s)", err, rec.Body.String())
		}
	}
	return out, rec
}

func TestJournalAppendAndRead(t *testing.T) {
	h, queries := setup(t)
	declareJournal(t, queries, `{"moves":{"max":10,"rules":1}}`)

	rec := appendJournal(t, h.JournalAppend, "moves", `{"cell":4}`, 0, visitorA)
	if rec.Code != http.StatusOK {
		t.Fatalf("append status = %d, body %s", rec.Code, rec.Body.String())
	}

	out, readRec := readJournal(t, h.JournalRead, "moves", 0)
	if readRec.Code != http.StatusOK {
		t.Fatalf("read status = %d", readRec.Code)
	}
	if out.Match != 1 || out.Rules != 1 {
		t.Errorf("match/rules = %d/%d, want 1/1", out.Match, out.Rules)
	}
	if len(out.Rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(out.Rows))
	}
	row := out.Rows[0]
	if row.Visitor != publicID(visitorA) {
		t.Errorf("visitor = %q, want the derived id %q", row.Visitor, publicID(visitorA))
	}
	if string(row.Payload) != `{"cell":4}` {
		t.Errorf("payload = %s", row.Payload)
	}

	after, _ := readJournal(t, h.JournalRead, "moves", row.ID)
	if len(after.Rows) != 0 {
		t.Errorf("rows after the cursor = %d, want 0", len(after.Rows))
	}
}

func TestJournalRejectsUndeclaredKey(t *testing.T) {
	h, queries := setup(t)
	declareJournal(t, queries, `{"moves":{"max":10,"rules":1}}`)

	rec := appendJournal(t, h.JournalAppend, "nope", `{"x":1}`, 0, visitorA)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestJournalMatchBoundary(t *testing.T) {
	h, queries := setup(t)
	declareJournal(t, queries, `{"moves":{"max":10,"rules":1}}`)

	if rec := appendJournal(
		t,
		h.JournalAppend,
		"moves",
		`{"x":1}`,
		1,
		visitorA,
	); rec.Code != http.StatusOK {
		t.Fatalf("first append = %d", rec.Code)
	}
	if rec := appendJournal(
		t,
		h.JournalAppend,
		"moves",
		`{"x":2}`,
		2,
		visitorA,
	); rec.Code != http.StatusOK {
		t.Fatalf("new match append = %d, body %s", rec.Code, rec.Body.String())
	}
	if rec := appendJournal(
		t,
		h.JournalAppend,
		"moves",
		`{"x":3}`,
		1,
		visitorA,
	); rec.Code != http.StatusBadRequest {
		t.Fatalf("old match = %d, want 400", rec.Code)
	}
	if rec := appendJournal(
		t,
		h.JournalAppend,
		"moves",
		`{"x":4}`,
		4,
		visitorA,
	); rec.Code != http.StatusBadRequest {
		t.Fatalf("skipped match = %d, want 400", rec.Code)
	}

	out, _ := readJournal(t, h.JournalRead, "moves", 0)
	if out.Match != 2 {
		t.Errorf("match = %d, want 2", out.Match)
	}
}

func TestJournalTrimKeepsNewest(t *testing.T) {
	h, queries := setup(t)
	declareJournal(t, queries, `{"moves":{"max":2,"rules":1}}`)

	for _, payload := range []string{`{"n":1}`, `{"n":2}`, `{"n":3}`} {
		if rec := appendJournal(
			t,
			h.JournalAppend,
			"moves",
			payload,
			0,
			visitorA,
		); rec.Code != http.StatusOK {
			t.Fatalf("append = %d", rec.Code)
		}
	}

	out, _ := readJournal(t, h.JournalRead, "moves", 0)
	if len(out.Rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(out.Rows))
	}
	if string(out.Rows[0].Payload) != `{"n":2}` || string(out.Rows[1].Payload) != `{"n":3}` {
		t.Errorf("kept %s and %s, want the newest two", out.Rows[0].Payload, out.Rows[1].Payload)
	}
}

func TestJournalAssignsVisitor(t *testing.T) {
	h, queries := setup(t)
	declareJournal(t, queries, `{"moves":{"max":10,"rules":1}}`)

	body := strings.NewReader(`{"payload":{"cell":1},"rules":1}`)
	req := httptest.NewRequest(http.MethodPost, "/journal/moves", body)
	req.Header.Set("Content-Type", "application/json")
	req = handlers.WithTestPrincipal(req, visitorA, "dave", false, true)
	req = withURLParam(req, "key", "moves")
	rec := httptest.NewRecorder()
	h.JournalAppend(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	out, _ := readJournal(t, h.JournalRead, "moves", 0)
	if len(out.Rows) != 1 || out.Rows[0].Visitor != visitorA {
		t.Fatalf("rows = %+v, want visitor %q", out.Rows, visitorA)
	}
	if cookies := rec.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("append set cookies %v, want none", cookies)
	}
}

func TestClientErrorCollapsesBurst(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		req := httptest.NewRequest(
			http.MethodPost,
			"/errors",
			strings.NewReader(`{"message":"reduce is not a function"}`),
		)
		rec := httptest.NewRecorder()
		h.ClientError(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", rec.Code)
		}
	}

	rows, err := queries.ListRoomLog(ctx, sqlc.ListRoomLogParams{
		ID:    0,
		ID_2:  1 << 40,
		Limit: 100,
	})
	if err != nil {
		t.Fatalf("room log: %v", err)
	}
	found := 0
	for _, row := range rows {
		if row.Kind == "alert" {
			found++
		}
	}
	if found != 1 {
		t.Fatalf("alert turns = %d, want 1 after a burst", found)
	}
}

// TestGameRequestShipsAWorkingFeed walks the whole loop a visitor sees: a post
// asks for a game, the model declares a feed and ships the applet, the page
// carries the runtime, and a second visitor can write to the feed.
func TestGameRequestShipsAWorkingFeed(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	rec := postForm(t, h.CreatePost, "/posts", url.Values{
		"body": {"make a two player game mockgame"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("post status = %d, want 303", rec.Code)
	}

	waitFor(t, "the game version", func() bool {
		site, err := queries.CurrentSite(ctx)
		return err == nil &&
			strings.Contains(site.JournalSchema, `"moves"`) &&
			strings.Contains(site.Html, `bd.journal("moves")`)
	})

	site, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if !strings.Contains(site.Html, "{{posts}}") {
		t.Fatal("the game page dropped the posts placeholder")
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = handlers.WithTestPrincipal(req, "dave", "dave", false, true)
	rec2 := httptest.NewRecorder()
	h.Index(rec2, req)
	page := rec2.Body.String()
	if !strings.Contains(page, `id="bd-journal"`) {
		t.Fatal("the served page has no journal config")
	}
	if !strings.Contains(page, `"key":"moves"`) && !strings.Contains(page, `"moves":`) {
		t.Fatal("the journal config does not name the feed")
	}

	if rec := appendJournal(
		t,
		h.JournalAppend,
		"moves",
		`{"join":1}`,
		0,
		visitorB,
	); rec.Code != http.StatusOK {
		t.Fatalf("join = %d, body %s", rec.Code, rec.Body.String())
	}
	out, _ := readJournal(t, h.JournalRead, "moves", 0)
	if len(out.Rows) != 1 || out.Rows[0].Visitor != publicID(visitorB) {
		t.Fatalf("rows = %+v, want the join from %s", out.Rows, visitorB)
	}
}

// A tab still running a replaced reducer sends the old rules number. Its write
// is refused before it can land under rules it does not follow.
func TestJournalRefusesStaleRules(t *testing.T) {
	h, queries := setup(t)
	declareJournal(t, queries, `{"moves":{"max":10,"rules":2}}`)

	for _, rules := range []int64{0, 1, 3} {
		rec := appendJournalRules(t, h.JournalAppend, "moves", `{"x":1}`, 0, rules, visitorA)
		if rec.Code != http.StatusConflict {
			t.Fatalf("rules %d: status = %d, want 409", rules, rec.Code)
		}
	}
	if rec := appendJournalRules(
		t,
		h.JournalAppend,
		"moves",
		`{"x":1}`,
		0,
		2,
		visitorA,
	); rec.Code != http.StatusOK {
		t.Fatalf("current rules: status = %d, body %s", rec.Code, rec.Body.String())
	}

	out, _ := readJournal(t, h.JournalRead, "moves", 0)
	if len(out.Rows) != 1 || out.Rows[0].Rules != 2 {
		t.Fatalf("rows = %+v, want one row under rules 2", out.Rows)
	}
}

// The runtime matches this refusal by its text, so the handler must send the
// shared constant.
func TestJournalClosedMatchSendsTheSharedText(t *testing.T) {
	h, queries := setup(t)
	declareJournal(t, queries, `{"moves":{"max":10,"rules":1}}`)

	appendJournal(t, h.JournalAppend, "moves", `{"x":1}`, 2, visitorA)
	rec := appendJournal(t, h.JournalAppend, "moves", `{"x":2}`, 1, visitorB)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Error != webmaster.JournalMatchClosed {
		t.Fatalf("error = %q, want %q", body.Error, webmaster.JournalMatchClosed)
	}
}

func countAlerts(t *testing.T, queries *sqlc.Queries) int {
	t.Helper()
	rows, err := queries.ListRoomLog(context.Background(), sqlc.ListRoomLogParams{
		ID:    0,
		ID_2:  1 << 40,
		Limit: 100,
	})
	if err != nil {
		t.Fatalf("room log: %v", err)
	}
	found := 0
	for _, row := range rows {
		if row.Kind == "alert" {
			found++
		}
	}
	return found
}

func sendClientError(t *testing.T, h *handlers.Handlers, body string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/errors", strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ClientError(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
}

// An error from a replaced page is about code nobody is served any more, so
// it never reaches the room.
func TestClientErrorDropsReplacedPages(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	old, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	declareJournal(t, queries, `{"moves":{"rules":1}}`)
	current, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}

	sendClientError(t, h, `{"message":"old page broke","version":`+
		strconv.FormatInt(old.ID, 10)+`}`)
	if got := countAlerts(t, queries); got != 0 {
		t.Fatalf("alerts = %d, want 0 from a replaced page", got)
	}

	sendClientError(t, h, `{"message":"current page broke","version":`+
		strconv.FormatInt(current.ID, 10)+`}`)
	if got := countAlerts(t, queries); got != 1 {
		t.Fatalf("alerts = %d, want 1 from the current page", got)
	}
}

// The prompt shows the newest rows of the match being played, with who wrote
// them, and nothing from an older match or older rules.
func TestJournalStateShowsTheNewestMatch(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	declareJournal(t, queries, `{"moves":{"max":10,"rules":1}}`)

	appendJournal(t, h.JournalAppend, "moves", `{"cell":0}`, 1, visitorA)
	appendJournal(t, h.JournalAppend, "moves", `{"cell":1}`, 1, visitorB)
	appendJournal(t, h.JournalAppend, "moves", `{"start":1}`, 2, visitorA)
	appendJournal(t, h.JournalAppend, "moves", `{"cell":4}`, 2, visitorB)

	state := h.JournalState(ctx, `{"moves":{"max":10,"rules":1}}`)["moves"]
	if state.Match != 2 || state.Rows != 4 {
		t.Fatalf("state = %+v, want match 2 with 4 rows", state)
	}
	if len(state.Last) != 2 {
		t.Fatalf("last = %+v, want the two rows of match 2", state.Last)
	}
	first, second := state.Last[0], state.Last[1]
	if string(first.Payload) != `{"start":1}` || first.Visitor != publicID(visitorA) {
		t.Errorf("first = %+v, want visitor A's start", first)
	}
	if string(second.Payload) != `{"cell":4}` || second.Visitor != publicID(visitorB) ||
		second.Match != 2 {
		t.Errorf("second = %+v, want visitor B's move in match 2", second)
	}

	// Under new rules the old match's rows are a different game.
	bumped := h.JournalState(ctx, `{"moves":{"max":10,"rules":2}}`)["moves"]
	if len(bumped.Last) != 0 {
		t.Fatalf("last = %+v, want nothing under rules 2", bumped.Last)
	}
}

// The schema tool's floor counts rows under every key, declared or not.
func TestJournalRulesUsedCountsUndeclaredKeys(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	declareJournal(t, queries, `{"moves":{"max":10,"rules":3},"chat":{"max":10,"rules":1}}`)
	appendJournalRules(t, h.JournalAppend, "moves", `{"x":1}`, 0, 3, visitorA)
	appendJournal(t, h.JournalAppend, "chat", `{"x":1}`, 0, visitorA)
	declareJournal(t, queries, `{"chat":{"max":10,"rules":1}}`)

	stored := h.JournalStored(ctx)
	if stored["moves"].Rules != 3 || stored["chat"].Rules != 1 {
		t.Fatalf("stored = %v, want moves 3 and chat 1", stored)
	}
}

// Heal clears the journal with the version it writes. A write that fails
// leaves the game and the shared state where they were.
func TestHealKeepsTheJournalWhenTheWriteFails(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	declareJournal(t, queries, `{"moves":{"max":10,"rules":1}}`)
	appendJournal(t, h.JournalAppend, "moves", `{"x":1}`, 0, visitorA)
	if err := queries.UpsertSharedState(ctx, sqlc.UpsertSharedStateParams{
		Key:   "votes",
		Value: "7",
	}); err != nil {
		t.Fatalf("upsert state: %v", err)
	}

	if err := h.ExecForTest(ctx, `CREATE TRIGGER no_versions BEFORE INSERT ON site_versions
		BEGIN SELECT RAISE(ABORT, 'no versions'); END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	postAdmin(t, h.HealSite, "/admin/heal", url.Values{})
	if count, err := queries.CountJournal(ctx); err != nil || count != 1 {
		t.Fatalf("journal rows after a failed heal = %d (%v), want 1", count, err)
	}
	if state, err := queries.ListSharedState(ctx); err != nil || len(state) != 1 {
		t.Fatalf("state after a failed heal = %+v (%v), want the vote kept", state, err)
	}

	if err := h.ExecForTest(ctx, `DROP TRIGGER no_versions`); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	postAdmin(t, h.HealSite, "/admin/heal", url.Values{})
	if count, err := queries.CountJournal(ctx); err != nil || count != 0 {
		t.Fatalf("journal rows after a heal = %d (%v), want 0", count, err)
	}
}

// A read between an append and its trim sees one row over the limit. The first
// load must keep the newest rows, in ascending order.
func TestJournalFirstReadKeepsNewestRows(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	declareJournal(t, queries, `{"moves":{"max":1000,"rules":1}}`)

	// One statement with no trim, so 1001 rows sit under the key.
	if err := h.ExecForTest(ctx, `
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 1001)
		INSERT INTO journal (key, visitor, payload, match, rules)
		SELECT 'moves', 'seed', '{"n":' || i || '}', 1, 1 FROM n`); err != nil {
		t.Fatalf("seed rows: %v", err)
	}
	if count, err := queries.CountJournal(ctx); err != nil || count != 1001 {
		t.Fatalf("rows = %d (%v), want 1001 before the read", count, err)
	}

	out, rec := readJournal(t, h.JournalRead, "moves", 0)
	if rec.Code != http.StatusOK {
		t.Fatalf("read status = %d", rec.Code)
	}
	if len(out.Rows) != 1000 {
		t.Fatalf("rows = %d, want 1000", len(out.Rows))
	}
	first, last := out.Rows[0], out.Rows[len(out.Rows)-1]
	if string(first.Payload) != `{"n":2}` || string(last.Payload) != `{"n":1001}` {
		t.Errorf("rows run from %s to %s, want n 2 to n 1001", first.Payload, last.Payload)
	}
	for i := 1; i < len(out.Rows); i++ {
		if out.Rows[i].ID <= out.Rows[i-1].ID {
			t.Fatalf("row %d (id %d) is not after row %d (id %d)",
				i, out.Rows[i].ID, i-1, out.Rows[i-1].ID)
		}
	}
}

// A cursor read returns the rows after the cursor in ascending order, so the
// page can keep the last id it received as its cursor.
func TestJournalCursorReadStaysAscending(t *testing.T) {
	h, queries := setup(t)
	declareJournal(t, queries, `{"moves":{"max":10,"rules":1}}`)

	for _, payload := range []string{`{"n":1}`, `{"n":2}`, `{"n":3}`} {
		if rec := appendJournal(
			t,
			h.JournalAppend,
			"moves",
			payload,
			0,
			visitorA,
		); rec.Code != http.StatusOK {
			t.Fatalf("append = %d", rec.Code)
		}
	}

	all, _ := readJournal(t, h.JournalRead, "moves", 0)
	if len(all.Rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(all.Rows))
	}
	out, rec := readJournal(t, h.JournalRead, "moves", all.Rows[0].ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("read status = %d", rec.Code)
	}
	if len(out.Rows) != 2 {
		t.Fatalf("rows after the cursor = %d, want 2", len(out.Rows))
	}
	if string(out.Rows[0].Payload) != `{"n":2}` || string(out.Rows[1].Payload) != `{"n":3}` {
		t.Errorf("rows = %s then %s, want n 2 then n 3", out.Rows[0].Payload, out.Rows[1].Payload)
	}
}

// journalRows reads the stored rows of one key behind the latest read, so a
// test can see what the table holds rather than what a feed start returns.
func journalRows(t *testing.T, queries *sqlc.Queries, key string) []sqlc.Journal {
	t.Helper()
	rows, err := queries.ListJournalSince(context.Background(), sqlc.ListJournalSinceParams{
		Key:   key,
		ID:    0,
		Limit: 100,
	})
	if err != nil {
		t.Fatalf("list journal: %v", err)
	}
	return rows
}

// A latest key holds one row per visitor per match. A second append from the
// same visitor replaces the first, and ids keep moving forward.
func TestJournalLatestReplacesTheVisitorRow(t *testing.T) {
	h, queries := setup(t)
	declareJournal(t, queries, `{"presence":{"max":100,"rules":1,"latest":true}}`)

	appendJournal(t, h.JournalAppend, "presence", `{"x":1}`, 0, visitorA)
	first, _ := readJournal(t, h.JournalRead, "presence", 0)
	if len(first.Rows) != 1 {
		t.Fatalf("rows after one append = %d, want 1", len(first.Rows))
	}

	appendJournal(t, h.JournalAppend, "presence", `{"x":2}`, 0, visitorA)
	stored := journalRows(t, queries, "presence")
	if len(stored) != 1 {
		t.Fatalf("stored rows = %d, want the one newest row", len(stored))
	}
	if stored[0].Payload != `{"x":2}` {
		t.Errorf("payload = %s, want the newer one", stored[0].Payload)
	}
	if stored[0].ID <= first.Rows[0].ID {
		t.Errorf("id = %d after %d, want ids to keep rising", stored[0].ID, first.Rows[0].ID)
	}
}

// Two visitors each keep their own row, and a key without the flag still
// appends every row it is given.
func TestJournalLatestKeepsEachVisitorAndPlainKeysKeepAll(t *testing.T) {
	h, queries := setup(t)
	declareJournal(t, queries,
		`{"presence":{"max":100,"rules":1,"latest":true},"moves":{"max":100,"rules":1}}`)

	appendJournal(t, h.JournalAppend, "presence", `{"at":1}`, 0, visitorA)
	appendJournal(t, h.JournalAppend, "presence", `{"at":2}`, 0, visitorB)
	appendJournal(t, h.JournalAppend, "presence", `{"at":3}`, 0, visitorA)
	if rows := journalRows(t, queries, "presence"); len(rows) != 2 {
		t.Fatalf("latest rows = %d, want one for each of two visitors", len(rows))
	}

	appendJournal(t, h.JournalAppend, "moves", `{"at":1}`, 0, visitorA)
	appendJournal(t, h.JournalAppend, "moves", `{"at":2}`, 0, visitorA)
	if rows := journalRows(t, queries, "moves"); len(rows) != 2 {
		t.Fatalf("plain rows = %d, want both appends kept", len(rows))
	}
}

// The rules check runs before the transaction, so a stale tab's append is
// refused without touching the newest row.
func TestJournalLatestRefusalDeletesNothing(t *testing.T) {
	h, queries := setup(t)
	declareJournal(t, queries, `{"presence":{"max":100,"rules":2,"latest":true}}`)

	appendJournalRules(t, h.JournalAppend, "presence", `{"at":1}`, 0, 2, visitorA)
	rec := appendJournalRules(t, h.JournalAppend, "presence", `{"at":2}`, 0, 1, visitorA)
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale rules = %d, want 409", rec.Code)
	}

	stored := journalRows(t, queries, "presence")
	if len(stored) != 1 || stored[0].Payload != `{"at":1}` {
		t.Fatalf("stored = %+v, want the earlier row left alone", stored)
	}
}

// A latest key's first read returns the newest row per visitor of the newest
// match, oldest first. Three rows from two visitors give two. A cursor read
// still returns every row written after it.
func TestJournalLatestFirstReadIsNewestPerVisitor(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	declareJournal(t, queries, `{"presence":{"max":100,"rules":1,"latest":true}}`)

	// Written straight in: an append would replace the older row.
	if err := h.ExecForTest(ctx, `
		INSERT INTO journal (key, visitor, payload, match, rules) VALUES
		('presence', '`+visitorA+`', '{"n":1}', 1, 1),
		('presence', '`+visitorB+`', '{"n":2}', 1, 1),
		('presence', '`+visitorA+`', '{"n":3}', 1, 1)`); err != nil {
		t.Fatalf("seed rows: %v", err)
	}

	out, rec := readJournal(t, h.JournalRead, "presence", 0)
	if rec.Code != http.StatusOK {
		t.Fatalf("read status = %d", rec.Code)
	}
	if len(out.Rows) != 2 {
		t.Fatalf("rows = %d, want the newest from each of two visitors", len(out.Rows))
	}
	if out.Rows[0].Visitor != visitorB || string(out.Rows[0].Payload) != `{"n":2}` {
		t.Errorf("first = %+v, want b's newest row", out.Rows[0])
	}
	if out.Rows[1].Visitor != visitorA || string(out.Rows[1].Payload) != `{"n":3}` {
		t.Errorf("second = %+v, want a's newest row", out.Rows[1])
	}

	appendJournal(t, h.JournalAppend, "presence", `{"n":4}`, 0, visitorA)
	after, _ := readJournal(t, h.JournalRead, "presence", out.Rows[0].ID)
	if len(after.Rows) != 1 || string(after.Rows[0].Payload) != `{"n":4}` {
		t.Fatalf("cursor read = %+v, want only the row written after it", after.Rows)
	}
}
