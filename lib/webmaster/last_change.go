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

// lastChangeRunes caps the diff the last change section carries. A page-wide
// rewrite is not an edit, and the model can read the page itself.
const lastChangeRunes = 3000

// LastChange is the version the new posts follow, when a turn wrote it
// recently. The prompt shows what that turn changed, so a post saying it did
// not work can be read against the change it means.
type LastChange struct {
	Version int64
	// Age is how long before the newest trigger post the version was written.
	Age     time.Duration
	Reason  string
	OldHTML string
	NewHTML string
	OldCSS  string
	NewCSS  string
}

// lastChangeText writes the last change section: the version, how long before
// the newest post it landed, the turn's reason, then a line diff of html and
// css against the version before it. A diff over lastChangeRunes is cut and
// marked, so the section cannot crowd out the page.
func lastChangeText(change *LastChange) string {
	var b strings.Builder
	fmt.Fprintf(
		&b,
		"LAST CHANGE:\nversion %d, %s before the newest post. reason: %q\n",
		change.Version,
		lastChangeAge(change.Age),
		change.Reason,
	)
	writeChangeDiff(&b, "html", change.OldHTML, change.NewHTML)
	writeChangeDiff(&b, "css", change.OldCSS, change.NewCSS)

	text := b.String()
	if runes := []rune(text); len(runes) > lastChangeRunes {
		return string(runes[:lastChangeRunes]) + "\n(diff clipped)\n"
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
