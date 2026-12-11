package webmaster

import (
	"fmt"
	"strings"
	"testing"
)

func TestRenderLogShowsTheWebmastersOwnTurns(t *testing.T) {
	log := []Turn{
		{ID: 1, Kind: TurnPost, Author: "dave", Body: "make it pink"},
		{
			ID: 2, Kind: TurnChangeset, Said: "pink, as asked.",
			Changes: "stylesheet; html", VersionID: 2,
		},
		{ID: 3, Kind: TurnPost, Author: "kit", Body: "ugly"},
		{ID: 4, Kind: TurnChangeset, Said: "kit is wrong.", Status: "kept"},
	}

	got := RenderLog(log, nil, DefaultLimits().LogRunes)
	for _, want := range []string{
		`#1 dave: make it pink`,
		`#2 you (v2): "pink, as asked." [stylesheet; html]`,
		`#3 kit: ugly`,
		`#4 you: "kit is wrong." [kept the page]`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("room log is missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "<") {
		t.Errorf("the room log carries markup:\n%s", got)
	}
}

// A reply is read back once, whole, on its own line after the turn, even
// when it is longer than a post line is clipped to.
func TestRenderLogShowsRepliesWhole(t *testing.T) {
	long := strings.Repeat("dams hold water. ", 30)
	log := []Turn{
		{ID: 1, Kind: TurnPost, Author: "dave", Body: "why dams?"},
		{ID: 2, Kind: TurnChangeset, Said: "answered dave", Status: "kept"},
		{ID: 3, Kind: TurnReply, Author: "webmaster", Body: long},
	}
	got := RenderLog(log, nil, DefaultLimits().LogRunes)
	lines := strings.Split(got, "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[2], "#3 ") {
		t.Fatalf("want the reply as the third line:\n%s", got)
	}
	if !strings.Contains(lines[2], strings.TrimSpace(long)) {
		t.Errorf("reply was clipped:\n%s", lines[2])
	}
	if strings.Count(got, "dams hold water") != 30 {
		t.Errorf("reply appears more than once:\n%s", got)
	}
}

func TestRenderLogSkipsTheTriggerPosts(t *testing.T) {
	log := []Turn{
		{ID: 1, Kind: TurnPost, Author: "dave", Body: "old"},
		{ID: 2, Kind: TurnPost, Author: "kit", Body: "the new one"},
	}

	got := RenderLog(log, map[int64]bool{2: true}, DefaultLimits().LogRunes)
	if strings.Contains(got, "the new one") {
		t.Errorf("trigger post is repeated in the room log:\n%s", got)
	}
	if !strings.Contains(got, "#1 dave: old") {
		t.Errorf("older post disappeared:\n%s", got)
	}
}

func TestRenderLogBudgetDropsOldestFirst(t *testing.T) {
	count := DefaultLimits().LogRunes/200 + 50
	log := make([]Turn, 0, count)
	for i := 1; i <= count; i++ {
		log = append(log, Turn{
			ID:     int64(i),
			Kind:   TurnPost,
			Author: "dave",
			Body:   strings.Repeat("x", 400),
		})
	}

	got := RenderLog(log, nil, DefaultLimits().LogRunes)
	if len([]rune(got)) > DefaultLimits().LogRunes+500 {
		t.Fatalf("room log is over budget: %d runes", len([]rune(got)))
	}
	if strings.Contains(got, "#1 dave") {
		t.Error("the oldest line survived the budget")
	}
	if !strings.Contains(got, fmt.Sprintf("#%d dave", count)) {
		t.Error("the newest line was dropped")
	}
}

func TestDescribeChangesNamesFieldsNotMarkup(t *testing.T) {
	before := Site{
		CSS:  "old",
		HTML: "<h1>old</h1>" + PostsPlaceholder,
	}
	after := Site{
		CSS:  "new",
		HTML: "<h1>old</h1>" + PostsPlaceholder,
	}

	got := DescribeChanges(before, after)
	if got != "stylesheet" {
		t.Errorf("summary = %q, want stylesheet", got)
	}
	if strings.Contains(got, "<") {
		t.Errorf("summary carries markup: %s", got)
	}
}

// A changed field carries its byte delta, so the model reads how big the page
// it wrote became.
func TestDescribeChangesCarriesTheByteDelta(t *testing.T) {
	before := Site{HTML: PostsPlaceholder}
	after := Site{HTML: strings.Repeat("x", 1240) + PostsPlaceholder}

	if got := DescribeChanges(before, after); got != "html +1240 bytes" {
		t.Errorf("summary = %q, want the html delta", got)
	}
	if got := DescribeChanges(after, before); got != "html -1240 bytes" {
		t.Errorf("summary = %q, want the shrink", got)
	}
	if got := DescribeChanges(before, Site{HTML: "<p>" + PostsPlaceholder}); got == "" {
		t.Error("a changed field got no summary")
	}
}

// The room line carries the delta and the rejected calls together, which is
// what the model sees of a turn that fought the editor.
func TestRenderLogShowsTheDeltaAndRejectedCalls(t *testing.T) {
	got := RenderLog([]Turn{{
		ID:        2,
		Kind:      TurnChangeset,
		VersionID: 73,
		Said:      "made it bigger",
		Changes:   "html +1240 bytes, 2 rejected",
	}}, nil, DefaultLimits().LogRunes)
	if !strings.Contains(got, `[html +1240 bytes, 2 rejected]`) {
		t.Errorf("room log = %q, want the delta and the rejected count", got)
	}
}

func TestRenderLogLabelsBrowserErrors(t *testing.T) {
	got := RenderLog([]Turn{{
		ID:   3,
		Kind: TurnAlert,
		Body: "reduce is not a function",
	}}, nil, DefaultLimits().LogRunes)
	want := "#3 browser (reported by a visitor's page): reduce is not a function"
	if !strings.Contains(got, want) {
		t.Fatalf("log = %q, want a line containing %q", got, want)
	}
}

// A cleared journal is a server event in words, with no payloads.
func TestRenderLogShowsAClearedJournal(t *testing.T) {
	got := RenderLog([]Turn{
		{
			ID:   9,
			Kind: TurnJournal,
			Body: `the admin cleared journal "moves" (12 rows, was match 3); it starts empty at match 1`,
		},
	}, nil, DefaultLimits().LogRunes)
	want := `#9 server: the admin cleared journal "moves" (12 rows, was match 3)`
	if !strings.Contains(got, want) {
		t.Fatalf("log = %q, want a line containing %q", got, want)
	}
}

// A failed turn still happened: the say it posted must not look like a change
// that shipped. The line names the failure instead of a missing change.
func TestRenderLogLabelsAFailedTurn(t *testing.T) {
	got := RenderLog([]Turn{
		{ID: 1, Kind: TurnPost, Author: "dave", Body: "add a menu"},
		{ID: 2, Kind: TurnReply, Author: "webmaster", Body: "on it"},
		{ID: 3, Kind: TurnChangeset, Status: "error"},
	}, nil, DefaultLimits().LogRunes)

	want := `#3 you: "(no words)" [failed before writing the page]`
	if !strings.Contains(got, want) {
		t.Fatalf("log = %q, want a line containing %q", got, want)
	}
	if strings.Contains(got, "[no visible change]") {
		t.Errorf("a failed turn looks like an empty one:\n%s", got)
	}
}
