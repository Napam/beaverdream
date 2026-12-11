package webmaster

import (
	"strings"
	"testing"
	"time"
)

// The section names the version, its age before the newest post and the turn's
// reason, then the lines the page gained and lost.
func TestLastChangeTextShowsTheChange(t *testing.T) {
	change := &LastChange{
		Version: 12,
		Age:     4 * time.Minute,
		Reason:  "made the sun yellow",
		OldHTML: "<h1>red</h1>\n<p>{{posts}}</p>",
		NewHTML: "<h1>yellow</h1>\n<p>{{posts}}</p>",
	}
	got := lastChangeText(change)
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

func TestLastChangeTextClipsALongDiff(t *testing.T) {
	change := &LastChange{
		Version: 4,
		Age:     30 * time.Second,
		Reason:  "rewrote the page",
		OldHTML: strings.Repeat("old markup line\n", 400),
		NewHTML: strings.Repeat("new markup line\n", 400),
	}
	got := lastChangeText(change)
	if !strings.HasSuffix(got, "(diff clipped)\n") {
		t.Error("a long diff was not marked as clipped")
	}
	if runes := len([]rune(got)); runes > lastChangeRunes+len("\n(diff clipped)\n") {
		t.Errorf("clipped diff is %d runes, over the cap", runes)
	}
}

// A turn that answers a post after its own change carries the change right
// after the new post.
func TestUserPromptShowsTheLastChange(t *testing.T) {
	room := Room{LastChange: &LastChange{
		Version: 12,
		Age:     4 * time.Minute,
		Reason:  "made the sun yellow",
		OldHTML: "<h1>red</h1>\n<p>{{posts}}</p>",
		NewHTML: "<h1>yellow</h1>\n<p>{{posts}}</p>",
		OldCSS:  "h1{color:red}",
		NewCSS:  "h1{color:gold}",
	}}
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
