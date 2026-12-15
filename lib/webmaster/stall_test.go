package webmaster

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
)

// sseChunk writes one chat.completion.chunk event and flushes it.
func sseChunk(w http.ResponseWriter, choice map[string]any, usage map[string]any) {
	chunk := map[string]any{
		"id":                 "chatcmpl-test",
		"object":             "chat.completion.chunk",
		"model":              "backend-a",
		"system_fingerprint": "fp-1",
		"choices":            []any{},
	}
	if choice != nil {
		chunk["choices"] = []any{choice}
	}
	if usage != nil {
		chunk["usage"] = usage
	}
	data, _ := json.Marshal(chunk)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func sseHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
}

// writeEdit streams a call's name, then its arguments in one piece.
func writeEdit(w http.ResponseWriter, name, arguments string) {
	sseChunk(w, map[string]any{"index": 0, "delta": map[string]any{
		"tool_calls": []any{map[string]any{
			"index": 0, "id": "call_1", "type": "function",
			"function": map[string]any{"name": name, "arguments": ""},
		}},
	}}, nil)
	if arguments != "" {
		sseChunk(w, map[string]any{"index": 0, "delta": map[string]any{
			"tool_calls": []any{map[string]any{
				"index": 0, "function": map[string]any{"arguments": arguments},
			}},
		}}, nil)
	}
}

// stallAfterName answers like a gateway that sends a call's name and then
// goes quiet until the client gives up.
func stallAfterName(w http.ResponseWriter, r *http.Request) {
	sseHeaders(w)
	sseChunk(w, map[string]any{"index": 0, "delta": map[string]any{
		"reasoning_content": "thinking about it",
	}}, nil)
	writeEdit(w, "edit", "")
	<-r.Context().Done()
}

// scriptedModel serves request n with handlers[min(n, len-1)] and records
// every request body.
type scriptedModel struct {
	mu       sync.Mutex
	bodies   [][]byte
	handlers []http.HandlerFunc
}

func (s *scriptedModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	n := len(s.bodies)
	s.bodies = append(s.bodies, body)
	s.mu.Unlock()
	h := s.handlers[min(n, len(s.handlers)-1)]
	h(w, r)
}

func (s *scriptedModel) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.bodies)
}

func stallChangesetRunner(srv *httptest.Server, maxRounds int) *ChangesetRunner {
	m := New(
		openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")),
		"m", maxRounds, "",
	)
	m.idle = IdleLimits{
		First: 2 * time.Second,
		Think: 2 * time.Second,
		Call:  500 * time.Millisecond,
	}
	m.stallPause = 0
	return m
}

