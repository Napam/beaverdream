package webmaster

import (
	"strings"
	"testing"
	"time"
)

// The section names the version, its age before the newest post and the turn's
// reason, then the lines the page gained and lost.
func TestLastChangeTextShowsTheChange(t *testing.T) {
	changes := []LastChange{{
		Version: 12,
		Age:     4 * time.Minute,
		Reason:  "made the sun yellow",
		OldHTML: "<h1>red</h1>\n<p>{{posts}}</p>",
		NewHTML: "<h1>yellow</h1>\n<p>{{posts}}</p>",
	}}
	got := lastChangeText(changes)
	for _, want := range []string{
		"version 12",
		"4m before the newest post",
		`"made the sun yellow"`,
		"-<h1>red</h1>",
		"+<h1>yellow</h1>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("last change is missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "css:") {
		t.Errorf("an unchanged stylesheet was sent:\n%s", got)
	}
}

// Older changes follow the newest one, so a post about the last edit reads
// against the right entry.
func TestLastChangeTextListsNewestFirst(t *testing.T) {
	changes := []LastChange{
		{Version: 12, Age: time.Minute, Reason: "newest", OldHTML: "a", NewHTML: "b"},
		{Version: 11, Age: 2 * time.Minute, Reason: "middle", OldHTML: "b", NewHTML: "c"},
		{Version: 10, Age: 3 * time.Minute, Reason: "oldest", OldHTML: "c", NewHTML: "d"},
	}
	got := lastChangeText(changes)
	newest := strings.Index(got, "version 12")
	middle := strings.Index(got, "version 11")
	oldest := strings.Index(got, "version 10")
	if newest < 0 || middle < newest || oldest < middle {
		t.Errorf("changes are not newest first:\n%s", got)
	}
}

// The whole section clips at the extra room the older changes may use, even
// when every entry is a page-wide rewrite.
func TestLastChangeTextClipsTheWholeSection(t *testing.T) {
	huge := func(version int64) LastChange {
		return LastChange{
			Version: version,
			Age:     30 * time.Second,
			Reason:  "rewrote the page",
			OldHTML: strings.Repeat("old markup line\n", 400),
			NewHTML: strings.Repeat("new markup line\n", 400),
		}
	}
	got := lastChangeText([]LastChange{huge(4), huge(3), huge(2)})
	if runes := len([]rune(got)); runes > lastChangesRunes {
		t.Errorf("section is %d runes, over the %d cap", runes, lastChangesRunes)
	}
	if !strings.Contains(got, "(diff clipped)") {
		t.Error("a long section was not marked as clipped")
	}
}

// Refusal counts are one line each on the entry that carries them, and the
// section says nothing when there are none.
func TestLastChangeTextNamesRefusals(t *testing.T) {
	changes := []LastChange{{
		Version: 12,
		Age:     time.Minute,
		Reason:  "tried the journal",
		Refusals: []Refusal{
			{Key: "moves:slow", N: 3},
			{Key: "gold:not enough", N: 1},
		},
	}}
	got := lastChangeText(changes)
	for _, want := range []string{
		"refused 3x: moves:slow",
		"refused 1x: gold:not enough",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("last change is missing %q:\n%s", want, got)
		}
	}

	plain := lastChangeText([]LastChange{{Version: 12, Age: time.Minute, Reason: "no writes"}})
	if strings.Contains(plain, "refused") {
		t.Errorf("a version with no refusals got a refusal line:\n%s", plain)
	}
}

// A turn that answers a post after its own change carries the change right
// after the new post.
func TestUserPromptShowsTheLastChange(t *testing.T) {
	room := Room{LastChanges: []LastChange{{
		Version: 12,
		Age:     4 * time.Minute,
		Reason:  "made the sun yellow",
		OldHTML: "<h1>red</h1>\n<p>{{posts}}</p>",
		NewHTML: "<h1>yellow</h1>\n<p>{{posts}}</p>",
		OldCSS:  "h1{color:red}",
		NewCSS:  "h1{color:gold}",
	}}}
	prompt, sections := userPromptSections(
		Site{CSS: "h1{color:gold}", HTML: "<h1>yellow</h1>\n<p>{{posts}}</p>"},
		room,
		[]Post{{ID: 9, Author: "dave", Body: "it still looks red"}},
	)

	post := strings.Index(prompt, "NEW POST #9")
	change := strings.Index(prompt, "LAST CHANGE:")
	if post < 0 || change < post {
		t.Errorf("the last change does not follow the new post:\n%s", prompt)
	}
	if !strings.Contains(prompt, `"made the sun yellow"`) {
		t.Errorf("the prompt lost the reason:\n%s", prompt)
	}
	if !strings.Contains(prompt, "-h1{color:red}") || !strings.Contains(prompt, "+h1{color:gold}") {
		t.Errorf("the prompt lost the css change:\n%s", prompt)
	}

	at := 0
	var found bool
	for _, section := range sections {
		if section.Start != at {
			t.Fatalf("section %q starts at %d, want %d", section.Name, section.Start, at)
		}
		at = section.End
		if section.Name == "last change" {
			found = true
		}
	}
	if !found {
		t.Error("the prompt has no last change section")
	}
	if at != len(prompt) {
		t.Errorf("sections end at %d, prompt is %d bytes", at, len(prompt))
	}
}

func TestUserPromptWithoutLastChangeHasNoSection(t *testing.T) {
	prompt, sections := userPromptSections(
		Site{CSS: "body{}", HTML: PostsPlaceholder},
		Room{},
		[]Post{{ID: 9, Author: "dave", Body: "yo"}},
	)
	if strings.Contains(prompt, "LAST CHANGE") {
		t.Errorf("a turn with no recent change got a last change section:\n%s", prompt)
	}
	for _, section := range sections {
		if section.Name == "last change" {
			t.Errorf("unexpected last change section: %+v", section)
		}
	}
}

// The carry-forward refusal entry is metadata about the current page, not a
// model change. It must not take the newest diff's clip room.
func TestLastChangeMetadataKeepsTheNewestDiffCap(t *testing.T) {
	newest := LastChange{
		Version: 11,
		Age:     time.Minute,
		Reason:  "the model's page",
		OldHTML: "<h1>old</h1>",
		NewHTML: strings.Repeat("<h1>new</h1>\n", 150) + "<p>tail marker</p>",
	}
	metadata := LastChange{
		Version:  12,
		Age:      30 * time.Second,
		Reason:   "healed the page",
		Refusals: []Refusal{{Key: "moves:rules", N: 2}},
		Metadata: true,
	}
	got := lastChangeText([]LastChange{metadata, newest})
	if strings.Contains(got, "(diff clipped)") {
		t.Fatalf("the newest model diff was clipped at the refusal entry's cap:\n%s", got)
	}
	if !strings.Contains(got, "refused 2x: moves:rules") {
		t.Errorf("the refusal entry is missing:\n%s", got)
	}
	if !strings.Contains(got, "+<p>tail marker</p>") {
		t.Errorf("the newest model diff lost its last line:\n%s", got)
	}
}
