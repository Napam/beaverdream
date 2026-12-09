//nolint:bodyclose // bodies are closed by body().
package handlers_test

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/webmaster"
)

func TestAdminSettingsEffortCardShowsModelName(t *testing.T) {
	in := newInstance(t, instanceOptions{modelName: "distinctive-model-xyz"})
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)

	page := body(t, admin.get(in.appURLFor("/admin/settings")))
	if !strings.Contains(page, `data-model-name="distinctive-model-xyz"`) {
		t.Error("effort card does not show the configured model name")
	}
}

func TestAdminSetsBudgetsTurnAndEffort(t *testing.T) {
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

	shown := func() string {
		t.Helper()
		return body(t, admin.get(in.appURLFor("/admin/settings")))
	}
	nothingStored := func() {
		t.Helper()
		if _, ok, err := in.reg.DailyTokensIdentity(ctx); err != nil || ok {
			t.Fatalf("identity budget stored: %v, %v", ok, err)
		}
		if _, ok, err := in.reg.DailyTokensGlobal(ctx); err != nil || ok {
			t.Fatalf("global budget stored: %v, %v", ok, err)
		}
		if _, ok, err := in.reg.TurnMaxRounds(ctx); err != nil || ok {
			t.Fatalf("rounds stored: %v, %v", ok, err)
		}
		if _, ok, err := in.reg.LLMMaxOutputTokens(ctx); err != nil || ok {
			t.Fatalf("output tokens stored: %v, %v", ok, err)
		}
		if _, ok, err := in.reg.ReasoningEffort(ctx); err != nil || ok {
			t.Fatalf("effort stored: %v, %v", ok, err)
		}
	}

	// Member and missing CSRF are refused on every new route.
	for _, tc := range []struct {
		name   string
		path   string
		b      *browser
		form   url.Values
		status int
	}{
		{"member budgets", "/admin/settings/budgets", member, url.Values{"csrf": {memberCSRF}, "identity_tokens": {"1"}, "global_tokens": {"1"}}, http.StatusNotFound},
		{"member turn", "/admin/settings/turn", member, url.Values{"csrf": {memberCSRF}, "rounds": {"5"}, "output_tokens": {"1000"}}, http.StatusNotFound},
		{"member effort", "/admin/settings/effort", member, url.Values{"csrf": {memberCSRF}, "effort": {"high"}}, http.StatusNotFound},
		{"no csrf budgets", "/admin/settings/budgets", admin, url.Values{"identity_tokens": {"1"}, "global_tokens": {"1"}}, http.StatusForbidden},
		{"no csrf turn", "/admin/settings/turn", admin, url.Values{"rounds": {"5"}, "output_tokens": {"1000"}}, http.StatusForbidden},
		{"no csrf effort", "/admin/settings/effort", admin, url.Values{"effort": {"high"}}, http.StatusForbidden},
	} {
		resp := tc.b.post(in.appURLFor(tc.path), tc.form)
		if resp.StatusCode != tc.status {
			t.Fatalf("%s: status = %d, want %d", tc.name, resp.StatusCode, tc.status)
		}
		_ = body(t, resp)
		nothingStored()
	}

	// Bad values are refused and store nothing.
	for _, tc := range []struct {
		path string
		form url.Values
	}{
		{"/admin/settings/budgets", url.Values{"csrf": {csrf}, "identity_tokens": {"-5"}, "global_tokens": {"100"}}},
		{"/admin/settings/budgets", url.Values{"csrf": {csrf}, "identity_tokens": {"10"}, "global_tokens": {"1.5"}}},
		{"/admin/settings/budgets", url.Values{"csrf": {csrf}, "identity_tokens": {""}, "global_tokens": {"100"}}},
		{"/admin/settings/budgets", url.Values{"csrf": {csrf}, "identity_tokens": {"10"}, "global_tokens": {strconv.FormatInt(registry.MaxDailyTokens+1, 10)}}},
		{"/admin/settings/turn", url.Values{"csrf": {csrf}, "rounds": {"0"}, "output_tokens": {"1000"}}},
		{"/admin/settings/turn", url.Values{"csrf": {csrf}, "rounds": {"5"}, "output_tokens": {"255"}}},
		{"/admin/settings/turn", url.Values{"csrf": {csrf}, "rounds": {"many"}, "output_tokens": {"1000"}}},
		{"/admin/settings/turn", url.Values{"csrf": {csrf}, "rounds": {"101"}, "output_tokens": {"1000"}}},
		{"/admin/settings/effort", url.Values{"csrf": {csrf}, "effort": {"turbo"}}},
	} {
		resp := admin.post(in.appURLFor(tc.path), tc.form)
		if resp.StatusCode == http.StatusSeeOther {
			t.Fatalf("%v was accepted with a redirect", tc.form)
		}
		_ = body(t, resp)
		nothingStored()
	}

	// Budgets save with both toggles on: a stored 0 shows as unlimited and
	// as set by an admin.
	resp := admin.post(in.appURLFor("/admin/settings/budgets"), url.Values{
		"csrf":                             {csrf},
		"identity_tokens":                  {"0"},
		"identity_tokens_override_present": {"1"},
		"identity_tokens_override":         {"1"},
		"global_tokens":                    {"5000"},
		"global_tokens_override_present":   {"1"},
		"global_tokens_override":           {"1"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("budgets save status = %d", resp.StatusCode)
	}
	_ = body(t, resp)
	page := shown()
	if got := shownLimit(t, page, "data-budget-identity"); got != 0 {
		t.Fatalf("shown identity budget = %d, want the stored 0", got)
	}
	if got := shownLimit(t, page, "data-budget-global"); got != 5000 {
		t.Fatalf("shown global budget = %d, want 5000", got)
	}
	if !strings.Contains(page, "0 (unlimited)") ||
		!strings.Contains(page, "set by an admin; the env value is") {
		t.Fatal("the budgets card does not show unlimited and its source")
	}
	if !toggleOn(t, page, "identity_tokens") || !toggleOn(t, page, "global_tokens") {
		t.Fatal("with both budget rows stored both toggles are not on")
	}
	// Toggling one field off (its garbage input ignored) clears only that
	// row; the other field saves its new value.
	resp = admin.post(
		in.appURLFor("/admin/settings/budgets"),
		url.Values{
			"csrf":                             {csrf},
			"identity_tokens":                  {"junk"},
			"identity_tokens_override_present": {"1"},
			"global_tokens":                    {"6000"},
			"global_tokens_override_present":   {"1"},
			"global_tokens_override":           {"1"},
		},
	)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("budgets toggle-off status = %d", resp.StatusCode)
	}
	_ = body(t, resp)
	if _, ok, err := in.reg.DailyTokensIdentity(ctx); err != nil || ok {
		t.Fatalf("identity row after toggle off: %v, %v", ok, err)
	}
	if got, ok, err := in.reg.DailyTokensGlobal(ctx); err != nil || !ok || got != 6000 {
		t.Fatalf("global after identity toggle off = %d, %v, %v; want the new 6000", got, ok, err)
	}
	page = shown()
	if toggleOn(t, page, "identity_tokens") || !fieldDisabled(t, page, "identity_tokens") {
		t.Fatal("the identity toggle is not off with its input disabled after toggle off")
	}
	if !toggleOn(t, page, "global_tokens") {
		t.Fatal("the global toggle is not on after its toggle-on save")
	}
	if !strings.Contains(page, "per identity using the env value") {
		t.Fatal("the budgets card does not show the env source after toggle off")
	}

	// Turn settings save, then toggle off per field.
	resp = admin.post(in.appURLFor("/admin/settings/turn"), url.Values{
		"csrf": {csrf}, "rounds": {"7"}, "output_tokens": {"9999"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("turn save status = %d", resp.StatusCode)
	}
	_ = body(t, resp)
	page = shown()
	if got := shownLimit(t, page, "data-turn-rounds"); got != 7 {
		t.Fatalf("shown rounds = %d, want 7", got)
	}
	if got := shownLimit(t, page, "data-output-tokens"); got != 9999 {
		t.Fatalf("shown output tokens = %d, want 9999", got)
	}
	resp = admin.post(
		in.appURLFor("/admin/settings/turn"),
		url.Values{
			"csrf":                           {csrf},
			"rounds":                         {"junk"},
			"rounds_override_present":        {"1"},
			"output_tokens":                  {"9999"},
			"output_tokens_override_present": {"1"},
			"output_tokens_override":         {"1"},
		},
	)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("rounds toggle-off status = %d", resp.StatusCode)
	}
	_ = body(t, resp)
	if _, ok, err := in.reg.TurnMaxRounds(ctx); err != nil || ok {
		t.Fatalf("rounds row after toggle off: %v, %v", ok, err)
	}
	if got, ok, err := in.reg.LLMMaxOutputTokens(ctx); err != nil || !ok || got != 9999 {
		t.Fatalf("output after rounds toggle off = %d, %v, %v; want 9999 left alone", got, ok, err)
	}
	if page := shown(); toggleOn(t, page, "rounds") || !toggleOn(t, page, "output_tokens") {
		t.Fatal("the turn toggles do not match the cleared and stored rows")
	}
	// With no rounds row the card shows the runner's env default (3 here).
	if got := shownLimit(t, shown(), "data-turn-rounds"); got != 3 {
		t.Fatalf("rounds after toggle off = %d, want the env default 3", got)
	}

	// Effort save, stored provider default (toggle on), and toggle off.
	post := func(form url.Values) {
		t.Helper()
		resp := admin.post(in.appURLFor("/admin/settings/effort"), form)
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("effort save status = %d", resp.StatusCode)
		}
		_ = body(t, resp)
	}
	post(url.Values{"csrf": {csrf}, "effort": {"high"}})
	if page := shown(); !strings.Contains(page, `data-effort="high"`) ||
		!strings.Contains(page, "set by an admin; the env value is provider default") {
		t.Fatal("the effort card does not show high and its source")
	}
	post(url.Values{
		"csrf":                    {csrf},
		"effort":                  {""},
		"effort_override_present": {"1"},
		"effort_override":         {"1"},
	})
	if got, ok, err := in.reg.ReasoningEffort(ctx); err != nil || !ok || got != "" {
		t.Fatalf(
			"stored provider default read as %q, %v, %v; want a present empty override",
			got,
			ok,
			err,
		)
	}
	if page := shown(); !strings.Contains(
		page,
		"set by an admin; the env value is provider default",
	) {
		t.Fatal("the effort card does not show the stored provider default as set by an admin")
	}
	if page := shown(); !toggleOn(t, page, "effort") || fieldDisabled(t, page, "effort") {
		t.Fatal("with a stored effort the toggle is not on with its select enabled")
	}
	// Toggle off ignores the submitted value, garbage included.
	post(url.Values{
		"csrf":                    {csrf},
		"effort":                  {"turbo"},
		"effort_override_present": {"1"},
	})
	if _, ok, err := in.reg.ReasoningEffort(ctx); err != nil || ok {
		t.Fatalf("effort row after toggle off: %v, %v", ok, err)
	}
	page = shown()
	if toggleOn(t, page, "effort") || !fieldDisabled(t, page, "effort") {
		t.Fatal("after toggle off the effort toggle is not off with its select disabled")
	}
	if !strings.Contains(page, "using the env value (provider default)") {
		t.Fatal("the effort card does not show the env source after toggle off")
	}
}

// A toggle-on garbage value on a two-field card refuses the whole post:
// nothing is stored and the off field's row survives too. A member or a
// no-CSRF post with toggles off likewise stores and clears nothing.
func TestOverrideToggleRefusalIsAtomic(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()
	if _, err := in.reg.CreateIdentityWithPassword(
		ctx, "member", "member-password", "Member",
	); err != nil {
		t.Fatal(err)
	}
	member, admin := in.newBrowser(t), in.newBrowser(t)
	member.login(in, "member", "member-password")
	admin.login(in, "admin", acceptanceAdminPassword)
	csrf, memberCSRF := admin.csrf(in, "/admin/settings"), member.csrf(in, "/")

	if err := in.reg.SetDailyTokensIdentity(ctx, in.adminID, 111); err != nil {
		t.Fatal(err)
	}
	if err := in.reg.SetDailyTokensGlobal(ctx, in.adminID, 222); err != nil {
		t.Fatal(err)
	}
	if err := in.reg.SetTurnMaxRounds(ctx, in.adminID, 7); err != nil {
		t.Fatal(err)
	}
	if err := in.reg.SetLLMMaxOutputTokens(ctx, in.adminID, 9999); err != nil {
		t.Fatal(err)
	}
	budgetsIntact := func() {
		t.Helper()
		if got, ok, err := in.reg.DailyTokensIdentity(ctx); err != nil || !ok || got != 111 {
			t.Fatalf("identity budget = %d, %v, %v; want 111 left alone", got, ok, err)
		}
		if got, ok, err := in.reg.DailyTokensGlobal(ctx); err != nil || !ok || got != 222 {
			t.Fatalf("global budget = %d, %v, %v; want 222 left alone", got, ok, err)
		}
	}

	// Identity on with garbage, global off: refused, both rows survive.
	resp := admin.post(in.appURLFor("/admin/settings/budgets"), url.Values{
		"csrf":                             {csrf},
		"identity_tokens":                  {"junk"},
		"identity_tokens_override_present": {"1"},
		"identity_tokens_override":         {"1"},
		"global_tokens":                    {"999"},
		"global_tokens_override_present":   {"1"},
	})
	if resp.StatusCode == http.StatusSeeOther {
		t.Fatal("toggle-on garbage was accepted")
	}
	_ = body(t, resp)
	budgetsIntact()

	// Rounds on out of range, output off: refused, both rows survive.
	resp = admin.post(in.appURLFor("/admin/settings/turn"), url.Values{
		"csrf":                           {csrf},
		"rounds":                         {"0"},
		"rounds_override_present":        {"1"},
		"rounds_override":                {"1"},
		"output_tokens":                  {"8888"},
		"output_tokens_override_present": {"1"},
	})
	if resp.StatusCode == http.StatusSeeOther {
		t.Fatal("toggle-on out-of-range rounds was accepted")
	}
	_ = body(t, resp)
	if got, ok, err := in.reg.TurnMaxRounds(ctx); err != nil || !ok || got != 7 {
		t.Fatalf("rounds = %d, %v, %v; want 7 left alone", got, ok, err)
	}
	if got, ok, err := in.reg.LLMMaxOutputTokens(ctx); err != nil || !ok || got != 9999 {
		t.Fatalf("output tokens = %d, %v, %v; want 9999 left alone", got, ok, err)
	}

	// Member and no-CSRF toggle-off posts clear nothing.
	off := func(token string) url.Values {
		form := url.Values{
			"identity_tokens":                  {"junk"},
			"identity_tokens_override_present": {"1"},
			"global_tokens":                    {"junk"},
			"global_tokens_override_present":   {"1"},
		}
		if token != "" {
			form["csrf"] = []string{token}
		}
		return form
	}
	resp = member.post(in.appURLFor("/admin/settings/budgets"), off(memberCSRF))
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("member toggle-off status = %d, want 404", resp.StatusCode)
	}
	_ = body(t, resp)
	budgetsIntact()
	resp = admin.post(in.appURLFor("/admin/settings/budgets"), off(""))
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("no-csrf toggle-off status = %d, want 403", resp.StatusCode)
	}
	_ = body(t, resp)
	budgetsIntact()

	// A valid mixed save applies both sides at once.
	resp = admin.post(in.appURLFor("/admin/settings/budgets"), url.Values{
		"csrf":                             {csrf},
		"identity_tokens":                  {"junk"},
		"identity_tokens_override_present": {"1"},
		"global_tokens":                    {"0"},
		"global_tokens_override_present":   {"1"},
		"global_tokens_override":           {"1"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("mixed toggle save status = %d", resp.StatusCode)
	}
	_ = body(t, resp)
	if _, ok, err := in.reg.DailyTokensIdentity(ctx); err != nil || ok {
		t.Fatalf("identity row after mixed save: %v, %v", ok, err)
	}
	if got, ok, err := in.reg.DailyTokensGlobal(ctx); err != nil || !ok || got != 0 {
		t.Fatalf("global after mixed save = %d, %v, %v; want the stored 0", got, ok, err)
	}
	page := body(t, admin.get(in.appURLFor("/admin/settings")))
	if toggleOn(t, page, "identity_tokens") || !toggleOn(t, page, "global_tokens") {
		t.Fatal("the budget toggles do not match the cleared and stored rows")
	}
}

func (b *browser) postDatastar(target string, form url.Values) *http.Response {
	b.t.Helper()
	req, err := http.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		b.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", datastarAccept)
	req.Header.Set("Datastar-Request", "true")
	resp, err := b.client.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	return resp
}

// assertSettingsPatch checks the raw SSE framing: the patch-elements event
// naming #app-admin. The datastar-go writer omits the mode line for outer,
// its default, so an outer patch carries no mode dataline at all.
func assertSettingsPatch(t *testing.T, name string, resp *http.Response, page string) {
	t.Helper()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("%s: Content-Type = %q, want text/event-stream", name, ct)
	}
	if !strings.Contains(page, "event: datastar-patch-elements\n") {
		t.Fatalf("%s: no patch-elements event line in %q", name, page[:min(len(page), 200)])
	}
	if !strings.Contains(page, "data: selector #app-admin\n") {
		t.Fatalf("%s: no selector dataline for #app-admin", name)
	}
	head, _, _ := strings.Cut(page, "data: elements ")
	for _, line := range strings.Split(head, "\n") {
		if strings.HasPrefix(line, "data: mode ") {
			t.Fatalf("%s: mode dataline %q, want outer (omitted)", name, line)
		}
	}
}

