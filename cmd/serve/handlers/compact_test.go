package handlers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

func setupCompaction(t *testing.T) (*handlers.Handlers, *sqlc.Queries) {
	t.Helper()
	return setupWithConfig(t, handlers.Config{
		CompactAfterTokens: 2500,
		CompactAfterTurns:  40,
	})
}

var promptTokenField = regexp.MustCompile(`"prompt_tokens":(\d+)`)

// rewritePromptTokens scales the prompt tokens the fake model reports, so a
// test can put a turn over the token budget without writing a long history.
// A factor of zero is a model that reports no usage at all.
func rewritePromptTokens(body []byte, factor int64) []byte {
	return promptTokenField.ReplaceAllFunc(body, func(field []byte) []byte {
		digits := strings.TrimPrefix(string(field), `"prompt_tokens":`)
		n, err := strconv.ParseInt(digits, 10, 64)
		if err != nil {
			return field
		}
		return []byte(`"prompt_tokens":` + strconv.FormatInt(n*factor, 10))
	})
}

// scaledUsage wraps the fake model and rewrites the prompt tokens in its
// answers. The stream is buffered, which the client does not mind in a test.
func scaledUsage(factor int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rec := httptest.NewRecorder()
			next.ServeHTTP(rec, r)
			for key, values := range rec.Header() {
				w.Header()[key] = values
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rewritePromptTokens(rec.Body.Bytes(), factor))
		})
	}
}

// lastPromptTokens is the prompt size the provider charged for a stored turn,
// read from its last round.
func lastPromptTokens(t *testing.T, messagesJSON string) int64 {
	t.Helper()
	var messages []webmaster.Message
	if err := json.Unmarshal([]byte(messagesJSON), &messages); err != nil {
		t.Fatalf("decode messages: %v", err)
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Stats != nil {
			return messages[i].Stats.PromptTokens
		}
	}
	return 0
}

// asInt64 reads an aggregate that sqlc types as interface{}.
func asInt64(value any) int64 {
	switch number := value.(type) {
	case int64:
		return number
	case int:
		return int64(number)
	case float64:
		return int64(number)
	}
	return 0
}

// Mirrors the handler's message threshold so these tests do not depend on an
// unexported constant across packages.
const compactionTurns = 40

// Compaction is the opencode shape: once the history gets big, replace it
// with one summary, then build a new log after that point. It runs after the
// turn lands, so the next turn is the first to read the summary, and the turn
// that triggered it stays in that log.
func TestCompactionReplacesTheHistoryWithOneMessage(t *testing.T) {
	h, queries := setupCompaction(t)
	ctx := context.Background()

	const posts = compactionTurns + 5
	for i := 1; i <= posts; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave",
			Body:   "message " + strconv.Itoa(i) + " with enough words to look real",
		}); err != nil {
			t.Fatalf("create post %d: %v", i, err)
		}
	}

	rec := postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"make it pink"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin runChangeset status = %d", rec.Code)
	}

	summary, err := queries.GetLatestSummary(ctx)
	if err != nil {
		t.Fatalf("no summary was written: %v", err)
	}
	if summary.ThroughTurnID != posts {
		t.Errorf("summary covers through turn %d, want %d", summary.ThroughTurnID, posts)
	}
	if summary.Text == "" {
		t.Error("summary is empty")
	}

	postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"mocknoop"},
	})
	turns, err := queries.ListChangesets(ctx, 10)
	if err != nil || len(turns) != 2 {
		t.Fatalf("list turns: %v %+v", err, turns)
	}
	var messages []webmaster.Message
	if err := json.Unmarshal([]byte(turns[0].Messages), &messages); err != nil {
		t.Fatalf("decode messages: %v", err)
	}
	prompt := messages[1].Content

	if !strings.Contains(prompt, "COMPACTED HISTORY:\n"+summary.Text) {
		t.Errorf("prompt does not carry the summary text:\n%s", prompt)
	}
	if strings.Contains(prompt, "#1 dave:") || strings.Contains(prompt, "#45 dave:") {
		t.Errorf("compacted post is still in the room log:\n%s", prompt)
	}
	if !strings.Contains(prompt, "#"+strconv.FormatInt(turns[1].ID, 10)+" you (v2)") {
		t.Errorf("the turn that compacted is missing from the next log:\n%s", prompt)
	}
}

