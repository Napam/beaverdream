package webmaster

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Napam/beaverdream/lib/mockllm"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
)

func testChangesetRunner(t *testing.T) (*ChangesetRunner, func()) {
	t.Helper()
	srv := httptest.NewServer(mockllm.Handler())
	client := openai.NewClient(
		option.WithBaseURL(srv.URL),
		option.WithAPIKey("test"),
	)
	return New(client, "mock-model", 3, ""), srv.Close
}

func TestRunAppliesMockTheme(t *testing.T) {
	m, closeServer := testChangesetRunner(t)
	defer closeServer()

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Author: "dave", Body: "make it look like the matrix"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Changed {
		t.Fatal("expected a change")
	}
	if !strings.Contains(res.Site.CSS, "00ff6a") {
		t.Errorf("css does not carry the matrix palette: %q", res.Site.CSS)
	}
	if !strings.Contains(res.Site.HTML, PostsPlaceholder) {
		t.Errorf("html lost the posts placeholder: %q", res.Site.HTML)
	}
	if res.Reason == "" {
		t.Error("done reason was not recorded")
	}

	// system, user, assistant(edits), assistant(done)
	if len(res.Messages) != 4 {
		t.Fatalf("messages = %d, want 4", len(res.Messages))
	}
	if res.Messages[0].Role != "system" || res.Messages[1].Role != "user" {
		t.Fatalf("unexpected prefix: %q, %q", res.Messages[0].Role, res.Messages[1].Role)
	}
	if len(res.Messages[2].ToolCalls) != 2 {
		t.Fatalf(
			"first round called %d tools, want the css edit and set_site",
			len(res.Messages[2].ToolCalls),
		)
	}
	for _, call := range res.Messages[2].ToolCalls {
		if call.Result != "ok" {
			t.Errorf("tool %s result = %q, want ok", call.Name, call.Result)
		}
	}
}

// editBytes sums the arguments of every call that changed the page, which is
// what the model had to write out.
func editBytes(res Result) int {
	total := 0
	for _, message := range res.Messages {
		for _, call := range message.ToolCalls {
			if call.Name != "done" {
				total += len(call.Arguments)
			}
		}
	}
	return total
}

// The round streams. A watcher hears the prompt first, then the reply growing
// chunk by chunk, then each finished round, and the drafts add up to exactly
// what the turn stores.
func TestRunStreamsTheRound(t *testing.T) {
	m, closeServer := testChangesetRunner(t)
	defer closeServer()
	var drafts []Draft
	var heard []Message
	m.OnDraft = func(d Draft) { drafts = append(drafts, d) }
	m.OnMessage = func(msg Message) { heard = append(heard, msg) }

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Author: "dave", Body: "make it look like the matrix"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(heard) != len(res.Messages) || heard[0].Role != "system" || heard[1].Role != "user" {
		t.Fatalf("heard %d messages, stored %d, want the same and the prompt first",
			len(heard), len(res.Messages))
	}

	var first []Draft
	for _, d := range drafts {
		if d.Round == 1 {
			first = append(first, d)
		}
	}
	if len(first) < 10 {
		t.Fatalf("round 1 sent %d drafts, want it to grow in many small pieces", len(first))
	}
	if first[0].Reasoning == "" || len(first[0].Calls) != 0 {
		t.Errorf("first draft = %+v, want the reasoning before any call", first[0])
	}
	last := first[len(first)-1]
	stored := res.Messages[2]
	if last.Reasoning != stored.Reasoning {
		t.Errorf("drafted reasoning %q, stored %q", last.Reasoning, stored.Reasoning)
	}
	if len(last.Calls) != len(stored.ToolCalls) ||
		last.Calls[0].Arguments != stored.ToolCalls[0].Arguments {
		t.Errorf("drafted calls %+v do not add up to the stored calls", last.Calls)
	}
	for i := 1; i < len(first); i++ {
		if len(first[i].Calls) > 0 && len(first[i-1].Calls) > 0 &&
			!strings.HasPrefix(first[i].Calls[0].Arguments, first[i-1].Calls[0].Arguments) {
			t.Fatal("a draft rewrote arguments an earlier draft had shown")
		}
	}
	if res.Rounds[0].PromptTokens == 0 || res.Rounds[0].FirstToken <= 0 {
		t.Errorf("round stats = %+v, want usage and a first token time", res.Rounds[0])
	}
}

// A provider that sends reasoning_content, even null, gets it back beside the
// tool call. DeepSeek's thinking mode rejects the next request without it.
func TestRunEchoesStreamedReasoning(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(body))
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		chunk := func(delta string) {
			_, _ = io.WriteString(
				w,
				`data: {"id":"x","object":"chat.completion.chunk","model":"m",`+
					`"choices":[{"index":0,"delta":`+delta+`}]}`+"\n\n",
			)
			flusher.Flush()
		}
		finish := func() {
			_, _ = io.WriteString(
				w,
				`data: {"id":"x","object":"chat.completion.chunk","model":"m",`+
					`"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`+"\n\n",
			)
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			flusher.Flush()
		}
		if len(bodies) == 1 {
			chunk(`{"role":"assistant","reasoning_content":null}`)
			chunk(`{"tool_calls":[{"index":0,"id":"c1","type":"function",` +
				`"function":{"name":"edit","arguments":"{\"target\":\"css\",\"old\":\"\",` +
				`\"new\":\"h1{color:red}\"}"}}]}`)
		} else {
			chunk(`{"role":"assistant","reasoning_content":"that is enough"}`)
			chunk(`{"tool_calls":[{"index":0,"id":"c2","type":"function",` +
				`"function":{"name":"done","arguments":"{\"reason\":\"kept\"}"}}]}`)
		}
		finish()
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 3, "")

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Author: "dave", Body: "paint it"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Done {
		t.Fatal("the done round did not end the turn")
	}
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want 2", len(bodies))
	}
	if !strings.Contains(bodies[1], `"reasoning_content"`) {
		t.Error("the next request dropped reasoning_content that arrived as null")
	}
}

// A small change is a small answer: the edit and done in one response, with
// arguments a fraction of a whole rewrite.
func TestRunAppliesASmallEditInOneRound(t *testing.T) {
	m, closeServer := testChangesetRunner(t)
	defer closeServer()
	rounds := 0
	m.OnRoundDone = func(RoundStats) { rounds++ }

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Author: "dave", Body: "mockedit the heading red"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Changed || !res.Done || !strings.HasPrefix(res.Changes, "stylesheet") {
		t.Fatalf("changed %v, done %v, changes %q", res.Changed, res.Done, res.Changes)
	}
	if res.Site.CSS != "h1{color:#c00}" {
		t.Errorf("css = %q", res.Site.CSS)
	}
	if rounds != 1 {
		t.Errorf("rounds = %d, want 1", rounds)
	}

	theme, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Author: "dave", Body: "make it look like the matrix"},
	)
	if err != nil {
		t.Fatalf("Run theme: %v", err)
	}
	small, whole := editBytes(res), editBytes(theme)
	if small > 200 || small*4 > whole {
		t.Errorf("edit wrote %d bytes, a whole rewrite %d", small, whole)
	}
}