// A Datastar settings save answers with a patch of the settings body, not a
// redirect, so the page keeps its scroll. A refusal patches the error back
// and stores nothing.
func TestSettingsDatastarSavesPatchInPlace(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	csrf := admin.csrf(in, "/admin/settings")

	for _, tc := range []struct {
		name  string
		path  string
		form  url.Values
		wants []string
	}{
		{
			"limits", "/admin/settings/limits",
			url.Values{
				"csrf": {csrf}, "tokens": {"60000"},
				"tokens_override_present": {"1"}, "tokens_override": {"1"},
			},
			[]string{`id="app-admin"`, "set by an admin"},
		},
		{
			"budgets", "/admin/settings/budgets",
			url.Values{
				"csrf":                             {csrf},
				"identity_tokens":                  {"1234"},
				"identity_tokens_override_present": {"1"},
				"identity_tokens_override":         {"1"},
				"global_tokens":                    {"5678"},
				"global_tokens_override_present":   {"1"},
				"global_tokens_override":           {"1"},
			},
			[]string{`id="app-admin"`, `data-budget-identity="1234"`, `data-budget-global="5678"`},
		},
		{
			"turn", "/admin/settings/turn",
			url.Values{
				"csrf": {csrf}, "rounds": {"9"}, "output_tokens": {"8888"},
				"rounds_override_present": {"1"}, "rounds_override": {"1"},
				"output_tokens_override_present": {"1"}, "output_tokens_override": {"1"},
			},
			[]string{`id="app-admin"`, `data-turn-rounds="9"`, `data-output-tokens="8888"`},
		},
		{
			"effort", "/admin/settings/effort",
			url.Values{
				"csrf": {csrf}, "effort": {"high"},
				"effort_override_present": {"1"}, "effort_override": {"1"},
			},
			[]string{`id="app-admin"`, `data-effort="high"`},
		},
	} {
		resp := admin.postDatastar(in.appURLFor(tc.path), tc.form)
		page := body(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", tc.name, resp.StatusCode)
		}
		assertSettingsPatch(t, tc.name, resp, page)
		if loc := resp.Header.Get("Location"); loc != "" {
			t.Fatalf("%s: Location = %q, want none", tc.name, loc)
		}
		for _, want := range tc.wants {
			if !strings.Contains(page, want) {
				t.Fatalf("%s: patch does not contain %q", tc.name, want)
			}
		}
	}

	// A refusal patches the error back and stores or clears nothing.
	resp := admin.postDatastar(in.appURLFor("/admin/settings/budgets"), url.Values{
		"csrf":                             {csrf},
		"identity_tokens":                  {"junk"},
		"identity_tokens_override_present": {"1"},
		"identity_tokens_override":         {"1"},
		"global_tokens":                    {"999"},
		"global_tokens_override_present":   {"1"},
	})
	page := body(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("refusal: status = %d, want 200", resp.StatusCode)
	}
	assertSettingsPatch(t, "refusal", resp, page)
	if loc := resp.Header.Get("Location"); loc != "" {
		t.Fatalf("refusal: Location = %q, want none", loc)
	}
	if !strings.Contains(page, `id="app-admin"`) ||
		!strings.Contains(page, "enter a whole number of tokens") {
		t.Fatal("refusal: the patch does not show the error")
	}
	if got, ok, err := in.reg.DailyTokensIdentity(ctx); err != nil || !ok || got != 1234 {
		t.Fatalf("refusal changed the identity budget: %d, %v, %v; want 1234", got, ok, err)
	}
	if got, ok, err := in.reg.DailyTokensGlobal(ctx); err != nil || !ok || got != 5678 {
		t.Fatalf("refusal changed the global budget: %d, %v, %v; want 5678", got, ok, err)
	}
}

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
