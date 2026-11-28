package webmaster

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
	"unicode"

	"github.com/Napam/beaverdream/lib/webmaster/skills"
)

// StateKey is one model-declared entry in the state schema. Op decides how a
// visitor may change it; the handler owns the actual application.
//
// A counter with Scope "visitor" is a count each visitor owns. Max is then
// the most one visitor can hold and PerHour the most one visitor can gain in
// a rolling hour; 0 means the ceiling. A "recipe" is not a value at all: it
// trades the Cost counts for the Gain counts in one step.
type StateKey struct {
	Op      string           `json:"op"`
	Scope   string           `json:"scope,omitempty"`
	Label   string           `json:"label,omitempty"`
	Max     int64            `json:"max,omitempty"`
	PerHour int64            `json:"per_hour,omitempty"`
	Options []string         `json:"options,omitempty"`
	Cost    map[string]int64 `json:"cost,omitempty"`
	Gain    map[string]int64 `json:"gain,omitempty"`
	// Earn is passive income on a visitor counter: producer counter name to
	// whole units per second for each unit of that producer held.
	Earn map[string]int64 `json:"earn,omitempty"`
	// EarnHours is how many hours of income an absent visitor is credited.
	// 0 with Earn set means DefaultEarnHours.
	EarnHours int `json:"earn_hours,omitempty"`
	// Growth is a recipe's price multiplier per unit held of its gain; 0 or
	// 1 is a flat price.
	Growth float64 `json:"growth,omitempty"`
}

// EarnWindowHours is the offline accrual window of a counter with Earn.
func (k StateKey) EarnWindowHours() int {
	if k.EarnHours <= 0 {
		return DefaultEarnHours
	}
	return k.EarnHours
}

// RecipePrice is ceil(base * growth^held), clamped to MaxVisitorHolding. A
// growth of 1 or less is a flat price. The math is float64 (math.Pow and
// math.Ceil), exact for results under 2^53, which MaxVisitorHolding is.
func RecipePrice(base int64, growth float64, held int64) int64 {
	if base <= 0 {
		return 0
	}
	if growth <= 1 || held <= 0 {
		return min(base, MaxVisitorHolding)
	}
	price := math.Ceil(float64(base) * math.Pow(growth, float64(held)))
	if math.IsNaN(price) || price >= float64(MaxVisitorHolding) {
		return MaxVisitorHolding
	}
	return int64(price)
}

// RecipeTotal sums the n successive prices from held, each clamped like
// RecipePrice, and clamps the sum to MaxVisitorHolding.
func RecipeTotal(base int64, growth float64, held, n int64) int64 {
	var total int64
	for i := range n {
		total += RecipePrice(base, growth, held+i)
		if total >= MaxVisitorHolding {
			return MaxVisitorHolding
		}
	}
	return total
}

// ScopeVisitor marks a counter that every visitor holds on their own.
const ScopeVisitor = "visitor"

// Visitor reports a per-visitor counter.
func (k StateKey) Visitor() bool { return k.Op == "counter" && k.Scope == ScopeVisitor }

// Global reports a value everyone shares: a counter, list or choice.
func (k StateKey) Global() bool { return !k.Visitor() && k.Op != "recipe" }

// HoldingCap is the most one visitor can hold of a visitor counter.
func (k StateKey) HoldingCap() int64 {
	if k.Max <= 0 || k.Max > MaxVisitorHolding {
		return MaxVisitorHolding
	}
	return k.Max
}

// HourCap is the most one visitor can gain of a visitor counter in an hour.
// A counter without per_hour carries no cap, so it reads as the ceiling.
func (k StateKey) HourCap() int64 {
	if k.PerHour <= 0 || k.PerHour > MaxVisitorPerHour {
		return MaxVisitorPerHour
	}
	return k.PerHour
}

// ParseStateSchema reads a stored state schema. A broken one reads as
// empty, so a bad row cannot open writes to undeclared keys.
func ParseStateSchema(raw string) map[string]StateKey {
	schema := make(map[string]StateKey)
	if strings.TrimSpace(raw) == "" {
		return schema
	}
	if err := json.Unmarshal([]byte(raw), &schema); err != nil {
		return make(map[string]StateKey)
	}
	return schema
}

type stateKeyInput struct {
	Name    string           `json:"name"`
	Op      string           `json:"op"`
	Scope   string           `json:"scope"`
	Label   string           `json:"label"`
	Max     int64            `json:"max"`
	PerHour int64            `json:"per_hour"`
	Options []string         `json:"options"`
	Cost    map[string]int64 `json:"cost"`
	Gain    map[string]int64 `json:"gain"`

	Earn      map[string]int64 `json:"earn"`
	EarnHours int              `json:"earn_hours"`
	Growth    float64          `json:"growth"`
}

