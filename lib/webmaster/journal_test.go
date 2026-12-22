package webmaster

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Napam/beaverdream/lib/mockllm"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
)

// cleanJournalSchema writes a schema into a world with no schema and no rows.
func cleanJournalSchema(keys []JournalKeyInput) (string, error) {
	schema, _, err := CleanJournalSchema(keys, nil, nil)
	return schema, err
}

func TestCleanJournalSchema(t *testing.T) {
	raw, err := cleanJournalSchema([]JournalKeyInput{
		{Name: "moves", Max: 10},
		{Name: "chat"},
	})
	if err != nil {
		t.Fatalf("clean: %v", err)
	}
	schema := ParseJournalSchema(raw)
	if len(schema) != 2 {
		t.Fatalf("keys = %d, want 2", len(schema))
	}
	if schema["moves"].Max != 10 {
		t.Errorf("moves max = %d, want 10", schema["moves"].Max)
	}
	if schema["chat"].Max != defaultJournalMax {
		t.Errorf("chat max = %d, want default %d", schema["chat"].Max, defaultJournalMax)
	}
	if schema["chat"].Rules != 1 {
		t.Errorf("chat rules = %d, want 1", schema["chat"].Rules)
	}
}

// Stored schemas are normalized on read, so a hand-edited zero cannot make
// the server trim every row or stamp rules 0.
func TestParseJournalSchemaNormalizesStoredKeys(t *testing.T) {
	schema := ParseJournalSchema(`{"zero":{"max":0,"rules":0},"huge":{"max":5000,"rules":2}}`)

	if schema["zero"].Max != defaultJournalMax {
		t.Errorf("zero max = %d, want the default %d", schema["zero"].Max, defaultJournalMax)
	}
	if schema["zero"].Rules != 1 {
		t.Errorf("zero rules = %d, want 1", schema["zero"].Rules)
	}
	if schema["huge"].Max != maxJournalRows {
		t.Errorf("huge max = %d, want the cap %d", schema["huge"].Max, maxJournalRows)
	}
	if schema["huge"].Rules != 2 {
		t.Errorf("huge rules = %d, want 2", schema["huge"].Rules)
	}
}

// The system prompt is built with Sprintf from the server's constants.
func TestSystemPromptFormats(t *testing.T) {
	if strings.Contains(systemPrompt(Limits{}), "%!") {
		t.Error("prompt has a formatting error")
	}
}

func latestFlag(v bool) *bool { return &v }

// A key can keep one row per visitor. The flag is part of the stored schema
// and defaults off, so a key that never asks for it is a normal log.
func TestJournalLatestFlag(t *testing.T) {
	raw, err := cleanJournalSchema([]JournalKeyInput{
		{Name: "presence", Latest: latestFlag(true)},
		{Name: "chat"},
	})
	if err != nil {
		t.Fatalf("clean: %v", err)
	}
	schema := ParseJournalSchema(raw)
	if !schema["presence"].Latest {
		t.Error("presence lost latest")
	}
	if schema["chat"].Latest {
		t.Error("chat is latest without asking")
	}

	schema = ParseJournalSchema(`{"moves":{"max":10,"rules":2}}`)
	if schema["moves"].Latest {
		t.Error("moves is latest without the field")
	}
	if schema["moves"].Max != 10 || schema["moves"].Rules != 2 {
		t.Errorf("moves = %+v, want max 10 rules 2", schema["moves"])
	}
}

