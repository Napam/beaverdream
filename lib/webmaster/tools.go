package webmaster

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/Napam/beaverdream/lib/webmaster/skills"
)

// editor applies tool calls to a copy of the site. Nothing reaches the
// database until the whole changeset finishes, so a failed round cannot leave a
// half-written page behind.
type editor struct {
	site   Site
	limits Limits
	reason string
	reply  string
	notes  *string
	done   bool
	dirty  bool
	// rejected counts rejected calls. The loop resets it before each
	// response.
	rejected int
	// badArguments counts calls whose arguments did not parse, so the loop
	// can tell a round of broken tool markup from a round of wrong edits.
	badArguments int
	// terminal is set when a done call was accepted in this response. The
	// loop resets it before each response.
	terminal bool
	// loaded names the skills this turn already returned. Their bodies stay
	// in the conversation, so a second load only points back at them.
	loaded map[string]bool
	// say posts a message in the room while the turn runs. Nil means
	// nobody listens, and say only reports ok.
	say func(text string) error
}

func newEditor(site Site) *editor {
	return &editor{site: site, limits: DefaultLimits(), loaded: map[string]bool{}}
}

// run applies one tool call and returns the text fed back to the model. It
// never returns a Go error: a rejected argument is a normal result the model
// can correct on the next round. Rejections are counted so the loop can tell
// whether a response that called done still has something to fix.
func (e *editor) run(name, arguments string) string {
	result := e.apply(name, arguments)
	if strings.HasPrefix(result, "rejected:") {
		e.rejected++
	}
	return result
}

// argumentsRejected is what a call whose arguments did not parse gets back.
// Broken JSON is a provider failure, so it counts toward the loop's cap: an
// all-bad round is resampled, and a broken call in a mixed round is replayed
// as an empty object. Valid JSON of the wrong shape is a normal model mistake
// the model can fix from the message.
func (e *editor) argumentsRejected(arguments string, err error) string {
	if json.Valid([]byte(arguments)) {
		return "rejected: arguments do not match the schema (" + err.Error() + ")"
	}
	e.badArguments++
	return "rejected: arguments are not valid JSON and were dropped; send them again as one JSON object"
}

// decodeCall reads one tool call's arguments and refuses any field the tool
// does not define. An unknown field is a normal schema mistake, so the result
// names it and shows the corrected call shape the model can send next round.
// An empty result means the arguments are usable.
func (e *editor) decodeCall(tool, arguments string, into any, example string) string {
	dec := json.NewDecoder(strings.NewReader(arguments))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		if field, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
			return fmt.Sprintf(
				"rejected: %s has no field %s; the call takes %s",
				tool, field, example,
			)
		}
		return e.argumentsRejected(arguments, err)
	}
	if strings.TrimSpace(arguments) == "null" {
		return fmt.Sprintf("rejected: %s needs a JSON object; the call takes %s", tool, example)
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return "rejected: arguments carry more than one JSON value; send one object"
	}
	return ""
}

func missingRequired(tool, fields, example string) string {
	return fmt.Sprintf("rejected: %s requires %s; the call takes %s", tool, fields, example)
}