func TestRunPatchesAValueInPlace(t *testing.T) {
	m, closeServer := testChangesetRunner(t)
	defer closeServer()

	first, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Author: "dave", Body: "hello"},
	)
	if err != nil {
		t.Fatalf("Run default theme: %v", err)
	}
	res, err := m.Run(
		context.Background(),
		first.Site,
		Room{},
		Post{Author: "dave", Body: "mockpatch the accent"},
	)
	if err != nil {
		t.Fatalf("Run patch: %v", err)
	}
	if !strings.HasPrefix(res.Changes, "stylesheet") {
		t.Errorf("changes = %q, want stylesheet", res.Changes)
	}
	if !strings.Contains(res.Site.CSS, mockllm.PatchedAccent) ||
		strings.Contains(res.Site.CSS, "--accent:#9db4ff") {
		t.Errorf("accent was not patched: %q", res.Site.CSS)
	}
	if res.Site.HTML != first.Site.HTML {
		t.Error("a stylesheet edit changed the page")
	}
}

// The room line the model reads next turn says how big the page it wrote got
// and how many calls the editor refused, so a rejected edit is not invisible
// once the turn ends.
func TestRunRecordsTheDeltaAndTheRejectedCalls(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		if requests == 1 {
			writeCompletion(
				w,
				"",
				testCall{
					name:      "edit",
					arguments: `{"target":"css","old":"no such text","new":"x"}`,
				},
				testCall{name: "done", arguments: `{"reason":"tried"}`},
			)
			return
		}
		writeCompletion(w, "",
			testCall{name: "edit", arguments: `{"target":"html","old":"","new":"<p>hi</p>"}`},
			testCall{name: "done", arguments: `{"reason":"added a line"}`},
		)
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 3, "")

	res, err := m.Run(
		context.Background(),
		Site{CSS: "body{margin:0}", HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Changed {
		t.Fatal("the repair round changed nothing")
	}
	delta := len(res.Site.HTML) - len(PostsPlaceholder)
	if !strings.Contains(res.Changes, fmt.Sprintf("html +%d bytes", delta)) {
		t.Errorf("changes = %q, want the html delta of %d bytes", res.Changes, delta)
	}
	if !strings.Contains(res.Changes, "1 rejected") {
		t.Errorf("changes = %q, want the rejected call counted", res.Changes)
	}
	log := RenderLog([]Turn{{
		ID: 2, Kind: TurnChangeset, VersionID: 2, Said: "added a line", Changes: res.Changes,
	}}, nil, DefaultLimits().LogRunes)
	if !strings.Contains(log, "["+res.Changes+"]") {
		t.Errorf("room log = %q, want the change summary", log)
	}
}

// A done next to a rejected edit would end the turn before the model saw the
// rejection. With rounds left, the turn stays open for one fix.
func TestRunDefersDoneAfterARejectedEdit(t *testing.T) {
	m, closeServer := testChangesetRunner(t)
	defer closeServer()
	var rounds []RoundStats
	m.OnRoundDone = func(stats RoundStats) { rounds = append(rounds, stats) }

	res, err := m.Run(
		context.Background(),
		Site{CSS: "body{margin:0}", HTML: PostsPlaceholder},
		Room{},
		Post{Author: "dave", Body: "mockbadedit"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(rounds) != 2 {
		t.Fatalf("rounds = %d, want 2", len(rounds))
	}
	if rounds[0].Rejected != 1 || strings.Join(rounds[0].Tools, ",") != "edit,done" {
		t.Errorf("first round = %+v", rounds[0])
	}
	first := res.Messages[2].ToolCalls
	if !strings.HasPrefix(first[0].Result, "rejected:") {
		t.Errorf("edit result = %q, want a rejection", first[0].Result)
	}
	if first[1].Result != doneDeferred {
		t.Errorf("done result = %q, want it deferred", first[1].Result)
	}
	if !res.Done || res.Changed {
		t.Errorf("done %v, changed %v", res.Done, res.Changed)
	}
}

// A page can look edited while its script no longer parses. The browser then
// refuses the whole block, so done waits once for a repair.
func TestRunDefersDoneAfterABrokenScript(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		if requests == 1 {
			writeCompletion(w, "",
				testCall{
					name:      "edit",
					arguments: `{"target":"html","old":"","new":"<script>let a = ;</script>"}`,
				},
				testCall{name: "done", arguments: `{"reason":"added a script"}`},
			)
			return
		}
		writeToolCall(w, "done", `{"reason":"kept it"}`)
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 3, "")

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Rounds) != 2 {
		t.Fatalf("rounds = %d, want the repair round", len(res.Rounds))
	}
	done := res.Messages[2].ToolCalls[1]
	if !strings.HasPrefix(done.Result, "not finished:") ||
		!strings.Contains(done.Result, "html line") {
		t.Errorf("done result = %q, want the script problem", done.Result)
	}
	if !res.Done || res.Reason != "kept it" {
		t.Fatalf("done %v, reason %q", res.Done, res.Reason)
	}
	// The second done keeps the broken page. The gate is a warning, not a
	// second validation that has to pass.
	if !res.Changed || !strings.Contains(res.Site.HTML, "let a = ;") {
		t.Errorf("the kept page was not written: changed %v, html %q", res.Changed, res.Site.HTML)
	}
}

// On the last round there is nobody left to fix it, so done ends the turn.
func TestRunAcceptsDoneOnTheLastRound(t *testing.T) {
	m, closeServer := testChangesetRunner(t)
	defer closeServer()
	m.maxRounds = 1

	res, err := m.Run(
		context.Background(),
		Site{CSS: "body{margin:0}", HTML: PostsPlaceholder},
		Room{},
		Post{Author: "dave", Body: "mockbadedit"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Done || res.Reason != "a small edit" {
		t.Fatalf("done %v, reason %q", res.Done, res.Reason)
	}
	if got := res.Messages[2].ToolCalls[1].Result; got != "ok" {
		t.Errorf("done result = %q, want ok", got)
	}
}

// scopeLog records the shadow-mode scope findings a run logs. The rule and the
// name are the data the section exists for, so the test reads those, not the
// message text.
type scopeLog struct {
	findings []string
}

func (l *scopeLog) Enabled(context.Context, slog.Level) bool { return true }

func (l *scopeLog) Handle(_ context.Context, record slog.Record) error {
	if record.Level != slog.LevelWarn {
		return nil
	}
	rule, name := "", ""
	record.Attrs(func(attr slog.Attr) bool {
		switch attr.Key {
		case "rule":
			rule = attr.Value.String()
		case "name":
			name = attr.Value.String()
		}
		return true
	})
	if rule != "" {
		l.findings = append(l.findings, rule+"\x00"+name)
	}
	return nil
}

func (l *scopeLog) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *scopeLog) WithGroup(string) slog.Handler      { return l }

func (l *scopeLog) has(rule, name string) bool {
	for _, finding := range l.findings {
		if finding == rule+"\x00"+name {
			return true
		}
	}
	return false
}

// captureScopeLog runs fn with the default logger replaced and returns what it
// logged.
func captureScopeLog(t *testing.T, fn func()) *scopeLog {
	t.Helper()
	log := &scopeLog{}
	previous := slog.Default()
	slog.SetDefault(slog.New(log))
	defer slog.SetDefault(previous)
	fn()
	return log
}

// The last round is the last time the scope check can see the change, and a
// turn that edits and calls done in one round is still a change.
func TestRunLogsScopeFindingsOnTheLastRound(t *testing.T) {
	srv := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, _ *http.Request) {
		writeCompletion(w, "",
			testCall{
				name:      "edit",
				arguments: `{"target":"html","old":"","new":"<script>neverDeclared;</script>"}`,
			},
			testCall{name: "done", arguments: `{"reason":"added a script"}`},
		)
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 1, "")

	var err error
	log := captureScopeLog(t, func() {
		_, err = m.Run(
			context.Background(),
			Site{HTML: PostsPlaceholder},
			Room{},
			Post{Body: "hi"},
		)
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !log.has(scopeNoUndef, "neverDeclared") {
		t.Errorf("logged = %q, want the undeclared read", log.findings)
	}
}

// Dropping a journal key leaves the literal bd.journal call that opens it with
// no row behind it, so a schema-only change is a change the check sees too.
func TestRunLogsAJournalKeyTheSchemaChangeDropped(t *testing.T) {
	srv := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, _ *http.Request) {
		writeCompletion(w, "",
			testCall{name: "set_journal_schema", arguments: `{"keys":[]}`},
			testCall{name: "done", arguments: `{"reason":"dropped the feed"}`},
		)
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 2, "")

	var err error
	log := captureScopeLog(t, func() {
		_, err = m.Run(
			context.Background(),
			Site{
				HTML:          `<script>bd.journal("chat");</script>`,
				JournalSchema: `{"chat":{"max":10}}`,
			},
			Room{},
			Post{Body: "hi"},
		)
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !log.has(scopeJournalKey, "chat") {
		t.Errorf("logged = %q, want the dropped journal key", log.findings)
	}
}

// One rewrite can introduce many findings at once. The log keeps a few and
// counts the rest instead of writing a record for every name.
func TestRunCapsScopeWarningsPerTurn(t *testing.T) {
	var names strings.Builder
	for i := 0; i < scopeLogLimit+10; i++ {
		fmt.Fprintf(&names, "missing%d;", i)
	}
	edit := fmt.Sprintf(
		`{"target":"html","old":"","new":"<script>%s</script>"}`,
		names.String(),
	)
	srv := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, _ *http.Request) {
		writeCompletion(w, "",
			testCall{name: "edit", arguments: edit},
			testCall{name: "done", arguments: `{"reason":"added a script"}`},
		)
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 1, "")

	var err error
	log := captureScopeLog(t, func() {
		_, err = m.Run(
			context.Background(),
			Site{HTML: PostsPlaceholder},
			Room{},
			Post{Body: "hi"},
		)
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	logged := 0
	for _, finding := range log.findings {
		if strings.HasPrefix(finding, scopeNoUndef+"\x00") {
			logged++
		}
	}
	if logged == 0 || logged > scopeLogLimit {
		t.Errorf("logged %d scope findings, want 1 to %d", logged, scopeLogLimit)
	}
}

// A turn that runs out of rounds never calls done, and its page is written
// anyway, so the scope check looks at what the turn ships, not at done.
func TestRunLogsScopeFindingsWhenTheRoundsRunOut(t *testing.T) {
	srv := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, _ *http.Request) {
		writeCompletion(w, "",
			testCall{
				name:      "edit",
				arguments: `{"target":"html","old":"","new":"<script>neverDeclared;</script>"}`,
			},
		)
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 1, "")

	var res Result
	var err error
	log := captureScopeLog(t, func() {
		res, err = m.Run(
			context.Background(),
			Site{HTML: PostsPlaceholder},
			Room{},
			Post{Body: "hi"},
		)
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Done || !res.Changed {
		t.Fatalf("done %v, changed %v, want an unfinished turn that ships", res.Done, res.Changed)
	}
	if !log.has(scopeNoUndef, "neverDeclared") {
		t.Errorf("logged = %q, want the undeclared read", log.findings)
	}
}

// Each assistant message carries the stats of its round, so a stored turn says
// what every completion cost.
func TestRunRecordsRoundStats(t *testing.T) {
	m, closeServer := testChangesetRunner(t)
	defer closeServer()

	res, err := m.Run(
		context.Background(),
		Site{CSS: "body{margin:0}", HTML: PostsPlaceholder},
		Room{},
		Post{Author: "dave", Body: "mockbadedit"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Rounds) != 2 || res.DoneRound != 2 {
		t.Fatalf("rounds %d, done round %d", len(res.Rounds), res.DoneRound)
	}
	first := res.Messages[2].Stats
	if first == nil || first.Round != 1 || first.Rejected != 1 ||
		strings.Join(first.Tools, ",") != "edit,done" {
		t.Fatalf("first round stats = %+v", first)
	}
	if first.Deferred != doneDeferred {
		t.Errorf("deferred = %q, want the done reason", first.Deferred)
	}
	if len(first.Outcomes) != 2 || !strings.HasPrefix(first.Outcomes[0], "edit: rejected:") ||
		!strings.HasPrefix(first.Outcomes[1], "done: not finished:") {
		t.Errorf("outcomes = %q", first.Outcomes)
	}
	if res.Messages[3].Stats == nil || res.Messages[3].Stats.Round != 2 {
		t.Fatalf("second round stats = %+v", res.Messages[3].Stats)
	}

	data, err := json.Marshal(res.Messages)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(data), `"stats":{"round":1,`) {
		t.Errorf("stored messages lack the stats: %s", data)
	}
}

// DeepSeek reports cache hits in its own usage field. It counts when the
// OpenAI field is missing.
func TestRunReadsDeepSeekCacheHits(t *testing.T) {
	srv := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"x","object":"chat.completion","created":0,"model":"m",`+
			`"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant",`+
			`"content":"","tool_calls":[{"id":"c1","type":"function","function":`+
			`{"name":"done","arguments":"{\"reason\":\"hi\"}"}}]}}],`+
			`"usage":{"prompt_tokens":1000,"completion_tokens":10,"total_tokens":1010,`+
			`"prompt_cache_hit_tokens":900,"prompt_cache_miss_tokens":100}}`)
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 3, "")

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Rounds) != 1 || res.Rounds[0].CachedTokens != 900 {
		t.Fatalf("rounds = %+v, want 900 cached tokens", res.Rounds)
	}
}

// Every completion asks for a tool call, so the model cannot end a turn in
// prose.
func TestRunRequiresAToolCall(t *testing.T) {
	var choices []any
	mock := mockllm.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ToolChoice any `json:"tool_choice"`
		}
		_ = json.Unmarshal(body, &req)
		choices = append(choices, req.ToolChoice)
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		mock.ServeHTTP(w, r)
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 3, "")

	if _, err := m.Run(
		context.Background(),
		Site{CSS: "body{margin:0}", HTML: PostsPlaceholder},
		Room{},
		Post{Author: "dave", Body: "mockbadedit"},
	); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(choices) != 2 {
		t.Fatalf("completions = %d, want 2", len(choices))
	}
	for i, choice := range choices {
		if choice != "required" {
			t.Errorf("round %d tool_choice = %v, want required", i+1, choice)
		}
	}
}

// A provider that accepts only tool_choice auto gets the round resent with
// auto after rejecting required, and later rounds stay on auto.
func TestRunFallsBackToAutoToolChoice(t *testing.T) {
	var choices []any
	mock := mockllm.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ToolChoice any `json:"tool_choice"`
		}
		_ = json.Unmarshal(body, &req)
		choices = append(choices, req.ToolChoice)
		if req.ToolChoice == "required" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			bad, _ := json.Marshal(map[string]any{"error": map[string]any{
				"message": "only \"auto\" is supported for tool_choice. \"required\" is not supported",
				"type":    "server_error",
				"code":    "upstream_error",
			}})
			_, _ = w.Write(bad)
			return
		}
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		mock.ServeHTTP(w, r)
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 3, "")

	if _, err := m.Run(
		context.Background(),
		Site{CSS: "body{margin:0}", HTML: PostsPlaceholder},
		Room{},
		Post{Author: "dave", Body: "mocknoop"},
	); err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := []any{"required", "auto"}
	if len(choices) != len(want) {
		t.Fatalf("completions = %v, want %v", choices, want)
	}
	for i, choice := range choices {
		if choice != want[i] {
			t.Errorf("completion %d tool_choice = %v, want %v", i+1, choice, want[i])
		}
	}
}

// A model that answers in words with no tool call ends the turn in one round,
// whatever the budget says. The reason must name that round, not the budget.
func TestRunStopsOnAProseReply(t *testing.T) {
	m, closeServer := testChangesetRunner(t)
	defer closeServer()
	m.maxRounds = 16384

	res, err := m.Run(
		context.Background(),
		Site{CSS: "body{margin:0}", HTML: PostsPlaceholder},
		Room{},
		Post{Author: "dave", Body: "mockprose"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Rounds) != 1 || res.Done {
		t.Fatalf("rounds %d, done %v", len(res.Rounds), res.Done)
	}
	if strings.Contains(res.Reason, "16384") {
		t.Errorf("reason names the budget, not the round: %q", res.Reason)
	}
	if res.Reason != "i would restyle this, but i have nothing in hand." {
		t.Errorf("reason = %q, want the prose", res.Reason)
	}
	if res.Rounds[0].FinishReason != "stop" {
		t.Errorf("finish reason = %q", res.Rounds[0].FinishReason)
	}
}

// A reply that stopped at the output cap never got far enough to call a tool.
// The reason says so instead of blaming the round budget.
func TestRunNamesTheOutputCap(t *testing.T) {
	srv := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"cap","object":"chat.completion","model":"m",` +
			`"choices":[{"index":0,"message":{"role":"assistant","content":""},` +
			`"finish_reason":"length"}],` +
			`"usage":{"prompt_tokens":10,"completion_tokens":8000,"total_tokens":8010}}`))
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 5, "")

	res, err := m.Run(
		context.Background(),
		Site{CSS: "body{margin:0}", HTML: PostsPlaceholder},
		Room{},
		Post{Author: "dave", Body: "hello"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Rounds) != 1 {
		t.Fatalf("rounds = %d, want 1", len(res.Rounds))
	}
	if !strings.Contains(res.Reason, "output cap in round 1") {
		t.Errorf("reason = %q, want the cap named", res.Reason)
	}
}

