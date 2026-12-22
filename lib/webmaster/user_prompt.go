package webmaster

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// PromptSection names one stretch of the user prompt by byte offsets. The
// sections tile the prompt in order, so the admin panel can show exactly what
// the model read and how much room each part took.
type PromptSection struct {
	Name  string `json:"name"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}

// promptBuilder is a strings.Builder that marks where each section starts.
// Opening a section closes the one before it.
type promptBuilder struct {
	strings.Builder
	sections []PromptSection
}

func (b *promptBuilder) section(name string) {
	b.close()
	b.sections = append(b.sections, PromptSection{Name: name, Start: b.Len()})
}

func (b *promptBuilder) close() {
	if n := len(b.sections); n > 0 {
		b.sections[n-1].End = b.Len()
	}
}

// userPrompt assembles the compacted history, the current page, the room's
// notes and conversation, and the one new message the model has to answer. The
// page is the big block that changes least, so it comes right after the
// history; the log changes every turn and sits after the notes, and the new
// post comes last. The movement hint follows the new post on pages that
// already move, and the sharing hint on pages with a journal, so neither
// shifts the cached prefix. A recent turn's change sits right after the new
// post, where the post that says it did not work can be read against it.
func userPrompt(site Site, room Room, triggers []Post) string {
	prompt, _ := userPromptSections(site, room, triggers)
	return prompt
}

// userPromptSections is userPrompt with the sections it wrote.
func userPromptSections(site Site, room Room, triggers []Post) (string, []PromptSection) {
	var b promptBuilder

	b.section("compacted history")
	b.WriteString("COMPACTED HISTORY:\n")
	if summary := strings.TrimSpace(room.Summary); summary != "" {
		b.WriteString(summary)
		b.WriteString("\n")
	} else {
		b.WriteString("(nothing compacted yet)\n")
	}

	b.WriteString("\n")
	writePage(&b, site)

	b.WriteString("\n")
	b.section("notes")
	b.WriteString("YOUR NOTES:\n")
	if notes := strings.TrimSpace(room.Notes); notes != "" {
		b.WriteString(notes)
		b.WriteString("\n")
	} else {
		b.WriteString("(none yet)\n")
	}

	triggerIDs := make(map[int64]bool, len(triggers))
	for _, trigger := range triggers {
		triggerIDs[trigger.ID] = true
	}

	b.WriteString("\n")
	b.section("room log")
	b.WriteString("ROOM LOG AFTER THAT, oldest first:\n")
	if log := RenderLog(room.Log, triggerIDs, room.Limits.orDefault().LogRunes); log != "" {
		b.WriteString(log)
		b.WriteString("\n")
	} else {
		b.WriteString("(nothing since the compacted history)\n")
	}

	b.WriteString("\n")
	b.section("new post")
	if len(triggers) == 1 {
		trigger := triggers[0]
		b.WriteString("NEW POST")
		if trigger.ID != 0 {
			fmt.Fprintf(&b.Builder, " #%d", trigger.ID)
		}
		if trigger.Author != "" {
			fmt.Fprintf(&b.Builder, " from %s", trigger.Author)
		}
		b.WriteString(":\n")
		b.WriteString(trigger.Body)
		b.WriteString("\n")
	} else {
		// An admin turn can run between a post and the turn that answers
		// it, so these are not "since the last change".
		fmt.Fprintf(
			&b.Builder,
			"NEW POSTS to answer this turn, oldest first (%d):\n",
			len(triggers),
		)
		for _, trigger := range triggers {
			author := trigger.Author
			if author == "" {
				author = "anon"
			}
			fmt.Fprintf(&b.Builder, "#%d %s: %s\n", trigger.ID, author, trigger.Body)
		}
	}

	if len(room.LastChanges) > 0 {
		b.WriteString("\n")
		b.section("last change")
		b.WriteString(lastChangeText(room.LastChanges))
	}

	if pageMoves(site.HTML) {
		b.WriteString("\n")
		b.section("controls")
		b.WriteString("This page already moves with keys. For changes to movement or combat,\n")
		b.WriteString("send the relevant skill loads with your say, before planning the change.\n")
	}

	if len(ParseJournalSchema(site.JournalSchema)) > 0 {
		b.WriteString("\n")
		b.section("shared")
		b.WriteString("If this edit changes what another visitor sees, does or shares,\n")
		b.WriteString("load multiplayer with your say. Use one path from accepted rows\n")
		b.WriteString("to the screen.\n")
	}

	// The play report comes last, after the hints, so the cached prefix through
	// the new post never moves. It is the only thing the model learns from the
	// browsers running the page it shipped.
	if play := RenderPlay(room.Play); play != "" {
		b.WriteString("\n")
		b.section("play")
		b.WriteString(play)
		b.WriteString("\n")
	}

	b.close()
	return b.String(), b.sections
}

// ToolsRunes is the size of the tool definitions sent with every completion,
// as JSON. They count against the prompt like any message.
func ToolsRunes() int {
	data, err := json.Marshal(toolParams())
	if err != nil {
		return 0
	}
	return utf8.RuneCount(data)
}

// PageRunes is the size of the page sections of the prompt. The compaction
// budget counts it, because the model reads the page on every turn.
func PageRunes(site Site) int {
	return utf8.RuneCountInString(pagePrompt(site))
}

// pagePrompt renders the current page: stylesheet, html, shared state,
// and the plain flag.
func pagePrompt(site Site) string {
	var b promptBuilder
	writePage(&b, site)
	return b.String()
}

// writeHoldings lists the declared visitor counters with what visitors hold,
// then the keys that still hold something but are not declared now, so the
// model reuses a name instead of starting over. It writes nothing on a page
// without either.
func writeHoldings(b *promptBuilder, site Site) {
	schema := ParseStateSchema(site.StateSchema)
	totals := make(map[string]HoldingTotal, len(site.Holdings))
	for _, total := range site.Holdings {
		totals[total.Key] = total
	}
	var declared, hidden []string
	for key, def := range schema {
		if def.Visitor() {
			declared = append(declared, key)
		}
	}
	for key := range totals {
		if !schema[key].Visitor() {
			hidden = append(hidden, key)
		}
	}
	sort.Strings(declared)
	sort.Strings(hidden)

	held := func(key string) string {
		total, ok := totals[key]
		if !ok {
			return "nobody holds any yet"
		}
		return fmt.Sprintf("%d held by %d visitors", total.Total, total.Holders)
	}
	if len(declared) > 0 {
		b.WriteString("visitor keys:\n")
		for _, key := range declared {
			fmt.Fprintf(&b.Builder, "%s (%q): %s\n", key, schema[key].Label, held(key))
		}
	}
	if len(hidden) > 0 {
		b.WriteString("hidden visitor keys, holdings kept until declared again:\n")
		for _, key := range hidden {
			fmt.Fprintf(&b.Builder, "%s: %s\n", key, held(key))
		}
	}
}

// writePage writes the page sections of the prompt.
func writePage(b *promptBuilder, site Site) {
	b.section("stylesheet")
	b.WriteString("CURRENT STYLESHEET:\n")
	if strings.TrimSpace(site.CSS) == "" {
		b.WriteString("(empty, base styles only)\n")
	} else {
		b.WriteString(site.CSS)
		b.WriteString("\n")
	}

	b.WriteString("\n")
	b.section("html")
	b.WriteString("CURRENT HTML:\n" + site.HTML + "\n")

	b.WriteString("\n")
	b.section("shared state")
	b.WriteString("CURRENT SHARED STATE:\n")
	if strings.TrimSpace(site.StateSchema) == "" || strings.TrimSpace(site.StateSchema) == "{}" {
		b.WriteString("(no schema)\n")
	} else {
		b.WriteString("schema: ")
		b.WriteString(site.StateSchema)
		b.WriteString("\n")
		hasGlobal := false
		for _, def := range ParseStateSchema(site.StateSchema) {
			hasGlobal = hasGlobal || def.Global()
		}
		if len(site.Shared) == 0 {
			if hasGlobal {
				b.WriteString("(no values yet)\n")
			}
		} else {
			keys := make([]string, 0, len(site.Shared))
			for key := range site.Shared {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				fmt.Fprintf(&b.Builder, "%s: %s\n", key, site.Shared[key])
			}
		}
	}

	writeHoldings(b, site)

	b.WriteString("\n")
	b.section("journal")
	b.WriteString("CURRENT JOURNAL:\n")
	if strings.TrimSpace(site.JournalSchema) == "" ||
		strings.TrimSpace(site.JournalSchema) == "{}" {
		b.WriteString("(no keys)\n")
	} else {
		b.WriteString("schema: ")
		b.WriteString(site.JournalSchema)
		b.WriteString("\n")
		keys := make([]string, 0, len(site.Journal))
		for key := range site.Journal {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			state := site.Journal[key]
			fmt.Fprintf(
				&b.Builder,
				"%s: match %d, rules %d, %d rows",
				key,
				state.Match,
				state.Rules,
				state.Rows,
			)
			if len(state.Last) > 0 {
				b.WriteString(", newest rows of this match:")
				for _, row := range state.Last {
					row.Payload = promptPayload(row.Payload)
					data, err := json.Marshal(row)
					if err != nil {
						continue
					}
					b.WriteString(" ")
					b.Write(data)
				}
			}
			b.WriteString("\n")
		}
	}

	b.WriteString("\n")
	b.section("flags")
	b.WriteString("WORLD IS PLAIN: ")
	if site.Plain {
		b.WriteString("yes\n")
	} else {
		b.WriteString("no\n")
	}
	fmt.Fprintf(&b.Builder, "CHANGES SINCE THE LAST HEAL: %d\n", site.ChangesSinceHeal)
	b.close()
}

// promptHead is how much of a long payload the prompt shows.
const promptHead = 120

// promptPayload keeps a row of an items key from filling the prompt: a payload
// longer than an ordinary row can be becomes a string with its size and
// start. A payload is always an object, so the string cannot be mistaken for
// one.
func promptPayload(raw json.RawMessage) json.RawMessage {
	if len(raw) <= maxJournalPayload {
		return raw
	}
	text := fmt.Sprintf(
		"%d bytes, starts %s",
		len(raw),
		strings.ToValidUTF8(string(raw[:promptHead]), ""),
	)
	data, err := json.Marshal(text)
	if err != nil {
		return json.RawMessage(`"long payload"`)
	}
	return data
}