// Max and rules survive a schema write that omits them. Latest cannot: a bool
// cannot tell an omitted field from false, so the tool description tells the
// model to send it with the key every time. A key that leaves it out goes
// back to keeping every row.
func TestJournalSchemaLatestSurvivesOmission(t *testing.T) {
	site := Site{
		HTML:          journalPage,
		JournalSchema: `{"presence":{"max":300,"rules":1,"latest":true}}`,
	}

	ed := newEditor(site)
	result := ed.run(
		"set_journal_schema",
		`{"keys":[{"name":"presence","latest":true},{"name":"chat"}]}`,
	)
	if result != "ok" {
		t.Fatalf("result = %q, want ok", result)
	}
	if !ParseJournalSchema(ed.site.JournalSchema)["presence"].Latest {
		t.Error("presence lost latest when the key was sent again")
	}

	ed = newEditor(site)
	result = ed.run("set_journal_schema", `{"keys":[{"name":"presence"},{"name":"chat"}]}`)
	if result != "ok" {
		t.Fatalf("result = %q, want ok", result)
	}
	schema := ParseJournalSchema(ed.site.JournalSchema)["presence"]
	if !schema.Latest {
		t.Error("presence lost latest when the key left it out")
	}
	if schema.Max != 300 || schema.Rules != 1 {
		t.Errorf("presence = %+v, want max 300 rules 1 kept", schema)
	}

	ed = newEditor(site)
	result = ed.run(
		"set_journal_schema",
		`{"keys":[{"name":"presence","latest":false},{"name":"chat"}]}`,
	)
	if result != "ok" {
		t.Fatalf("result = %q, want ok", result)
	}
	if ParseJournalSchema(ed.site.JournalSchema)["presence"].Latest {
		t.Error("presence kept latest after it was set false")
	}
}