func TestRunNoopKeepsSite(t *testing.T) {
	m, closeServer := testChangesetRunner(t)
	defer closeServer()

	original := Site{CSS: "body{color:red}", HTML: PostsPlaceholder}
	res, err := m.Run(
		context.Background(),
		original,
		Room{},
		Post{Author: "dave", Body: "mocknoop please"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Changed {
		t.Fatal("expected no change")
	}
	if res.Site.CSS != original.CSS {
		t.Fatalf("site changed: %q", res.Site.CSS)
	}
	if res.Reason == "" {
		t.Fatal("expected a reason for doing nothing")
	}
}

func TestUserPromptCapsHistoryAndNamesTheTrigger(t *testing.T) {
	site := Site{Version: 8, HTML: PostsPlaceholder, ChangesSinceHeal: 7}
	room := Room{Log: []Turn{{
		ID:     1,
		Kind:   TurnPost,
		Author: "long",
		Body:   strings.Repeat("x", 1000),
	}}}
	trigger := Post{ID: 9, Author: "dave", Body: "hello"}

	got := userPrompt(site, room, []Post{trigger})
	if strings.Contains(got, strings.Repeat("x", historyPostLen+1)) {
		t.Error("old post was not shortened")
	}
	if !strings.Contains(got, "WORLD IS PLAIN: no") {
		t.Error("prompt does not say whether the world is plain")
	}
	if !strings.Contains(got, "CHANGES SINCE THE LAST HEAL: 7") {
		t.Error("prompt does not carry the change count")
	}
	if !strings.Contains(got, "NEW POST #9 from dave") {
		t.Error("prompt does not name the trigger post")
	}
}

// The page is the big stable block, so it comes right after the history and
// before the notes and the log, which change every turn.
func TestUserPromptPutsThePageBeforeTheLog(t *testing.T) {
	room := Room{Summary: "old news", Notes: "keep an eye on dave", Log: []Turn{{
		ID: 1, Kind: TurnPost, Author: "kit", Body: "hi",
	}}}
	trigger := Post{ID: 9, Author: "dave", Body: "yo"}
	got, sections := userPromptSections(Site{CSS: "body{}", Plain: true}, room, []Post{trigger})

	order := []string{
		"compacted history",
		"stylesheet",
		"html",
		"shared state",
		"journal",
		"flags",
		"notes",
		"room log",
		"new post",
	}
	at := make(map[string]PromptSection, len(sections))
	for _, section := range sections {
		at[section.Name] = section
	}
	last := -1
	for _, name := range order {
		section, ok := at[name]
		if !ok {
			t.Fatalf("prompt has no %q section: %+v", name, sections)
		}
		if section.Start < last {
			t.Fatalf("section %q starts at %d, out of order: %+v", name, section.Start, sections)
		}
		last = section.Start
	}
	page, notes, log := at["stylesheet"], at["notes"], at["room log"]
	if page.Start >= notes.Start || notes.Start >= log.Start {
		t.Fatalf("page %+v, notes %+v and log %+v are out of order", page, notes, log)
	}
	if last := sections[len(sections)-1]; last.Name != "new post" || last.End != len(got) {
		t.Errorf("last section is %+v, want the new post ending the prompt", last)
	}
}

// The sections tile the prompt with no gap or overlap, and each one starts at
// its own heading, so the admin panel shows exactly what the model read.
func TestUserPromptSectionsTileThePrompt(t *testing.T) {
	room := Room{Summary: "old news", Notes: "keep an eye on dave", Log: []Turn{{
		ID: 1, Kind: TurnPost, Author: "kit", Body: "hi",
	}}}
	site := Site{CSS: "body{}", HTML: "<h1>hi</h1>{{posts}}"}
	prompt, sections := userPromptSections(site, room, []Post{{ID: 9, Author: "dave", Body: "yo"}})

	if prompt != userPrompt(site, room, []Post{{ID: 9, Author: "dave", Body: "yo"}}) {
		t.Fatal("the sectioned prompt differs from the prompt")
	}
	starts := map[string]string{
		"compacted history": "COMPACTED HISTORY:",
		"room log":          "ROOM LOG AFTER THAT",
		"notes":             "YOUR NOTES:",
		"stylesheet":        "CURRENT STYLESHEET:",
		"html":              "CURRENT HTML:\n<h1>hi</h1>{{posts}}",
		"shared state":      "CURRENT SHARED STATE:",
		"journal":           "CURRENT JOURNAL:",
		"flags":             "WORLD IS PLAIN:",
		"new post":          "NEW POST #9 from dave",
	}
	if len(sections) != len(starts) {
		t.Fatalf("got %d sections, want %d: %+v", len(sections), len(starts), sections)
	}
	at := 0
	for _, s := range sections {
		if s.Start != at || s.End < s.Start {
			t.Fatalf("section %q spans %d..%d, want it to start at %d", s.Name, s.Start, s.End, at)
		}
		if !strings.HasPrefix(prompt[s.Start:s.End], starts[s.Name]) {
			t.Errorf("section %q starts with %q", s.Name, prompt[s.Start:min(s.End, s.Start+30)])
		}
		at = s.End
	}
	if at != len(prompt) {
		t.Errorf("sections end at %d, prompt is %d bytes", at, len(prompt))
	}
}

// The play report is the only thing the model learns from the browsers. It
// comes after the new post and its hints, so the cached prefix holds, and its
// sections tile the prompt like every other.
func TestUserPromptReportsPlayOnTheLastVersion(t *testing.T) {
	site := Site{CSS: "body{}", HTML: PostsPlaceholder}
	room := Room{Play: &PlayReport{
		Version:  73,
		Age:      2 * time.Hour,
		Visitors: 7,
		Counters: []PlayCounter{
			{Kind: "load", N: 42},
			{Kind: "journal", Key: "moves", N: 318},
			{Kind: "journal_refused", Key: "moves:slow", N: 12},
			{Kind: "journal", Key: "chat", N: 4},
			{Kind: "state", Key: "cash", N: 9},
			{Kind: "state_refused", Key: "cash:short", N: 2},
			{
				Kind: "alert",
				Key:  "TypeError: cannot read properties of undefined (reading 'x')",
				N:    2,
			},
			{Kind: "alert", Key: "ReferenceError: foo is not defined", N: 1},
		},
	}}
	triggers := []Post{{ID: 9, Author: "dave", Body: "yo"}}

	prompt, sections := userPromptSections(site, room, triggers)
	for _, want := range []string{
		"PLAY ON THIS VERSION (v73, shipped 2h ago)",
		"42 loads, 7 visitors",
		"journal moves 318 ok, 12 refused (slow 12); chat 4 ok",
		"state cash 9 ok, 2 refused (short 2)",
		"alerts 3: TypeError: cannot read properties of undefined (reading 'x') (2), ReferenceError: foo is not defined (1)",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt is missing %q:\n%s", want, prompt)
		}
	}
	if strings.Index(prompt, "PLAY ON THIS VERSION") < strings.Index(prompt, "NEW POST #9") {
		t.Errorf("the play report comes before the new post:\n%s", prompt)
	}
	last := sections[len(sections)-1]
	if last.Name != "play" || last.End != len(prompt) {
		t.Fatalf("last section is %+v, want the play report ending the prompt", last)
	}

	// The sections still tile the prompt byte for byte.
	at := 0
	for _, s := range sections {
		if s.Start != at || s.End < s.Start {
			t.Fatalf("section %q spans %d..%d, want it to start at %d", s.Name, s.Start, s.End, at)
		}
		at = s.End
	}
	if at != len(prompt) {
		t.Errorf("sections end at %d, prompt is %d bytes", at, len(prompt))
	}
}

// A version nobody has used yet adds nothing: no section, no heading.
func TestUserPromptWithoutPlayHasNoPlaySection(t *testing.T) {
	prompt, sections := userPromptSections(
		Site{CSS: "body{}", HTML: PostsPlaceholder},
		Room{},
		[]Post{{ID: 9, Author: "dave", Body: "yo"}},
	)
	if strings.Contains(prompt, "PLAY ON THIS VERSION") {
		t.Errorf("a version with no play got a report:\n%s", prompt)
	}
	for _, s := range sections {
		if s.Name == "play" {
			t.Errorf("a version with no play got a play section: %+v", s)
		}
	}
}

// A notes rewrite must not touch the cacheable prefix: the compacted history
// and the page stay byte for byte the same.
func TestUserPromptKeepsThePagePrefixWhenNotesChange(t *testing.T) {
	room := Room{Summary: "old news", Log: []Turn{
		{ID: 1, Kind: TurnPost, Author: "kit", Body: "hi"},
		{ID: 2, Kind: TurnChangeset, Said: "hello kit", Status: "kept"},
	}}
	trigger := []Post{{ID: 3, Author: "dave", Body: "yo"}}

	room.Notes = "first notes"
	before := userPrompt(Site{CSS: "body{}"}, room, trigger)
	room.Notes = "completely different notes"
	after := userPrompt(Site{CSS: "body{}"}, room, trigger)

	cut := strings.Index(before, "\nYOUR NOTES:")
	if cut < 0 || !strings.HasPrefix(after, before[:cut]) {
		t.Fatalf("notes changed the prefix before them:\n%s\n---\n%s", before, after)
	}
	if !strings.Contains(before[:cut], "CURRENT HTML:") {
		t.Errorf("the page is not inside the stable prefix:\n%s", before[:cut])
	}
}

func TestPageRunesCountsThePageSections(t *testing.T) {
	small := PageRunes(Site{CSS: "x"})
	big := PageRunes(Site{CSS: strings.Repeat("x", 4001)})
	if big-small != 4000 {
		t.Errorf("page runes grew by %d, want 4000", big-small)
	}
}

func TestUserPromptCreditsABurstToEveryone(t *testing.T) {
	got := userPrompt(Site{Version: 9}, Room{}, []Post{
		{ID: 8, Author: "kit", Body: "one"},
		{ID: 9, Author: "dave", Body: "two"},
	})
	// The admin panel tells a batch from one post by this prefix.
	if !strings.Contains(got, "NEW POSTS") {
		t.Errorf("burst is not labeled as several posts: %s", got)
	}
	first, second := strings.Index(got, "#8 kit: one"), strings.Index(got, "#9 dave: two")
	if first < 0 || second < 0 {
		t.Errorf("burst is missing a poster: %s", got)
	}
	if first > second {
		t.Errorf("burst is not oldest first: %s", got)
	}
}

func TestRunReportsModelFailure(t *testing.T) {
	m, closeServer := testChangesetRunner(t)
	defer closeServer()

	if _, err := m.Run(
		context.Background(),
		Site{},
		Room{},
		Post{Body: "mockfail"},
	); err == nil {
		t.Fatal("expected an error")
	}
}

func TestSystemPromptIsStable(t *testing.T) {
	prompt := systemPrompt(Limits{})
	if prompt != systemPrompt(Limits{}) {
		t.Fatal("the system prompt is not a stable string")
	}
	if !strings.Contains(prompt, strings.TrimSpace(BaseCSS)) {
		t.Error("the prompt lacks BaseCSS")
	}
}

// testCall is one tool call a scripted completion makes.
type testCall struct {
	name      string
	arguments string
}

// writeCompletion answers one completion with these calls and, when set, the
// reasoning the provider reports alongside them.
func writeCompletion(w http.ResponseWriter, reasoning string, calls ...testCall) {
	toolCalls := make([]any, len(calls))
	for i, call := range calls {
		toolCalls[i] = map[string]any{
			"id":   fmt.Sprintf("call_%d", i+1),
			"type": "function",
			"function": map[string]any{
				"name":      call.name,
				"arguments": call.arguments,
			},
		}
	}
	message := map[string]any{
		"role":       "assistant",
		"content":    "",
		"tool_calls": toolCalls,
	}
	if reasoning != "" {
		message["reasoning_content"] = reasoning
	}
	reply, _ := json.Marshal(map[string]any{
		"id":      "chatcmpl-test",
		"object":  "chat.completion",
		"created": 0,
		"model":   "m",
		"choices": []any{map[string]any{
			"index":         0,
			"message":       message,
			"finish_reason": "tool_calls",
		}},
		"usage": map[string]any{
			"prompt_tokens":     1,
			"completion_tokens": 1,
			"total_tokens":      2,
		},
	})
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(reply)
}

func writeToolCall(w http.ResponseWriter, name, arguments string) {
	writeCompletion(w, "", testCall{name: name, arguments: arguments})
}

// brokenArguments is the shape a provider returns when it leaks its native
// tool markup into the arguments instead of JSON.
const brokenArguments = `{"target">footer</｜DSML｜: "`

// A round whose calls all failed to parse is sampled again, not replayed: the
// next request looks exactly like the one before it, so the provider's broken
// markup never enters the conversation.
func TestRunResamplesARoundOfBrokenArguments(t *testing.T) {
	var requests [][]byte
	srv := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests = append(requests, body)
		if len(requests) == 1 {
			writeToolCall(w, "edit", brokenArguments)
			return
		}
		writeToolCall(w, "done", `{"reason":"left it alone"}`)
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 3, "")

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(requests) != 2 {
		t.Fatalf("completions = %d, want 2", len(requests))
	}
	var second struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(requests[1], &second); err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if len(second.Messages) != 2 {
		t.Errorf(
			"the resampled request has %d messages, want system and user",
			len(second.Messages),
		)
	}
	if strings.Contains(string(requests[1]), "DSML") {
		t.Error("the next prompt carries the provider's tool markup")
	}
	if !res.Done {
		t.Error("done after the broken round was not accepted")
	}
	// The turn still records what arrived, for the admin, and marks the round
	// as one the model never saw.
	if len(res.Messages) != 4 {
		t.Fatalf("stored messages = %d, want the broken round and the done", len(res.Messages))
	}
	if !res.Rounds[0].Resampled || res.Messages[2].Stats.Resampled != true {
		t.Error("the broken round is not marked as resampled")
	}
	stored := res.Messages[2].ToolCalls[0]
	if stored.Arguments != brokenArguments {
		t.Errorf("stored arguments = %q, want what arrived", stored.Arguments)
	}
	if !strings.Contains(stored.Result, "tool markup") {
		t.Errorf("result = %q, want a markup rejection", stored.Result)
	}
}