// editor applies tool calls to a copy of the site. Nothing reaches the
// database until the whole changeset finishes, so a failed round cannot leave a
// half-written page behind.
type editor struct {
	site   Site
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
	return &editor{site: site, loaded: map[string]bool{}}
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
		if err := checkPageSize(css, page); err != nil {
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
		text := truncateRunes(strings.TrimSpace(in.Text), maxSayLen)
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
			e.reply = truncateRunes(reply, maxReplyLen)
		}
		if in.Notes != nil {
			notes := truncateRunes(strings.TrimSpace(*in.Notes), maxNotesLen)
			e.notes = &notes
		}
		return "ok"
	}

	return fmt.Sprintf("rejected: unknown tool %q", name)
}

// edit changes part of one field of the shared page. The result goes through
// the same cleaning as a whole-field write, so an edit cannot produce a page
// that set_site would refuse. A rejected edit leaves the field as it was.
func (e *editor) edit(target, old, replacement string) string {
	var field *string
	var section string
	switch target {
	case targetCSS:
		field, section = &e.site.CSS, "CURRENT STYLESHEET"
	case targetHTML:
		field, section = &e.site.HTML, "CURRENT HTML"
	default:
		return fmt.Sprintf("rejected: unknown target %q, use css or html", target)
	}

	before := len(*field)
	next, spans := applyEditSpans(*field, old, replacement)
	switch {
	case len(spans) == 0:
		return fmt.Sprintf(
			"rejected: old text not found in %s. Copy it exactly from %s, "+
				`use a shorter piece, or use old="" to append.`,
			target, section,
		) + editMissHint(*field, old, target)
	case len(spans) > 1:
		return fmt.Sprintf(
			"rejected: old text matches %d places in %s. "+
				"Include more surrounding text so it matches once.",
			len(spans), target,
		) + editMatchHint(*field, spans)
	}

	var err error
	if target == targetCSS {
		next, err = cleanCSS(next)
	} else {
		next, err = cleanHTML(next)
	}
	if err != nil {
		return "rejected: " + err.Error() + "; the edit was not applied"
	}
	// An edit that brings an over-cap page back toward the cap is progress:
	// refusing it would leave the page stuck over the cap. Only an edit that
	// grows or holds the size is rejected.
	sizeErr := checkPageSizeFor(target, next, e.site)
	shrink := 0
	if sizeErr != nil {
		if len(next) >= before {
			return "rejected: " + sizeErr.Error() + "; the edit was not applied"
		}
		shrink = before - len(next)
	}
	if next == *field {
		return "ok (no change)"
	}
	*field = next
	e.dirty = true
	if sizeErr != nil {
		return fmt.Sprintf(
			"ok (shrunk %d bytes; still %d over the cap)",
			shrink, len(e.site.CSS)+len(e.site.HTML)-maxPageLen,
		)
	}
	return "ok"
}

// checkPageSizeFor measures the page with one field replaced by next, so an
// edit can tell whether it grew or shrank the page.
func checkPageSizeFor(target, next string, site Site) error {
	if target == targetCSS {
		return checkPageSize(next, site.HTML)
	}
	return checkPageSize(site.CSS, next)
}

// editMissHint describes what the field holds near where old should have
// been. A model that copied a section from memory is usually a few characters
// off, so showing the current lines around the longest line of old is more
// useful than repeating the section label.
func editMissHint(field, old, target string) string {
	lines := strings.Split(field, "\n")
	anchor := longestLine(old)
	var anchors []string
	if head := truncateRunes(strings.TrimSpace(anchor), 24); head != "" {
		anchors = append(anchors, head)
		words := strings.Fields(anchor)
		if len(words) > 6 {
			words = words[:6]
		}
		if joined := strings.Join(words, " "); joined != "" && joined != head {
			anchors = append(anchors, joined)
		}
	}
	for _, anchor := range anchors {
		if len([]rune(anchor)) < 4 {
			continue
		}
		at := strings.Index(field, anchor)
		if at < 0 {
			continue
		}
		line := 1 + strings.Count(field[:at], "\n")
		first, last := max(1, line-2), min(len(lines), line+2)
		var b strings.Builder
		for n := first; n <= last; n++ {
			fmt.Fprintf(&b, "\n%d: %s", n, clip(strings.TrimSpace(lines[n-1]), 120))
		}
		return "\nThe %s now reads:" + clip(b.String(), 600)
	}
	return fmt.Sprintf(
		"\nThe %s has %d lines; copy a shorter piece that appears once, "+
			`or use old="" to append.`,
		target, len(lines),
	)
}