// A stream that goes quiet after the tool name is cut at the idle limit and
// the same request is sent again.
func TestRunRetriesAStalledRound(t *testing.T) {
	model := &scriptedModel{handlers: []http.HandlerFunc{stallAfterName, realDone}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	m := stallChangesetRunner(srv, 3)

	started := time.Now()
	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if time.Since(started) > 5*time.Second {
		t.Errorf("took %s, the watchdog did not cut the stall", time.Since(started))
	}
	if !res.Done || model.count() != 2 {
		t.Fatalf("done %v, requests %d, want a done on the second request", res.Done, model.count())
	}
	first := res.Rounds[0]
	if !first.Stalled || first.FinishReason != "stalled" {
		t.Errorf("first round = %+v, want it stalled", first)
	}
	if first.Trace == nil || !first.Trace.Stalled || first.Trace.StallPhase != "call" {
		t.Errorf("trace = %+v, want a stall in the call phase", first.Trace)
	}
	if first.Trace.Name == 0 || first.Trace.Model != "backend-a" ||
		first.Trace.Fingerprint != "fp-1" {
		t.Errorf("trace = %+v, want the tool-name time and the backend", first.Trace)
	}
	if string(model.bodies[0]) != string(model.bodies[1]) {
		t.Error("the retry is not the same request")
	}
	if strings.Contains(string(model.bodies[1]), "thinking about it") {
		t.Error("the stalled round's reasoning went back to the provider")
	}
}

// realDone answers one round with a finished done call.
func realDone(w http.ResponseWriter, _ *http.Request) {
	sseHeaders(w)
	writeEdit(w, "done", `{"reason":"kept it"}`)
	sseChunk(w, map[string]any{
		"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls",
	}, nil)
	sseChunk(w, nil, map[string]any{
		"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15,
		"completion_tokens_details": map[string]any{"reasoning_tokens": 2},
	})
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
}

// A model that stalls round after round ends the turn with an error and no
// change to the page.
func TestRunStallStreakEndsTheTurn(t *testing.T) {
	model := &scriptedModel{handlers: []http.HandlerFunc{stallAfterName}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	m := stallChangesetRunner(srv, 10)

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err == nil || !strings.Contains(err.Error(), "failed 3 rounds") {
		t.Fatalf("err = %v, want the stall streak named", err)
	}
	if model.count() != maxStallStreak {
		t.Errorf("requests = %d, want %d", model.count(), maxStallStreak)
	}
	if res.Done || res.Changed {
		t.Errorf("done %v, changed %v, want the page untouched", res.Done, res.Changed)
	}
}

// A stream that closes cleanly with a call but no arguments and no finish
// reason is a broken stream, so it is asked for again.
func TestRunRetriesAStreamWithoutAFinishReason(t *testing.T) {
	early := func(w http.ResponseWriter, _ *http.Request) {
		sseHeaders(w)
		writeEdit(w, "edit", "")
		sseChunk(w, nil, map[string]any{
			"prompt_tokens": 10, "completion_tokens": 1, "total_tokens": 11,
		})
	}
	model := &scriptedModel{handlers: []http.HandlerFunc{early, realDone}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	m := stallChangesetRunner(srv, 3)

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Done || len(res.Rounds) != 2 {
		t.Fatalf("done %v, rounds %d, want a retry that finished", res.Done, len(res.Rounds))
	}
	if got := res.Rounds[0]; !got.Stalled || got.FinishReason != "no finish reason" {
		t.Errorf("first round = %+v", got)
	}
	if got := res.Rounds[0]; got.PromptTokens != 10 || got.CompletionTokens != 1 {
		t.Errorf("discarded round usage = %+v, want the reported 10+1 tokens kept", got)
	}
	if res.Rounds[1].Trace.ReasoningTokens != 2 {
		t.Errorf("reasoning tokens = %d, want 2", res.Rounds[1].Trace.ReasoningTokens)
	}
}

// A complete call whose only fault is a missing finish chunk is kept.
func TestRunKeepsACompleteRoundWithoutAFinishReason(t *testing.T) {
	model := &scriptedModel{
		handlers: []http.HandlerFunc{func(w http.ResponseWriter, _ *http.Request) {
			sseHeaders(w)
			writeEdit(w, "done", `{"reason":"kept it"}`)
		}},
	}
	srv := httptest.NewServer(model)
	defer srv.Close()
	m := stallChangesetRunner(srv, 3)

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil || !res.Done || model.count() != 1 {
		t.Fatalf("err %v, done %v, requests %d, want one kept round", err, res.Done, model.count())
	}
}

// A stream that keeps moving, however slowly, is not a stall.
func TestRunDoesNotCutASlowStream(t *testing.T) {
	slow := func(w http.ResponseWriter, _ *http.Request) {
		sseHeaders(w)
		writeEdit(w, "done", "")
		for _, piece := range []string{
			`{"reas`, `on":"s`, `low `, `but `, `alive`, `"}`, ` `, ` `, ` `, ` `, ` `,
		} {
			time.Sleep(50 * time.Millisecond)
			sseChunk(w, map[string]any{"index": 0, "delta": map[string]any{
				"tool_calls": []any{map[string]any{
					"index": 0, "function": map[string]any{"arguments": piece},
				}},
			}}, nil)
		}
		sseChunk(w, map[string]any{
			"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls",
		}, nil)
	}
	srv := httptest.NewServer(&scriptedModel{handlers: []http.HandlerFunc{slow}})
	defer srv.Close()
	m := stallChangesetRunner(srv, 3)

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil || !res.Done {
		t.Fatalf("err %v, done %v, want the slow round to finish", err, res.Done)
	}
	if res.Rounds[0].Stalled {
		t.Error("a moving stream was marked stalled")
	}
}

// A cancelled turn is a cancel, not a stall: no retry, an error comes back.
func TestRunDoesNotMistakeACancelForAStall(t *testing.T) {
	model := &scriptedModel{handlers: []http.HandlerFunc{stallAfterName}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	m := stallChangesetRunner(srv, 3)
	m.idle = IdleLimits{First: time.Minute, Think: time.Minute, Call: time.Minute}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	_, err := m.Run(ctx, Site{HTML: PostsPlaceholder}, Room{}, Post{Body: "hi"})
	if err == nil || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("err = %v, want a cancel", err)
	}
	if model.count() != 1 {
		t.Errorf("requests = %d, a cancel must not be retried", model.count())
	}
}

// A stalled or resampled round does not use up a work round.
func TestRunStallsDoNotUseWorkRounds(t *testing.T) {
	model := &scriptedModel{handlers: []http.HandlerFunc{stallAfterName, stallAfterName, realDone}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	m := stallChangesetRunner(srv, 1)

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil || !res.Done {
		t.Fatalf("err %v, done %v, want done after two stalls with one work round", err, res.Done)
	}
	if res.DoneRound != 3 {
		t.Errorf("done round = %d, want 3", res.DoneRound)
	}
}

// A call cut off by the output cap is rejected with a message, not resampled.
func TestRunRejectsATruncatedCall(t *testing.T) {
	cut := func(w http.ResponseWriter, _ *http.Request) {
		sseHeaders(w)
		writeEdit(w, "set_site", `{"html":"<main>{{posts}}`)
		sseChunk(w, map[string]any{
			"index": 0, "delta": map[string]any{}, "finish_reason": "length",
		}, nil)
	}
	model := &scriptedModel{handlers: []http.HandlerFunc{cut, realDone}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	m := stallChangesetRunner(srv, 3)

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil || !res.Done {
		t.Fatalf("err %v, done %v", err, res.Done)
	}
	if res.Rounds[0].Resampled {
		t.Error("a truncated call was resampled")
	}
	if !strings.Contains(string(model.bodies[1]), "output cap") {
		t.Error("the next request does not tell the model its call was cut off")
	}
}

// A dropped round's markup never becomes the turn's reason.
func TestRunFallbackReasonSkipsResampledMarkup(t *testing.T) {
	broken := func(w http.ResponseWriter, _ *http.Request) {
		sseHeaders(w)
		sseChunk(w, map[string]any{"index": 0, "delta": map[string]any{
			"content": "<｜DSML｜ leaked",
		}}, nil)
		writeEdit(w, "edit", `{"target":`)
		sseChunk(w, map[string]any{
			"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls",
		}, nil)
	}
	prose := func(w http.ResponseWriter, _ *http.Request) {
		sseHeaders(w)
		sseChunk(w, map[string]any{
			"index": 0, "delta": map[string]any{}, "finish_reason": "stop",
		}, nil)
	}
	srv := httptest.NewServer(&scriptedModel{handlers: []http.HandlerFunc{broken, prose}})
	defer srv.Close()
	m := stallChangesetRunner(srv, 3)

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if strings.Contains(res.Reason, "DSML") {
		t.Errorf("reason = %q carries the dropped round's markup", res.Reason)
	}
}

// The trace holds raw chunks and counts, off the message text.
func TestRunTraceStaysOutOfTheMessages(t *testing.T) {
	srv := httptest.NewServer(&scriptedModel{handlers: []http.HandlerFunc{realDone}})
	defer srv.Close()
	m := stallChangesetRunner(srv, 3)

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	trace := res.Rounds[0].Trace
	if trace == nil || len(trace.Head) != 2 || len(trace.Tail) == 0 || !trace.Finished {
		t.Fatalf("trace = %+v, want raw chunks and a finish", trace)
	}
	if trace.Attempts != 1 || trace.Status != 200 || trace.PromptRunes == 0 {
		t.Errorf("trace = %+v, want attempts, status and prompt size", trace)
	}
	if trace.Events.ToolName != 1 || trace.Events.ToolArgs != 1 || trace.Events.UsageOnly != 1 {
		t.Errorf("events = %+v", trace.Events)
	}
	for _, message := range res.Messages {
		if strings.Contains(message.Content, "chatcmpl-test") ||
			strings.Contains(message.Reasoning, "chatcmpl-test") {
			t.Error("raw chunk text reached a message body")
		}
	}
}

// A stream that closes with no chunk at all is broken and asked for again.
func TestRunRetriesAnEmptyStream(t *testing.T) {
	empty := func(w http.ResponseWriter, _ *http.Request) { sseHeaders(w) }
	model := &scriptedModel{handlers: []http.HandlerFunc{empty, realDone}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	m := stallChangesetRunner(srv, 3)

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil || !res.Done || len(res.Rounds) != 2 || !res.Rounds[0].Stalled {
		t.Fatalf(
			"err %v, done %v, rounds %+v, want a retry after the empty stream",
			err,
			res.Done,
			res.Rounds,
		)
	}
}

// A stall streak counts rounds in a row: a real round in between clears it, so
// two stalls, a real round and two more stalls still finish.
func TestRunStallStreakResetsAfterARealRound(t *testing.T) {
	edit := func(w http.ResponseWriter, _ *http.Request) {
		sseHeaders(w)
		writeEdit(w, "edit", `{"target":"css","old":"","new":"h1{color:red}"}`)
		sseChunk(w, map[string]any{
			"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls",
		}, nil)
	}
	model := &scriptedModel{handlers: []http.HandlerFunc{
		stallAfterName, stallAfterName, edit, stallAfterName, stallAfterName, realDone,
	}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	m := stallChangesetRunner(srv, 5)

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil || !res.Done {
		t.Fatalf("err %v, done %v, want the turn to finish", err, res.Done)
	}
	if !strings.Contains(res.Site.CSS, "h1{color:red}") {
		t.Errorf("css = %q, want the real round's edit", res.Site.CSS)
	}
}

// A cancel that lands during the pause before a retry ends the turn at once.
func TestRunCancelDuringTheRetryPause(t *testing.T) {
	model := &scriptedModel{handlers: []http.HandlerFunc{stallAfterName}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	m := stallChangesetRunner(srv, 3)
	m.stallPause = 30 * time.Second

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(1200 * time.Millisecond)
		cancel()
	}()
	started := time.Now()
	_, err := m.Run(ctx, Site{HTML: PostsPlaceholder}, Room{}, Post{Body: "hi"})
	if err == nil || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("err = %v, want a cancel", err)
	}
	if time.Since(started) > 5*time.Second || model.count() != 1 {
		t.Errorf(
			"took %s with %d requests, want the pause cut short",
			time.Since(started),
			model.count(),
		)
	}
}

// A zero limit turns a phase's check off, even after an earlier phase armed it.
func TestWatchdogZeroLimitDisarms(t *testing.T) {
	fired := make(chan struct{}, 1)
	dog := newWatchdog(func() { fired <- struct{}{} })
	defer dog.stop()
	dog.reset(50 * time.Millisecond)
	dog.reset(0)
	select {
	case <-fired:
		t.Fatal("the watchdog fired after a zero limit")
	case <-time.After(200 * time.Millisecond):
	}
}

// Tool calls are assembled by provider index and dispatched in ascending index
// order, even when the stream sends them interleaved and out of order.
func TestRunDispatchesInterleavedToolCallsByIndex(t *testing.T) {
	first := func(w http.ResponseWriter, _ *http.Request) {
		sseHeaders(w)
		call := func(fields map[string]any) {
			sseChunk(w, map[string]any{
				"index": 0,
				"delta": map[string]any{"tool_calls": []any{fields}},
			}, nil)
		}
		call(map[string]any{
			"index": 1, "id": "b", "type": "function",
			"function": map[string]any{"name": "edit", "arguments": ""},
		})
		call(map[string]any{
			"index": 0, "id": "a", "type": "function",
			"function": map[string]any{"name": "edit", "arguments": ""},
		})
		call(map[string]any{
			"index": 1, "function": map[string]any{
				"arguments": `{"target":"html","old":"one",`,
			},
		})
		call(map[string]any{
			"index": 0, "function": map[string]any{
				"arguments": `{"target":"html","old":"one",`,
			},
		})
		call(map[string]any{
			"index": 1, "function": map[string]any{"arguments": `"new":"two"}`},
		})
		call(map[string]any{
			"index": 0, "function": map[string]any{"arguments": `"new":"three"}`},
		})
		sseChunk(w, map[string]any{
			"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls",
		}, nil)
		sseChunk(w, nil, map[string]any{
			"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15,
		})
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}
	model := &scriptedModel{handlers: []http.HandlerFunc{first, realDone}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	m := stallChangesetRunner(srv, 4)

	res, err := m.Run(
		context.Background(),
		Site{HTML: "<h1>one</h1>" + PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil || !res.Done {
		t.Fatalf("err %v, done %v", err, res.Done)
	}
	want := "<h1>three</h1>" + PostsPlaceholder
	if res.Site.HTML != want {
		t.Errorf("html = %q, want index 0 dispatched before index 1: %q", res.Site.HTML, want)
	}
	calls := res.Messages[2].ToolCalls
	if len(calls) != 2 || calls[0].ID != "a" || calls[1].ID != "b" {
		t.Fatalf("calls = %+v, want a before b", calls)
	}
	if calls[0].Result != "ok" || !strings.HasPrefix(calls[1].Result, "rejected:") {
		t.Errorf("results = %q, %q", calls[0].Result, calls[1].Result)
	}
}

// Duplicate provider IDs are normalized to unique IDs shared by the assistant
// call and its tool result.
func TestRunNormalizesDuplicateToolCallIDs(t *testing.T) {
	first := func(w http.ResponseWriter, _ *http.Request) {
		sseHeaders(w)
		call := func(tc map[string]any) {
			sseChunk(w, map[string]any{
				"index": 0,
				"delta": map[string]any{"tool_calls": []any{tc}},
			}, nil)
		}
		call(map[string]any{
			"index": 0, "id": "dup", "type": "function",
			"function": map[string]any{
				"name": "edit", "arguments": `{"target":"html","old":"one","new":"two"}`,
			},
		})
		call(map[string]any{
			"index": 1, "id": "dup", "type": "function",
			"function": map[string]any{
				"name": "edit", "arguments": `{"target":"html","old":"two","new":"three"}`,
			},
		})
		sseChunk(w, map[string]any{
			"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls",
		}, nil)
	}
	model := &scriptedModel{handlers: []http.HandlerFunc{first, realDone}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	m := stallChangesetRunner(srv, 4)

	res, err := m.Run(
		context.Background(),
		Site{HTML: "<h1>one</h1>" + PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil || !res.Done {
		t.Fatalf("err %v, done %v", err, res.Done)
	}
	if res.Site.HTML != "<h1>three</h1>"+PostsPlaceholder {
		t.Errorf("html = %q", res.Site.HTML)
	}
	ids := map[string]bool{}
	for _, call := range res.Messages[2].ToolCalls {
		if call.ID == "" || ids[call.ID] {
			t.Errorf("tool call id %q is missing or duplicated", call.ID)
		}
		ids[call.ID] = true
	}
	var req struct {
		Messages []struct {
			Role       string `json:"role"`
			ToolCallID string `json:"tool_call_id"`
			ToolCalls  []struct {
				ID string `json:"id"`
			} `json:"tool_calls"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(model.bodies[1], &req); err != nil {
		t.Fatalf("decode retry request: %v", err)
	}
	var assistantIDs, resultIDs []string
	for _, message := range req.Messages {
		if message.Role == "assistant" {
			for _, call := range message.ToolCalls {
				assistantIDs = append(assistantIDs, call.ID)
			}
		}
		if message.Role == "tool" {
			resultIDs = append(resultIDs, message.ToolCallID)
		}
	}
	if len(assistantIDs) != 2 || len(resultIDs) != 2 ||
		assistantIDs[0] == assistantIDs[1] ||
		assistantIDs[0] != resultIDs[0] || assistantIDs[1] != resultIDs[1] {
		t.Errorf("assistant ids %v, result ids %v, want two matching unique ids",
			assistantIDs, resultIDs)
	}
}

// A provider that omits tool call indices still gets separate calls instead of
// collapsing them into index zero.
func TestRunKeepsCallsWhenTheProviderOmitsIndices(t *testing.T) {
	first := func(w http.ResponseWriter, _ *http.Request) {
		sseHeaders(w)
		call := func(id, arguments string) {
			sseChunk(w, map[string]any{
				"index": 0,
				"delta": map[string]any{"tool_calls": []any{map[string]any{
					"id": id, "type": "function",
					"function": map[string]any{"name": "edit", "arguments": arguments},
				}}},
			}, nil)
		}
		call("a", `{"target":"css","old":"","new":"a{}"}`)
		call("b", `{"target":"css","old":"","new":"b{}"}`)
		sseChunk(w, map[string]any{
			"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls",
		}, nil)
	}
	model := &scriptedModel{handlers: []http.HandlerFunc{first, realDone}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	m := stallChangesetRunner(srv, 4)

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil || !res.Done {
		t.Fatalf("err %v, done %v", err, res.Done)
	}
	if res.Site.CSS != "a{}\nb{}" {
		t.Errorf("css = %q, want both calls applied in order", res.Site.CSS)
	}
}

// A provider that omits tool call indices and streams the name in chunks
// still gets one call with the assembled name.
func TestRunAssemblesChunkedToolNameWhenTheProviderOmitsIndex(t *testing.T) {
	first := func(w http.ResponseWriter, _ *http.Request) {
		sseHeaders(w)
		call := func(tc map[string]any) {
			sseChunk(w, map[string]any{
				"index": 0,
				"delta": map[string]any{"tool_calls": []any{tc}},
			}, nil)
		}
		call(map[string]any{
			"id": "a", "type": "function",
			"function": map[string]any{"name": "set_", "arguments": ""},
		})
		call(map[string]any{
			"function": map[string]any{"name": "site", "arguments": ""},
		})
		call(map[string]any{
			"function": map[string]any{
				"arguments": `{"html":"<h1>hi</h1>` + PostsPlaceholder + `"}`,
			},
		})
		sseChunk(w, map[string]any{
			"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls",
		}, nil)
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}
	model := &scriptedModel{handlers: []http.HandlerFunc{first, realDone}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	m := stallChangesetRunner(srv, 4)

	res, err := m.Run(
		context.Background(),
		Site{HTML: "<h1>one</h1>" + PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil || !res.Done {
		t.Fatalf("err %v, done %v", err, res.Done)
	}
	calls := res.Messages[2].ToolCalls
	if len(calls) != 1 || calls[0].Name != "set_site" || calls[0].ID != "a" ||
		calls[0].Result != "ok" {
		t.Fatalf("calls = %+v, want one set_site call with id a", calls)
	}
	if res.Site.HTML != "<h1>hi</h1>"+PostsPlaceholder {
		t.Errorf("html = %q", res.Site.HTML)
	}
}

// A provider that sends the call ID after the first index-less delta still
// attaches it to the same call.
func TestRunAttachesLateToolCallIDWhenTheProviderOmitsIndex(t *testing.T) {
	first := func(w http.ResponseWriter, _ *http.Request) {
		sseHeaders(w)
		call := func(tc map[string]any) {
			sseChunk(w, map[string]any{
				"index": 0,
				"delta": map[string]any{"tool_calls": []any{tc}},
			}, nil)
		}
		call(map[string]any{
			"type": "function",
			"function": map[string]any{
				"name": "set_site", "arguments": `{"html":"<h1>hi</h1>`,
			},
		})
		call(map[string]any{
			"id": "a", "type": "function",
			"function": map[string]any{"arguments": PostsPlaceholder + `"}`},
		})
		sseChunk(w, map[string]any{
			"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls",
		}, nil)
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}
	model := &scriptedModel{handlers: []http.HandlerFunc{first, realDone}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	m := stallChangesetRunner(srv, 4)

	res, err := m.Run(
		context.Background(),
		Site{HTML: "<h1>one</h1>" + PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil || !res.Done {
		t.Fatalf("err %v, done %v", err, res.Done)
	}
	calls := res.Messages[2].ToolCalls
	if len(calls) != 1 || calls[0].Name != "set_site" || calls[0].ID != "a" ||
		calls[0].Result != "ok" {
		t.Fatalf("calls = %+v, want one set_site call with id a", calls)
	}
	if res.Site.HTML != "<h1>hi</h1>"+PostsPlaceholder {
		t.Errorf("html = %q", res.Site.HTML)
	}
}

// Reusing one provider index for a different call is a protocol error.
func TestRunRejectsIncompatibleToolCallIndexReuse(t *testing.T) {
	first := func(w http.ResponseWriter, _ *http.Request) {
		sseHeaders(w)
		call := func(id string) {
			sseChunk(w, map[string]any{
				"index": 0,
				"delta": map[string]any{"tool_calls": []any{map[string]any{
					"index": 0, "id": id, "type": "function",
					"function": map[string]any{
						"name": "edit", "arguments": `{"target":"css","old":"","new":"a{}"}`,
					},
				}}},
			}, nil)
		}
		call("a")
		call("b")
		sseChunk(w, map[string]any{
			"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls",
		}, nil)
	}
	model := &scriptedModel{handlers: []http.HandlerFunc{first, realDone}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	m := stallChangesetRunner(srv, 4)

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err == nil || !strings.Contains(err.Error(), "reused tool call index") {
		t.Fatalf("err = %v, want incompatible index reuse", err)
	}
	if model.count() != 1 || res.Changed {
		t.Errorf("requests %d, changed %v, want one failed request", model.count(), res.Changed)
	}
}

// Empty tool deltas are keepalive noise and must not rearm the stall watchdog.
func TestRunEmptyToolDeltasDoNotRearmTheWatchdog(t *testing.T) {
	emptyDeltas := func(w http.ResponseWriter, r *http.Request) {
		sseHeaders(w)
		sseChunk(w, map[string]any{"index": 0, "delta": map[string]any{
			"tool_calls": []any{map[string]any{
				"index": 0, "id": "c1", "type": "function",
				"function": map[string]any{"name": "edit", "arguments": ""},
			}},
		}}, nil)
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for range 40 {
			select {
			case <-r.Context().Done():
				return
			case <-ticker.C:
				sseChunk(w, map[string]any{"index": 0, "delta": map[string]any{
					"tool_calls": []any{map[string]any{"index": 0}},
				}}, nil)
			}
		}
		sseChunk(w, map[string]any{
			"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls",
		}, nil)
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}
	model := &scriptedModel{handlers: []http.HandlerFunc{emptyDeltas, realDone}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	m := stallChangesetRunner(srv, 3)
	m.idle = IdleLimits{
		First: 2 * time.Second,
		Think: 2 * time.Second,
		Call:  200 * time.Millisecond,
	}
	started := time.Now()
	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil || !res.Done || model.count() != 2 {
		t.Fatalf("err %v, done %v, requests %d", err, res.Done, model.count())
	}
	if !res.Rounds[0].Stalled {
		t.Error("the quiet round with empty tool deltas was not marked stalled")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Errorf("took %s, the empty deltas kept resetting the watchdog", elapsed)
	}
}

// A 200 SSE response with an in-band provider error or malformed event JSON is
// permanent: it fails on the first request instead of being retried as a
// transport drop.
func TestRunDoesNotRetryPermanentStreamErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload string
		want    string
	}{
		{
			name:    "provider error event",
			payload: `data: {"error":{"message":"provider says no","type":"invalid_request_error"}}` + "\n\n",
			want:    "provider says no",
		},
		{
			name:    "malformed event json",
			payload: `data: {"id":"chatcmpl-test",` + "\n\n",
			want:    "unexpected end of JSON input",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fail := func(w http.ResponseWriter, _ *http.Request) {
				sseHeaders(w)
				_, _ = io.WriteString(w, tc.payload)
			}
			model := &scriptedModel{handlers: []http.HandlerFunc{fail, realDone}}
			srv := httptest.NewServer(model)
			defer srv.Close()
			m := stallChangesetRunner(srv, 3)

			res, err := m.Run(
				context.Background(),
				Site{HTML: PostsPlaceholder},
				Room{},
				Post{Body: "hi"},
			)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if model.count() != 1 {
				t.Errorf("requests = %d, want the permanent error surfaced at once", model.count())
			}
			if res.Changed {
				t.Error("a failed permanent error changed the page")
			}
		})
	}
}

// A stream cut by a transport error mid-response is retried through the bounded
// stall path instead of failing the turn at once.
func TestRunRetriesATransportFailureMidstream(t *testing.T) {
	abort := func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = fmt.Fprint(buf, "HTTP/1.1 200 OK\r\n"+
			"Content-Type: text/event-stream\r\nContent-Length: 10000\r\n\r\n")
		_, _ = fmt.Fprint(buf,
			`data: {"id":"x","object":"chat.completion.chunk","model":"m",`+
				`"choices":[{"index":0,"delta":{"content":"partial"}}]}`+"\n\n")
		_ = buf.Flush()
	}
	model := &scriptedModel{handlers: []http.HandlerFunc{abort, realDone}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	m := stallChangesetRunner(srv, 3)

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil || !res.Done || model.count() != 2 {
		t.Fatalf("err %v, done %v, requests %d, want a retry after the transport cut",
			err, res.Done, model.count())
	}
	first := res.Rounds[0]
	if !first.Stalled || first.Trace == nil || first.Trace.StallPhase != "transport" {
		t.Errorf("first round = %+v, want a transport stall", first)
	}
	if strings.Contains(res.Messages[2].Content, "partial") &&
		len(res.Messages[2].ToolCalls) == 0 {
		t.Errorf("partial transport text reached the transcript: %+v", res.Messages[2])
	}
	if string(model.bodies[0]) != string(model.bodies[1]) {
		t.Error("the retry is not the same request")
	}
}