// A post still waiting in the queue is answered by a later turn, so the
// summary must stop before it.
func TestCompactionLeavesQueuedPostsOut(t *testing.T) {
	h, queries := setupCompaction(t)
	ctx := context.Background()

	for i := 1; i <= compactionTurns+5; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave",
			Body:   "message " + strconv.Itoa(i),
		}); err != nil {
			t.Fatalf("create post %d: %v", i, err)
		}
	}
	queued, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
		Author: "kit",
		Body:   "waiting my turn",
	})
	if err != nil {
		t.Fatalf("create queued post: %v", err)
	}
	h.HoldPost(createdPostRow(queued))

	postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"make it pink"},
	})
	summary, err := queries.GetLatestSummary(ctx)
	if err != nil {
		t.Fatalf("no summary was written: %v", err)
	}
	if summary.ThroughTurnID != queued.ID-1 {
		t.Errorf("summary covers through %d, want %d", summary.ThroughTurnID, queued.ID-1)
	}
}

// setupWithSummarizer serves the mock model, but sends every summarizer call
// to summary instead.
func setupWithSummarizer(
	t *testing.T,
	cfg handlers.Config,
	summary http.HandlerFunc,
) (*handlers.Handlers, *sqlc.Queries) {
	t.Helper()
	return setupWithModel(t, cfg, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(strings.NewReader(string(body)))
			var req struct {
				ToolChoice string `json:"tool_choice"`
			}
			if err := json.Unmarshal(body, &req); err != nil {
				t.Errorf("decode model request: %v", err)
				http.Error(w, "bad model request", http.StatusBadRequest)
				return
			}
			if req.ToolChoice == "" {
				summary(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
}

// A summary that fails must not cost the turn its page.
func TestFailedSummaryStillLandsTheTurn(t *testing.T) {
	var calls atomic.Int32
	h, queries := setupWithSummarizer(t, handlers.Config{
		CompactAfterTokens: 2500,
		CompactAfterTurns:  compactionTurns,
	}, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "summarizer down", http.StatusBadRequest)
	})
	ctx := context.Background()

	for i := 1; i <= compactionTurns+5; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave",
			Body:   "message " + strconv.Itoa(i),
		}); err != nil {
			t.Fatalf("create post %d: %v", i, err)
		}
	}
	postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"make it pink"},
	})

	turns, err := queries.ListChangesets(ctx, 10)
	if err != nil || len(turns) != 1 || turns[0].Status != "changed" {
		t.Fatalf("turn did not land: %v %+v", err, turns)
	}
	if site, err := queries.CurrentSite(ctx); err != nil || site.ID != 2 {
		t.Fatalf("version did not land: %v %+v", err, site)
	}
	if summary, err := queries.GetLatestSummary(ctx); err == nil {
		t.Errorf("a failed summary was stored: %+v", summary)
	}
	if calls.Load() == 0 {
		t.Error("the summarizer was never asked")
	}
}

// The page is visible before a slow summary finishes.
func TestSlowSummaryDoesNotDelayTheVersion(t *testing.T) {
	release := make(chan struct{})
	h, queries := setupWithSummarizer(t, handlers.Config{
		CompactAfterTokens: 2500,
		CompactAfterTurns:  compactionTurns,
	}, func(w http.ResponseWriter, _ *http.Request) {
		<-release
		http.Error(w, "too late", http.StatusBadRequest)
	})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	ctx := context.Background()

	for i := 1; i <= compactionTurns+5; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave",
			Body:   "message " + strconv.Itoa(i),
		}); err != nil {
			t.Fatalf("create post %d: %v", i, err)
		}
	}
	postForm(t, h.CreatePost, "/posts", url.Values{"body": {"make it pink"}})

	waitFor(t, "the version while the summary is still running", func() bool {
		site, err := queries.CurrentSite(ctx)
		return err == nil && site.ID == 2
	})
	turns, err := queries.ListChangesets(ctx, 10)
	if err != nil || len(turns) != 1 || turns[0].Status != "changed" {
		t.Fatalf("turn is not finished while the summary runs: %v %+v", err, turns)
	}
	close(release)
}

// Under the message threshold but over the token estimate: long posts still
// force a compaction.
func TestCompactionTriggersOnTokenEstimate(t *testing.T) {
	h, queries := setupCompaction(t)
	ctx := context.Background()

	const posts = compactionTurns - 5
	for i := 1; i <= posts; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave",
			Body:   strings.Repeat("x", 1000),
		}); err != nil {
			t.Fatalf("create post %d: %v", i, err)
		}
	}

	rec := postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"make it pink"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin runChangeset status = %d", rec.Code)
	}
	if _, err := queries.GetLatestSummary(ctx); err != nil {
		t.Fatalf("token estimate did not trigger compaction: %v", err)
	}
}

