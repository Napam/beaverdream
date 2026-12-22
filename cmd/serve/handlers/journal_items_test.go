package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

func TestJournalItemsReplaceAndRefuseWithoutDeleting(t *testing.T) {
	h, queries := setup(t)
	declareJournal(t, queries, `{"art":{"max":2,"rules":1,"items":true}}`)
	stored := func() string {
		var out []string
		for _, row := range journalRows(t, queries, "art") {
			out = append(out, row.Item+"="+row.Payload)
		}
		return strings.Join(out, " ")
	}
	expect := func(rec *httptest.ResponseRecorder, status int, want string) {
		t.Helper()
		if rec.Code != status {
			t.Fatalf("status = %d, want %d: %s", rec.Code, status, rec.Body)
		}
		if got := stored(); got != want {
			t.Fatalf("stored = %s, want %s", got, want)
		}
	}
	post := func(item, payload string, match int64, visitor string) *httptest.ResponseRecorder {
		return appendJournalRules(t, h.JournalAppend, "art", payload, match, 1, visitor, item)
	}

	expect(post("a/1", `{"n":1}`, 0, visitorA), 200, `a/1={"n":1}`)
	expect(post("a/2", `{"n":2}`, 0, visitorA), 200, `a/1={"n":1} a/2={"n":2}`)
	full := `a/1={"n":1} a/2={"n":2}`
	expect(post("a/3", `{"n":3}`, 0, visitorB), http.StatusUnprocessableEntity, full)
	// Another writer replaces an item while the key is full.
	full = `a/2={"n":2} a/1={"n":4}`
	expect(post("a/1", `{"n":4}`, 0, visitorB), 200, full)
	expect(post("a/1", `{"n":5}`, 2, visitorB), http.StatusBadRequest, full)
	expect(post("", `{"n":5}`, 0, visitorB), http.StatusBadRequest, full)
	expect(post("no spaces", `{"n":5}`, 0, visitorB), http.StatusBadRequest, full)

	// A page on an ordinary schema for this key cannot trim the items away.
	declareJournal(t, queries, `{"art":{"max":1,"rules":1}}`)
	appendJournal(t, h.JournalAppend, "art", `{"n":6}`, 0, visitorA)
	appendJournal(t, h.JournalAppend, "art", `{"n":7}`, 0, visitorA)
	if got, want := stored(), full+` ={"n":7}`; got != want {
		t.Fatalf("stored = %s, want %s", got, want)
	}
}

// Restoring a version from before the key held items must not put the items
// on an ordinary schema or hide them behind other rules.
func TestRestoreKeepsItemsKeys(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	declareJournal(t, queries, `{"art":{"max":1,"rules":2,"latest":true}}`)
	old, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatal(err)
	}
	declareJournal(t, queries, `{"art":{"max":5,"rules":1,"items":true}}`)
	appendJournalRules(t, h.JournalAppend, "art", `{}`, 0, 1, visitorA, "a")

	req := withURLParam(
		withAdmin(httptest.NewRequest(http.MethodPost, "/", nil)),
		"id", strconv.FormatInt(old.ID, 10),
	)
	h.RestoreVersion(httptest.NewRecorder(), req)

	site, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatal(err)
	}
	key := webmaster.ParseJournalSchema(site.JournalSchema)["art"]
	if site.ID == old.ID || !key.Items || key.Latest || key.Rules != 1 {
		t.Fatalf("restored key = %+v, want items at rules 1", key)
	}
	turns := roomLog(t, queries)
	if !slices.ContainsFunc(turns, func(turn sqlc.ListRoomLogRow) bool {
		return turn.Kind == webmaster.TurnJournal && strings.Contains(turn.Body, "art")
	}) {
		t.Errorf("room log = %+v, want the refit key named", turns)
	}
}

func TestJournalNameIsNeverTheID(t *testing.T) {
	h, queries := setup(t)
	declareJournal(t, queries, `{"chat":{"max":10,"rules":1}}`)
	named, err := h.Registry().CreateIdentityWithPassword(
		context.Background(), "ada", "a long password", "Ada",
	)
	if err != nil {
		t.Fatalf("create identity: %v", err)
	}

	for visitor, want := range map[string]string{named.ID: "Ada", visitorB: "someone"} {
		rec := appendJournal(t, h.JournalAppend, "chat", `{}`, 0, visitor)
		var row struct{ Name string }
		if err := json.Unmarshal(rec.Body.Bytes(), &row); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if row.Name != want {
			t.Errorf("appended name = %q, want %q", row.Name, want)
		}
	}
	out, _ := readJournal(t, h.JournalRead, "chat", 0)
	if len(out.Rows) != 2 {
		t.Fatalf("read %d rows, want 2", len(out.Rows))
	}
	for _, row := range out.Rows {
		if row.Name == "" || row.Name == row.Visitor {
			t.Errorf("read name = %q for visitor %q", row.Name, row.Visitor)
		}
	}
}

