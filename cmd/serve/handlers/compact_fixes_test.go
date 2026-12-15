package handlers_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/db/world/generated/sqlc"
)

func summaryUserPrompt(t *testing.T, body []byte) string {
	t.Helper()
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatalf("decode summary request: %v", err)
	}
	for _, message := range req.Messages {
		if message.Role == "user" {
			return message.Content
		}
	}
	t.Fatalf("summary request has no user message: %s", body)
	return ""
}

func writeSummaryReply(w http.ResponseWriter, text, finish string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id":     "chatcmpl-summary",
		"object": "chat.completion",
		"choices": []any{map[string]any{
			"index": 0,
			"message": map[string]any{
				"role":    "assistant",
				"content": text,
			},
			"finish_reason": finish,
		}},
	})
}

// Compaction builds oldest-forward chunks inside the log budget. A backlog
// larger than the allowance is folded in order, and every turn reaches
// exactly one summary request.
func TestCompactionSummarizesOldestChunksWithinBudget(t *testing.T) {
	var mu sync.Mutex
	var prompts []string
	h, queries := setupWithSummarizer(t, handlers.Config{
		CompactAfterTokens: 1000,
		CompactAfterTurns:  100,
	}, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		prompt := summaryUserPrompt(t, body)
		mu.Lock()
		prompts = append(prompts, prompt)
		n := len(prompts)
		mu.Unlock()
		writeSummaryReply(w, fmt.Sprintf("memory %d", n), "stop")
	})
	ctx := context.Background()

	const posts = 30
	for i := 1; i <= posts; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave",
			Body:   fmt.Sprintf("post-%02d %s", i, strings.Repeat("x", 500)),
		}); err != nil {
			t.Fatalf("create post %d: %v", i, err)
		}
	}
	rec := postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"make it pink"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin changeset status = %d", rec.Code)
	}

	mu.Lock()
	gotPrompts := append([]string(nil), prompts...)
	mu.Unlock()
	if len(gotPrompts) < 2 {
		t.Fatalf("summary calls = %d, want the backlog split into chunks", len(gotPrompts))
	}
	idPattern := regexp.MustCompile(`#(\d+) dave:`)
	var ids []int
	for _, prompt := range gotPrompts {
		var chunk []int
		for _, match := range idPattern.FindAllStringSubmatch(prompt, -1) {
			id, _ := strconv.Atoi(match[1])
			chunk = append(chunk, id)
		}
		if len(chunk) == 0 {
			t.Fatalf("a summary request carried no turns:\n%s", prompt)
		}
		ids = append(ids, chunk...)
	}
	want := make([]int, posts)
	for i := range want {
		want[i] = i + 1
	}
	if !reflect.DeepEqual(ids, want) {
		t.Errorf("summarized turn ids = %v, want %v", ids, want)
	}
	summarized, err := queries.GetLatestSummary(ctx)
	if err != nil {
		t.Fatalf("no summary: %v", err)
	}
	if summarized.ThroughTurnID != posts {
		t.Errorf("summary covers through %d, want %d", summarized.ThroughTurnID, posts)
	}
}

// A summary that hits the output cap is thrown away and retried with a
// smaller oldest chunk, so neither the truncated text nor skipped turns are
// stored.
func TestCompactionRetriesATruncatedSummaryWithASmallerChunk(t *testing.T) {
	var mu sync.Mutex
	var prompts []string
	calls := 0
	h, queries := setupWithSummarizer(t, handlers.Config{
		CompactAfterTokens: 10_000_000,
		CompactAfterTurns:  5,
	}, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		prompt := summaryUserPrompt(t, body)
		mu.Lock()
		prompts = append(prompts, prompt)
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			writeSummaryReply(w, "TRUNCATED", "length")
			return
		}
		writeSummaryReply(w, "recovered", "stop")
	})
	ctx := context.Background()

	for i := 1; i <= 6; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave",
			Body:   fmt.Sprintf("post-%02d", i),
		}); err != nil {
			t.Fatalf("create post %d: %v", i, err)
		}
	}
	rec := postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"make it pink"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin changeset status = %d", rec.Code)
	}

	mu.Lock()
	gotPrompts := append([]string(nil), prompts...)
	mu.Unlock()
	if len(gotPrompts) != 2 {
		t.Fatalf("summary calls = %d, want one rejected and one retried", len(gotPrompts))
	}
	for i := 1; i <= 6; i++ {
		if !strings.Contains(gotPrompts[0], fmt.Sprintf("post-%02d", i)) {
			t.Errorf("first request is missing post-%02d", i)
		}
	}
	for i := 1; i <= 3; i++ {
		if !strings.Contains(gotPrompts[1], fmt.Sprintf("post-%02d", i)) {
			t.Errorf("smaller request is missing post-%02d", i)
		}
	}
	if strings.Contains(gotPrompts[1], "post-04") {
		t.Errorf("smaller request still carries post-04:\n%s", gotPrompts[1])
	}
	summary, err := queries.GetLatestSummary(ctx)
	if err != nil {
		t.Fatalf("no summary: %v", err)
	}
	if summary.ThroughTurnID != 3 {
		t.Errorf("summary covers through %d, want 3", summary.ThroughTurnID)
	}
	if summary.Text != "recovered" {
		t.Errorf("summary text = %q, want the retried answer", summary.Text)
	}
}

