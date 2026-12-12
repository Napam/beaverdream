package handlers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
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

// publishPage sends one publish body as an admin and returns the response.
func publishPage(
	t *testing.T,
	h *handlers.Handlers,
	body map[string]any,
) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal publish body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/admin/publish", bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req = withAdmin(req)
	rec := httptest.NewRecorder()
	h.PublishPage(rec, req)
	return rec
}

func roomLog(t *testing.T, queries *sqlc.Queries) []sqlc.ListRoomLogRow {
	t.Helper()
	rows, err := queries.ListRoomLog(context.Background(), sqlc.ListRoomLogParams{
		ID:    0,
		ID_2:  math.MaxInt64,
		Limit: 100,
	})
	if err != nil {
		t.Fatalf("list room log: %v", err)
	}
	return rows
}

func TestPublishPageAcceptsAdminBearerOnTheWorldRoute(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	_, token, err := in.createAdminAPIToken(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/admin/worlds/heroes/publish",
		strings.NewReader(`{"html":"<main>{{posts}}</main>","notes":"new page"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	in.app.AppRouter().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"version":`) {
		t.Fatalf("publish status = %d, body %s", rec.Code, rec.Body.String())
	}
}

func TestPublishPageAcceptsDynamicStateRoutes(t *testing.T) {
	schema := make([]map[string]any, 0, 9)
	for lane := 1; lane <= 9; lane++ {
		schema = append(schema, map[string]any{"name": "l" + strconv.Itoa(lane), "op": "counter"})
	}
	for name, call := range map[string]string{
		"route concatenation": `fetch('state/l' + lane + '?add=1', {method: 'POST'})`,
		"route template":      "fetch(`state/l${lane}?add=1`, {method: 'POST'})",
		"call concatenation":  `bd.state.add('l' + lane, 1)`,
		"call template":       "bd.state.add(`l${lane}`, 1)",
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := setup(t)
			rec := publishPage(t, h, map[string]any{
				"html":         `<main>{{posts}}</main><script>const lane = 1; ` + call + `</script>`,
				"state_schema": schema,
			})
			if rec.Code != http.StatusOK {
				t.Fatalf("publish status = %d, body %s", rec.Code, rec.Body.String())
			}
		})
	}
}

