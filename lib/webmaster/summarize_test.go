package webmaster

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
)

func TestRenderLogOldestStopsBeforeTheBudget(t *testing.T) {
	log := []Turn{
		{ID: 1, Kind: TurnPost, Author: "dave", Body: "one"},
		{ID: 2, Kind: TurnPost, Author: "kit", Body: "two"},
		{ID: 3, Kind: TurnPost, Author: "dave", Body: strings.Repeat("x", 40)},
	}
	firstTwo := "#1 dave: one\n#2 kit: two"
	budget := len([]rune(firstTwo)) + 2 + 1
	text, included := RenderLogOldest(log, nil, budget)
	if included != 2 || text != firstTwo {
		t.Fatalf("RenderLogOldest = %d, %q; want 2, %q", included, text, firstTwo)
	}
	if got := RenderLog(log[:included], nil, budget); got != text {
		t.Errorf("RenderLog on the chunk = %q, want all of %q", got, text)
	}
	if text, included := RenderLogOldest(log, nil, 4); included != 0 || text != "" {
		t.Errorf("a budget smaller than the first line = %d, %q; want 0, empty",
			included, text)
	}
}

func TestRenderLogOldestConsumesSilentTurns(t *testing.T) {
	log := []Turn{
		{ID: 1, Kind: TurnPost, Author: "dave", Body: "one"},
		{ID: 2, Kind: "unknown"},
		{ID: 3, Kind: TurnPost, Author: "kit", Body: "three"},
	}
	text, included := RenderLogOldest(log, nil, len([]rune("#1 dave: one"))+1)
	if included != 2 || text != "#1 dave: one" {
		t.Fatalf("RenderLogOldest = %d, %q; want 2 and the first line", included, text)
	}
}

func summarizerFor(t *testing.T, finish, content string) *ChangesetRunner {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":     "chatcmpl-summary",
			"object": "chat.completion",
			"choices": []any{map[string]any{
				"index": 0,
				"message": map[string]any{
					"role":    "assistant",
					"content": content,
				},
				"finish_reason": finish,
			}},
		})
	}))
	t.Cleanup(srv.Close)
	client := openai.NewClient(
		option.WithBaseURL(srv.URL),
		option.WithAPIKey("test"),
	)
	return New(client, "mock-model", 1, "")
}

// A summary cut off by the output cap is rejected so the caller retries with
// a smaller chunk instead of storing half a memory.
func TestSummarizeRejectsATruncatedCompletion(t *testing.T) {
	runner := summarizerFor(t, "length", "half a thought")
	_, err := runner.Summarize(
		context.Background(),
		"",
		[]Turn{{ID: 1, Kind: TurnPost, Author: "dave", Body: "hi"}},
		DefaultLimits(),
		TurnModel{},
	)
	if !errors.Is(err, ErrSummaryTruncated) {
		t.Fatalf("Summarize error = %v, want ErrSummaryTruncated", err)
	}
}

// A summary request whose prompt plus output cap cannot fit the configured
// context window is rejected before any network call.
func TestSummarizeRejectsARequestOverTheContextWindow(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-summary", "object": "chat.completion",
			"choices": []any{map[string]any{
				"index": 0,
				"message": map[string]any{
					"role": "assistant", "content": "too late",
				},
				"finish_reason": "stop",
			}},
		})
	}))
	defer srv.Close()
	runner := New(openai.NewClient(
		option.WithBaseURL(srv.URL), option.WithAPIKey("test"),
	), "mock-model", 1, "")
	runner.contextTokens = 2500

	_, err := runner.Summarize(
		context.Background(),
		strings.Repeat("previous memory ", 300),
		[]Turn{{
			ID: 1, Kind: TurnPost, Author: "dave",
			Body: "hi",
		}},
		DefaultLimits(),
		TurnModel{},
	)
	if !errors.Is(err, ErrSummaryTruncated) {
		t.Fatalf("Summarize error = %v, want ErrSummaryTruncated", err)
	}
	if calls != 0 {
		t.Errorf("summary requests = %d, want the local check to stop before sending", calls)
	}
}

// A provider context-limit refusal asks compaction to retry a smaller chunk.
func TestSummarizeMapsContextLimitErrorToTruncated(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w,
			`{"error":{"message":"maximum context length is 32768 tokens",`+
				`"type":"invalid_request_error","code":"context_length_exceeded"}}`)
	}))
	defer srv.Close()
	runner := New(openai.NewClient(
		option.WithBaseURL(srv.URL), option.WithAPIKey("test"),
	), "mock-model", 1, "")
	_, err := runner.Summarize(
		context.Background(), "", []Turn{{ID: 1, Kind: TurnPost, Body: "hi"}},
		DefaultLimits(), TurnModel{},
	)
	if !errors.Is(err, ErrSummaryTruncated) {
		t.Fatalf("Summarize error = %v, want ErrSummaryTruncated", err)
	}
}

func TestSummarizeAcceptsAStoppedCompletion(t *testing.T) {
	runner := summarizerFor(t, "stop", "a complete memory")
	got, err := runner.Summarize(
		context.Background(),
		"",
		[]Turn{{ID: 1, Kind: TurnPost, Author: "dave", Body: "hi"}},
		DefaultLimits(),
		TurnModel{},
	)
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	if got != "a complete memory" {
		t.Errorf("summary = %q", got)
	}
}

