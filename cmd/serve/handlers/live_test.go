package handlers_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

// datastarAccept is what a Datastar action sends. It includes text/html, so a
// handler that redirects on it would get the body patched into the page.
const datastarAccept = "text/event-stream, text/html, application/json"

type sseEvent struct {
	name string
	data string
}

type liveClient struct {
	events chan sseEvent
	seen   []sseEvent
	// stop ends the stream now, instead of at the test's cleanup.
	stop func()
}

type cursor struct {
	Version int64 `json:"version"`
	Post    int64 `json:"post"`
	Journal int64 `json:"journal"`
}

// openLive opens the live stream the way a page does: with its name cookie
// and its cursor in the datastar query parameter.
func openLive(t *testing.T, h *handlers.Handlers, at cursor) *liveClient {
	t.Helper()
	return openLiveAs(t, h, at, "dave")
}

// openLiveAs opens the play page's live stream as one visitor.
func openLiveAs(t *testing.T, h *handlers.Handlers, at cursor, id string) *liveClient {
	t.Helper()
	signals, err := json.Marshal(map[string]cursor{"_bd": at})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return openSSE(
		t,
		h.Live,
		"/live?datastar="+url.QueryEscape(string(signals)),
		func(next http.Handler) http.Handler {
			return handlers.AuthForTest(h, next, id, id, false)
		},
		func(req *http.Request) *http.Request {
			req.Header.Set("Datastar-Request", "true")
			return req
		},
	)
}

// openSSE opens any event stream in the test server. set adds the headers the
// caller needs.
func openSSE(
	t *testing.T,
	handler http.HandlerFunc,
	path string,
	wrap func(http.Handler) http.Handler,
	set func(*http.Request) *http.Request,
) *liveClient {
	t.Helper()
	var served http.Handler = handler
	if wrap != nil {
		served = wrap(served)
	}
	srv := httptest.NewServer(served)
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if set != nil {
		req = set(req)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = resp.Body.Close()
	})
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content type = %q, want an event stream", ct)
	}

	c := &liveClient{events: make(chan sseEvent, 256), stop: cancel}
	go func() {
		defer close(c.events)
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
		var event sseEvent
		var data []string
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case line == "":
				if event.name != "" {
					event.data = strings.Join(data, "\n")
					c.events <- event
				}
				event, data = sseEvent{}, nil
			case strings.HasPrefix(line, "event: "):
				event.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				data = append(data, strings.TrimPrefix(line, "data: "))
			}
		}
	}()
	return c
}

// next waits for an event that has every fragment and none of the banned
// ones. Events it passes over stay in seen for the failure message.
func (c *liveClient) next(t *testing.T, want []string, banned ...string) sseEvent {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case event, ok := <-c.events:
			if !ok {
				t.Fatalf("stream closed while waiting for %q; saw %+v", want, c.seen)
			}
			c.seen = append(c.seen, event)
			if hasAll(event.data, want) && !hasAny(event.data, banned) {
				return event
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %q; saw %+v", want, c.seen)
		}
	}
}

// quiet fails if an event with fragment arrives within wait.
func (c *liveClient) quiet(t *testing.T, fragment string, wait time.Duration) {
	t.Helper()
	deadline := time.After(wait)
	for {
		select {
		case event, ok := <-c.events:
			if !ok {
				t.Fatalf("stream closed while checking for %q", fragment)
			}
			c.seen = append(c.seen, event)
			if strings.Contains(event.data, fragment) {
				t.Fatalf("unexpected %q in %+v", fragment, event)
			}
		case <-deadline:
			return
		}
	}
}

func hasAll(s string, parts []string) bool {
	for _, part := range parts {
		if !strings.Contains(s, part) {
			return false
		}
	}
	return true
}

func hasAny(s string, parts []string) bool {
	for _, part := range parts {
		if strings.Contains(s, part) {
			return true
		}
	}
	return false
}

// datastarPost sends a form the way the seed's data-on:submit does.
func datastarPost(
	t *testing.T,
	h http.HandlerFunc,
	path string,
	form url.Values,
	name string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", datastarAccept)
	req.Header.Set("Datastar-Request", "true")
	if name != "" {
		req = withIdentity(req, name)
	}
	if key, ok := strings.CutPrefix(req.URL.Path, "/state/"); ok {
		req = withURLParam(req, "key", key)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func currentVersion(t *testing.T, queries *sqlc.Queries) int64 {
	t.Helper()
	site, err := queries.CurrentSite(context.Background())
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	return site.ID
}

func cursorSignal(c cursor) string {
	return fmt.Sprintf(`"_bd":{"version":%d,"post":%d,"journal":%d}`, c.Version, c.Post, c.Journal)
}

// A post reaches every open page in place. The poster gets 204, not a
// redirect: the post arrives over the stream like everyone else's. The first
// post replaces the empty post list; later ones are prepended alone.
func TestLiveStreamPushesPostsInPlace(t *testing.T) {
	h, queries := setup(t)
	version := currentVersion(t, queries)
	live := openLive(t, h, cursor{Version: version})
	live.next(t, []string{`"shared":`})

	rec := datastarPost(t, h.CreatePost, "/posts", url.Values{"body": {"first mocknoop"}}, "dave")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("datastar post: status = %d, want 204", rec.Code)
	}
	live.next(t, []string{"selector #bd-posts", "mode inner", "first mocknoop"})
	live.next(t, []string{`bdLive.posts(1, "replace", [1])`})
	live.next(t, []string{cursorSignal(cursor{Version: version, Post: 1})})

	// Another name, so the rewrite cooldown does not matter.
	rec = datastarPost(t, h.CreatePost, "/posts", url.Values{"body": {"second mocknoop"}}, "erin")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("second post: status = %d, want 204", rec.Code)
	}
	live.next(
		t,
		[]string{"selector #bd-posts", "mode prepend", "second mocknoop"},
		"first mocknoop",
	)
	// The changeset may reserve its id before or after this post, so the
	// id itself varies.
	live.next(t, []string{`bdLive.posts(`, `"prepend", [`})
}

// A page that reconnects sends the cursor it holds and gets only what it
// lacks. A cursor past the newest post means a reset deleted posts, so the
// page gets the whole post list again.
func TestLiveStreamResumesFromThePagesCursor(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	version := currentVersion(t, queries)
	for _, body := range []string{"one", "two"} {
		if _, err := queries.CreatePost(
			ctx,
			sqlc.CreatePostParams{Author: "dave", Body: body},
		); err != nil {
			t.Fatalf("create post: %v", err)
		}
	}

	behind := openLive(t, h, cursor{Version: version, Post: 1})
	behind.next(t, []string{"mode prepend", ">two<"}, ">one<")

	ahead := openLive(t, h, cursor{Version: version, Post: 5})
	ahead.next(t, []string{"mode inner", ">two<", ">one<"})

	current := openLive(t, h, cursor{Version: version, Post: 2})
	current.quiet(t, "#bd-posts", 300*time.Millisecond)
}

