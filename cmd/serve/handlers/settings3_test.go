//nolint:bodyclose // bodies are closed by body().
package handlers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Napam/beaverdream/lib/mockllm"
	"github.com/Napam/beaverdream/lib/registry"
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

// recordedModel captures each completion request and always answers with one
// harmless edit and no done, so a turn uses every round it is given.
type recordedModel struct {
	mu           sync.Mutex
	bodies       []map[string]any
	promptTokens int
}

func (m *recordedModel) handler() http.Handler {
	tokens := m.promptTokens
	if tokens == 0 {
		tokens = 10
	}
	reply := mockllm.Streamed(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		edit := `{"target":"css","old":"","new":"/*r*/"}`
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","created":0,"model":"m",` +
			`"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"",` +
			`"tool_calls":[{"id":"a","type":"function","function":{"name":"edit","arguments":` +
			strconv.Quote(edit) + `}}]}}],` +
			`"usage":{"prompt_tokens":` + strconv.Itoa(tokens) + `,"completion_tokens":10,"total_tokens":20}}`))
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err == nil {
			m.mu.Lock()
			m.bodies = append(m.bodies, body)
			m.mu.Unlock()
		}
		if body["stream"] != true {
			// The summarizer answers without streaming and wants prose.
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"s","object":"chat.completion","created":0,"model":"m",` +
				`"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant",` +
				`"content":"folded memory"}}],` +
				`"usage":{"prompt_tokens":10,"completion_tokens":10,"total_tokens":20}}`))
			return
		}
		reply.ServeHTTP(w, r)
	})
}

func (m *recordedModel) requests() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]map[string]any(nil), m.bodies...)
}

// A lowered rounds cap stops the next turn at that many rounds, and the
// output cap and effort reach the provider. Clearing rounds restores the
// runner's default.
func TestTurnSettingsReachTheNextTurn(t *testing.T) {
	rec := &recordedModel{}
	in := newInstance(t, instanceOptions{
		model: func(http.Handler) http.Handler {
			return rec.handler()
		},
	})
	ctx := context.Background()
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	worldURL, _ := admin.play(in, "heroes")

	if err := in.reg.SetTurnMaxRounds(ctx, in.adminID, 2); err != nil {
		t.Fatal(err)
	}
	if err := in.reg.SetLLMMaxOutputTokens(ctx, in.adminID, 9999); err != nil {
		t.Fatal(err)
	}
	if err := in.reg.SetReasoningEffort(ctx, in.adminID, "high"); err != nil {
		t.Fatal(err)
	}

	post := func() {
		t.Helper()
		before := countWorldRows(t, in, in.heroesID, "changesets")
		resp := admin.postWorld(worldURL, url.Values{"body": {"again"}})
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("post status = %d", resp.StatusCode)
		}
		_ = body(t, resp)
		waitFor(t, "the turn to finish", func() bool {
			return countWorldRows(t, in, in.heroesID, "changesets") > before &&
				countRunningTurns(t, in, in.heroesID) == 0
		})
	}

	post()
	bodies := rec.requests()
	if len(bodies) != 2 {
		t.Fatalf("requests after lowering the rounds = %d, want 2", len(bodies))
	}
	for _, b := range bodies {
		if got := b["max_tokens"]; got != float64(9999) {
			t.Fatalf("max_tokens = %v, want the stored 9999", got)
		}
		if got := b["reasoning_effort"]; got != "high" {
			t.Fatalf("reasoning_effort = %v, want the stored high", got)
		}
	}

	// Clearing rounds returns to the runner's default (3 in these tests).
	if err := in.reg.ClearTurnMaxRounds(ctx, in.adminID); err != nil {
		t.Fatal(err)
	}
	post()
	if got := len(rec.requests()); got != 2+3 {
		t.Fatalf("requests after clearing rounds = %d, want 5 (2 + the default 3)", got)
	}
}

// A stored provider-default effort ("") beats a nonempty env effort at the
// provider: env "low" reaches the wire first, then the stored "" leaves
// reasoning_effort out of the request entirely.
func TestStoredEmptyEffortBeatsEnvEffortAtTheProvider(t *testing.T) {
	rec := &recordedModel{}
	in := newInstance(t, instanceOptions{
		effort:    "low",
		effortSet: true,
		model: func(http.Handler) http.Handler {
			return rec.handler()
		},
	})
	ctx := context.Background()
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	worldURL, _ := admin.play(in, "heroes")

	if err := in.reg.SetTurnMaxRounds(ctx, in.adminID, 1); err != nil {
		t.Fatal(err)
	}
	post := func() {
		t.Helper()
		before := countWorldRows(t, in, in.heroesID, "changesets")
		resp := admin.postWorld(worldURL, url.Values{"body": {"again"}})
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("post status = %d", resp.StatusCode)
		}
		_ = body(t, resp)
		waitFor(t, "the turn to finish", func() bool {
			return countWorldRows(t, in, in.heroesID, "changesets") > before &&
				countRunningTurns(t, in, in.heroesID) == 0
		})
	}

	post()
	bodies := rec.requests()
	if len(bodies) != 1 {
		t.Fatalf("requests with env effort = %d, want 1", len(bodies))
	}
	if got := bodies[0]["reasoning_effort"]; got != "low" {
		t.Fatalf("reasoning_effort with env low = %v, want low", got)
	}

	if err := in.reg.SetReasoningEffort(ctx, in.adminID, ""); err != nil {
		t.Fatal(err)
	}
	post()
	bodies = rec.requests()
	if len(bodies) != 2 {
		t.Fatalf("requests with stored empty effort = %d, want 2", len(bodies))
	}
	if got, present := bodies[1]["reasoning_effort"]; present {
		t.Fatalf("reasoning_effort with a stored provider default = %v, want the field absent", got)
	}
}

// During a compaction-triggering turn the summarizer runs under the turn's
// stored model settings: its request carries the stored effort and the
// stored output cap clamped to the summarizer's own 2000-token cap.
func TestSummarizerRunsUnderTheTurnsStoredSettings(t *testing.T) {
	rec := &recordedModel{promptTokens: 20_000}
	in := newInstance(t, instanceOptions{
		model: func(http.Handler) http.Handler {
			return rec.handler()
		},
	})
	ctx := context.Background()
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	worldURL, _ := admin.play(in, "heroes")

	if err := in.reg.SetCompactAfterTokens(
		ctx,
		in.adminID,
		registry.MinCompactAfterTokens,
	); err != nil {
		t.Fatal(err)
	}
	if err := in.reg.SetTurnMaxRounds(ctx, in.adminID, 1); err != nil {
		t.Fatal(err)
	}
	if err := in.reg.SetLLMMaxOutputTokens(ctx, in.adminID, 9999); err != nil {
		t.Fatal(err)
	}
	if err := in.reg.SetReasoningEffort(ctx, in.adminID, "high"); err != nil {
		t.Fatal(err)
	}

	before := countWorldRows(t, in, in.heroesID, "changesets")
	resp := admin.postWorld(worldURL, url.Values{"body": {"fill the room"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("post status = %d", resp.StatusCode)
	}
	_ = body(t, resp)
	waitFor(t, "the turn to finish", func() bool {
		return countWorldRows(t, in, in.heroesID, "changesets") > before &&
			countRunningTurns(t, in, in.heroesID) == 0
	})

	summaries := func() []map[string]any {
		var out []map[string]any
		for _, b := range rec.requests() {
			if _, hasTools := b["tools"]; !hasTools {
				out = append(out, b)
			}
		}
		return out
	}
	waitFor(t, "the summarizer request", func() bool { return len(summaries()) > 0 })
	for _, b := range summaries() {
		if got := b["reasoning_effort"]; got != "high" {
			t.Fatalf("summarizer reasoning_effort = %v, want the stored high", got)
		}
		if got := b["max_tokens"]; got != float64(2000) {
			t.Fatalf("summarizer max_tokens = %v, want 2000 (the stored 9999 clamped)", got)
		}
	}
	// The changeset round in the same turn carried the unclamped stored cap.
	var changeset []map[string]any
	for _, b := range rec.requests() {
		if _, hasTools := b["tools"]; hasTools {
			changeset = append(changeset, b)
		}
	}
	if len(changeset) == 0 {
		t.Fatal("no changeset request recorded")
	}
	if got := changeset[0]["max_tokens"]; got != float64(9999) {
		t.Fatalf("changeset max_tokens = %v, want the stored 9999", got)
	}
}

// After lowering the global budget below used tokens a post is refused, and
// after clearing the row it is allowed again.
func TestDailyBudgetSettingAppliesAndClears(t *testing.T) {
	in := newInstance(t, instanceOptions{budget: registry.Budget{Identity: 0, Global: 1_000_000}})
	ctx := context.Background()
	member, err := in.reg.CreateIdentityWithPassword(ctx, "member", "member-password", "Member")
	if err != nil {
		t.Fatal(err)
	}
	if err := in.reg.RecordUsage(ctx, member.ID, in.heroesID, 100, 1); err != nil {
		t.Fatal(err)
	}
	browser := in.newBrowser(t)
	browser.login(in, "member", "member-password")
	worldURL, _ := browser.play(in, "heroes")
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)

	if err := in.reg.SetDailyTokensGlobal(ctx, in.adminID, 50); err != nil {
		t.Fatal(err)
	}
	before := countWorldRows(t, in, in.heroesID, "turns")
	resp := browser.postWorld(worldURL, url.Values{"body": {"too poor already"}})
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("post over the lowered budget status = %d, want 429", resp.StatusCode)
	}
	_ = body(t, resp)
	if after := countWorldRows(t, in, in.heroesID, "turns"); after != before {
		t.Fatal("a budget refusal stored a turn")
	}

	if err := in.reg.ClearDailyTokensGlobal(ctx, in.adminID); err != nil {
		t.Fatal(err)
	}
	resp = browser.postWorld(worldURL, url.Values{"body": {"rich again"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("post after clearing the budget status = %d, want a redirect", resp.StatusCode)
	}
	_ = body(t, resp)
	waitFor(t, "the turn to finish", func() bool {
		return countWorldRows(t, in, in.heroesID, "changesets") > 0 &&
			countRunningTurns(t, in, in.heroesID) == 0
	})
}

// A stored 0 budget is unlimited and wins over a nonzero env value.
func TestStoredZeroBudgetBeatsTheEnvValue(t *testing.T) {
	in := newInstance(t, instanceOptions{budget: registry.Budget{Identity: 10, Global: 10}})
	ctx := context.Background()
	member, err := in.reg.CreateIdentityWithPassword(ctx, "member", "member-password", "Member")
	if err != nil {
		t.Fatal(err)
	}
	if err := in.reg.RecordUsage(ctx, member.ID, in.heroesID, 100, 1); err != nil {
		t.Fatal(err)
	}
	if err := in.reg.SetDailyTokensGlobal(ctx, in.adminID, 0); err != nil {
		t.Fatal(err)
	}
	if err := in.reg.SetDailyTokensIdentity(ctx, in.adminID, 0); err != nil {
		t.Fatal(err)
	}
	browser := in.newBrowser(t)
	browser.login(in, "member", "member-password")
	worldURL, _ := browser.play(in, "heroes")

	resp := browser.get(in.playURLFor("/worlds/heroes/budget"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("budget status = %d", resp.StatusCode)
	}
	text := body(t, resp)
	if !strings.Contains(text, `"limit":0`) {
		t.Fatalf("budget = %s, want the stored unlimited 0 over the env 10", text)
	}
	// And a post goes through despite usage past the env value.
	resp = browser.postWorld(worldURL, url.Values{"body": {"unlimited now"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf(
			"post under a stored unlimited budget status = %d, want a redirect",
			resp.StatusCode,
		)
	}
	_ = body(t, resp)
}