// A provider context-limit refusal halves the summary chunk just like a
// truncated summary.
func TestCompactionHalvesOnContextLimitError(t *testing.T) {
	var mu sync.Mutex
	var prompts []string
	calls := 0
	h, queries := setupWithSummarizer(t, handlers.Config{
		CompactAfterTokens: 10_000_000,
		CompactAfterTurns:  5,
	}, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		prompt := summaryUserPrompt(t, body)
		mu.Lock()
		prompts = append(prompts, prompt)
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w,
				`{"error":{"message":"This model's maximum context length is 32768 tokens",`+
					`"type":"invalid_request_error","code":"context_length_exceeded"}}`)
			return
		}
		writeSummaryReply(w, "recovered", "stop")
	})
	ctx := context.Background()

	for i := 1; i <= 6; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave",
			Body:   fmt.Sprintf("post-%02d", i),
		}); err != nil {
			t.Fatalf("create post %d: %v", i, err)
		}
	}
	rec := postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"make it pink"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin changeset status = %d", rec.Code)
	}

	mu.Lock()
	gotPrompts := append([]string(nil), prompts...)
	mu.Unlock()
	if len(gotPrompts) != 2 {
		t.Fatalf("summary calls = %d, want one rejected and one retried", len(gotPrompts))
	}
	for i := 1; i <= 3; i++ {
		if !strings.Contains(gotPrompts[1], fmt.Sprintf("post-%02d", i)) {
			t.Errorf("smaller request is missing post-%02d", i)
		}
	}
	if strings.Contains(gotPrompts[1], "post-04") {
		t.Errorf("smaller request still carries post-04:\n%s", gotPrompts[1])
	}
	summary, err := queries.GetLatestSummary(ctx)
	if err != nil {
		t.Fatalf("no summary: %v", err)
	}
	if summary.ThroughTurnID != 3 || summary.Text != "recovered" {
		t.Errorf("summary = through %d %q, want through 3 recovered",
			summary.ThroughTurnID, summary.Text)
	}
}

// A truncated summary retry stops when interactive work is queued behind the
// changeset lock.
func TestCompactionStopsRetryingWhenWorkIsWaiting(t *testing.T) {
	var calls atomic.Int32
	h, queries := setupWithSummarizer(t, handlers.Config{
		CompactAfterTokens: 10_000_000,
		CompactAfterTurns:  5,
	}, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		writeSummaryReply(w, "TRUNCATED", "length")
	})
	ctx := context.Background()
	for i := 1; i <= 6; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave",
			Body:   fmt.Sprintf("post-%02d", i),
		}); err != nil {
			t.Fatalf("create post %d: %v", i, err)
		}
	}
	queued, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
		Author: "kit", Body: "waiting",
	})
	if err != nil {
		t.Fatalf("create queued post: %v", err)
	}
	h.HoldPost(createdPostRow(queued))

	rec := postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"make it pink"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin changeset status = %d", rec.Code)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("summary calls = %d, want the retry stopped after one call", got)
	}
	if summary, err := queries.GetLatestSummary(ctx); err == nil {
		t.Errorf("a truncated summary was stored: %+v", summary)
	}
}

// Retries count against the total summary call budget for one changeset.
func TestCompactionCapsTotalSummaryCalls(t *testing.T) {
	var calls atomic.Int32
	h, queries := setupWithSummarizer(t, handlers.Config{
		CompactAfterTokens: 10_000_000,
		CompactAfterTurns:  1,
	}, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		writeSummaryReply(w, "TRUNCATED", "length")
	})
	ctx := context.Background()
	for i := 1; i <= 1000; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave", Body: fmt.Sprintf("p%d", i),
		}); err != nil {
			t.Fatalf("create post %d: %v", i, err)
		}
	}
	rec := postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"make it pink"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin changeset status = %d", rec.Code)
	}
	if got := calls.Load(); got > 8 {
		t.Errorf("summary calls = %d, want at most 8 total including retries", got)
	}
	if summary, err := queries.GetLatestSummary(ctx); err == nil {
		t.Errorf("a truncated summary was stored: %+v", summary)
	}
}

// changesetUsageSequence rewrites the prompt token count of successive
// changeset requests; summary requests pass through untouched.
func changesetUsageSequence(factors ...int64) func(http.Handler) http.Handler {
	var calls atomic.Int32
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			var req map[string]json.RawMessage
			_ = json.Unmarshal(body, &req)
			if _, ok := req["tools"]; !ok {
				next.ServeHTTP(w, r)
				return
			}
			rec := httptest.NewRecorder()
			next.ServeHTTP(rec, r)
			i := int(calls.Add(1)) - 1
			factor := factors[len(factors)-1]
			if i < len(factors) {
				factor = factors[i]
			}
			for key, values := range rec.Header() {
				w.Header()[key] = values
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rewritePromptTokens(rec.Body.Bytes(), factor))
		})
	}
}