// The provider's own prompt count is what decides, not a rune estimate that
// leaves out the cached system message. A prompt the estimate calls small
// compacts when the provider charged more than the budget for it.
func TestCompactionUsesTheProvidersPromptTokens(t *testing.T) {
	const budget = 2500
	h, queries := setupWithModel(t, handlers.Config{
		CompactAfterTokens: budget,
		CompactAfterTurns:  compactionTurns,
	}, scaledUsage(3))
	ctx := context.Background()

	var last sqlc.CreatePostRow
	for i := 1; i <= 10; i++ {
		row, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave",
			Body:   "message " + strconv.Itoa(i),
		})
		if err != nil {
			t.Fatalf("create post %d: %v", i, err)
		}
		last = row
	}

	site, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	stats, err := queries.SummaryStats(ctx, sqlc.SummaryStatsParams{
		ID:   0,
		ID_2: last.ID,
	})
	if err != nil {
		t.Fatalf("measure the room: %v", err)
	}
	pageRunes := int64(webmaster.PageRunes(webmaster.Site{
		CSS:           site.Css,
		HTML:          site.Html,
		StateSchema:   site.StateSchema,
		JournalSchema: site.JournalSchema,
		Plain:         true,
	}))
	estimate := (asInt64(stats.Chars) + pageRunes) / 4
	if estimate >= budget {
		t.Fatalf("the rune estimate %d is over the %d budget; the test would not prove the unit",
			estimate, budget)
	}

	rec := postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"mocknoop"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin runChangeset status = %d", rec.Code)
	}

	turns, err := queries.ListChangesets(ctx, 1)
	if err != nil || len(turns) != 1 {
		t.Fatalf("list turns: %v %+v", err, turns)
	}
	if tokens := lastPromptTokens(t, turns[0].Messages); tokens < budget {
		t.Fatalf("stored prompt tokens = %d, want over the %d budget", tokens, budget)
	}

	summary, err := queries.GetLatestSummary(ctx)
	if err != nil {
		t.Fatalf("prompt tokens over the budget did not compact: %v", err)
	}
	if summary.ThroughTurnID != last.ID {
		t.Errorf("summary covers through turn %d, want %d", summary.ThroughTurnID, last.ID)
	}
}

// A model that reports no usage (the mock, a crash) must still compact on the
// old four-runes-per-token estimate.
func TestCompactionFallsBackToTheRuneEstimate(t *testing.T) {
	const budget = 1200
	h, queries := setupWithModel(t, handlers.Config{
		CompactAfterTokens: budget,
		CompactAfterTurns:  compactionTurns,
	}, scaledUsage(0))
	ctx := context.Background()

	var last sqlc.CreatePostRow
	for i := 1; i <= 10; i++ {
		row, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave",
			Body:   strings.Repeat("x", 1000),
		})
		if err != nil {
			t.Fatalf("create post %d: %v", i, err)
		}
		last = row
	}

	rec := postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"mocknoop"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin runChangeset status = %d", rec.Code)
	}

	turns, err := queries.ListChangesets(ctx, 1)
	if err != nil || len(turns) != 1 {
		t.Fatalf("list turns: %v %+v", err, turns)
	}
	if tokens := lastPromptTokens(t, turns[0].Messages); tokens != 0 {
		t.Fatalf("stored prompt tokens = %d, want 0 for the fallback", tokens)
	}

	summary, err := queries.GetLatestSummary(ctx)
	if err != nil {
		t.Fatalf("the rune estimate did not compact when usage was missing: %v", err)
	}
	if summary.ThroughTurnID != last.ID {
		t.Errorf("summary covers through turn %d, want %d", summary.ThroughTurnID, last.ID)
	}
}

