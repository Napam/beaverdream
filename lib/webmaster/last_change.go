package webmaster

import (
	"fmt"
	"strings"
	"time"
)

// LastChangeWindow is how recently a turn's version must have landed for the
// prompt to show it as the last change: the change is still what the newest
// post is answering.
const LastChangeWindow = 30 * time.Minute

// lastChangeRunes caps the newest change's diff. A page-wide rewrite is not an
// edit, and the model can read the page itself.
const lastChangeRunes = 3000

// lastChangesRunes caps the whole section: the newest change keeps its room,
// and the older ones fit in the stretch above it.
const lastChangesRunes = 4500

// lastChangeCaps clip each entry, newest first. An older change is context for
// the newest one, so it gets a shorter clip.
var lastChangeCaps = [...]int{lastChangeRunes, 800, 500}

// Refusal is one count of a refused write on a version, filed under the page's
// key and the reason it was turned down.
type Refusal struct {
	Key string
	N   int64
}

// LastChange is one version a turn wrote recently. The prompt shows what that
// turn changed, so a post saying it did not work can be read against the change
// it means.
type LastChange struct {
	Version int64
	// Age is how long before the newest trigger post the version was written.
	Age     time.Duration
	Reason  string
	OldHTML string
	NewHTML string
	OldCSS  string
	NewCSS  string
	// Refusals are the current version's refused writes, top first.
	Refusals []Refusal
	// Metadata marks an entry that carries the current carry-forward page's
	// refusals and no model diff. It does not take a model change's clip slot.
	Metadata bool
}

// lastChangeText writes the last change section: each change newest first, with
// the version, how long before the newest post it landed, the turn's reason, any
// refusal counts, then a line diff of html and css against its predecessor. A
// diff over the entry's cap is cut and marked, so the section cannot crowd out
// the page.
func lastChangeText(changes []LastChange) string {
	var b strings.Builder
	b.WriteString("LAST CHANGE:\n")
	// model is the clip slot of the next model change. A metadata entry for a
	// carry-forward page carries refusals only and must not push the newest
	// diff down to a shorter cap.
	model := 0
	for _, change := range changes {
		var entry strings.Builder
		fmt.Fprintf(
			&entry,
			"version %d, %s before the newest post. reason: %q\n",
			change.Version,
			lastChangeAge(change.Age),
			change.Reason,
		)
		for _, refusal := range change.Refusals {
			fmt.Fprintf(&entry, "refused %dx: %s\n", refusal.N, refusal.Key)
		}
		writeChangeDiff(&entry, "html", change.OldHTML, change.NewHTML)
		writeChangeDiff(&entry, "css", change.OldCSS, change.NewCSS)

		text := entry.String()
		clipAt := lastChangeCaps[len(lastChangeCaps)-1]
		if !change.Metadata && model < len(lastChangeCaps) {
			clipAt = lastChangeCaps[model]
			model++
		}
		if runes := []rune(text); len(runes) > clipAt {
			text = string(runes[:clipAt]) + "\n(diff clipped)\n"
		}
		b.WriteString(text)
	}

	text := b.String()
	if runes := []rune(text); len(runes) > lastChangesRunes {
		return string(runes[:lastChangesRunes]) + "\n(diff clipped)\n"
	}
	return text
}

// writeChangeDiff writes one field's hunks and nothing when the turn left the
// field alone, so a css change does not resend the whole html.
func writeChangeDiff(b *strings.Builder, name, before, after string) {
	if before == after {
		return
	}
	b.WriteString(name)
	b.WriteString(":\n")
	for _, line := range diffLines(before, after) {
		b.WriteString(line)
		b.WriteString("\n")
	}
}

// lastChangeAge keeps the version's age short. The window is under an hour,
// so minutes and seconds are all the section needs.
func lastChangeAge(age time.Duration) string {
	if age < time.Minute {
		return fmt.Sprintf("%ds", int(age.Seconds()))
	}
	return fmt.Sprintf("%dm", int(age.Minutes()))
}