// A provider that rejects max_tokens gets the summary resent with
// max_completion_tokens, and the runner remembers it for later summaries.
func TestSummarizeFallsBackToMaxCompletionTokens(t *testing.T) {
	oldParam := configuredOutputTokenParam
	t.Cleanup(func() { configuredOutputTokenParam = oldParam })
	configuredOutputTokenParam = outputTokenParamMaxTokens

	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(data, &body)
		bodies = append(bodies, body)
		if _, ok := body["max_tokens"]; ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w,
				`{"error":{"message":"Unsupported parameter: 'max_tokens' `+
					`is not supported with this model. Use 'max_completion_tokens' instead.",`+
					`"type":"invalid_request_error","param":"max_tokens",`+
					`"code":"unsupported_parameter"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":     "chatcmpl-summary",
			"object": "chat.completion",
			"choices": []any{map[string]any{
				"index": 0,
				"message": map[string]any{
					"role":    "assistant",
					"content": "a complete memory",
				},
				"finish_reason": "stop",
			}},
		})
	}))
	t.Cleanup(srv.Close)
	client := openai.NewClient(
		option.WithBaseURL(srv.URL),
		option.WithAPIKey("test"),
	)
	runner := New(client, "mock-model", 1, "")
	turns := []Turn{{ID: 1, Kind: TurnPost, Author: "dave", Body: "hi"}}
	if _, err := runner.Summarize(
		context.Background(), "", turns, DefaultLimits(), TurnModel{},
	); err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	if len(bodies) != 2 {
		t.Fatalf("summary requests = %d, want rejected + retry", len(bodies))
	}
	if _, ok := bodies[0]["max_tokens"]; !ok {
		t.Error("first summary did not start with max_tokens")
	}
	if _, ok := bodies[1]["max_completion_tokens"]; !ok {
		t.Errorf("retry lacks max_completion_tokens: %v", bodies[1])
	}
	if _, ok := bodies[1]["max_tokens"]; ok {
		t.Errorf("retry still carries max_tokens: %v", bodies[1])
	}
	if _, err := runner.Summarize(
		context.Background(), "", turns, DefaultLimits(), TurnModel{},
	); err != nil {
		t.Fatalf("second Summarize: %v", err)
	}
	if len(bodies) != 3 {
		t.Fatalf("summary requests after second call = %d, want 3", len(bodies))
	}
	if _, ok := bodies[2]["max_completion_tokens"]; !ok {
		t.Errorf("second summary did not remember max_completion_tokens: %v", bodies[2])
	}
	if _, ok := bodies[2]["max_tokens"]; ok {
		t.Errorf("second summary still carries max_tokens: %v", bodies[2])
	}
}

// Summaries use the same sampling options as changeset requests, omitting the
// fields when they are disabled.
func TestSummarizeSendsConfiguredSamplingOptions(t *testing.T) {
	oldTemp, oldTopP, oldSeed := configuredTemperature, configuredTopP, configuredSeed
	t.Cleanup(func() {
		configuredTemperature = oldTemp
		configuredTopP = oldTopP
		configuredSeed = oldSeed
	})

	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		body = nil
		_ = json.Unmarshal(data, &body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":     "chatcmpl-summary",
			"object": "chat.completion",
			"choices": []any{map[string]any{
				"index": 0,
				"message": map[string]any{
					"role":    "assistant",
					"content": "a complete memory",
				},
				"finish_reason": "stop",
			}},
		})
	}))
	t.Cleanup(srv.Close)
	client := openai.NewClient(
		option.WithBaseURL(srv.URL),
		option.WithAPIKey("test"),
	)
	turns := []Turn{{ID: 1, Kind: TurnPost, Author: "dave", Body: "hi"}}

	temperature := 0.2
	topP := 0.9
	seed := int64(7)
	configuredTemperature = &temperature
	configuredTopP = &topP
	configuredSeed = &seed
	runner := New(client, "mock-model", 1, "")
	if _, err := runner.Summarize(
		context.Background(), "", turns, DefaultLimits(), TurnModel{},
	); err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	if body["temperature"] != 0.2 || body["top_p"] != 0.9 || body["seed"] != float64(7) {
		t.Errorf("sampling fields = temperature %v, top_p %v, seed %v",
			body["temperature"], body["top_p"], body["seed"])
	}

	configuredTemperature = nil
	configuredTopP = nil
	configuredSeed = nil
	runner = New(client, "mock-model", 1, "")
	if _, err := runner.Summarize(
		context.Background(), "", turns, DefaultLimits(), TurnModel{},
	); err != nil {
		t.Fatalf("Summarize with sampling off: %v", err)
	}
	for _, field := range []string{"temperature", "top_p", "seed"} {
		if _, ok := body[field]; ok {
			t.Errorf("omitted %s was still sent as %v", field, body[field])
		}
	}
}

func TestSummaryPromptKeepsEveryOfferedTurn(t *testing.T) {
	turns := []Turn{
		{ID: 1, Kind: TurnPost, Author: "dave", Body: "one"},
		{ID: 2, Kind: TurnPost, Author: "kit", Body: "two"},
	}
	prompt := summaryPrompt("", turns, DefaultLimits().LogRunes)
	lines := strings.Split(prompt, "\n")
	// PREVIOUS SUMMARY header, "(none yet)", blank, NEW TURNS header, two lines.
	if len(lines) != 6 || !reflect.DeepEqual(lines[4:], []string{
		"#1 dave: one",
		"#2 kit: two",
	}) {
		t.Fatalf("prompt lines = %#v, want both turns", lines)
	}
}