func TestCleanJournalSchemaRejects(t *testing.T) {
	cases := map[string][]JournalKeyInput{
		"bad name":   {{Name: "Moves!"}},
		"too short":  {{Name: "ab"}},
		"duplicate":  {{Name: "aaa"}, {Name: "aaa"}},
		"too many":   make([]JournalKeyInput, maxJournalKeys+1),
		"empty name": {{Name: ""}},
		"leading _":  {{Name: "_abc"}},
	}
	for name, keys := range cases {
		if _, err := cleanJournalSchema(keys); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

// The cap allows exactly maxJournalKeys feeds and refuses one more, so a
// world can keep each kind of event in its own key instead of multiplexing.
func TestCleanJournalSchemaKeyLimit(t *testing.T) {
	keys := make([]JournalKeyInput, maxJournalKeys)
	for i := range keys {
		keys[i] = JournalKeyInput{Name: fmt.Sprintf("k%02d", i)}
	}
	if _, err := cleanJournalSchema(keys); err != nil {
		t.Fatalf("%d keys should be allowed: %v", len(keys), err)
	}
	if _, err := cleanJournalSchema(append(keys, JournalKeyInput{Name: "k99"})); err == nil {
		t.Errorf("%d keys should be refused", len(keys)+1)
	}
}

func TestCleanJournalSchemaAllowsEmpty(t *testing.T) {
	raw, err := cleanJournalSchema(nil)
	if err != nil {
		t.Fatalf("empty list should be allowed: %v", err)
	}
	if raw != "{}" {
		t.Errorf("schema = %s, want {}", raw)
	}
}

func TestMissingJournalKeys(t *testing.T) {
	site := Site{
		JournalSchema: `{"moves":{"max":10,"rules":1},"chat":{"rules":1}}`,
		HTML:          `<div id="game"></div><script>bd.journal("moves")</script>{{posts}}`,
	}
	missing := MissingJournalKeys(site)
	if len(missing) != 1 || missing[0] != "chat" {
		t.Fatalf("missing = %v, want [chat]", missing)
	}

	site.HTML = `<script>var c = bd.journal( 'chat' ); bd.journal("moves")</script>{{posts}}`
	if missing := MissingJournalKeys(site); len(missing) != 0 {
		t.Fatalf("missing = %v, want none", missing)
	}

	// The bare word is prose, not a feed.
	site.HTML = `<p>chat about your moves</p>{{posts}}`
	if missing := MissingJournalKeys(site); len(missing) != 2 {
		t.Fatalf("missing = %v, want both keys when only prose names them", missing)
	}

	site.JournalSchema = "{}"
	if missing := MissingJournalKeys(site); len(missing) != 0 {
		t.Fatalf("no keys should never be missing, got %v", missing)
	}
}

func TestCleanJournalPayload(t *testing.T) {
	raw, err := CleanJournalPayload(json.RawMessage(`{"cell": 4}`), false)
	if err != nil {
		t.Fatalf("clean: %v", err)
	}
	if raw != `{"cell":4}` {
		t.Errorf("payload = %s, want compact JSON", raw)
	}

	if _, err := CleanJournalPayload(json.RawMessage(`not json`), false); err == nil {
		t.Error("invalid JSON should be rejected")
	}

	big := `"` + strings.Repeat("a", maxJournalPayload) + `"`
	if _, err := CleanJournalPayload(json.RawMessage(big), false); err == nil {
		t.Error("oversized payload should be rejected")
	}

	// Exactly the cap fits; one byte more does not.
	exact := `{"a":"` + strings.Repeat("a", maxJournalPayload-8) + `"}`
	got, err := CleanJournalPayload(json.RawMessage(exact), false)
	if err != nil || len(got) != maxJournalPayload {
		t.Errorf("payload of %d bytes = %q, %v; want it kept", len(exact), got, err)
	}
	over := `{"a":"` + strings.Repeat("a", maxJournalPayload-7) + `"}`
	if _, err := CleanJournalPayload(json.RawMessage(over), false); err == nil {
		t.Errorf("payload of %d bytes should be rejected", len(over))
	}
}

func TestJournalRuntimeIsOnEveryPage(t *testing.T) {
	doc := SiteDoc(Site{
		Version:       3,
		HTML:          `<main>{{posts}}</main>`,
		JournalSchema: `{"moves":{"max":10,"rules":1}}`,
		Journal:       map[string]JournalState{"moves": {Match: 2, Rules: 1, Rows: 4}},
		Visitor:       "0123456789abcdef",
	}, nil)
	if !strings.Contains(doc, `id="bd-journal"`) {
		t.Fatal("page is missing the journal config tag")
	}
	if !strings.Contains(doc, `window.bd`) {
		t.Fatal("page is missing the journal runtime")
	}
	if !strings.Contains(doc, `"visitor":"0123456789abcdef"`) {
		t.Fatal("journal config is missing the visitor id")
	}
	if !strings.Contains(doc, `"match":2`) {
		t.Fatal("journal config is missing the current match")
	}
}

type fakeToolCall struct {
	name string
	args string
}

// fakeModel answers each request with the next round of tool calls, so a test
// can script exactly what the model does across rounds.
func fakeModel(t *testing.T, rounds [][]fakeToolCall) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	next := 0
	server := httptest.NewServer(mockllm.Streamed(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		index := next
		next++
		mu.Unlock()

		calls := make([]map[string]any, 0)
		if index < len(rounds) {
			for i, call := range rounds[index] {
				calls = append(calls, map[string]any{
					"id":   fmt.Sprintf("call_%d_%d", index, i),
					"type": "function",
					"function": map[string]any{
						"name":      call.name,
						"arguments": call.args,
					},
				})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-test",
			"object":  "chat.completion",
			"created": 0,
			"model":   "fake",
			"choices": []any{map[string]any{
				"index": 0,
				"message": map[string]any{
					"role":       "assistant",
					"content":    "",
					"tool_calls": calls,
				},
				"finish_reason": "tool_calls",
			}},
			"usage": map[string]any{"prompt_tokens": 1, "completion_tokens": 1},
		})
	}))
	t.Cleanup(server.Close)
	return server
}