// A page more than one batch behind gets the whole post list instead of every
// missed post. The replacement is what the page would have been served.
func TestLiveStreamReplacesThePostListWhenThePageIsFarBehind(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	version := currentVersion(t, queries)
	for i := 1; i <= 201; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave",
			Body:   fmt.Sprintf("body-%03d", i),
		}); err != nil {
			t.Fatalf("create post %d: %v", i, err)
		}
	}

	live := openLive(t, h, cursor{Version: version, Post: 1})
	live.next(
		t,
		[]string{"selector #bd-posts", "mode inner", "body-201", "body-002"},
		"body-001",
	)
}

// A feed that rewinds, because a reset deleted its rows, reads every started
// feed again instead of asking for rows that no longer exist.
func TestLiveStreamResyncsWhenTheJournalRewinds(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	version := currentVersion(t, queries)
	row, err := queries.AppendJournal(ctx, sqlc.AppendJournalParams{
		Key:     "taps",
		Visitor: visitorA,
		Payload: `{"n":1}`,
		Match:   1,
		Rules:   1,
	})
	if err != nil {
		t.Fatalf("append journal: %v", err)
	}

	live := openLive(t, h, cursor{Version: version, Journal: row.ID + 5})
	live.next(t, []string{"bd._resync()"})
}

// A feed a whole batch behind reads again rather than carrying 500 rows in one
// script.
func TestLiveStreamResyncsAFeedMoreThanOneBatchBehind(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	version := currentVersion(t, queries)
	for i := 1; i <= 500; i++ {
		if _, err := queries.AppendJournal(ctx, sqlc.AppendJournalParams{
			Key:     "taps",
			Visitor: visitorA,
			Payload: `{"n":1}`,
			Match:   1,
			Rules:   1,
		}); err != nil {
			t.Fatalf("append journal %d: %v", i, err)
		}
	}

	live := openLive(t, h, cursor{Version: version})
	live.next(t, []string{"bd._resync()"})
}

