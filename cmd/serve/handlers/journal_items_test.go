package handlers_test

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

func appendItem(
	t *testing.T,
	h http.HandlerFunc,
	key, item, payload string,
	match int64,
	visitor string,
) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"payload": json.RawMessage(payload),
		"match":   match,
		"rules":   1,
		"item":    item,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/journal/"+key, strings.NewReader(string(body)))
	req = handlers.WithTestPrincipal(req, visitor, "dave", false, true)
	req = withURLParam(req, "key", key)
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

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
		return appendItem(t, h.JournalAppend, "art", item, payload, match, visitor)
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
	appendItem(t, h.JournalAppend, "art", "a", `{}`, 0, visitorA)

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
	_, rec := readJournal(t, h.JournalRead, "chat", 0)
	var out struct {
		Rows []struct{ Visitor, Name string }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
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
	appendItem(t, h.JournalAppend, "artwork", "a", `{}`, 0, visitorA)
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
	turns, err := queries.ListRoomLog(context.Background(), sqlc.ListRoomLogParams{
		ID_2: math.MaxInt64, Limit: 50,
	})
	if err != nil {
		t.Fatal(err)
	}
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
	appendItem(t, h.JournalAppend, "artwork", "a", `{}`, 0, visitorA)

	live := openLive(t, h, cursor{Version: currentVersion(t, queries), Journal: 2})
	live.next(t, []string{`"shared":`})

	h.HealSite(httptest.NewRecorder(), withAdmin(httptest.NewRequest(http.MethodPost, "/", nil)))
	live.next(t, []string{"bd._resync()"})
}