// editMatchHint lists where an ambiguous old matched, so the model can add
// the text that tells the places apart.
func editMatchHint(field string, spans []editSpan) string {
	lines := strings.Split(field, "\n")
	var b strings.Builder
	const shown = 5
	for i, span := range spans {
		if i == shown {
			fmt.Fprintf(&b, "\n... and %d more", len(spans)-shown)
			break
		}
		line := 1 + strings.Count(field[:span.start], "\n")
		fmt.Fprintf(&b, "\nline %d: %s", line, clip(strings.TrimSpace(lines[line-1]), 120))
	}
	return b.String()
}

// longestLine is the line of old with the most runes, which is the most
// likely piece to still appear in the field.
func longestLine(text string) string {
	longest := ""
	for _, line := range strings.Split(text, "\n") {
		if len([]rune(line)) > len([]rune(longest)) {
			longest = line
		}
	}
	return longest
}

// editSpan is one place old matched field, as a byte range. The replacement
// goes where the span is, so a hint can name the line without re-searching.
type editSpan struct{ start, end int }

// applyEdit replaces the one place old appears in field and reports how many
// places matched; the returned text is only meaningful when that is 1. An
// empty old appends replacement on a new line.
func applyEdit(field, old, replacement string) (string, int) {
	next, spans := applyEditSpans(field, old, replacement)
	return next, len(spans)
}

// applyEditSpans is applyEdit, with every match's range so the caller can
// show an ambiguous or missing anchor's surroundings.
//
// Models often copy a section with different indentation, line breaks or
// spacing, so matching tries three steps and stops at the first that finds
// anything: the exact text, then any whitespace between words, then optional
// whitespace around { } : ; , and >. Each step matches a superset of the one
// before, so stopping early never turns an ambiguous match into a unique one.
func applyEditSpans(field, old, replacement string) (string, []editSpan) {
	if strings.TrimSpace(old) == "" {
		if strings.TrimSpace(field) == "" {
			return replacement, []editSpan{{0, 0}}
		}
		return field + "\n" + replacement, []editSpan{{len(field), len(field)}}
	}

	var spans []editSpan
	for rest := 0; rest <= len(field); {
		at := strings.Index(field[rest:], old)
		if at < 0 {
			break
		}
		start := rest + at
		spans = append(spans, editSpan{start, start + len(old)})
		rest = start + len(old)
	}
	switch len(spans) {
	case 1:
		span := spans[0]
		return field[:span.start] + replacement + field[span.end:], spans
	case 0:
	default:
		return field, spans
	}

	for _, pattern := range []string{wordPattern(old), punctuationPattern(old)} {
		found := regexp.MustCompile(pattern).FindAllStringIndex(field, -1)
		switch len(found) {
		case 0:
			continue
		case 1:
			span := found[0]
			return field[:span[0]] + replacement + field[span[1]:], []editSpan{{span[0], span[1]}}
		default:
			spans := make([]editSpan, len(found))
			for i, match := range found {
				spans[i] = editSpan{match[0], match[1]}
			}
			return field, spans
		}
	}
	return field, nil
}

// wordPattern matches old with any run of whitespace between its words.
func wordPattern(old string) string {
	words := strings.Fields(old)
	for i, word := range words {
		words[i] = regexp.QuoteMeta(word)
	}
	return strings.Join(words, `\s+`)
}

// editPunctuation is where CSS and markup spacing is a matter of taste.
const editPunctuation = "{}:;,>"

// punctuationPattern is wordPattern that also lets whitespace appear or vanish
// around editPunctuation, so `a { color: red }` matches `a{color:red}`.
func punctuationPattern(old string) string {
	var b strings.Builder
	space := false
	afterPunct := true
	for _, r := range strings.TrimSpace(old) {
		switch {
		case unicode.IsSpace(r):
			space = true
		case strings.ContainsRune(editPunctuation, r):
			b.WriteString(`\s*`)
			b.WriteString(regexp.QuoteMeta(string(r)))
			b.WriteString(`\s*`)
			space, afterPunct = false, true
		default:
			if space && !afterPunct {
				b.WriteString(`\s+`)
			}
			b.WriteString(regexp.QuoteMeta(string(r)))
			space, afterPunct = false, false
		}
	}
	// Whitespace at the ends belongs to the neighbors, not to the match, or a
	// replaced rule would swallow the line break after it.
	pattern := strings.TrimPrefix(b.String(), `\s*`)
	return strings.TrimSuffix(pattern, `\s*`)
}

