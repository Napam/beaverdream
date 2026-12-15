package webmaster

import (
	"fmt"
	"strings"
)

// Turn is one thing that happened in the room: a visitor post, a webmaster
// turn, or a server event. ID is the conversation order.
type Turn struct {
	ID     int64
	Kind   string
	Author string
	Body   string
	// Said is the done reason, the webmaster's one log sentence. What it
	// posts in the room is a separate TurnReply row, with the text in Body.
	Said      string
	Changes   string
	Status    string
	VersionID int64
}

// Room is the conversation the webmaster reads before it answers again.
// Summary is the compacted history: one message standing in for everything
// older than Log. Notes are its own private memory, carried forward
// independently. Play is what visitors did on the current version.
// LastChanges are the recent versions the new posts follow, newest first. An
// empty slice leaves the section out.
type Room struct {
	Summary     string
	Log         []Turn
	Notes       string
	Play        *PlayReport
	LastChanges []LastChange
	// Limits are the sizes this turn measures against. Zero means the default.
	Limits Limits
	// Model holds the per-turn model settings. Zero fields mean the runner's
	// configured defaults.
	Model TurnModel
}

// TurnModel is the model settings one turn runs under, read once at turn
// start. ReasoningEffortSet distinguishes an explicit provider default ("")
// from an unset field, which uses the runner's configured effort.
type TurnModel struct {
	MaxRounds          int
	MaxOutputTokens    int
	ReasoningEffort    string
	ReasoningEffortSet bool
}

// RenderLog writes the room as plain text, dropping the oldest lines once it
// passes budget runes. Nothing here is markup: the page stays in the CURRENT
// sections, and full tool calls stay in the admin view. triggerIDs are shown
// in the NEW POST section instead, so they are skipped.
func RenderLog(log []Turn, triggerIDs map[int64]bool, budget int) string {
	lines := logLines(log, triggerIDs)

	total := 0
	first := len(lines)
	for i := len(lines) - 1; i >= 0; i-- {
		total += len([]rune(lines[i])) + 1
		if total > budget {
			break
		}
		first = i
	}
	return strings.Join(lines[first:], "\n")
}

// RenderLogOldest renders the longest oldest prefix of log whose rendered
// lines fit within budget runes, and reports how many turns of log it
// consumed. A turn with no rendered line still counts as consumed, so a
// caller advancing a cursor never stops on it. It stops before adding a line
// that would pass the budget; if even the oldest line is too long, it consumes
// nothing.
func RenderLogOldest(log []Turn, triggerIDs map[int64]bool, budget int) (string, int) {
	var b strings.Builder
	used := 0
	lines := 0
	included := 0
	for i, turn := range log {
		if turn.Kind == TurnPost && triggerIDs[turn.ID] {
			included = i + 1
			continue
		}
		line := renderTurn(turn)
		if line == "" {
			included = i + 1
			continue
		}
		size := len([]rune(line)) + 1
		if used+size > budget {
			break
		}
		if lines > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(line)
		used += size
		lines++
		included = i + 1
	}
	return b.String(), included
}

// LogRunes counts what RenderLog would emit before its budget, so the caller
// can decide whether the uncompacted history is big enough to compact.
func LogRunes(log []Turn, triggerIDs map[int64]bool) int {
	total := 0
	for _, line := range logLines(log, triggerIDs) {
		total += len([]rune(line)) + 1
	}
	return total
}

func logLines(log []Turn, triggerIDs map[int64]bool) []string {
	lines := make([]string, 0, len(log))
	for _, turn := range log {
		if turn.Kind == TurnPost && triggerIDs[turn.ID] {
			continue
		}
		line := renderTurn(turn)
		if line == "" {
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

func renderTurn(turn Turn) string {
	switch turn.Kind {
	case TurnPost:
		author := turn.Author
		if author == "" {
			author = "anon"
		}
		return fmt.Sprintf("#%d %s: %s", turn.ID, author, clip(turn.Body, historyPostLen))

	case TurnChangeset:
		return renderChangesetTurn(turn)

	case TurnReply:
		// Kept whole: a follow-up question needs the full answer it follows.
		return fmt.Sprintf("#%d you replied: %q", turn.ID, clip(turn.Body, MaxReplyLen))

	case TurnHeal, TurnUndo, TurnRestore, TurnPublish, TurnJournal, TurnState:
		return fmt.Sprintf("#%d server: %s", turn.ID, turn.Body)

	case TurnAlert:
		return fmt.Sprintf(
			"#%d browser (reported by a visitor's page): %s",
			turn.ID,
			clip(turn.Body, 200),
		)
	}
	return ""
}

func renderChangesetTurn(turn Turn) string {
	var b strings.Builder
	fmt.Fprintf(&b, "#%d you", turn.ID)
	if turn.VersionID > 0 {
		fmt.Fprintf(&b, " (v%d)", turn.VersionID)
	}
	if body := strings.TrimSpace(turn.Body); body != "" {
		fmt.Fprintf(&b, ", answering admin: %q", clip(body, historyPostLen))
	}
	b.WriteString(": ")

	said := strings.TrimSpace(turn.Said)
	if said == "" {
		said = "(no words)"
	}
	fmt.Fprintf(&b, "%q", said)

	switch {
	case turn.Status == "error":
		b.WriteString(" [failed before writing the page]")
	case turn.Changes != "":
		fmt.Fprintf(&b, " [%s]", turn.Changes)
	case turn.Status == "kept":
		b.WriteString(" [kept the page]")
	case turn.Status == "silent":
		b.WriteString(" [ended without done]")
	default:
		b.WriteString(" [no visible change]")
	}
	return b.String()
}

// DescribeChanges names what a turn changed, for its line in the room log. It
// reports fields, never markup: the log explains the page, the page is the page.
// A changed field carries its byte delta, so a model that ballooned the html
// reads the size it wrote.
func DescribeChanges(before, after Site) string {
	var parts []string
	if before.CSS != after.CSS {
		parts = append(parts, fieldDelta("stylesheet", len(before.CSS), len(after.CSS)))
	}
	if before.HTML != after.HTML {
		parts = append(parts, fieldDelta("html", len(before.HTML), len(after.HTML)))
	}
	if NormalizeSchema(before.StateSchema) != NormalizeSchema(after.StateSchema) {
		parts = append(parts, "shared state")
	}
	if NormalizeSchema(before.JournalSchema) != NormalizeSchema(after.JournalSchema) {
		parts = append(parts, "journal")
	}

	if len(parts) == 0 {
		return ""
	}
	return clip(strings.Join(parts, "; "), 400)
}

// fieldDelta names a changed field and how many bytes it grew or shrank. An
// unchanged size keeps the bare name.
func fieldDelta(name string, before, after int) string {
	if before == after {
		return name
	}
	return fmt.Sprintf("%s %+d bytes", name, after-before)
}

// NormalizeSchema keeps an empty schema equal to the stored default.
func NormalizeSchema(schema string) string {
	if strings.TrimSpace(schema) == "" {
		return "{}"
	}
	return schema
}