// A round with one good call and one broken one keeps the good edit and
// replays the broken call as an empty object, so the model reads the
// rejection without the markup.
func TestRunDropsBrokenArgumentsFromAMixedRound(t *testing.T) {
	var requests [][]byte
	srv := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests = append(requests, body)
		if len(requests) == 1 {
			writeCompletion(
				w,
				"",
				testCall{
					name:      "edit",
					arguments: `{"target":"css","old":"","new":"h1{color:red}"}`,
				},
				testCall{name: "edit", arguments: brokenArguments},
			)
			return
		}
		writeToolCall(w, "done", `{"reason":"touched the css"}`)
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 3, "")

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(requests) != 2 {
		t.Fatalf("completions = %d, want 2", len(requests))
	}
	if strings.Contains(string(requests[1]), "DSML") {
		t.Error("the next prompt carries the provider's tool markup")
	}
	if !strings.Contains(string(requests[1]), `"arguments":"{}"`) {
		t.Error("the broken call was not replayed as an empty object")
	}
	if !res.Changed || !strings.Contains(res.Site.CSS, "color:red") {
		t.Errorf("the good edit was dropped: changed %v, css %q", res.Changed, res.Site.CSS)
	}
	calls := res.Messages[2].ToolCalls
	if len(calls) != 2 || calls[0].Result != "ok" ||
		!strings.Contains(calls[1].Result, "tool markup") {
		t.Errorf("stored calls = %+v", calls)
	}
}