// cleanHTML checks the page body. The posts placeholder is the one structural
// rule: everything around it is the model's. It must appear exactly once: a
// second copy would make a second post list with the same ids, and the live
// stream only patches the first.
func cleanHTML(html string) (string, error) {
	html = strings.TrimSpace(html)
	switch strings.Count(html, PostsPlaceholder) {
	case 0:
		return "", fmt.Errorf("html must contain %s, where the posts go", PostsPlaceholder)
	case 1:
	default:
		return "", fmt.Errorf(
			"html must contain %s exactly once, not in a comment or a script string too",
			PostsPlaceholder,
		)
	}
	return html, nil
}

// cleanStateSchema validates the model's state keys and recipes and stores
// them as one compact JSON object. Only declared keys can be written, so a
// visitor cannot invent state the model did not ask for.
func cleanStateSchema(keys []stateKeyInput) (string, error) {
	if len(keys) > maxStateKeys {
		return "", fmt.Errorf("at most %d state keys and recipes together", maxStateKeys)
	}

	schema := make(map[string]StateKey, len(keys))
	for _, input := range keys {
		name := strings.TrimSpace(input.Name)
		if !validStateName(name) {
			return "", fmt.Errorf("bad state key %q: use lowercase letters, digits, _ or -", name)
		}
		if _, exists := schema[name]; exists {
			return "", fmt.Errorf("duplicate state key %q", name)
		}
		scope := strings.TrimSpace(input.Scope)
		if scope != "" && scope != "global" && scope != ScopeVisitor {
			return "", fmt.Errorf("state key %q: scope is global or visitor", name)
		}
		if scope == ScopeVisitor && input.Op != "counter" {
			return "", fmt.Errorf("state key %q: only a counter can have scope visitor", name)
		}

		if input.Growth != 0 && input.Op != "recipe" {
			return "", fmt.Errorf("state key %q: growth belongs on a recipe", name)
		}
		if input.EarnHours < 0 || input.EarnHours > MaxEarnHours {
			return "", fmt.Errorf("state key %q: earn_hours must be 1 to %d", name, MaxEarnHours)
		}

		key := StateKey{Op: input.Op}
		switch input.Op {
		case "counter":
			if scope == ScopeVisitor {
				key.Scope = ScopeVisitor
				key.Label = truncateRunes(CleanStateValue(input.Label), maxStateLabel)
				key.Max = clampPositive(input.Max, MaxVisitorHolding)
				key.PerHour = clampPositive(input.PerHour, MaxVisitorPerHour)
				if len(input.Earn) > 0 {
					key.Earn = input.Earn
					key.EarnHours = input.EarnHours
				} else if input.EarnHours != 0 {
					return "", fmt.Errorf("state key %q: earn_hours needs earn", name)
				}
			} else if len(input.Earn) > 0 || input.EarnHours != 0 {
				return "", fmt.Errorf(
					"state key %q: earn and earn_hours belong on a counter with scope visitor",
					name,
				)
			}
		case "list":
			key.Max = input.Max
			if key.Max <= 0 {
				key.Max = defaultListMax
			}
			if key.Max > maxStateList {
				key.Max = maxStateList
			}
		case "choice":
			if len(input.Options) < minStateOpts || len(input.Options) > maxStateOpts {
				return "", fmt.Errorf("choice %q needs 2 to %d options", name, maxStateOpts)
			}
			for _, option := range input.Options {
				option = CleanStateValue(option)
				if option == "" {
					return "", fmt.Errorf("choice %q has an empty option", name)
				}
				key.Options = append(key.Options, option)
			}
		case "recipe":
			key.Cost = input.Cost
			key.Gain = input.Gain
			if input.Growth != 0 {
				if math.IsNaN(input.Growth) || input.Growth < 1 || input.Growth > MaxRecipeGrowth {
					return "", fmt.Errorf(
						"recipe %q: growth must be 1.0 to %.1f, or left out for a flat price",
						name,
						MaxRecipeGrowth,
					)
				}
				if input.Growth > 1 {
					key.Growth = input.Growth
				}
			}
		default:
			return "", fmt.Errorf(
				"unknown state op %q, use counter, list, choice or recipe", input.Op)
		}
		schema[name] = key
	}

	// Recipes name visitor counters, which may be declared after them.
	for name, key := range schema {
		if len(key.Earn) > 0 {
			if len(key.Earn) > MaxEarnProducers {
				return "", fmt.Errorf(
					"state key %q: earn takes at most %d producers",
					name,
					MaxEarnProducers,
				)
			}
			for producer, rate := range key.Earn {
				if producer == name || !schema[producer].Visitor() {
					return "", fmt.Errorf(
						"state key %q: earn names %q, which must be another counter with scope visitor",
						name,
						producer,
					)
				}
				if rate < 1 || rate > MaxEarnRate {
					return "", fmt.Errorf(
						"state key %q: earn rate for %q must be 1 to %d a second",
						name,
						producer,
						MaxEarnRate,
					)
				}
			}
		}
		if key.Op != "recipe" {
			continue
		}
		if err := checkRecipeSide(schema, name, "cost", key.Cost); err != nil {
			return "", err
		}
		if err := checkRecipeSide(schema, name, "gain", key.Gain); err != nil {
			return "", err
		}
		for item := range key.Cost {
			if _, ok := key.Gain[item]; ok {
				return "", fmt.Errorf("recipe %q has %q in both cost and gain", name, item)
			}
		}
		if key.Growth > 1 && len(key.Gain) != 1 {
			return "", fmt.Errorf(
				"recipe %q: growth needs exactly one gain key, the thing the price rises with",
				name,
			)
		}
		if key.Growth > 1 {
			for item, amount := range key.Gain {
				if amount != 1 {
					return "", fmt.Errorf(
						"recipe %q: growth needs a gain of exactly 1 of %q",
						name, item,
					)
				}
				if len(schema[item].Earn) > 0 {
					return "", fmt.Errorf(
						"recipe %q: growth cannot price against %q, "+
							"which earns on its own; its price would move between pushes",
						name, item,
					)
				}
			}
		}
		for item, amount := range key.Cost {
			target := schema[item]
			if amount > target.HoldingCap() {
				return "", fmt.Errorf(
					"recipe %q is unreachable: costs %d %q, which holds at most %d",
					name, amount, item, target.HoldingCap())
			}
			if target.PerHour > 0 && len(target.Earn) == 0 && amount > target.PerHour {
				return "", fmt.Errorf(
					"recipe %q is unreachable: costs %d %q, a visitor can gain at most %d an hour",
					name, amount, item, target.PerHour)
			}
		}
	}

	data, err := json.Marshal(schema)
	if err != nil {
		return "", fmt.Errorf("encode state schema: %w", err)
	}
	return string(data), nil
}

