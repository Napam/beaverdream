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
	"github.com/Napam/beaverdream/lib/webmaster"
)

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