// Valid JSON of the wrong shape is a normal model mistake, not provider
// corruption, so it is named as a schema error and does not count toward the
// broken-arguments cap.
func TestRunNamesASchemaMismatch(t *testing.T) {
	rounds := 0
	srv := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, r *http.Request) {
		rounds++
		if rounds == 1 {
			writeToolCall(w, "edit", `{"target":5}`)
			return
		}
		writeToolCall(w, "done", `{"reason":"nothing to do"}`)
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 3, "")

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := res.Messages[2].ToolCalls[0].Result; !strings.HasPrefix(
		got,
		"rejected: arguments do not match the schema",
	) {
		t.Errorf("result = %q, want a schema mismatch", got)
	}
	if !res.Done || len(res.Rounds) != 2 {
		t.Errorf("done %v after %d rounds, want done in round 2", res.Done, len(res.Rounds))
	}
}

// Tool markup inside otherwise valid JSON is still provider corruption. The
// call is dropped, never applied to the page, and a mixed round must not
// replay it either: the markup would go straight back into the next prompt.
func TestRunDropsToolMarkupFromAMixedRound(t *testing.T) {
	arguments := `{"target":"css","old":"","new":"h1{color:red}` + providerToolMarkup + `"}`
	var requests [][]byte
	rounds := 0
	srv := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests = append(requests, body)
		rounds++
		if rounds == 1 {
			writeCompletion(
				w,
				"",
				testCall{
					name:      "edit",
					arguments: `{"target":"css","old":"","new":"h1{color:blue}"}`,
				},
				testCall{name: "edit", arguments: arguments},
			)
			return
		}
		writeToolCall(w, "done", `{"reason":"dropped the markup"}`)
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 3, "")

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(res.Site.CSS, "color:blue") ||
		strings.Contains(res.Site.CSS, providerToolMarkup) {
		t.Errorf("css = %q, want the good edit and no markup", res.Site.CSS)
	}
	if strings.Contains(string(requests[1]), "DSML") {
		t.Error("the next prompt carries the provider's tool markup")
	}
	if !strings.Contains(string(requests[1]), `"arguments":"{}"`) {
		t.Error("the markup call was not replayed as an empty object")
	}
	if got := res.Messages[2].ToolCalls[1].Result; !strings.Contains(got, "tool markup") {
		t.Errorf("result = %q, want a markup rejection", got)
	}
}