// A second compaction folds the previous summary into the new one, the same
// way the rune-estimate path did.
func TestCompactionChainsTheSummary(t *testing.T) {
	const budget = 2500
	var summaryBodies []string
	summary := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		summaryBodies = append(summaryBodies, string(body))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":     "chatcmpl-summary",
			"object": "chat.completion",
			"choices": []any{map[string]any{
				"index": 0,
				"message": map[string]any{
					"role":    "assistant",
					"content": fmt.Sprintf("memory %d", len(summaryBodies)),
				},
				"finish_reason": "stop",
			}},
		})
	}
	h, queries := setupWithModel(t, handlers.Config{
		CompactAfterTokens: budget,
		CompactAfterTurns:  compactionTurns,
	}, func(next http.Handler) http.Handler {
		turn := scaledUsage(3)(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			var req struct {
				ToolChoice string `json:"tool_choice"`
			}
			if err := json.Unmarshal(body, &req); err != nil {
				t.Errorf("decode model request: %v", err)
				http.Error(w, "bad model request", http.StatusBadRequest)
				return
			}
			if req.ToolChoice == "" {
				summary(w, r)
				return
			}
			turn.ServeHTTP(w, r)
		})
	})
	ctx := context.Background()

	create := func(n int) sqlc.CreatePostRow {
		t.Helper()
		var last sqlc.CreatePostRow
		for i := 0; i < n; i++ {
			row, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
				Author: "dave",
				Body:   "message " + strconv.Itoa(i),
			})
			if err != nil {
				t.Fatalf("create post: %v", err)
			}
			last = row
		}
		return last
	}

	first := create(5)
	postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"mocknoop"},
	})
	firstSummary, err := queries.GetLatestSummary(ctx)
	if err != nil {
		t.Fatalf("no first summary: %v", err)
	}
	if firstSummary.ThroughTurnID != first.ID {
		t.Fatalf("first summary covers through %d, want %d",
			firstSummary.ThroughTurnID, first.ID)
	}

	second := create(5)
	postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"mocknoop"},
	})
	secondSummary, err := queries.GetLatestSummary(ctx)
	if err != nil {
		t.Fatalf("no second summary: %v", err)
	}
	if secondSummary.ThroughTurnID != second.ID {
		t.Errorf("second summary covers through %d, want %d",
			secondSummary.ThroughTurnID, second.ID)
	}
	if len(summaryBodies) != 2 {
		t.Fatalf("summarizer calls = %d, want 2", len(summaryBodies))
	}
	if !strings.Contains(summaryBodies[1], firstSummary.Text) {
		t.Errorf("the second summary does not carry the first:\n%s", summaryBodies[1])
	}
}

// The default thresholds must actually fire. This failed when the trigger was
// measured on the capped summarizer chunk instead of the whole history.
func TestCompactionFiresAtDefaultThresholds(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	// About 296 runes per turn after the 280-rune clip. The default prompt
	// budget is 500k tokens, so 7500 posts clear it.
	const posts = 7500
	for i := 1; i <= posts; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave",
			Body:   strings.Repeat("x", 400),
		}); err != nil {
			t.Fatalf("create post %d: %v", i, err)
		}
	}

	rec := postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"make it pink"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin runChangeset status = %d", rec.Code)
	}

	summary, err := queries.GetLatestSummary(ctx)
	if err != nil {
		t.Fatalf("default thresholds never compacted: %v", err)
	}
	if summary.ThroughTurnID == 0 {
		t.Errorf("summary covers no turns: %+v", summary)
	}
}

// Below the turn backstop the log keeps every turn since the last summary. A
// fixed 2000-turn cap would drop the oldest line on every turn instead.
func TestRoomLogKeepsEveryTurnBelowTheBackstop(t *testing.T) {
	h, queries := setupWithConfig(t, handlers.Config{
		CompactAfterTokens: 10_000_000,
		CompactAfterTurns:  3000,
	})
	ctx := context.Background()

	const posts = 2500
	for i := 1; i <= posts; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave",
			Body:   "message " + strconv.Itoa(i),
		}); err != nil {
			t.Fatalf("create post %d: %v", i, err)
		}
	}
	postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"mocknoop"},
	})

	turns, err := queries.ListChangesets(ctx, 1)
	if err != nil || len(turns) != 1 {
		t.Fatalf("list turns: %v %+v", err, turns)
	}
	var messages []webmaster.Message
	if err := json.Unmarshal([]byte(turns[0].Messages), &messages); err != nil {
		t.Fatalf("decode messages: %v", err)
	}
	prompt := messages[1].Content
	if !strings.Contains(prompt, "#1 dave: message 1\n") {
		t.Error("the oldest uncompacted post fell out of the log")
	}
	if !strings.Contains(prompt, "#2500 dave: message 2500\n") {
		t.Error("the newest post is missing from the log")
	}
}

// When the page alone is over the budget, summarizing the log cannot help, so
// nothing is compacted.
func TestCompactionSkipsWhenThePageAloneIsOverBudget(t *testing.T) {
	h, queries := setupWithConfig(t, handlers.Config{
		CompactAfterTokens: 10,
		CompactAfterTurns:  5,
	})
	ctx := context.Background()

	for i := 1; i <= 20; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave",
			Body:   "message " + strconv.Itoa(i),
		}); err != nil {
			t.Fatalf("create post %d: %v", i, err)
		}
	}
	rec := postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"make it pink"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin runChangeset status = %d", rec.Code)
	}
	if summary, err := queries.GetLatestSummary(ctx); err == nil {
		t.Errorf("compacted although the page fills the budget: %+v", summary)
	}
}