func TestHealKeepsItems(t *testing.T) {
	h, queries := setup(t)
	declareJournal(t, queries, `{"artwork":{"max":5,"items":true},"chat":{"max":5}}`)
	appendJournalRules(t, h.JournalAppend, "artwork", `{}`, 0, 1, visitorA, "a")
	appendJournal(t, h.JournalAppend, "chat", `{}`, 0, visitorA)

	h.HealSite(httptest.NewRecorder(), withAdmin(httptest.NewRequest(http.MethodPost, "/", nil)))

	if art, chat := len(
		journalRows(t, queries, "artwork"),
	), len(
		journalRows(t, queries, "chat"),
	); art != 1 ||
		chat != 0 {
		t.Fatalf("after heal: %d items rows and %d ordinary rows, want 1 and 0", art, chat)
	}
	turns := roomLog(t, queries)
	if last := turns[len(turns)-1]; last.Kind != webmaster.TurnHeal ||
		!strings.Contains(last.Body, "artwork") {
		t.Errorf("heal turn = %q %q, want the kept key named", last.Kind, last.Body)
	}
}

// The newest row is an item, so heal leaves the newest id where it was.
func TestLiveStreamResyncsAfterAHeal(t *testing.T) {
	h, queries := setup(t)
	declareJournal(t, queries, `{"artwork":{"max":5,"items":true},"chat":{"max":5}}`)
	appendJournal(t, h.JournalAppend, "chat", `{}`, 0, visitorA)
	appendJournalRules(t, h.JournalAppend, "artwork", `{}`, 0, 1, visitorA, "a")

	live := openLive(t, h, cursor{Version: currentVersion(t, queries), Journal: 2})
	live.next(t, []string{`"shared":`})

	h.HealSite(httptest.NewRecorder(), withAdmin(httptest.NewRequest(http.MethodPost, "/", nil)))
	live.next(t, []string{"bd._resync()"})
}

// bytesOf is a compact JSON object exactly n bytes long.
func bytesOf(n int) string {
	return `{"a":"` + strings.Repeat("a", n-8) + `"}`
}

// A row of an items key can hold a whole picture; the same row on an
// ordinary key is refused.
func TestJournalItemRowsHoldMoreThanOrdinaryRows(t *testing.T) {
	h, queries := setup(t)
	declareJournal(t, queries, `{"art":{"max":5,"items":true},"chat":{"max":5}}`)
	big := bytesOf(100 * 1024)

	rec := appendJournalRules(t, h.JournalAppend, "art", big, 0, 1, visitorA, "pic")
	if rec.Code != http.StatusOK {
		t.Fatalf("items append status = %d: %.200s", rec.Code, rec.Body)
	}
	out, _ := readJournal(t, h.JournalRead, "art", 0)
	if len(out.Rows) != 1 || string(out.Rows[0].Payload) != big {
		t.Fatalf("read back %d rows, want the 100 KB row whole", len(out.Rows))
	}

	if rec := appendJournal(
		t,
		h.JournalAppend,
		"chat",
		big,
		0,
		visitorA,
	); rec.Code != http.StatusBadRequest {
		t.Errorf("ordinary append of 100 KB status = %d, want 400", rec.Code)
	}
	tooBig := bytesOf(128*1024 + 1)
	if rec := appendJournalRules(
		t,
		h.JournalAppend,
		"art",
		tooBig,
		0,
		1,
		visitorA,
		"pic2",
	); rec.Code != http.StatusBadRequest {
		t.Errorf("items append past the row limit status = %d, want 400", rec.Code)
	}
}

// An items key stops growing at its total: a new item or a bigger replacement
// is refused as full, and a replacement that shrinks always works.
func TestJournalItemsKeyHasATotalCap(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	declareJournal(t, queries, `{"art":{"max":200,"items":true}}`)
	put := func(item string, n int) {
		t.Helper()
		_, err := queries.AppendJournal(ctx, sqlc.AppendJournalParams{
			Key: "art", Visitor: visitorA, Payload: bytesOf(n), Match: 1, Rules: 1, Item: item,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	row := 128 * 1024
	for i := range webmaster.MaxItemsBytes/row - 1 {
		put("big"+strconv.Itoa(i), row)
	}
	put("small", 1000)
	put("extra", 500)
	post := func(item string, n int) *httptest.ResponseRecorder {
		return appendJournalRules(t, h.JournalAppend, "art", bytesOf(n), 0, 1, visitorB, item)
	}
	refused := func(rec *httptest.ResponseRecorder, what string) {
		t.Helper()
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: status = %d, want 422 full: %.200s", what, rec.Code, rec.Body)
		}
	}

	refused(post("new", row), "a new item past the total")
	refused(post("small", row), "a replacement that grows past the total")
	if rec := post("small", 1000); rec.Code != http.StatusOK {
		t.Errorf("a same-size replacement status = %d, want 200", rec.Code)
	}
	if rec := post("big0", 100); rec.Code != http.StatusOK {
		t.Errorf("a shrinking replacement status = %d, want 200", rec.Code)
	}
	if rec := post("new", row); rec.Code != http.StatusOK {
		t.Errorf("a new item into the room that shrinking freed status = %d, want 200", rec.Code)
	}
}

// A push of items rows that adds up to more than liveJournalBytes is a resync,
// not a script carrying megabytes.
func TestLiveStreamResyncsWhenTheJournalPushIsLarge(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	version := currentVersion(t, queries)
	for i := range 20 {
		if _, err := queries.AppendJournal(ctx, sqlc.AppendJournalParams{
			Key: "art", Visitor: visitorA, Payload: bytesOf(128 * 1024), Match: 1, Rules: 1,
			Item: "pic" + strconv.Itoa(i),
		}); err != nil {
			t.Fatal(err)
		}
	}

	live := openLive(t, h, cursor{Version: version})
	live.next(t, []string{"bd._resync()"})
}