// A provider that answers with broken arguments round after round gets a few
// resamples, not the whole round budget.
func TestRunStopsWhenBrokenArgumentsKeepComing(t *testing.T) {
	srv := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, r *http.Request) {
		writeToolCall(w, "edit", `{"target":`)
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 10, "")

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Rounds) != maxBrokenArgumentRounds {
		t.Errorf("rounds = %d, want %d", len(res.Rounds), maxBrokenArgumentRounds)
	}
	if !strings.Contains(res.Reason, "not JSON") {
		t.Errorf("reason = %q, want it to name the broken arguments", res.Reason)
	}
	if res.Done || res.Changed {
		t.Errorf("done %v, changed %v, want the page untouched", res.Done, res.Changed)
	}
}

// DeepSeek's thinking mode needs the reasoning behind a tool call sent back
// with it; without it the model loses the thread of its own tool format.
func TestRunReplaysDeepSeekReasoning(t *testing.T) {
	var requests [][]byte
	srv := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests = append(requests, body)
		if len(requests) == 1 {
			writeCompletion(
				w,
				"the css needs a heading color",
				testCall{
					name:      "edit",
					arguments: `{"target":"css","old":"","new":"h1{color:red}"}`,
				},
			)
			return
		}
		writeCompletion(
			w,
			"done",
			testCall{name: "done", arguments: `{"reason":"colored the heading"}`},
		)
	}))
	defer srv.Close()
	m := New(
		openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")),
		"deepseek-v4.1-flash",
		3,
		"",
	)

	if _, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(requests) != 2 {
		t.Fatalf("completions = %d, want 2", len(requests))
	}
	var second struct {
		Messages []struct {
			Role             string            `json:"role"`
			ReasoningContent string            `json:"reasoning_content"`
			ToolCalls        []json.RawMessage `json:"tool_calls"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(requests[1], &second); err != nil {
		t.Fatalf("decode request: %v", err)
	}
	for _, msg := range second.Messages {
		if msg.Role == "assistant" && len(msg.ToolCalls) > 0 {
			if msg.ReasoningContent != "the css needs a heading color" {
				t.Errorf("reasoning_content = %q, want the round's reasoning", msg.ReasoningContent)
			}
			return
		}
	}
	t.Error("the next request has no assistant tool call")
}

func TestNewDefaultsRoundsAndReportsModel(t *testing.T) {
	m := New(openai.NewClient(), "distinctive-model-xyz", 0, "")
	if m.MaxRounds() != 50 {
		t.Errorf("rounds = %d, want the 50 default", m.MaxRounds())
	}
	if m.Model() != "distinctive-model-xyz" {
		t.Errorf("model = %q, want distinctive-model-xyz", m.Model())
	}
}

// A schema write can drop a key the page still opens. The final pair is
// checked at done, so a schema-only turn gets one chance to put it back.
func TestRunDefersDoneWhenTheSchemaDropsAnOpenKey(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		if requests == 1 {
			writeCompletion(w, "",
				testCall{name: "set_journal_schema", arguments: `{"keys":[]}`},
				testCall{name: "done", arguments: `{"reason":"dropped the feed"}`},
			)
			return
		}
		writeToolCall(w, "done", `{"reason":"kept it"}`)
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 3, "")

	res, err := m.Run(
		context.Background(),
		Site{
			HTML:          `<script>var chat = bd.journal("chat");</script>` + PostsPlaceholder,
			JournalSchema: `{"chat":{"max":10}}`,
		},
		Room{},
		Post{Body: "drop the chat"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Rounds) != 2 {
		t.Fatalf("rounds = %d, want the repair round", len(res.Rounds))
	}
	done := res.Messages[2].ToolCalls[1]
	if !strings.HasPrefix(done.Result, "not finished:") || !strings.Contains(done.Result, "chat") {
		t.Errorf("done result = %q, want the dropped journal key", done.Result)
	}
	if !res.Done || res.Reason != "kept it" {
		t.Fatalf("done %v, reason %q", res.Done, res.Reason)
	}
}

// The page can also open a state key the schema never declared. The same
// final-pair check covers it and defers done once.
func TestRunDefersDoneWhenThePageOpensAnUndeclaredStateKey(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		if requests == 1 {
			writeCompletion(w, "",
				testCall{
					name:      "edit",
					arguments: `{"target":"html","old":"","new":"<script>var g = bd.state.live(\"gems\");</script>"}`,
				},
				testCall{name: "done", arguments: `{"reason":"added a gems read"}`},
			)
			return
		}
		writeToolCall(w, "done", `{"reason":"kept it"}`)
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 3, "")

	res, err := m.Run(
		context.Background(),
		Site{
			HTML:        PostsPlaceholder,
			StateSchema: `{"coins":{"op":"counter","scope":"visitor"}}`,
		},
		Room{},
		Post{Body: "show gems"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Rounds) != 2 {
		t.Fatalf("rounds = %d, want the repair round", len(res.Rounds))
	}
	done := res.Messages[2].ToolCalls[1]
	if !strings.HasPrefix(done.Result, "not finished:") || !strings.Contains(done.Result, "gems") {
		t.Errorf("done result = %q, want the undeclared state key", done.Result)
	}
	if !res.Done {
		t.Fatal("the second done did not finish")
	}
}

// A key the page already probed without a declaration is not this turn's
// mistake, so the pair check leaves it alone.
func TestRunLeavesAnOldUndeclaredKeyAlone(t *testing.T) {
	srv := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, _ *http.Request) {
		writeCompletion(w, "",
			testCall{
				name:      "edit",
				arguments: `{"target":"html","old":"","new":"<p>hi</p>"}`,
			},
			testCall{name: "done", arguments: `{"reason":"added a line"}`},
		)
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 3, "")

	res, err := m.Run(
		context.Background(),
		Site{
			HTML: `<script>var g = bd.state.live("gems");</script>` + PostsPlaceholder,
		},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Rounds) != 1 {
		t.Fatalf("rounds = %d, want the done accepted", len(res.Rounds))
	}
	if !res.Done {
		t.Fatal("done did not finish")
	}
}

// An unbound name this turn introduced gates done once, like a broken
// script, so the model hears the crash before the page ships.
func TestRunDefersDoneForAnIntroducedScopeRule(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		if requests == 1 {
			writeCompletion(w, "",
				testCall{
					name:      "edit",
					arguments: `{"target":"html","old":"","new":"<script>neverDeclared;</script>"}`,
				},
				testCall{name: "done", arguments: `{"reason":"added a script"}`},
			)
			return
		}
		writeToolCall(w, "done", `{"reason":"kept it"}`)
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 3, "")

	res, err := m.Run(
		context.Background(),
		Site{HTML: PostsPlaceholder},
		Room{},
		Post{Body: "hi"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Rounds) != 2 {
		t.Fatalf("rounds = %d, want the repair round", len(res.Rounds))
	}
	done := res.Messages[2].ToolCalls[1]
	if !strings.HasPrefix(done.Result, "not finished:") ||
		!strings.Contains(done.Result, scopeNoUndef+" neverDeclared") {
		t.Errorf("done result = %q, want the unbound name", done.Result)
	}
	if !res.Done {
		t.Fatal("the second done did not finish")
	}
}

// The newer time-text and startup-var rules stay in the log and never hold
// done: they describe risk the model may not be able to settle this round.
func TestRunLogsNewScopeRulesWithoutDeferringDone(t *testing.T) {
	page := `<script>` +
		`world.spawn();` +
		`var world = build();` +
		`function build() { return { spawn: function () {} }; }` +
		`var row = { at: "x" };` +
		`var t = Number(row.at);` +
		`</script>`
	srv := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, _ *http.Request) {
		writeCompletion(w, "",
			testCall{
				name:      "edit",
				arguments: `{"target":"html","old":"","new":` + strconv.Quote(page) + `}`,
			},
			testCall{name: "done", arguments: `{"reason":"added a script"}`},
		)
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 3, "")

	var res Result
	var err error
	log := captureScopeLog(t, func() {
		res, err = m.Run(
			context.Background(),
			Site{HTML: PostsPlaceholder},
			Room{},
			Post{Body: "hi"},
		)
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Rounds) != 1 || !res.Done {
		t.Fatalf("rounds %d, done %v, want the done accepted", len(res.Rounds), res.Done)
	}
	if !log.has(scopeStartupVar, "world") || !log.has(scopeTimeText, "at") {
		t.Errorf("logged = %q, want the startup-var and time-text rules", log.findings)
	}
}

// A journal call inside a try/catch is a probe the page handles, not a feed it
// needs, so dropping that key from the schema does not hold done.
func TestRunKeepsDoneForAJournalProbeInsideTry(t *testing.T) {
	srv := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, _ *http.Request) {
		writeCompletion(w, "",
			testCall{name: "set_journal_schema", arguments: `{"keys":[]}`},
			testCall{name: "done", arguments: `{"reason":"dropped the feed"}`},
		)
	}))
	defer srv.Close()
	m := New(openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test")), "m", 3, "")

	res, err := m.Run(
		context.Background(),
		Site{
			HTML: `<script>try { bd.journal("chat"); } catch (e) {}</script>` +
				PostsPlaceholder,
			JournalSchema: `{"chat":{"max":10}}`,
		},
		Room{},
		Post{Body: "drop the chat"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Rounds) != 1 || !res.Done {
		t.Fatalf("rounds %d, done %v, want the probe left alone", len(res.Rounds), res.Done)
	}
}