// A publish is an ordinary version: it becomes current, and undo brings back
// the page it replaced.
func TestPublishPageCreatesAVersionUndoCanRevert(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	before, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}

	rec := publishPage(t, h, map[string]any{
		"html":         `<main id="shipped">{{posts}}</main>`,
		"css":          "main { color: teal }",
		"state_schema": []map[string]any{{"name": "gold", "op": "counter"}},
		"reason":       "a hand-written page",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("publish status = %d, body %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Version     int64           `json:"version"`
		StateSchema json.RawMessage `json:"state_schema"`
		Reason      string          `json:"reason"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode reply: %v", err)
	}

	current, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if current.ID != out.Version || current.ID <= before.ID {
		t.Fatalf("current version %d, reply %d, previous %d", current.ID, out.Version, before.ID)
	}
	if string(out.StateSchema) != current.StateSchema {
		t.Errorf(
			"reply state schema = %s, stored schema = %s",
			out.StateSchema,
			current.StateSchema,
		)
	}
	if current.Html != `<main id="shipped">{{posts}}</main>` {
		t.Errorf("current html = %q", current.Html)
	}
	if current.Css != "main { color: teal }" {
		t.Errorf("current css = %q", current.Css)
	}
	if out.Reason != "a hand-written page" {
		t.Errorf("reply reason = %q", out.Reason)
	}

	found := false
	for _, row := range roomLog(t, queries) {
		if row.Kind == webmaster.TurnPublish && row.Body != "" {
			found = true
		}
	}
	if !found {
		t.Fatalf("publish left no room log line")
	}

	undo := postAdmin(t, h.UndoLast, "/admin/undo", url.Values{})
	if undo.Code != http.StatusOK {
		t.Fatalf("undo status = %d", undo.Code)
	}
	restored, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if restored.ID <= current.ID {
		t.Fatalf("undo did not append a version: %d", restored.ID)
	}
	if restored.Html != before.Html || restored.Css != before.Css {
		t.Errorf("undo did not return to the previous page")
	}
}

// Each check runs before the write, and the refusal names the failed checks.
func TestPublishPageRefusesEachFailedCheck(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	before, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}

	cases := []struct {
		name string
		body map[string]any
		want string
	}{
		{
			name: "long reason",
			body: map[string]any{
				"html":   "<main>{{posts}}</main>",
				"reason": strings.Repeat("é", webmaster.MaxReasonLen+1),
			},
			want: "reason is over 300 characters",
		},
		{
			name: "long notes",
			body: map[string]any{
				"html":  "<main>{{posts}}</main>",
				"notes": strings.Repeat("n", webmaster.MaxNotesLen+1),
			},
			want: "notes are over",
		},
		{
			name: "missing posts",
			body: map[string]any{"html": "<main>no posts here</main>"},
			want: "{{posts}}",
		},
		{
			name: "duplicate posts",
			body: map[string]any{"html": "<main>{{posts}}{{posts}}</main>"},
			want: "exactly once",
		},
		{
			name: "broken script",
			body: map[string]any{
				"html": `<main>{{posts}}</main><script>import "three";</script>`,
			},
			want: "page scripts",
		},
		{
			name: "undeclared journal",
			body: map[string]any{
				"html": `<main>{{posts}}</main><script>bd.journal("chat")</script>`,
			},
			want: "journal-key",
		},
		{
			name: "undeclared name",
			body: map[string]any{"html": `<main>{{posts}}</main><script>missing();</script>`},
			want: "no-undef",
		},
		{
			name: "read before initialization",
			body: map[string]any{
				"html": `<main>{{posts}}</main><script>console.log(later); let later = 1;</script>`,
			},
			want: "startup-tdz",
		},
		{
			name: "unopened journal",
			body: map[string]any{
				"html":           `<main>{{posts}}</main>`,
				"journal_schema": []map[string]any{{"name": "chat"}},
			},
			want: "opens journal key",
		},
		{
			name: "undeclared state",
			body: map[string]any{
				"html": `<main>{{posts}}</main><script>bd.state.add("gold", 1)</script>`,
			},
			want: "state schema does not declare",
		},
		{
			name: "undeclared literal state route",
			body: map[string]any{
				"html": `<main>{{posts}}</main><script>const lane = 1;
					fetch('state/l' + lane + '?add=1'); fetch('state/l?add=' + lane);
				</script>`,
			},
			want: "state schema does not declare",
		},
		{
			name: "hidden posts",
			body: map[string]any{"html": `<main><textarea>{{posts}}</main>`},
			want: "hides every post",
		},
		{
			name: "bad state schema",
			body: map[string]any{
				"html":         "<main>{{posts}}</main>",
				"state_schema": []map[string]any{{"name": "Gold", "op": "counter"}},
			},
			want: "state key",
		},
		{
			name: "bad journal schema",
			body: map[string]any{
				"html":           "<main>{{posts}}</main>",
				"journal_schema": []map[string]any{{"name": "ab"}},
			},
			want: "journal key",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := publishPage(t, h, c.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), c.want) {
				t.Errorf("reply %s does not name %q", rec.Body.String(), c.want)
			}
		})
	}

	// One response lists every check the page failed, so a worker can fix
	// them in one pass.
	rec := publishPage(t, h, map[string]any{
		"html":         "<main>no posts here</main>",
		"state_schema": []map[string]any{{"name": "Gold", "op": "counter"}},
	})
	for _, want := range []string{"{{posts}}", "state key"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("reply %s does not name %q", rec.Body.String(), want)
		}
	}

	after, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if after.ID != before.ID {
		t.Errorf("a refused publish wrote version %d", after.ID)
	}
}

func TestPublishPageSuppliesNotesToTheNextTurn(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	old, err := queries.StartTurn(ctx, sqlc.StartTurnParams{Kind: webmaster.TurnChangeset})
	if err != nil {
		t.Fatal(err)
	}
	if err := queries.FinishTurn(ctx, sqlc.FinishTurnParams{
		ID: old.ID, Status: "kept", Notes: "old reducer",
	}); err != nil {
		t.Fatal(err)
	}

	body := map[string]any{"html": `<main>{{posts}}</main>`, "notes": " new reducer "}
	if rec := publishPage(t, h, body); rec.Code != http.StatusOK {
		t.Fatalf("publish status = %d, body %s", rec.Code, rec.Body.String())
	}
	delete(body, "notes")
	if rec := publishPage(t, h, body); rec.Code != http.StatusOK {
		t.Fatalf("publish status = %d, body %s", rec.Code, rec.Body.String())
	}
	got, err := queries.LatestNotes(ctx)
	if err != nil || got != "new reducer" {
		t.Errorf("latest notes = %q, error %v", got, err)
	}
	next, err := queries.StartTurn(ctx, sqlc.StartTurnParams{Kind: webmaster.TurnChangeset})
	if err != nil {
		t.Fatal(err)
	}
	if next.Notes != "new reducer" {
		t.Errorf("inherited notes = %q", next.Notes)
	}
}

func TestPublishPageDryRunChecksAndWritesNothing(t *testing.T) {
	h, queries := setup(t)
	before := currentVersion(t, queries)
	turns := len(roomLog(t, queries))
	body := map[string]any{
		"html":         `<main>{{posts}}</main><script>neverDeclared()</script>`,
		"state_schema": []map[string]any{{"name": "Gold", "op": "counter"}},
		"notes":        "new notes",
		"dry_run":      true,
	}
	rec := publishPage(t, h, body)
	if rec.Code != http.StatusBadRequest ||
		!hasAll(rec.Body.String(), []string{"state key", "no-undef"}) {
		t.Fatalf("dry run = %d, body %s", rec.Code, rec.Body.String())
	}
	delete(body, "state_schema")
	body["force"] = true
	rec = publishPage(t, h, body)
	if rec.Code != http.StatusOK ||
		!hasAll(rec.Body.String(), []string{`"dry_run":true`, `"warnings":["`, "no-undef"}) ||
		strings.Contains(rec.Body.String(), `"version"`) {
		t.Fatalf("forced dry run = %d, body %s", rec.Code, rec.Body.String())
	}
	if after := currentVersion(t, queries); after != before {
		t.Errorf("dry run wrote version %d", after)
	}
	if after := len(roomLog(t, queries)); after != turns {
		t.Errorf("dry run wrote %d turns", after-turns)
	}
}

func TestPublishPageForceReportsDroppedKeysAndKeepsStructuralChecks(t *testing.T) {
	h, queries := setup(t)
	page := `<main>{{posts}}</main><script>bd.journal("chat")</script>`
	rec := publishPage(t, h, map[string]any{
		"html": page, "journal_schema": []map[string]any{{"name": "chat"}},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("seed publish = %d, body %s", rec.Code, rec.Body.String())
	}
	rec = publishPage(t, h, map[string]any{"html": page})
	if rec.Code != http.StatusBadRequest ||
		!hasAll(rec.Body.String(), []string{"journal-key", "still opens chat"}) {
		t.Fatalf("dropped key = %d, body %s", rec.Code, rec.Body.String())
	}
	rec = publishPage(t, h, map[string]any{"html": page, "force": true})
	if rec.Code != http.StatusOK ||
		!hasAll(rec.Body.String(), []string{"journal-key", "still opens chat", `"version":`}) {
		t.Fatalf("forced publish = %d, body %s", rec.Code, rec.Body.String())
	}
	current, err := queries.CurrentSite(context.Background())
	if err != nil || len(webmaster.ParseJournalSchema(current.JournalSchema)) != 0 {
		t.Fatalf("forced schema = %q, error %v", current.JournalSchema, err)
	}
	rec = publishPage(t, h, map[string]any{"html": `<main>no posts</main>`, "force": true})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("forced publish without posts = %d, body %s", rec.Code, rec.Body.String())
	}
}

func TestPublishPageRefusesAnOversizedPage(t *testing.T) {
	h, queries := setupWithConfig(t, handlers.Config{CompactAfterTokens: 100})
	before, err := queries.CurrentSite(context.Background())
	if err != nil {
		t.Fatalf("current site: %v", err)
	}

	rec := publishPage(t, h, map[string]any{
		"html": strings.Repeat("a", 400) + "{{posts}}",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "over the") {
		t.Errorf("reply %s does not name the page cap", rec.Body.String())
	}
	after, err := queries.CurrentSite(context.Background())
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if after.ID != before.ID {
		t.Errorf("an oversized publish wrote version %d", after.ID)
	}
}

func TestPublishPageRefusesANonAdmin(t *testing.T) {
	h, queries := setup(t)
	before, err := queries.CurrentSite(context.Background())
	if err != nil {
		t.Fatalf("current site: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/admin/publish",
		strings.NewReader(`{"html":"<main>{{posts}}</main>"}`))
	req.Header.Set("Content-Type", "application/json")
	req = withIdentity(req, "dave")
	rec := httptest.NewRecorder()
	h.PublishPage(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	after, err := queries.CurrentSite(context.Background())
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if after.ID != before.ID {
		t.Errorf("a non-admin publish wrote version %d", after.ID)
	}
}

func TestPublishPageRefusesWhileATurnRuns(t *testing.T) {
	h, queries := setup(t)
	before, err := queries.CurrentSite(context.Background())
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	h.BeginRunForTest("post", []string{"dave"})
	t.Cleanup(h.EndRunForTest)

	rec := publishPage(t, h, map[string]any{"html": "<main>{{posts}}</main>"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409, body %s", rec.Code, rec.Body.String())
	}
	after, err := queries.CurrentSite(context.Background())
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if after.ID != before.ID {
		t.Errorf("a publish during a turn wrote version %d", after.ID)
	}
}

// A journal key declared again skips past rules numbers stored rows already
// carry, the same bump the schema tool applies.
func TestPublishPageBumpsJournalRulesPastStoredRows(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	first := publishPage(t, h, map[string]any{
		"html":           `<main>{{posts}}</main><script>bd.journal("chat")</script>`,
		"journal_schema": []map[string]any{{"name": "chat", "rules": 1}},
	})
	if first.Code != http.StatusOK {
		t.Fatalf("first publish = %d, body %s", first.Code, first.Body.String())
	}
	if _, err := queries.AppendJournal(ctx, sqlc.AppendJournalParams{
		Key:     "chat",
		Visitor: "dave",
		Payload: "{}",
		Match:   1,
		Rules:   5,
	}); err != nil {
		t.Fatalf("seed a stored journal row: %v", err)
	}

	second := publishPage(t, h, map[string]any{
		"html":           `<main>{{posts}}</main><script>bd.journal("chat")</script>`,
		"journal_schema": []map[string]any{{"name": "chat", "rules": 2}},
	})
	if second.Code != http.StatusOK {
		t.Fatalf("second publish = %d, body %s", second.Code, second.Body.String())
	}
	if !hasAll(second.Body.String(), []string{`"warnings":["`, "raised to 6"}) {
		t.Errorf("second publish did not return the rules warning: %s", second.Body.String())
	}

	current, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	schema := webmaster.ParseJournalSchema(current.JournalSchema)
	if got := schema["chat"].Rules; got != 6 {
		t.Errorf("chat rules = %d, want 6 past the stored rows' 5", got)
	}
}