// The served page carries the newest journal id, so a reload does not push
// every row the page already shows.
func TestIndexPageCarriesTheJournalCursor(t *testing.T) {
	h, queries := setup(t)
	row, err := queries.AppendJournal(context.Background(), sqlc.AppendJournalParams{
		Key:     "taps",
		Visitor: visitorA,
		Payload: `{"n":1}`,
		Match:   1,
		Rules:   1,
	})
	if err != nil {
		t.Fatalf("append journal: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = withIdentity(req, "dave")
	rec := httptest.NewRecorder()
	h.Index(rec, req)

	want := fmt.Sprintf(`&#34;journal&#34;:%d`, row.ID)
	if !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("the page is missing %s", want)
	}
}

// A rewrite that only touches the stylesheet is patched into open pages. The
// spinner shows while it runs and hides when it lands.
func TestLiveStreamSwapsAStylesheetInPlace(t *testing.T) {
	h, queries := setup(t)
	version := currentVersion(t, queries)
	live := openLive(t, h, cursor{Version: version})
	live.next(t, []string{`"shared":`})

	postForm(t, h.CreatePost, "/posts", url.Values{"body": {"mockedit please"}})
	live.next(t, []string{`id="bd-busy"`, "display:block!important"})
	live.next(t, []string{`<style id="bd-css">`, "h1{color:#c00}"})
	live.next(t, []string{"bdLive.css("}, "bdLive.reload(")
	live.next(t, []string{`id="bd-busy"`, "display:none!important"})
}

// openProgress opens the progress stream the way the popup's button does: with
// the open flag in the datastar query parameter.
func openProgress(t *testing.T, h *handlers.Handlers, open bool) *liveClient {
	t.Helper()
	return openProgressAs(t, h, open, false)
}

func openProgressAs(t *testing.T, h *handlers.Handlers, open, admin bool) *liveClient {
	t.Helper()
	return openSSE(
		t,
		h.Progress,
		fmt.Sprintf(
			"/progress?datastar=%s",
			url.QueryEscape(fmt.Sprintf(`{"_bdProgress":%v}`, open)),
		),
		func(next http.Handler) http.Handler {
			return handlers.AuthForTest(h, next, "dave", "dave", admin)
		},
		func(req *http.Request) *http.Request {
			req.Header.Set("Datastar-Request", "true")
			return req
		},
	)
}

// The live stream every page holds carries the progress button with the
// spinner and nothing else about the turn: no panel, no names, no phase.
func TestLiveStreamCarriesNoProgress(t *testing.T) {
	h, queries := setup(t)
	live := openLive(t, h, cursor{Version: currentVersion(t, queries)})
	live.next(t, []string{`"shared":`})

	h.BeginRunForTest("post", []string{"Quincy"})
	live.next(t, []string{`id="bd-progress-btn"`, "what the webmaster is doing"})
	h.SetDraftForTest(webmaster.Draft{Calls: []webmaster.ToolCall{
		{Name: "say", Arguments: `{"text":"SAYMARK`},
	}})
	h.AddRunMessageForTest(webmaster.Message{Role: "assistant"})
	h.EndRunForTest()
	live.next(t, []string{`id="bd-progress-btn"`, "<svg"})

	postForm(t, h.CreatePost, "/posts", url.Values{"body": {"mockedit please"}})
	live.next(t, []string{`id="bd-busy"`, "display:none!important"})
	for _, event := range live.seen {
		// The wrapper holds the open flag and the panel is the progress
		// stream's: a busy or idle patch replaces the button only, so it can
		// never close an open popup.
		for _, leaked := range []string{
			"Quincy", "Answering", "SAYMARK", `"progress"`,
			`id="bd-progress"`, `id="bd-progress-box"`, "data-signals",
		} {
			if strings.Contains(event.data, leaked) {
				t.Errorf("the live stream carried %q: %+v", leaked, event)
			}
		}
	}
}

// An open progress stream renders the panel on the server: the poster's name
// (escaped), a phase that follows the turn, the queue, and nothing the model
// or an admin wrote. It stays open when the turn ends, shows idle, and goes
// live again on the next turn, until the player closes it.
func TestProgressStreamStaysOpenThroughIdleAndGoesLiveAgain(t *testing.T) {
	h, _ := setup(t)
	before := h.SubscribersForTest()
	h.BeginRunForTest("post", []string{"Quincy <b>"})

	panel := []string{`id="bd-progress"`, "display:block!important"}
	progress := openProgress(t, h, true)
	first := progress.next(t, panel)
	if !strings.Contains(first.data, "Quincy &lt;b&gt;") ||
		strings.Contains(first.data, "Quincy <b>") {
		t.Errorf("the panel did not escape the poster's name: %s", first.data)
	}
	if got := h.SubscribersForTest(); got != before+1 {
		t.Errorf("subscribers = %d, want %d with the panel open", got, before+1)
	}

	h.AddRunMessageForTest(webmaster.Message{Role: "assistant"})
	second := progress.next(t, panel, first.data)
	h.HoldInstruction("INSTRUCTIONSECRET", "admin (ada)")
	progress.next(t, panel, first.data, second.data)
	h.EndRunForTest()
	// The instruction still waits, so the turn is not over for the page.
	h.RemoveInstructionForTest("INSTRUCTIONSECRET", "admin (ada)")
	idle := progress.next(
		t,
		[]string{`id="bd-progress"`, `data-phase="idle"`, "display:block!important"},
	)
	if !strings.Contains(idle.data, "Nothing running right now") ||
		strings.Contains(idle.data, "Naps is working") {
		t.Errorf("an idle panel does not say it is idle: %s", idle.data)
	}

	// The same stream goes live on the next turn.
	h.BeginRunForTest("post", []string{"Rae"})
	progress.next(t, append([]string{"Rae"}, panel...), `data-phase="idle"`)
	select {
	case _, ok := <-progress.events:
		if !ok {
			t.Fatal("the stream ended with the turn")
		}
	default:
	}
	for _, event := range progress.seen {
		if strings.Contains(event.data, "INSTRUCTIONSECRET") ||
			strings.Contains(event.data, "(ada)") ||
			strings.Contains(event.data, `"_bdProgress":false`) {
			t.Errorf("the panel carried admin text or closed itself: %+v", event)
		}
	}
	if got := h.SubscribersForTest(); got != before+1 {
		t.Errorf("subscribers = %d, want %d while the panel is open", got, before+1)
	}
}

// When a turn ends and the worker has already drained the next batch, the
// queue is empty and no run has begun yet. The popup stays open through that
// handoff, and the next turn's phase arrives on the same stream.
func TestProgressStreamSurvivesTheHandoffBetweenTurns(t *testing.T) {
	h, _ := setup(t)
	h.BeginRunForTest("post", []string{"Quincy"})
	h.HoldPost(sqlc.Post{ID: 1, Author: "Rae", Body: "next"})
	progress := openProgress(t, h, true)
	panel := []string{`id="bd-progress"`, "display:block!important"}
	progress.next(t, panel)

	h.DrainPendingForTest()
	h.EndRunForTest()
	progress.quiet(t, `data-phase="idle"`, 400*time.Millisecond)

	h.BeginRunForTest("post", []string{"Rae"})
	progress.next(t, append([]string{"Rae"}, panel...))
}

// roundMessage is a finished round as the run state keeps it: calls with
// arguments and results, and the model's reasoning.
func roundMessage() webmaster.Message {
	return webmaster.Message{
		Role:      "assistant",
		Reasoning: "REASONMARK",
		Stats:     &webmaster.RoundStats{Round: 1, Elapsed: 3 * time.Second},
		ToolCalls: []webmaster.ToolCall{
			{Name: "say", Arguments: `{"text":"on it <i>now</i>"}`, Result: "RESULTMARK"},
			{Name: "edit", Arguments: `{"css":"EDITMARK","old":"x"}`, Result: "ok"},
			{
				Name:      "done",
				Arguments: `{"reason":"REASONLINEMARK","notes":"NOTESMARK","reply":"all done"}`,
			},
		},
	}
}

// The open panel lists the rounds: only the say text and the done reply of
// the model's words, escaped, and no tool names. Nothing else a round carried or
// is writing reaches it.
func TestProgressStreamShowsRoundsAndOnlyTheSpokenText(t *testing.T) {
	h, _ := setup(t)
	h.BeginRunForTest("post", []string{"Quincy"})
	h.AddRunMessageForTest(roundMessage())
	h.SetDraftForTest(webmaster.Draft{
		Content: "DRAFTCONTENTMARK",
		Calls: []webmaster.ToolCall{
			{Name: "set_site", Arguments: `{"css":"DRAFTCSSMARK"}`},
			{Name: "say", Arguments: `{"text":"half a sen`},
		},
	})

	progress := openProgress(t, h, true)
	event := progress.next(t, []string{
		`id="bd-progress"`, "half a sen",
	})
	for _, want := range []string{"on it &lt;i&gt;now&lt;/i&gt;", "all done"} {
		if !strings.Contains(event.data, want) {
			t.Errorf("the panel is missing %q: %s", want, event.data)
		}
	}
	for _, event := range progress.seen {
		for _, leaked := range []string{
			"REASONMARK", "RESULTMARK", "EDITMARK", "REASONLINEMARK", "NOTESMARK",
			"DRAFTCONTENTMARK", "DRAFTCSSMARK", "<i>", ">edit<", ">set_site<", ">done<", ">say<",
		} {
			if strings.Contains(event.data, leaked) {
				t.Errorf("the panel carried %q: %s", leaked, event.data)
			}
		}
	}

	// The reply grows with the stream: a draft chunk moves the text.
	h.SetDraftForTest(webmaster.Draft{Calls: []webmaster.ToolCall{
		{Name: "say", Arguments: `{"text":"half a sentence"}`},
	}})
	progress.next(t, []string{"half a sentence"})
}

// Every finished round is listed, named from its tool names alone: no
// argument, skill name or result reaches the panel, and only the newest few
// are listed, the rest counted.
func TestProgressStreamNamesFinishedRoundsByWhatTheyDid(t *testing.T) {
	h, _ := setup(t)
	h.BeginRunForTest("post", []string{"Quincy"})
	round := func(n int, calls ...webmaster.ToolCall) {
		h.AddRunMessageForTest(webmaster.Message{
			Role: "assistant", Stats: &webmaster.RoundStats{Round: n, Elapsed: time.Second},
			ToolCalls: calls,
		})
	}
	round(
		1,
		webmaster.ToolCall{
			Name:      "load_skill",
			Arguments: `{"name":"SKILLSECRET"}`,
			Result:    "RESULTSECRET",
		},
	)
	round(
		1,
		webmaster.ToolCall{Name: "set_state_schema", Arguments: `{"schema":"SCHEMASECRET"}`},
	)
	round(
		2,
		webmaster.ToolCall{
			Name:      "edit",
			Arguments: `{"css":"ARGSECRET","old":"x"}`,
			Result:    "no match for REJECTSECRET",
		},
		webmaster.ToolCall{Name: "set_site", Arguments: `{"css":"ARGSECRET"}`},
		webmaster.ToolCall{Name: "edit", Arguments: `{"css":"ARGSECRET"}`},
	)
	round(3, webmaster.ToolCall{Name: "say", Arguments: `{"text":"on it <i>"}`})
	round(4)
	round(5, webmaster.ToolCall{Name: "done", Arguments: `{"reason":"REASONSECRET"}`})
	round(6, webmaster.ToolCall{Name: "done", Arguments: `{"reply":"all done"}`})
	h.SetDraftForTest(webmaster.Draft{Reasoning: "LIVETHOUGHT"})

	event := openProgress(t, h, true).next(t, []string{`id="bd-progress"`, "LIVETHOUGHT"})
	for _, want := range []string{
		"Naps replied", "Finished up", "Thinking it over", "Naps said", "on it &lt;i&gt;",
		"Edited the page (3 changes)", "and 1 earlier steps",
	} {
		if !strings.Contains(event.data, want) {
			t.Errorf("the panel is missing %q: %s", want, event.data)
		}
	}
	if strings.Contains(event.data, "Read up on a technique") {
		t.Errorf("the oldest round should be past the cap: %s", event.data)
	}
	for _, leaked := range []string{"SKILLSECRET", "RESULTSECRET", "SCHEMASECRET", "ARGSECRET", "REJECTSECRET", "REASONSECRET", ">Done<"} {
		if strings.Contains(event.data, leaked) {
			t.Errorf("the panel carried %q: %s", leaked, event.data)
		}
	}
}

// An admin turn shows its phase only: no say or reply text, no round labels
// and no reasoning, finished or in flight.
func TestProgressStreamShowsNoRoundsOfAnAdminTurn(t *testing.T) {
	h, _ := setup(t)
	h.BeginRunForTest("admin", nil)
	h.AddRunMessageForTest(webmaster.Message{
		Role: "assistant", Stats: &webmaster.RoundStats{Elapsed: time.Second},
		ToolCalls: []webmaster.ToolCall{
			{Name: "say", Arguments: `{"text":"ADMINSAY"}`},
			{Name: "edit", Arguments: `{}`},
		},
	})
	h.SetDraftForTest(webmaster.Draft{
		Reasoning: "ADMINTHOUGHT",
		Calls:     []webmaster.ToolCall{{Name: "say", Arguments: `{"text":"ADMINLIVE"}`}},
	})

	event := openProgress(t, h, true).next(t, []string{`id="bd-progress"`})
	for _, leaked := range []string{
		"ADMINSAY", "ADMINLIVE", "ADMINTHOUGHT", "Naps said", "Edited the page",
	} {
		if strings.Contains(event.data, leaked) {
			t.Errorf("the panel carried %q of an admin turn: %s", leaked, event.data)
		}
	}
}

// Adjacent finished rounds with the same label are one row: edit counts and
// times add up, rounds apart stay separate, and a round with a quote is never
// merged.
func TestProgressStreamMergesAdjacentRoundsWithTheSameLabel(t *testing.T) {
	h, _ := setup(t)
	h.BeginRunForTest("post", []string{"Quincy"})
	round := func(elapsed time.Duration, calls ...webmaster.ToolCall) {
		h.AddRunMessageForTest(webmaster.Message{
			Role: "assistant", Stats: &webmaster.RoundStats{Elapsed: elapsed},
			ToolCalls: calls,
		})
	}
	edit := webmaster.ToolCall{Name: "edit", Arguments: `{}`}
	skill := webmaster.ToolCall{Name: "load_skill", Arguments: `{}`}
	say := func(text string) webmaster.ToolCall {
		return webmaster.ToolCall{Name: "say", Arguments: `{"text":"` + text + `"}`}
	}
	round(3*time.Second, edit)
	round(4*time.Second, edit, edit)
	round(time.Second, skill)
	round(5*time.Second, edit)
	round(time.Second, skill)
	round(2*time.Second, skill)
	round(time.Second, say("first line"))
	round(time.Second, say("second line"))
	h.SetDraftForTest(webmaster.Draft{Reasoning: "x"})

	event := openProgress(t, h, true).next(t, []string{`id="bd-progress"`})
	row := func(label, elapsed string) string {
		return `>` + label + `</span><span class="bd-pg-elapsed">` + elapsed + `</span>`
	}
	for _, want := range []string{
		row("Edited the page (3 changes)", "7s"),
		row("Read up on a technique (x2)", "3s"),
		row("Edited the page", "5s"),
		row("Read up on a technique", "1s"),
		"first line", "second line",
	} {
		if !strings.Contains(event.data, want) {
			t.Errorf("the panel is missing %q: %s", want, event.data)
		}
	}
	if got := strings.Count(event.data, ">Naps said<"); got != 2 {
		t.Errorf("quote rounds should stay apart, got %d rows: %s", got, event.data)
	}
}

// The cap counts merged rows, so a long run of one label takes one place.
func TestProgressStreamCapsRowsAfterMerging(t *testing.T) {
	h, _ := setup(t)
	h.BeginRunForTest("post", []string{"Quincy"})
	round := func(calls ...webmaster.ToolCall) {
		h.AddRunMessageForTest(webmaster.Message{
			Role: "assistant", Stats: &webmaster.RoundStats{Elapsed: time.Second},
			ToolCalls: calls,
		})
	}
	call := func(name string) webmaster.ToolCall {
		return webmaster.ToolCall{Name: name, Arguments: `{}`}
	}
	round(call("set_state_schema"))
	round(call("set_journal_schema"))
	for range 4 {
		round(call("load_skill"))
	}
	round(call("edit"))
	round(call("done"))
	round()
	round(call("set_state_schema"))
	h.SetDraftForTest(webmaster.Draft{Reasoning: "x"})

	event := openProgress(t, h, true).next(t, []string{`id="bd-progress"`})
	for _, want := range []string{
		"Read up on a technique (x4)", "Set up the feed", "and 1 earlier steps",
	} {
		if !strings.Contains(event.data, want) {
			t.Errorf("the panel is missing %q: %s", want, event.data)
		}
	}
}

// A round that only loaded a skill gets the generic label.
func TestProgressStreamLabelsASkillRoundGenerically(t *testing.T) {
	h, _ := setup(t)
	h.BeginRunForTest("post", []string{"Quincy"})
	h.AddRunMessageForTest(webmaster.Message{
		Role: "assistant", Stats: &webmaster.RoundStats{Round: 1},
		ToolCalls: []webmaster.ToolCall{{Name: "load_skill", Arguments: `{"name":"SKILLSECRET"}`}},
	})
	h.SetDraftForTest(webmaster.Draft{Reasoning: "x"})
	event := openProgress(
		t,
		h,
		true,
	).next(t, []string{`id="bd-progress"`, "Read up on a technique"})
	if strings.Contains(event.data, "SKILLSECRET") {
		t.Errorf("the skill name leaked: %s", event.data)
	}
}

// The open panel shows the tail of the round being written: whitespace
// collapsed, cut to the cap with a leading ellipsis, escaped, and moving with
// the stream. A finished round keeps none of it, and neither does the
// idle panel.
func TestProgressStreamShowsTheLiveReasoningTail(t *testing.T) {
	h, _ := setup(t)
	h.BeginRunForTest("post", []string{"Quincy"})
	h.SetDraftForTest(webmaster.Draft{
		Reasoning: "OLDHEADMARK " + strings.Repeat("word  \n", 200) + "<script>alert(1)</script>",
	})

	progress := openProgress(t, h, true)
	event := progress.next(
		t,
		[]string{`class="bd-pg-think"`, "&lt;script&gt;alert(1)&lt;/script&gt;"},
	)
	if strings.Contains(event.data, "<script>") || strings.Contains(event.data, "OLDHEADMARK") {
		t.Errorf("the thinking block is not escaped or not cut to its tail: %s", event.data)
	}
	start := strings.Index(event.data, `class="bd-pg-think"`)
	block := event.data[start:]
	block = block[:strings.Index(block, "</div>")]
	if !strings.Contains(block, "</span>…") || !strings.Contains(block, "word word") ||
		strings.Contains(block, "\n") || strings.Contains(block, "  ") {
		t.Errorf("the tail is not collapsed with a leading ellipsis: %s", block)
	}
	text := block[strings.Index(block, "</span>")+len("</span>"):]
	text = strings.NewReplacer("&lt;", "<", "&gt;", ">").Replace(text)
	if got := len([]rune(text)); got != webmaster.MaxThinkingLen+1 {
		t.Errorf("tail is %d runes, want %d and the ellipsis", got, webmaster.MaxThinkingLen)
	}

	h.SetDraftForTest(webmaster.Draft{Reasoning: "NEWTHOUGHTMARK"})
	progress.next(t, []string{"NEWTHOUGHTMARK"})

	h.AddRunMessageForTest(webmaster.Message{Role: "assistant", Reasoning: "FINISHEDMARK"})
	after := progress.next(t, []string{`id="bd-progress"`}, "NEWTHOUGHTMARK")
	if strings.Contains(after.data, "bd-pg-think") || strings.Contains(after.data, "FINISHEDMARK") {
		t.Errorf("a finished round kept its reasoning: %s", after.data)
	}
	h.EndRunForTest()
	idle := progress.next(t, []string{`data-phase="idle"`})
	if strings.Contains(idle.data, "bd-pg-think") {
		t.Errorf("the idle panel shows thinking: %s", idle.data)
	}
}

// An admin instruction may be echoed in the model's reasoning, so its turn
// shows the phase only.
func TestProgressStreamHidesReasoningOnAdminTurns(t *testing.T) {
	h, _ := setup(t)
	h.BeginRunForTest("admin", []string{"admin (ada)"})
	h.SetDraftForTest(webmaster.Draft{Reasoning: "ADMINREASONMARK"})
	progress := openProgress(t, h, true)
	progress.next(t, []string{`id="bd-progress"`, "display:block!important"})
	h.SetDraftForTest(webmaster.Draft{Reasoning: "ADMINREASONMARK more"})
	progress.next(t, []string{`id="bd-progress"`})
	for _, event := range progress.seen {
		if strings.Contains(event.data, "ADMINREASONMARK") ||
			strings.Contains(event.data, "bd-pg-think") {
			t.Errorf("an admin turn showed its reasoning: %s", event.data)
		}
	}
}

// A real turn against the mock model, which streams a line of reasoning
// first: the panel shows no thinking once the turn is over.
func TestProgressStreamShowsMockReasoningDuringARealTurn(t *testing.T) {
	h, _ := setup(t)
	progress := openProgress(t, h, true)
	progress.next(t, []string{`data-phase="idle"`})
	postForm(t, h.CreatePost, "/posts", url.Values{"body": {"mockedit please"}})
	progress.next(t, []string{`id="bd-progress"`, "Naps is working on the page"})
	idle := progress.next(t, []string{`data-phase="idle"`, "recent turns", "changed"})
	if strings.Contains(idle.data, "bd-pg-think") {
		t.Errorf("thinking stayed after the turn ended: %s", idle.data)
	}
}

// Finished turns are listed once a turn is running: their status as a public
// word, and a failed turn's row holds its error.
func TestProgressStreamListsRecentTurns(t *testing.T) {
	h, queries := setup(t)
	live := openLive(t, h, cursor{Version: currentVersion(t, queries)})
	live.next(t, []string{`"shared":`})
	for _, body := range []string{"mockedit please", "mockfail please"} {
		postForm(t, h.CreatePost, "/posts", url.Values{"body": {body}})
		live.next(t, []string{`id="bd-busy"`, "display:block!important"})
		live.next(t, []string{`id="bd-busy"`, "display:none!important"})
	}

	var errorText string
	turns, err := queries.ListChangesets(context.Background(), 5)
	if err != nil {
		t.Fatalf("list changesets: %v", err)
	}
	for _, turn := range turns {
		if turn.Status == "error" {
			errorText = turn.ErrorText
		}
	}
	if errorText == "" {
		t.Fatal("the failing mock turn stored no error text")
	}

	h.BeginRunForTest("post", []string{"Quincy"})
	event := openProgress(t, h, true).next(t, []string{`id="bd-progress"`, "recent turns"})
	for _, want := range []string{"failed", "changed", `data-bd-time="short"`, `datetime="`} {
		if !strings.Contains(event.data, want) {
			t.Errorf("the panel is missing %q: %s", want, event.data)
		}
	}
	if !strings.Contains(event.data, errorText) {
		t.Errorf("the failed turn's row is missing its error %q: %s", errorText, event.data)
	}
}

// A recent post turn opens to its stored reason, collapsed, cut and escaped.
// A failed turn opens to its error, redacted the same way, or to its said
// line when it has no error. An admin instruction's row and a stop's row
// carry no text and cannot open.
func TestProgressStreamShowsTheReasonOfRecentTurns(t *testing.T) {
	h, _ := setup(t)
	ctx := context.Background()
	for _, query := range []string{
		`INSERT INTO turns (kind, status, said) VALUES ('changeset', 'changed', ` +
			`'<b>REASONSHOWN</b>  with   spaces ` + strings.Repeat("ñ", 400) + `')`,
		`INSERT INTO turns (kind, status, body, error_text) VALUES ('changeset', 'error', ` +
			`'ADMINFAILSECRET', 'ADMINERRORSECRET')`,
		`INSERT INTO turns (kind, status, said, error_text) VALUES ('changeset', 'error', ` +
			`'SAIDBEFOREFAIL', 'model failed: <u>ERRSHOWN</u> at https://api.example.com/v1?k=1 ` +
			`with Bearer abcdefghijklmnop and sk-ABCDEFGHIJKLMNOP1234')`,
		`INSERT INTO turns (kind, status, said, error_text) VALUES ('changeset', 'error', ` +
			`'ONLYSAID', '')`,
		`INSERT INTO turns (kind, status, said, error_text) VALUES ('changeset', 'error', ` +
			`'STOPPEDSAID', 'stopped by admin')`,
	} {
		if err := h.ExecForTest(ctx, query); err != nil {
			t.Fatalf("seed turn: %v", err)
		}
	}
	h.BeginRunForTest("post", []string{"Quincy"})
	event := openProgress(t, h, true).next(t, []string{`id="bd-progress"`, "recent turns"})

	if strings.Count(event.data, `class="bd-pg-item"`) != 3 {
		t.Errorf("want three expandable rows: a post turn and two failures: %s", event.data)
	}
	if strings.Count(event.data, `<div class="bd-pg-turn `) != 2 {
		t.Errorf("want the admin turn and the stop as plain rows: %s", event.data)
	}
	for _, want := range []string{
		"&lt;b&gt;REASONSHOWN&lt;/b&gt; with spaces ñ",
		"model failed: &lt;u&gt;ERRSHOWN&lt;/u&gt; at [url] with Bearer [redacted] and [redacted]",
		"no reason recorded",
	} {
		if !strings.Contains(event.data, want) {
			t.Errorf("the panel is missing %q: %s", want, event.data)
		}
	}
	// The reason is cut to MaxReasonLen runes, whitespace collapsed first.
	const lead = "<b>REASONSHOWN</b> with spaces "
	if got := strings.Count(event.data, "ñ"); got != webmaster.MaxReasonLen-len([]rune(lead)) {
		t.Errorf(
			"the reason keeps %d filler runes, want it cut to %d runes",
			got,
			webmaster.MaxReasonLen,
		)
	}
	for _, leaked := range []string{
		"ADMINFAILSECRET", "ADMINERRORSECRET",
		"SAIDBEFOREFAIL", "STOPPEDSAID", "ONLYSAID", "stopped by admin", "example.com",
		"abcdefghijklmnop", "ABCDEFGHIJKLMNOP1234", "<b>", "<u>",
	} {
		if strings.Contains(event.data, leaked) {
			t.Errorf("the panel carried %q: %s", leaked, event.data)
		}
	}
}

// Only an open panel listens for drafts. The page's live stream and a closed
// popup hold no draft subscription.
func TestOnlyAnOpenPanelListensForDrafts(t *testing.T) {
	h, queries := setup(t)
	openLive(t, h, cursor{Version: currentVersion(t, queries)})
	if got := h.DraftSubscribersForTest(); got != 0 {
		t.Fatalf("draft subscribers = %d with only the live stream open", got)
	}
	h.BeginRunForTest("post", []string{"Quincy"})
	openProgress(t, h, false).next(t, []string{`id="bd-progress"`, "display:none!important"})
	if got := h.DraftSubscribersForTest(); got != 0 {
		t.Fatalf("draft subscribers = %d after a closing request", got)
	}
	opened := openProgress(t, h, true)
	opened.next(t, []string{`id="bd-progress"`, "display:block!important"})
	if got := h.DraftSubscribersForTest(); got != 1 {
		t.Fatalf("draft subscribers = %d with the panel open, want 1", got)
	}
}

// A panel that is open when a real turn runs goes live, then idle with the
// finished turn in the recent list, and goes live again on the next turn, all
// on one stream.
func TestProgressStreamShowsAFinishedTurnAndGoesLiveAgain(t *testing.T) {
	h, _ := setup(t)
	progress := openProgress(t, h, true)
	progress.next(t, []string{`data-phase="idle"`})
	for i := 0; i < 2; i++ {
		postForm(t, h.CreatePost, "/posts", url.Values{"body": {"mockedit please"}})
		progress.next(t, []string{`id="bd-progress"`, "Naps is working on the page"})
		progress.next(t, []string{`data-phase="idle"`, "recent turns", "changed"})
	}
	if got := h.DraftSubscribersForTest(); got != 1 {
		t.Errorf("draft subscribers = %d, want the one open panel", got)
	}
}

// An admin turn shows its phase and no names.
func TestProgressStreamHidesAdminNames(t *testing.T) {
	h, _ := setup(t)
	h.BeginRunForTest("admin", []string{"admin (ada)"})
	event := openProgress(
		t,
		h,
		true,
	).next(t, []string{`id="bd-progress"`, "display:block!important"})
	if strings.Contains(event.data, "(ada)") || strings.Contains(event.data, "Answering") {
		t.Errorf("an admin turn named its sender: %s", event.data)
	}
}

// Closing the popup is a request with the flag off: it answers with a hidden
// panel and holds no subscription.
func TestProgressClosingRequestHidesThePanel(t *testing.T) {
	h, _ := setup(t)
	h.BeginRunForTest("post", []string{"Quincy"})
	before := h.SubscribersForTest()
	closing := openProgress(t, h, false)
	closing.next(t, []string{`id="bd-progress"`, "display:none!important"})
	if got := h.SubscribersForTest(); got != before {
		t.Errorf("subscribers = %d, want %d: a closing request must not subscribe", got, before)
	}
}

// Without a play session the progress stream answers 204, so Datastar stops.
func TestProgressWithoutASessionAnswers204(t *testing.T) {
	h, _ := setup(t)
	rec := httptest.NewRecorder()
	h.Progress(rec, httptest.NewRequest(http.MethodGet, "/progress", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
}

// A markup change reloads open pages, and a page that connects with an old
// version reloads at once.
func TestLiveStreamReloadsOnAMarkupChange(t *testing.T) {
	h, queries := setup(t)
	version := currentVersion(t, queries)
	live := openLive(t, h, cursor{Version: version})
	live.next(t, []string{`"shared":`})

	postForm(t, h.CreatePost, "/posts", url.Values{"body": {"make it matrix"}})
	live.next(t, []string{"bdLive.reload("}, "bdLive.css(")

	late := openLive(t, h, cursor{Version: version})
	late.next(t, []string{"bdLive.reload("})
}

// A reload waits for the visitor to stop typing, so the page has not adopted
// the new version yet. The cursor must stay old; otherwise a stream that dies
// during the wait reconnects with the new version and never reloads.
func TestLiveStreamKeepsTheOldVersionWhileAReloadWaits(t *testing.T) {
	h, queries := setup(t)
	old := currentVersion(t, queries)
	live := openLive(t, h, cursor{Version: old})
	live.next(t, []string{`"shared":`})

	postForm(t, h.CreatePost, "/posts", url.Values{"body": {"make it matrix"}})

	// The post cursor patch and the rewrite's reload can arrive in either
	// order when the model beats the stream. Collect both.
	var signals struct {
		BD cursor `json:"_bd"`
	}
	var sawReload, sawCursor bool
	deadline := time.After(10 * time.Second)
	for !sawReload || !sawCursor {
		select {
		case event, ok := <-live.events:
			if !ok {
				t.Fatal("stream closed before the reload and the cursor")
			}
			if strings.Contains(event.data, "bdLive.reload(") {
				sawReload = true
			}
			if strings.Contains(event.data, `"_bd":`) {
				raw := strings.TrimSpace(strings.TrimPrefix(event.data, "signals"))
				if err := json.Unmarshal([]byte(raw), &signals); err != nil {
					t.Fatalf("decode cursor: %v: %s", err, event.data)
				}
				sawCursor = true
			}
		case <-deadline:
			t.Fatalf("timed out; reload=%v cursor=%v", sawReload, sawCursor)
		}
	}
	if signals.BD.Version != old {
		t.Fatalf("cursor version = %d, want %d until the page reloads", signals.BD.Version, old)
	}
	if signals.BD.Post != 1 {
		t.Fatalf("cursor post = %d, want 1", signals.BD.Post)
	}
}

// A page that sent no cursor adopts the current version instead of reloading,
// or it would come back without one and reload forever.
func TestLiveStreamAdoptsAMissingVersion(t *testing.T) {
	h, queries := setup(t)
	version := currentVersion(t, queries)
	live := openLive(t, h, cursor{})
	live.next(t, []string{cursorSignal(cursor{Version: version})})
	live.quiet(t, "bdLive.reload(", 300*time.Millisecond)
}

// Shared state is pushed as the $shared signal to every open page. The
// Datastar click that wrote it gets 204, not a redirect to the page.
func TestLiveStreamPushesSharedState(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	seed, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	site, err := queries.CreateSiteVersion(ctx, sqlc.CreateSiteVersionParams{
		Css:         seed.Css,
		Html:        seed.Html,
		StateSchema: `{"likes":{"op":"counter"},"poll":{"op":"choice","options":["yes","no"]}}`,
		Reason:      "test declares state",
	})
	if err != nil {
		t.Fatalf("declare state: %v", err)
	}

	live := openLive(t, h, cursor{Version: site.ID})
	live.next(t, []string{`"shared":{`, `"likes":0`})

	rec := datastarPost(t, h.SetState, "/state/likes", nil, "dave")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("datastar state write: status = %d, want 204", rec.Code)
	}
	live.next(t, []string{`"shared":{`, `"likes":1`})
	live.next(t, []string{"bdLive.state(", `"likes":1`})

	rec = datastarPost(t, h.SetState, "/state/poll?value=yes", nil, "erin")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("choice from the query string: status = %d, want 204", rec.Code)
	}
	live.next(t, []string{`"poll":{"yes":1}`})
}

// Journal rows reach open pages as they are written, so a feed needs no poll.
func TestLiveStreamPushesJournalRows(t *testing.T) {
	h, queries := setup(t)
	declareJournal(t, queries, `{"moves":{"max":10,"rules":1}}`)
	version := currentVersion(t, queries)

	live := openLive(t, h, cursor{Version: version})
	live.next(t, []string{`"shared":`})

	rec := appendJournal(t, h.JournalAppend, "moves", `{"cell":4}`, 0, visitorA)
	if rec.Code != http.StatusOK {
		t.Fatalf("append: status = %d, body %s", rec.Code, rec.Body.String())
	}
	live.next(t, []string{`bd._rows([{"id":1,"key":"moves"`, `"payload":{"cell":4}`})
	live.next(t, []string{cursorSignal(cursor{Version: version, Journal: 1})})

	// A page that reconnects with the cursor gets nothing twice.
	again := openLive(t, h, cursor{Version: version, Journal: 1})
	again.quiet(t, "bd._rows(", 300*time.Millisecond)
}

// One visitor's tabs count once, and the list keeps join order through brief
// disconnects.
func TestLiveStreamTracksPresence(t *testing.T) {
	h, queries := setup(t)
	version := currentVersion(t, queries)

	dave := openLiveAs(t, h, cursor{Version: version}, "dave")
	dave.next(t, []string{`bd._here(["dave"])`})

	erin := openLiveAs(t, h, cursor{Version: version}, "erin")
	dave.next(t, []string{`bd._here(["dave","erin"])`})
	erin.next(t, []string{`bd._here(["dave","erin"])`})

	// A second tab of one visitor is the same visitor, so nothing changes
	// and closing it leaves them present.
	tab := openLiveAs(t, h, cursor{Version: version}, "dave")
	tab.next(t, []string{`bd._here(["dave","erin"])`})
	tab.stop()
	erin.quiet(t, `bd._here(`, 300*time.Millisecond)

	// The last tab gives up the host immediately but has a roster grace.
	dave.stop()
	erin.next(t, []string{`bd._host(true)`})
	erin.quiet(t, `bd._here(`, 100*time.Millisecond)
}

// The host grant belongs to one stream, not one visitor: a second tab of the
// oldest visitor renders rows while the first tab simulates.
func TestLivePresenceHostIsOneStreamPerVisitor(t *testing.T) {
	h, queries := setup(t)
	version := currentVersion(t, queries)

	dave := openLiveAs(t, h, cursor{Version: version}, "dave")
	dave.next(t, []string{`bd._host(true)`})

	tab := openLiveAs(t, h, cursor{Version: version}, "dave")
	tab.next(t, []string{`bd._host(false)`})

	// The older tab keeps the grant, so the new tab changes nothing there.
	dave.quiet(t, `bd._host(`, 300*time.Millisecond)
}

// When the host's stream leaves, the next oldest stream takes the grant. The
// disconnected page cannot keep simulating for the pages still connected.
func TestLivePresenceHostMovesToTheNextStream(t *testing.T) {
	h, queries := setup(t)
	version := currentVersion(t, queries)

	dave := openLiveAs(t, h, cursor{Version: version}, "dave")
	dave.next(t, []string{`bd._host(true)`})
	erin := openLiveAs(t, h, cursor{Version: version}, "erin")
	erin.next(t, []string{`bd._host(false)`})

	dave.stop()
	erin.next(t, []string{`bd._host(true)`})
}

// A peer that stopped reading without closing the connection can block an
// SSE write. Returning from that stream lets the next live tab simulate.
func TestLivePresenceReleasesHostWhenWritesBlock(t *testing.T) {
	h, queries := setup(t)
	version := currentVersion(t, queries)
	hostReady, blocked, exited := make(chan struct{}), make(chan struct{}), make(chan struct{})
	pipe, peer := net.Pipe()
	t.Cleanup(func() { _ = peer.Close() })
	t.Cleanup(func() { _ = pipe.Close() })
	writer := &blockedHostWriter{
		ResponseRecorder: httptest.NewRecorder(),
		conn:             pipe,
		ready:            hostReady,
		blocked:          blocked,
	}
	req := httptest.NewRequest(http.MethodGet, "/live", nil)
	serve := handlers.AuthForTest(h, http.HandlerFunc(h.Live), "dave", "dave", false)
	go func() {
		defer close(exited)
		serve.ServeHTTP(writer, req)
	}()
	select {
	case <-hostReady:
	case <-time.After(time.Second):
		t.Fatal("initial host grant did not arrive")
	}
	guest := openLiveAs(t, h, cursor{Version: version}, "erin")
	select {
	case <-blocked:
	case <-time.After(time.Second):
		t.Fatal("the roster update did not reach the blocked writer")
	}
	select {
	case <-exited:
	case <-time.After(time.Second):
		t.Fatal("a blocked write kept the host stream open")
	}
	guest.next(t, []string{`bd._host(true)`})
}

type blockedHostWriter struct {
	*httptest.ResponseRecorder
	conn    net.Conn
	ready   chan struct{}
	blocked chan struct{}
}

func (w *blockedHostWriter) Write(p []byte) (int, error) {
	switch {
	case strings.Contains(string(p), `bd._here(["dave","erin"])`):
		close(w.blocked)
		return w.conn.Write(p)
	case strings.Contains(string(p), `bd._host(true)`):
		close(w.ready)
	}
	return w.ResponseRecorder.Write(p)
}

func (w *blockedHostWriter) SetWriteDeadline(deadline time.Time) error {
	if !deadline.IsZero() {
		deadline = time.Now().Add(100 * time.Millisecond)
	}
	return w.conn.SetWriteDeadline(deadline)
}

// A reconnect joins at the tail, so the page that took over keeps the grant
// and the returning tab renders rows.
func TestLivePresenceReconnectDoesNotMakeTwoHosts(t *testing.T) {
	h, queries := setup(t)
	version := currentVersion(t, queries)

	dave := openLiveAs(t, h, cursor{Version: version}, "dave")
	dave.next(t, []string{`bd._host(true)`})
	erin := openLiveAs(t, h, cursor{Version: version}, "erin")
	erin.next(t, []string{`bd._host(false)`})

	dave.stop()
	erin.next(t, []string{`bd._host(true)`})
	erin.quiet(t, `bd._here(["erin"])`, 100*time.Millisecond)

	again := openLiveAs(t, h, cursor{Version: version}, "dave")
	again.next(t, []string{`bd._here(["dave","erin"])`})
	again.next(t, []string{`bd._host(false)`})
	erin.quiet(t, `bd._host(`, 300*time.Millisecond)
}

// Closing one tab does not reorder the roster: a visitor who stays present
// keeps the place of their first join.
func TestLivePresenceKeepsRosterPlaceWhenATabCloses(t *testing.T) {
	h, queries := setup(t)
	version := currentVersion(t, queries)

	dave := openLiveAs(t, h, cursor{Version: version}, "dave")
	dave.next(t, []string{`bd._host(true)`})
	erin := openLiveAs(t, h, cursor{Version: version}, "erin")
	erin.next(t, []string{`bd._here(["dave","erin"])`})
	tab := openLiveAs(t, h, cursor{Version: version}, "dave")
	tab.next(t, []string{`bd._here(["dave","erin"])`})

	// dave's oldest tab goes, but their later tab stays open.
	dave.stop()

	// A page opening now seeds the roster in identity join order, with dave
	// still ahead of erin and the closed tab counted once.
	cat := openLiveAs(t, h, cursor{Version: version}, "cat")
	cat.next(t, []string{`bd._here(["dave","erin","cat"])`})
}

// The host hears its grant again on the renewal tick, which is what keeps its
// lease alive, and the renewal goes to the host only.
func TestLivePresenceRenewsOnlyTheHostGrant(t *testing.T) {
	h, queries := setup(t)
	version := currentVersion(t, queries)

	host := openLiveAs(t, h, cursor{Version: version}, "dave")
	host.next(t, []string{`bd._host(true)`})
	guest := openLiveAs(t, h, cursor{Version: version}, "erin")
	guest.next(t, []string{`bd._host(false)`})

	host.next(t, []string{`bd._host(true)`})
	guest.quiet(t, `bd._host(`, 300*time.Millisecond)
}

// Admin and progress streams subscribe to the hub but never join presence, so
// closing the play stream still transfers the host grant.
func TestLivePresenceIgnoresAdminAndProgressStreams(t *testing.T) {
	h, queries := setup(t)
	version := currentVersion(t, queries)

	dave := openLiveAs(t, h, cursor{Version: version}, "dave")
	dave.next(t, []string{`bd._here(["dave"])`})
	erin := openLiveAs(t, h, cursor{Version: version}, "erin")
	dave.next(t, []string{`bd._here(["dave","erin"])`})

	progress := openProgress(t, h, true)
	progress.next(t, []string{`id="bd-progress"`})
	admin := openSSE(
		t,
		h.AdminLive,
		"/admin-live?page=overview",
		func(next http.Handler) http.Handler {
			return handlers.AuthForTest(h, next, "dave", "dave", true)
		},
		func(req *http.Request) *http.Request {
			req.Header.Set("Datastar-Request", "true")
			return req
		},
	)
	admin.next(t, []string{"admin-live"})

	dave.stop()
	erin.next(t, []string{`bd._host(true)`})
}

// The served page seeds presence, so bd.here() is right before the stream
// opens. This visitor is last, because their own stream has not joined yet.
func TestIndexSeedsPresence(t *testing.T) {
	h, queries := setup(t)
	version := currentVersion(t, queries)

	erin := openLiveAs(t, h, cursor{Version: version}, "erin")
	erin.next(t, []string{`bd._here(["erin"])`})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = withIdentity(req, "dave")
	rec := httptest.NewRecorder()
	h.Index(rec, req)

	if !strings.Contains(rec.Body.String(), `"here":["erin","dave"]`) {
		t.Fatal("the page does not seed presence with its visitor last")
	}
}

// The stream is for people with a name, like the page. 204 tells Datastar
// not to retry.
func TestLiveStreamNeedsAName(t *testing.T) {
	h, _ := setup(t)
	rec := httptest.NewRecorder()
	h.Live(rec, httptest.NewRequest(http.MethodGet, "/live", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
}

// A plain form post still works without Datastar: it is stored and sent back
// to the page.
func TestAPlainFormPostStillRedirects(t *testing.T) {
	h, _ := setup(t)
	rec := postForm(t, h.CreatePost, "/posts", url.Values{"body": {"plain mocknoop"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
}