func (e *editor) apply(name, arguments string) string {
	if strings.Contains(arguments, providerToolMarkup) {
		e.badArguments++
		return "rejected: the call carried tool markup, not plain JSON, and was dropped; send it again as one JSON object"
	}
	switch name {
	case "set_site":
		var in struct {
			CSS  *string `json:"css"`
			HTML *string `json:"html"`
		}
		if msg := e.decodeCall(
			"set_site", arguments, &in,
			`{"css":"body{margin:0}","html":"<main>{{posts}}</main>"}`,
		); msg != "" {
			return msg
		}
		if in.CSS == nil && in.HTML == nil {
			return "rejected: set_site needs css, html or both"
		}
		// Both fields are cleaned before either is assigned, so a rejected
		// call leaves the whole page as it was.
		css, page := e.site.CSS, e.site.HTML
		var err error
		if in.CSS != nil {
			if css, err = cleanCSS(*in.CSS); err != nil {
				return "rejected: " + err.Error() + "; nothing was applied"
			}
		}
		if in.HTML != nil {
			if page, err = CleanHTML(*in.HTML); err != nil {
				return "rejected: " + err.Error() + "; nothing was applied"
			}
		}
		if err := CheckPageSize(css, page, e.limits.PageBytes); err != nil {
			return "rejected: " + err.Error() + "; nothing was applied"
		}
		changed := css != e.site.CSS || page != e.site.HTML
		e.site.CSS, e.site.HTML = css, page
		if !changed {
			return "ok (no change)"
		}
		e.dirty = true
		return "ok"

	case "edit":
		var in struct {
			Target *string `json:"target"`
			Old    *string `json:"old"`
			New    *string `json:"new"`
		}
		example := `{"target":"html","old":"<h1>","new":"<h2>"}`
		if msg := e.decodeCall("edit", arguments, &in, example); msg != "" {
			return msg
		}
		if in.Target == nil || in.Old == nil || in.New == nil {
			return missingRequired("edit", "target, old and new", example)
		}
		return e.edit(*in.Target, *in.Old, *in.New)

	case "set_state_schema":
		var in struct {
			Keys *[]StateKeyInput `json:"keys"`
		}
		example := `{"keys":[{"name":"coins","op":"counter","scope":"visitor"}]}`
		if msg := e.decodeCall("set_state_schema", arguments, &in, example); msg != "" {
			return msg
		}
		if in.Keys == nil {
			return missingRequired(
				"set_state_schema",
				"keys (send an empty array to clear the schema)",
				example,
			)
		}
		schema, err := CleanStateSchema(*in.Keys)
		if err != nil {
			return "rejected: " + err.Error()
		}
		e.site.StateSchema = schema
		e.dirty = true
		return "ok"

	case "set_journal_schema":
		var in struct {
			Keys *[]JournalKeyInput `json:"keys"`
		}
		example := `{"keys":[{"name":"moves","max":300,"latest":true}]}`
		if msg := e.decodeCall("set_journal_schema", arguments, &in, example); msg != "" {
			return msg
		}
		if in.Keys == nil {
			return missingRequired(
				"set_journal_schema",
				"keys (send an empty array to clear the schema)",
				example,
			)
		}
		current := e.site
		schema, notes, err := CleanJournalSchema(
			*in.Keys, ParseJournalSchema(current.JournalSchema), current.JournalRulesUsed,
		)
		if err != nil {
			return "rejected: " + err.Error()
		}
		e.site.JournalSchema = schema
		e.dirty = true
		if warning := DroppedJournalWarning(current, e.site); warning != "" {
			notes = append(notes, "warning: "+warning)
		}
		if len(notes) > 0 {
			return "ok (" + strings.Join(notes, "; ") + ")"
		}
		return "ok"

	case "load_skill":
		var in struct {
			Name *string `json:"name"`
		}
		example := `{"name":"controls"}`
		if msg := e.decodeCall("load_skill", arguments, &in, example); msg != "" {
			return msg
		}
		if in.Name == nil {
			return missingRequired("load_skill", "name", example)
		}
		body, ok := skills.Body(*in.Name)
		if !ok {
			return fmt.Sprintf(
				"rejected: no skill %q; the skills are %s",
				*in.Name, strings.Join(skills.Names(), ", "),
			)
		}
		if e.loaded[*in.Name] {
			return fmt.Sprintf(
				"ok: %s was already loaded this turn; use the earlier result",
				*in.Name,
			)
		}
		e.loaded[*in.Name] = true
		return body

	case "say":
		var in struct {
			Text *string `json:"text"`
		}
		example := `{"text":"sure, adding a sun"}`
		if msg := e.decodeCall("say", arguments, &in, example); msg != "" {
			return msg
		}
		if in.Text == nil {
			return missingRequired("say", "text", example)
		}
		text := truncateRunes(strings.TrimSpace(*in.Text), MaxSayLen)
		if text == "" {
			return "rejected: say needs text"
		}
		if e.say != nil {
			if err := e.say(text); err != nil {
				return "rejected: could not post: " + err.Error()
			}
		}
		return "ok: posted. Now work quietly; your next words go in done's reply."

	case "done":
		var in struct {
			Reason *string `json:"reason"`
			Reply  *string `json:"reply"`
			Notes  *string `json:"notes"`
		}
		example := `{"reason":"added a sun","reply":"sun is up"}`
		if msg := e.decodeCall("done", arguments, &in, example); msg != "" {
			return msg
		}
		if in.Reason == nil {
			return missingRequired("done", "reason", example)
		}
		if e.terminal {
			return "rejected: done was already called in this response"
		}
		e.terminal = true
		e.done = true
		e.reason = truncateRunes(strings.TrimSpace(*in.Reason), maxReasonLen)
		// A deferred done may be called again after a fix without repeating
		// its reply, so an empty reply keeps the one already given.
		if in.Reply != nil {
			if reply := strings.TrimSpace(*in.Reply); reply != "" {
				e.reply = truncateRunes(reply, MaxReplyLen)
			}
		}
		if in.Notes != nil {
			notes := truncateRunes(strings.TrimSpace(*in.Notes), MaxNotesLen)
			e.notes = &notes
		}
		return "ok"
	}

	return fmt.Sprintf("rejected: unknown tool %q", name)
}

func truncateRunes(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit])
}
