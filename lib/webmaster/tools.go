package webmaster

import (
	"encoding/json"
	"fmt"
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
	// loaded names the skills this turn already returned. Their bodies stay
	// in the conversation, so a second load only points back at them.
	loaded map[string]bool
	// say posts a message in the room while the turn runs. Nil means
	// nobody listens, and say only reports ok.
	say func(text string) error
	// spoke is set once say posted, because a turn says one thing up front
	// and keeps the rest for done's reply.
	spoke bool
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
		if err := json.Unmarshal([]byte(arguments), &in); err != nil {
			return e.argumentsRejected(arguments, err)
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
			if page, err = cleanHTML(*in.HTML); err != nil {
				return "rejected: " + err.Error() + "; nothing was applied"
			}
		}
		if err := checkPageSize(css, page, e.limits.PageBytes); err != nil {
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
			Target string `json:"target"`
			Old    string `json:"old"`
			New    string `json:"new"`
		}
		if err := json.Unmarshal([]byte(arguments), &in); err != nil {
			return e.argumentsRejected(arguments, err)
		}
		return e.edit(in.Target, in.Old, in.New)

	case "set_state_schema":
		var in struct {
			Keys []stateKeyInput `json:"keys"`
		}
		if err := json.Unmarshal([]byte(arguments), &in); err != nil {
			return e.argumentsRejected(arguments, err)
		}
		schema, err := cleanStateSchema(in.Keys)
		if err != nil {
			return "rejected: " + err.Error()
		}
		e.site.StateSchema = schema
		e.dirty = true
		return "ok"

	case "set_journal_schema":
		var in struct {
			Keys []journalKeyInput `json:"keys"`
		}
		if err := json.Unmarshal([]byte(arguments), &in); err != nil {
			return e.argumentsRejected(arguments, err)
		}
		// An omitted rule or max keeps the declared value. Otherwise adding a
		// second key would silently reset the first one and replay its rows.
		// A new rules number skips past every number stored rows carry, so a
		// restore or a key declared again cannot replay an older reducer's
		// rows.
		current := ParseJournalSchema(e.site.JournalSchema)
		var raised []string
		for i := range in.Keys {
			name := strings.TrimSpace(in.Keys[i].Name)
			old, ok := current[name]
			used := e.site.JournalRulesUsed[name]
			rules, bumped, err := journalRules(in.Keys[i].Rules, old, ok, used)
			if err != nil {
				return fmt.Sprintf("rejected: rules for %q %s", name, err.Error())
			}
			if bumped {
				raised = append(raised, fmt.Sprintf(
					"rules for %q raised to %d, because stored rows already carry %d",
					name, rules, used,
				))
			}
			in.Keys[i].Rules = rules
			if ok && in.Keys[i].Max <= 0 {
				in.Keys[i].Max = old.Max
			}
			// latest is opt-in per key and a plain bool cannot tell an omitted
			// flag from false, so an omitted one keeps what the key declared.
			if ok && in.Keys[i].Latest == nil {
				kept := old.Latest
				in.Keys[i].Latest = &kept
			}
		}
		schema, err := cleanJournalSchema(in.Keys)
		if err != nil {
			return "rejected: " + err.Error()
		}
		e.site.JournalSchema = schema
		e.dirty = true
		if len(raised) > 0 {
			return "ok (" + strings.Join(raised, "; ") + ")"
		}
		return "ok"

	case "load_skill":
		var in struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal([]byte(arguments), &in); err != nil {
			return e.argumentsRejected(arguments, err)
		}
		body, ok := skills.Body(in.Name)
		if !ok {
			return fmt.Sprintf(
				"rejected: no skill %q; the skills are %s",
				in.Name, strings.Join(skills.Names(), ", "),
			)
		}
		if e.loaded[in.Name] {
			return fmt.Sprintf(
				"ok: %s was already loaded this turn; use the earlier result",
				in.Name,
			)
		}
		e.loaded[in.Name] = true
		return body

	case "say":
		var in struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal([]byte(arguments), &in); err != nil {
			return e.argumentsRejected(arguments, err)
		}
		text := truncateRunes(strings.TrimSpace(in.Text), MaxSayLen)
		if text == "" {
			return "rejected: say needs text"
		}
		if e.spoke {
			return "rejected: you already said something this turn; put the rest in done's reply"
		}
		if e.say != nil {
			if err := e.say(text); err != nil {
				return "rejected: could not post: " + err.Error()
			}
		}
		e.spoke = true
		return "ok: posted"

	case "done":
		var in struct {
			Reason string  `json:"reason"`
			Reply  string  `json:"reply"`
			Notes  *string `json:"notes"`
		}
		if err := json.Unmarshal([]byte(arguments), &in); err != nil {
			return e.argumentsRejected(arguments, err)
		}
		e.done = true
		e.reason = truncateRunes(strings.TrimSpace(in.Reason), maxReasonLen)
		// A deferred done may be called again after a fix without repeating
		// its reply, so an empty reply keeps the one already given.
		if reply := strings.TrimSpace(in.Reply); reply != "" {
			e.reply = truncateRunes(reply, MaxReplyLen)
		}
		if in.Notes != nil {
			notes := truncateRunes(strings.TrimSpace(*in.Notes), maxNotesLen)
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