// A restyle that drops the bd.journal call is caught even when the key still
// appears in prose: the done next to it is deferred, and the next round can
// fix it by dropping the key from the schema.
func TestDoneDefersWhenThePageDropsAJournalKey(t *testing.T) {
	server := fakeModel(t, [][]fakeToolCall{
		{
			{name: "set_site", args: `{"html":"<main><p>no more moves</p>{{posts}}</main>"}`},
			{name: "done", args: `{"reason":"made it plain"}`},
		},
		{
			{name: "set_journal_schema", args: `{"keys":[]}`},
			{name: "done", args: `{"reason":"dropped the game"}`},
		},
	})
	client := openai.NewClient(
		option.WithBaseURL(server.URL),
		option.WithAPIKey("test"),
	)
	m := New(client, "fake", 3, "")

	res, err := m.Run(
		context.Background(),
		Site{
			HTML:          journalPage,
			JournalSchema: `{"moves":{"rules":1}}`,
		},
		Room{},
		Post{Author: "dave", Body: "make it plain"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Done {
		t.Fatal("the turn never finished")
	}
	if res.DoneRound != 2 {
		t.Fatalf("done round = %d, want 2", res.DoneRound)
	}

	if res.Site.JournalSchema != "{}" {
		t.Errorf("schema = %s, want the key removed in round 2", res.Site.JournalSchema)
	}
}

// Declaring a second key must not reset the first one's max or rules, and the
// rules number can never go down: either would replay old rows through new
// code.
func TestJournalSchemaKeepsOmittedNumbers(t *testing.T) {
	site := Site{
		HTML:          `<main>moves {{posts}}</main>`,
		JournalSchema: `{"moves":{"max":400,"rules":2}}`,
	}
	ed := newEditor(site)

	result := ed.run("set_journal_schema", `{"keys":[{"name":"moves"},{"name":"chat"}]}`)
	if result != "ok" {
		t.Fatalf("result = %q, want ok", result)
	}
	schema := ParseJournalSchema(ed.site.JournalSchema)
	if schema["moves"].Rules != 2 || schema["moves"].Max != 400 {
		t.Errorf("moves = %+v, want max 400 rules 2", schema["moves"])
	}
	if schema["chat"].Rules != 1 || schema["chat"].Max != defaultJournalMax {
		t.Errorf("chat = %+v, want defaults", schema["chat"])
	}

	result = ed.run("set_journal_schema", `{"keys":[{"name":"moves","rules":1}]}`)
	if !strings.HasPrefix(result, "rejected:") {
		t.Fatalf("lowering rules = %q, want a rejection", result)
	}
	if ParseJournalSchema(ed.site.JournalSchema)["moves"].Rules != 2 {
		t.Error("a rejected schema write changed the stored rules")
	}
}

// journalPage is a page whose script opens the moves feed.
const journalPage = `<main><h2>moves</h2><div id="game"></div>` +
	`<script>var feed = bd.journal("moves")</script>{{posts}}</main>`

// moduleJournalPage opens its feeds a module script, the way a page that
// imports a built-in helper does. The journal calls stay literal, so the
// declared-but-unopened and undeclared-key checks see them without reading
// the module's source.
func moduleJournalPage(keys ...string) string {
	calls := ""
	for i, key := range keys {
		if i > 0 {
			calls += ", "
		}
		calls += `"` + key + `": bd.journal("` + key + `")`
	}
	return `<main><div id="stage"></div>{{posts}}</main>` +
		`<script type="module">` +
		`import { createNet } from "beaverdream/net";` +
		`const net = createNet({` + calls + `});` +
		`net.frame(0.016);` +
		`</script>`
}

// The pair checks that gate done and publish work on a page that imports a
// module: a declared key the page never opens is named, and a literal the
// schema does not declare is a scope error.
func TestModulePageJournalPairChecks(t *testing.T) {
	const schema = `{"moves":{"rules":1,"latest":true},"board":{"max":1000,"rules":1}}`
	// The baseline opens the same keys without a module, so the scope rules
	// run and a new finding would be introduced by the module page.
	classic := Site{
		HTML: `<main><div id="stage"></div><script>` +
			`const net = bd.journal("moves"); bd.journal("board");` +
			`</script>{{posts}}</main>`,
		JournalSchema: schema,
	}
	good := Site{HTML: moduleJournalPage("moves", "board"), JournalSchema: schema}

	problems, findings := ShipProblems(context.Background(), classic, good)
	if len(problems) != 0 || len(findings) != 0 {
		t.Fatalf("problems = %+v, findings = %+v, want none", problems, findings)
	}

	// A schema key the module page no longer opens.
	dropped := good
	dropped.HTML = moduleJournalPage("moves")
	problems, _ = ShipProblems(context.Background(), good, dropped)
	var journalProblem string
	for _, problem := range problems {
		if problem.check == "journal" {
			journalProblem = problem.Message
		}
	}
	if !strings.Contains(journalProblem, "board") {
		t.Fatalf("problems = %+v, want a journal problem naming board", problems)
	}

	// A key the page opens but the schema does not declare.
	undeclared := good
	undeclared.HTML = moduleJournalPage("moves", "board", "chat")
	problems, _ = ShipProblems(context.Background(), good, undeclared)
	var scopeProblem string
	for _, problem := range problems {
		if problem.check == "scope" {
			scopeProblem = problem.Message
		}
	}
	if !strings.Contains(scopeProblem, "chat") {
		t.Fatalf("problems = %+v, want a scope problem naming chat", problems)
	}
}

func runChangesetWith(t *testing.T, site Site, rounds [][]fakeToolCall) Result {
	t.Helper()
	server := fakeModel(t, rounds)
	client := openai.NewClient(
		option.WithBaseURL(server.URL),
		option.WithAPIKey("test"),
	)
	res, err := New(client, "fake", 3, "").Run(
		context.Background(),
		site,
		Room{},
		Post{Author: "dave", Body: "tidy up"},
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return res
}

// Editing prose that happens to name the key is not dropping the feed: the
// call is still there, so done ends the turn at once.
func TestDoneKeepsAProseEditWhenTheCallStays(t *testing.T) {
	res := runChangesetWith(t, Site{
		HTML:          journalPage,
		JournalSchema: `{"moves":{"rules":1}}`,
	}, [][]fakeToolCall{{
		{name: "edit", args: `{"target":"html","old":"<h2>moves</h2>","new":"<h2>play</h2>"}`},
		{name: "done", args: `{"reason":"renamed the heading"}`},
	}})
	if !res.Done || res.DoneRound != 1 {
		t.Fatalf("done = %v in round %d, want done in round 1", res.Done, res.DoneRound)
	}
	if strings.Contains(res.Site.HTML, "<h2>moves</h2>") {
		t.Fatal("the edit did not land")
	}
}

// A rules number already stamped on stored rows belongs to the reducer that
// wrote them. A bump, a new key and a key declared again all skip past it;
// keeping the declared number keeps the old rows.
func TestJournalSchemaSkipsStoredRules(t *testing.T) {
	site := Site{
		HTML:          journalPage,
		JournalSchema: `{"moves":{"max":300,"rules":1}}`,
		JournalStored: map[string]JournalStored{
			"moves": {Rules: 3, Rows: 9},
			"chat":  {Rules: 2, Rows: 1},
		},
	}

	ed := newEditor(site)
	result := ed.run("set_journal_schema", `{"keys":[{"name":"moves"}]}`)
	if result != "ok" {
		t.Fatalf("keeping rules = %q, want ok", result)
	}
	if got := ParseJournalSchema(ed.site.JournalSchema)["moves"].Rules; got != 1 {
		t.Fatalf("kept rules = %d, want 1 (a restored game keeps its rows)", got)
	}

	ed = newEditor(site)
	result = ed.run("set_journal_schema", `{"keys":[{"name":"moves","rules":2}]}`)
	if !strings.HasPrefix(result, "ok (") || !strings.Contains(result, "raised to 4") {
		t.Fatalf("bump = %q, want ok with the raise named", result)
	}
	if got := ParseJournalSchema(ed.site.JournalSchema)["moves"].Rules; got != 4 {
		t.Fatalf("bumped rules = %d, want 4, past the stored 3", got)
	}

	ed = newEditor(site)
	result = ed.run("set_journal_schema", `{"keys":[{"name":"moves","rules":7}]}`)
	if !strings.HasPrefix(result, "ok (") || !strings.Contains(result, "9 stored rows") {
		t.Fatalf("bump past the floor = %q, want ok with the hidden rows counted", result)
	}
	if got := ParseJournalSchema(ed.site.JournalSchema)["moves"].Rules; got != 7 {
		t.Fatalf("rules = %d, want 7 as asked", got)
	}

	// chat was dropped from the schema, but its rows are still stored.
	ed = newEditor(site)
	result = ed.run("set_journal_schema", `{"keys":[{"name":"moves"},{"name":"chat"}]}`)
	if !strings.HasPrefix(result, "ok") {
		t.Fatalf("redeclare = %q, want ok", result)
	}
	if got := ParseJournalSchema(ed.site.JournalSchema)["chat"].Rules; got != 3 {
		t.Fatalf("redeclared chat rules = %d, want 3, past the stored 2", got)
	}

	ed = newEditor(Site{
		JournalSchema: `{"moves":{"max":300,"rules":1}}`,
		JournalStored: map[string]JournalStored{
			"moves": {Rules: 3, Rows: 9},
			"chat":  {Rules: 2, Rows: 1},
		},
	})
	result = ed.run("set_journal_schema", `{"keys":[{"name":"fresh"}]}`)
	if result != "ok" || ParseJournalSchema(ed.site.JournalSchema)["fresh"].Rules != 1 {
		t.Fatalf("a key with no rows = %q, want ok at rules 1", result)
	}
}

// The page config carries only what the runtime reads: who is present, match,
// rules and the row window, and the visitor's own holdings and the top lists.
func TestJournalConfigLeavesOutPromptData(t *testing.T) {
	data := string(journalConfig(Site{
		Visitor:  "0123456789abcdef",
		Here:     []string{"aaa", "bbb"},
		Holdings: []HoldingTotal{{Key: "coins", Total: 99, Holders: 3}},
		Mine:     map[string]int64{"coins": 4},
		Journal: map[string]JournalState{"moves": {
			Match: 2,
			Rules: 3,
			Max:   300,
			Rows:  9,
			Last:  []JournalTailRow{{ID: 1, Payload: json.RawMessage(`{"secret":1}`)}},
		}},
	}))
	want := `{"visitor":"0123456789abcdef","here":["aaa","bbb"],` +
		`"keys":{"moves":{"match":2,"rules":3,"max":300}},` +
		`"mine":{"coins":4},"tops":{},"base":"","store":"bd:"}`
	if data != want {
		t.Fatalf("config = %s, want %s", data, want)
	}
}

// The prompt shows each recent row with who wrote it and which match it
// belongs to.
func TestPagePromptShowsJournalRows(t *testing.T) {
	prompt := pagePrompt(Site{
		JournalSchema: `{"moves":{"rules":1}}`,
		Journal: map[string]JournalState{"moves": {
			Match: 2,
			Rules: 1,
			Rows:  5,
			Last: []JournalTailRow{
				{ID: 4, Visitor: "aaaa", Match: 2, Payload: json.RawMessage(`{"cell":4}`)},
			},
		}},
	})
	want := `moves: match 2, rules 1, 5 rows, newest rows of this match: ` +
		`{"id":4,"visitor":"aaaa","match":2,"payload":{"cell":4}}`
	if !strings.Contains(prompt, want) {
		t.Fatalf("prompt journal line missing, want %q in:\n%s", want, prompt)
	}
}

// The runtime recognizes a closed match by the server's exact refusal text.
func TestJournalRuntimeKnowsTheClosedMatchText(t *testing.T) {
	if !strings.Contains(JournalRuntime, `'`+JournalMatchClosed+`'`) {
		t.Fatal("the runtime does not match the server's closed-match text")
	}
}

// Items rows are what players made: no schema write may trim or hide them.
func TestJournalSchemaProtectsStoredItems(t *testing.T) {
	site := Site{
		HTML:          journalPage,
		JournalSchema: `{"moves":{"max":300,"rules":1,"items":true}}`,
		JournalStored: map[string]JournalStored{
			"moves": {Rules: 1, Rows: 4, Items: true},
			"chat":  {Rules: 2, Rows: 1},
		},
	}
	for _, keys := range []string{
		`{"name":"moves","rules":2}`,
		`{"name":"moves","items":false}`,
		`{"name":"moves","latest":true}`,
		`{"name":"chat","items":true}`,
		`{"name":"fresh","items":true,"latest":true}`,
	} {
		ed := newEditor(site)
		result := ed.run("set_journal_schema", `{"keys":[`+keys+`]}`)
		if !strings.HasPrefix(result, "rejected:") || ed.site.JournalSchema != site.JournalSchema {
			t.Errorf("%s = %q, want rejected", keys, result)
		}
	}

	// Dropped and declared again, the key keeps its kind and rules.
	ed := newEditor(site)
	ed.run("set_journal_schema", `{"keys":[]}`)
	ed.run("set_journal_schema", `{"keys":[{"name":"moves"}]}`)
	if got := ParseJournalSchema(ed.site.JournalSchema)["moves"]; !got.Items || got.Rules != 1 {
		t.Errorf("redeclared = %+v, want items at rules 1", got)
	}
}

func TestItemsMaxStaysAtTheStoredCount(t *testing.T) {
	stored := map[string]JournalStored{"art": {Rules: 1, Rows: 500, Items: true}}
	for _, keys := range []string{`{"name":"art"}`, `{"name":"art","max":10}`} {
		ed := newEditor(Site{JournalStored: stored})
		result := ed.run("set_journal_schema", `{"keys":[`+keys+`]}`)
		if got := ParseJournalSchema(ed.site.JournalSchema)["art"].Max; got != 500 {
			t.Errorf("%s: max = %d, want the 500 stored items", keys, got)
		}
		if !strings.HasPrefix(result, "ok (") {
			t.Errorf("%s = %q, want a note", keys, result)
		}
	}
}

func TestRefitJournalNoteNamesChangedKeys(t *testing.T) {
	asked := `{"art":{"max":300,"rules":1,"items":true},"chat":{"max":300,"rules":1}}`
	fitted := FitJournalSchema(asked, map[string]JournalStored{
		"art":  {Rules: 1, Rows: 1},
		"chat": {Rules: 1, Rows: 1},
	})
	if note := RefitJournalNote(asked, fitted); !strings.Contains(note, "art") ||
		strings.Contains(note, "chat") {
		t.Errorf("note = %q, want art only", note)
	}
	if note := RefitJournalNote(asked, asked); note != "" {
		t.Errorf("unchanged note = %q", note)
	}
}

// A row of an items key may be longer than one of an ordinary key, up to its
// own limit.
func TestCleanJournalPayloadItemsRowLimit(t *testing.T) {
	row := func(n int) json.RawMessage {
		return json.RawMessage(`{"a":"` + strings.Repeat("a", n-8) + `"}`)
	}
	if _, err := CleanJournalPayload(row(maxItemPayload), true); err != nil {
		t.Errorf("an items row of %d bytes: %v", maxItemPayload, err)
	}
	if _, err := CleanJournalPayload(row(maxItemPayload+1), true); err == nil {
		t.Error("an items row past its limit should be rejected")
	}
	if _, err := CleanJournalPayload(row(maxJournalPayload+1), false); err == nil {
		t.Error("an ordinary row past its limit should be rejected")
	}
}

// The prompt shows a long payload as its size and start, and an ordinary row
// whole.
func TestPromptPayloadCutsOnlyLongRows(t *testing.T) {
	short := json.RawMessage(`{"n":1}`)
	if got := promptPayload(short); string(got) != string(short) {
		t.Errorf("short payload = %s, want it unchanged", got)
	}
	long := json.RawMessage(`{"data":"` + strings.Repeat("é", 50_000) + `"}`)
	got := promptPayload(long)
	if len(got) > 400 || !json.Valid(got) {
		t.Errorf(
			"long payload is %d bytes, valid %v; want a short JSON value",
			len(got),
			json.Valid(got),
		)
	}
	if !strings.Contains(string(got), strconv.Itoa(len(long))+" bytes") {
		t.Errorf("long payload %s does not give its size", got)
	}
}