// Usage reported by a later round must not stand in for the initial request
// when the first round reported none.
func TestCompactionIgnoresUsageFirstReportedByALaterRound(t *testing.T) {
	h, queries := setupWithModel(t, handlers.Config{
		CompactAfterTokens: 20_000,
		CompactAfterTurns:  40,
	}, changesetUsageSequence(0, 100))
	ctx := context.Background()

	for i := 1; i <= 5; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave",
			Body:   fmt.Sprintf("small %d", i),
		}); err != nil {
			t.Fatalf("create post %d: %v", i, err)
		}
	}
	postForm(t, h.CreatePost, "/posts", url.Values{"body": {"mockskill hello"}})
	waitFor(t, "the two-round turn", func() bool {
		turns, err := queries.ListChangesets(ctx, 1)
		return err == nil && len(turns) == 1 && turns[0].Status != "running"
	})
	if summary, err := queries.GetLatestSummary(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("a later round's usage triggered compaction: %+v, %v", summary, err)
	}
}

func writeCompletionChunk(w http.ResponseWriter, chunk map[string]any) {
	data, _ := json.Marshal(chunk)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

// hugePageModel answers a HUGE instruction with one large set_site and done,
// and reports a fixed prompt charge for that initial request.
func hugePageModel() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			var req map[string]json.RawMessage
			_ = json.Unmarshal(body, &req)
			_, hasTools := req["tools"]
			if !hasTools || !strings.Contains(string(body), "HUGE") {
				next.ServeHTTP(w, r)
				return
			}
			css := strings.Repeat("a", 8000)
			siteArgs, _ := json.Marshal(map[string]string{
				"css":  css,
				"html": `<h1>huge</h1>{{posts}}`,
			})
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			base := map[string]any{
				"id":                 "chatcmpl-huge",
				"object":             "chat.completion.chunk",
				"model":              "mock-model",
				"system_fingerprint": "fp-huge",
			}
			names := []any{
				map[string]any{
					"index": 0, "id": "call_site", "type": "function",
					"function": map[string]any{"name": "set_site", "arguments": ""},
				},
				map[string]any{
					"index": 1, "id": "call_done", "type": "function",
					"function": map[string]any{"name": "done", "arguments": ""},
				},
			}
			chunk := map[string]any{
				"choices": []any{map[string]any{
					"index": 0,
					"delta": map[string]any{"role": "assistant", "tool_calls": names},
				}},
			}
			for k, v := range base {
				chunk[k] = v
			}
			writeCompletionChunk(w, chunk)
			args := map[string]any{
				"choices": []any{map[string]any{
					"index": 0,
					"delta": map[string]any{"tool_calls": []any{
						map[string]any{
							"index":    0,
							"function": map[string]any{"arguments": string(siteArgs)},
						},
						map[string]any{
							"index":    1,
							"function": map[string]any{"arguments": `{"reason":"huge page"}`},
						},
					}},
				}},
			}
			for k, v := range base {
				args[k] = v
			}
			writeCompletionChunk(w, args)
			done := map[string]any{
				"choices": []any{map[string]any{
					"index":         0,
					"delta":         map[string]any{},
					"finish_reason": "tool_calls",
				}},
			}
			for k, v := range base {
				done[k] = v
			}
			writeCompletionChunk(w, done)
			usage := map[string]any{
				"choices": []any{},
				"usage": map[string]any{
					"prompt_tokens": 5000, "completion_tokens": 10, "total_tokens": 5010,
				},
			}
			for k, v := range base {
				usage[k] = v
			}
			writeCompletionChunk(w, usage)
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		})
	}
}

// A turn that rewrites the page much larger must compact the old history even
// when the previous request's provider charge was under budget: the next
// request would carry the larger page.
func TestCompactionAccountsForPageGrowth(t *testing.T) {
	h, queries := setupWithModel(t, handlers.Config{
		CompactAfterTokens: 5250,
		CompactAfterTurns:  100,
	}, hugePageModel())
	ctx := context.Background()

	for i := 1; i <= 5; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave",
			Body:   fmt.Sprintf("old %d", i),
		}); err != nil {
			t.Fatalf("create post %d: %v", i, err)
		}
	}
	rec := postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"HUGE page"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin changeset status = %d", rec.Code)
	}
	summary, err := queries.GetLatestSummary(ctx)
	if err != nil {
		t.Fatalf("the larger next page did not trigger compaction: %v", err)
	}
	if summary.ThroughTurnID != 5 {
		t.Errorf("summary covers through %d, want 5", summary.ThroughTurnID)
	}
}