func checkRecipeSide(
	schema map[string]StateKey,
	recipe, side string,
	items map[string]int64,
) error {
	if len(items) < 1 || len(items) > maxRecipeSide {
		return fmt.Errorf("recipe %q needs 1 to %d entries in %s", recipe, maxRecipeSide, side)
	}
	for item, amount := range items {
		if !schema[item].Visitor() {
			return fmt.Errorf(
				"recipe %q %s names %q, which is not a counter with scope visitor",
				recipe, side, item)
		}
		if amount < 1 || amount > MaxVisitorAmount {
			return fmt.Errorf(
				"recipe %q %s for %q must be 1 to %d", recipe, side, item, MaxVisitorAmount)
		}
	}
	return nil
}

// clampPositive keeps 0 for "no cap, the ceiling" and clamps anything else
// into 1..ceiling.
func clampPositive(value, ceiling int64) int64 {
	if value <= 0 {
		return 0
	}
	return min(value, ceiling)
}

func validStateName(name string) bool {
	if name == "" || len([]rune(name)) > maxStateName {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case (r == '_' || r == '-') && i > 0:
		default:
			return false
		}
	}
	return true
}

// CleanStateValue keeps visitor state to safe text. The page is trusted to
// display it as text, but stripping angle brackets keeps a careless script
// from turning state into stored HTML.
func CleanStateValue(value string) string {
	value = strings.Map(func(r rune) rune {
		switch r {
		case '<', '>', '"', '\'', '`', 0:
			return -1
		}
		return r
	}, value)
	value = strings.Join(strings.Fields(value), " ")
	return truncateRunes(value, maxStateValue)
}

func cleanCSS(css string) (string, error) {
	return strings.TrimSpace(css), nil
}

// checkPageSize enforces the one cap that covers both fields. The error names
// the overage so the model knows how much to remove instead of guessing.
func checkPageSize(css, html string) error {
	total := len(css) + len(html)
	if total <= maxPageLen {
		return nil
	}
	return fmt.Errorf(
		"page is %d bytes, over the %d cap; remove at least %d bytes",
		total, maxPageLen, total-maxPageLen,
	)
}

func truncateRunes(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit])
}
