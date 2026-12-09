//nolint:bodyclose // bodies are closed by body().
package handlers_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/Napam/beaverdream/lib/mockllm"
	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/webmaster"
)

// toggleOn reports whether field's Override env checkbox renders checked.
func toggleOn(t *testing.T, page, field string) bool {
	t.Helper()
	match := regexp.MustCompile(`<input[^>]*name="` + field + `_override"[^>]*>`).FindString(page)
	if match == "" {
		t.Fatalf("the page does not show the %s override toggle", field)
	}
	return strings.Contains(match, " checked")
}

// fieldDisabled reports whether field's value control renders disabled.
func fieldDisabled(t *testing.T, page, field string) bool {
	t.Helper()
	for _, pattern := range []string{
		`<formatted-integer-input[^>]*name="` + field + `"[^>]*>`,
		`<select[^>]*name="` + field + `"[^>]*>`,
	} {
		if match := regexp.MustCompile(pattern).FindString(page); match != "" {
			return strings.Contains(match, " disabled")
		}
	}
	t.Fatalf("the page does not show the %s control", field)
	return false
}

// shownLimit reads one number the settings tab shows from a data attribute.
func shownLimit(t *testing.T, page, attr string) int {
	t.Helper()
	match := regexp.MustCompile(attr + `="(\d+)"`).FindStringSubmatch(page)
	if match == nil {
		t.Fatalf("the page does not show %s", attr)
	}
	n, err := strconv.Atoi(match[1])
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAdminSetsTheCompactionBudget(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()
	if _, err := in.reg.CreateIdentityWithPassword(
		ctx,
		"member",
		"member-password",
		"Member",
	); err != nil {
		t.Fatal(err)
	}
	member, admin := in.newBrowser(t), in.newBrowser(t)
	member.login(in, "member", "member-password")
	admin.login(in, "admin", acceptanceAdminPassword)
	csrf, memberCSRF := admin.csrf(in, "/admin/settings"), member.csrf(in, "/")
	limitsURL := in.appURLFor("/admin/settings/limits")

	stored := func() (int, bool) {
		t.Helper()
		tokens, ok, err := in.reg.CompactAfterTokens(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return tokens, ok
	}
	shown := func() string {
		t.Helper()
		return body(t, admin.get(in.appURLFor("/admin/settings")))
	}

	// The model tab no longer carries the card, the old route is gone, and
	// the settings tab is marked active.
	if strings.Contains(body(t, admin.get(in.appURLFor("/admin/model"))), "data-page-cap") {
		t.Fatal("the model tab still shows the limits")
	}
	old := admin.post(
		in.appURLFor("/admin/model/limits"),
		url.Values{"csrf": {csrf}, "tokens": {"50000"}},
	)
	if old.StatusCode != http.StatusNotFound && old.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("old limits route status = %d, want 404", old.StatusCode)
	}
	_ = body(t, old)
	if _, ok := stored(); ok {
		t.Fatal("the old route stored a budget")
	}
	if page := shown(); !strings.Contains(page, `href="/admin/settings"`) ||
		!strings.Contains(page, `aria-current="page"`) {
		t.Fatal("the settings page does not mark its tab")
	}
	if got := body(
		t,
		member.get(in.appURLFor("/admin/settings")),
	); strings.Contains(
		got,
		"data-page-cap",
	) {
		t.Fatal("a member read the settings page")
	}

	// With no row the tab shows what the environment default implies.
	want := webmaster.DefaultLimits()
	page := shown()
	if !strings.Contains(page, `name="tokens"`) ||
		!strings.Contains(page, webmaster.SpacedInt(int64(want.LogRunes))+" characters") {
		t.Fatal("the settings page does not show the input and the grouped numbers")
	}
	if got := shownLimit(t, page, "data-page-cap"); got != want.PageBytes {
		t.Fatalf("default page cap = %d, want %d", got, want.PageBytes)
	}
	if got := shownLimit(t, page, "data-log-budget"); got != want.LogRunes {
		t.Fatalf("default log budget = %d, want %d", got, want.LogRunes)
	}
	if toggleOn(t, page, "tokens") || !fieldDisabled(t, page, "tokens") {
		t.Fatal("with no stored row the tokens toggle is not off with its input disabled")
	}

	for _, tc := range []struct {
		name   string
		b      *browser
		form   url.Values
		status int
	}{
		{"member", member, url.Values{"csrf": {memberCSRF}, "tokens": {"50000"}}, http.StatusNotFound},
		{"no csrf", admin, url.Values{"tokens": {"50000"}}, http.StatusForbidden},
	} {
		resp := tc.b.post(limitsURL, tc.form)
		if resp.StatusCode != tc.status {
			t.Fatalf("%s: status = %d, want %d", tc.name, resp.StatusCode, tc.status)
		}
		_ = body(t, resp)
		if _, ok := stored(); ok {
			t.Fatalf("%s: a refused request stored a budget", tc.name)
		}
	}

	for _, tokens := range []string{
		"", "many", "1.5", "0", "-5",
		strconv.Itoa(registry.MinCompactAfterTokens - 1),
		strconv.Itoa(registry.MaxCompactAfterTokens + 1),
	} {
		resp := admin.post(limitsURL, url.Values{"csrf": {csrf}, "tokens": {tokens}})
		page := body(t, resp)
		if !strings.Contains(page, "enter a whole number of tokens") {
			t.Fatalf("tokens %q: no refusal message", tokens)
		}
		if _, ok := stored(); ok {
			t.Fatalf("tokens %q was stored", tokens)
		}
	}

	resp := admin.post(limitsURL, url.Values{"csrf": {csrf}, "tokens": {"50000"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save status = %d", resp.StatusCode)
	}
	_ = body(t, resp)
	if tokens, ok := stored(); !ok || tokens != 50_000 {
		t.Fatalf("stored = %d, %v; want 50000", tokens, ok)
	}
	want = webmaster.LimitsFor(50_000)
	page = shown()
	if got := shownLimit(t, page, "data-page-cap"); got != want.PageBytes {
		t.Fatalf("page cap = %d, want %d", got, want.PageBytes)
	}
	if got := shownLimit(t, page, "data-log-budget"); got != want.LogRunes {
		t.Fatalf("log budget = %d, want %d", got, want.LogRunes)
	}
	if !toggleOn(t, page, "tokens") || fieldDisabled(t, page, "tokens") {
		t.Fatal("with a stored row the tokens toggle is not on with its input enabled")
	}

	// Toggle on with garbage refuses and stores nothing.
	resp = admin.post(limitsURL, url.Values{
		"csrf": {csrf}, "tokens": {"junk"},
		"tokens_override_present": {"1"}, "tokens_override": {"1"},
	})
	if resp.StatusCode == http.StatusSeeOther {
		t.Fatal("toggle-on garbage was accepted")
	}
	_ = body(t, resp)
	if tokens, ok := stored(); !ok || tokens != 50_000 {
		t.Fatalf("toggle-on garbage changed the row: %d, %v", tokens, ok)
	}

	// A member, or a post with no CSRF, cannot toggle the row off.
	off := url.Values{"tokens": {"50000"}, "tokens_override_present": {"1"}}
	resp = member.post(limitsURL, off)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("member toggle-off status = %d, want 404", resp.StatusCode)
	}
	_ = body(t, resp)
	resp = admin.post(limitsURL, off)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("no-csrf toggle-off status = %d, want 403", resp.StatusCode)
	}
	_ = body(t, resp)
	if tokens, ok := stored(); !ok || tokens != 50_000 {
		t.Fatalf("a refused toggle-off changed the row: %d, %v", tokens, ok)
	}
	memberOff := url.Values{"csrf": {memberCSRF}}
	for key, value := range off {
		memberOff[key] = value
	}
	resp = member.post(limitsURL, memberOff)
	_ = body(t, resp)
	if tokens, ok := stored(); !ok || tokens != 50_000 {
		t.Fatalf("a member toggle-off with CSRF changed the row: %d, %v", tokens, ok)
	}

	// Toggle off ignores the submitted value, garbage included, and clears
	// the row.
	resp = admin.post(limitsURL, url.Values{
		"csrf": {csrf}, "tokens": {"junk"}, "tokens_override_present": {"1"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("toggle-off status = %d", resp.StatusCode)
	}
	_ = body(t, resp)
	if _, ok := stored(); ok {
		t.Fatal("toggle off left the row")
	}
	page = shown()
	if toggleOn(t, page, "tokens") || !fieldDisabled(t, page, "tokens") {
		t.Fatal("after toggle off the tokens toggle is not off with its input disabled")
	}
	if got := shownLimit(t, page, "data-page-cap"); got != webmaster.DefaultLimits().PageBytes {
		t.Fatalf("page cap after toggle off = %d, want the default", got)
	}

	// A hand-edited invalid row renders as off with the env value, and a
	// toggle-off save deletes it.
	if _, err := in.reg.DB().ExecContext(ctx,
		`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, 'x')
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		registry.SettingCompactAfterTokens, "500"); err != nil {
		t.Fatal(err)
	}
	page = shown()
	if toggleOn(t, page, "tokens") || !fieldDisabled(t, page, "tokens") {
		t.Fatal("an invalid stored row does not render the toggle off")
	}
	resp = admin.post(limitsURL, url.Values{
		"csrf": {csrf}, "tokens": {"50000"}, "tokens_override_present": {"1"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("healing toggle-off status = %d", resp.StatusCode)
	}
	_ = body(t, resp)
	var rows int
	if err := in.reg.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM settings WHERE key = ?`, registry.SettingCompactAfterTokens,
	).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatal("toggle off did not delete the invalid row")
	}
}

// growBytes is more than a 10,000 token budget allows as a page and less than
// the default allows.
const growBytes = 40_000

// growingModel answers a post that says "growcss" with one edit that appends
// growBytes of css, and anything else with the mock model.
func growingModel(next http.Handler) http.Handler {
	grow := mockllm.Streamed(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		edit := `{"target":"css","old":"","new":"/*` + strings.Repeat("x", growBytes) + `*/"}`
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","created":0,"model":"m",` +
			`"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"",` +
			`"tool_calls":[` +
			`{"id":"a","type":"function","function":{"name":"edit","arguments":` + strconv.Quote(edit) + `}},` +
			`{"id":"b","type":"function","function":{"name":"done","arguments":"{\"reason\":\"grew\"}"}}]}}],` +
			`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prompt, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(prompt))
		if bytes.Contains(prompt, []byte("growcss")) {
			grow.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// An admin's change reaches the next turn with no restart: a lowered budget
// rejects an edit the default allowed, and clearing it allows the edit again.
func TestChangedBudgetAppliesToTheNextTurn(t *testing.T) {
	in := newInstance(t, instanceOptions{model: growingModel})
	ctx := context.Background()
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	worldURL, _ := admin.play(in, "heroes")

	post := func() {
		t.Helper()
		before := countWorldRows(t, in, in.heroesID, "changesets")
		resp := admin.postWorld(worldURL, url.Values{"body": {"growcss please"}})
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("post status = %d", resp.StatusCode)
		}
		_ = body(t, resp)
		waitFor(t, "the turn to finish", func() bool {
			return countWorldRows(t, in, in.heroesID, "changesets") > before &&
				countRunningTurns(t, in, in.heroesID) == 0
		})
	}
	versions := func() int { return countWorldRows(t, in, in.heroesID, "site versions") }

	low := webmaster.LimitsFor(registry.MinCompactAfterTokens)
	if growBytes <= low.PageBytes {
		t.Fatalf(
			"growBytes %d fits the lowest cap %d; the test proves nothing",
			growBytes,
			low.PageBytes,
		)
	}
	if err := in.reg.SetCompactAfterTokens(
		ctx,
		in.adminID,
		registry.MinCompactAfterTokens,
	); err != nil {
		t.Fatal(err)
	}
	post()
	if got := versions(); got != 1 {
		t.Fatalf("versions after the edit past the lowered cap = %d, want only the seed", got)
	}

	if err := in.reg.ClearCompactAfterTokens(ctx, in.adminID); err != nil {
		t.Fatal(err)
	}
	post()
	if got := versions(); got != 2 {
		t.Fatalf("versions after the cap went back to the default = %d, want 2", got)
	}
}
