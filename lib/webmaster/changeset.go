package webmaster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/shared"
)

// ChangesetRunner asks the model to rewrite the site.
type ChangesetRunner struct {
	client    openai.Client
	model     string
	maxRounds int
	effort    shared.ReasoningEffort
	// idle is how long a round's stream may stay quiet before it is cut and
	// asked for again. stallPause is the wait before that second try.
	idle       IdleLimits
	stallPause time.Duration

	// OnRound, when set, reports the round that is about to run. The admin
	// panel uses it to show progress.
	OnRound func(round int)
	// OnRoundDone reports what one round cost and which tools it called, so a
	// slow changeset can be told apart from a slow model, and a long answer
	// from a slow one.
	OnRoundDone func(stats RoundStats)
	// OnDraft reports the round being written each time the stream adds to
	// it: reasoning, reply text and tool call arguments as they arrive.
	OnDraft func(draft Draft)
	// OnMessage reports each entry as it joins the turn's record, the prompt
	// first, so a watcher can show the conversation before it is stored.
	OnMessage func(message Message)
	// OnSay posts a say call in the room right away, while the turn still
	// runs. Without it say is accepted and goes nowhere.
	OnSay func(ctx context.Context, text string) error
}

// New builds a ChangesetRunner. maxRounds caps how many tool rounds one changeset may
// take; values below one fall back to 50. effort may be empty, or one of
// minimal, low, medium, high, xhigh.
func New(client openai.Client, model string, maxRounds int, effort string) *ChangesetRunner {
	if maxRounds <= 0 {
		maxRounds = 50
	}
	return &ChangesetRunner{
		client:    client,
		model:     model,
		maxRounds: maxRounds,
		effort:    shared.ReasoningEffort(effort),

		idle:       DefaultIdleLimits,
		stallPause: defaultStallPause,
	}
}

// ToolCall is one call the model made, with the result it got back. Kept so
// the admin page can show exactly what happened.
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Result    string `json:"result,omitempty"`
}

// Message is one entry of the conversation sent to the model. Assistant
// entries carry the stats of the round that produced them, and the user entry
// names its sections.
type Message struct {
	Role       string          `json:"role"`
	Content    string          `json:"content,omitempty"`
	Sections   []PromptSection `json:"sections,omitempty"`
	Reasoning  string          `json:"reasoning,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	ToolCalls  []ToolCall      `json:"tool_calls,omitempty"`
	Stats      *RoundStats     `json:"stats,omitempty"`
}

// Result is what one changeset produced. Rounds holds every completion that
// was attempted, including a failed one. DoneRound is the round whose done
// ended the turn, or zero.
type Result struct {
	Site    Site
	Changed bool
	Done    bool
	Reason  string
	// Reply is what done posts in the room, or empty for nothing.
	Reply     string
	Changes   string
	Notes     *string
	Messages  []Message
	Rounds    []RoundStats
	DoneRound int
}

// RoundStats describes one completion. Elapsed covers the model call only.
// The token counts are what the server reported, zero when it reported
// nothing or the call failed. Tools lists the calls in order, and Rejected
// counts the ones the editor refused.
type RoundStats struct {
	Round            int           `json:"round"`
	Elapsed          time.Duration `json:"elapsed_ns"`
	PromptTokens     int64         `json:"prompt_tokens"`
	CachedTokens     int64         `json:"cached_tokens"`
	CompletionTokens int64         `json:"completion_tokens"`
	Tools            []string      `json:"tools,omitempty"`
	Rejected         int           `json:"rejected,omitempty"`
	// ReplyRunes and ReasoningRunes are the size of what the model said, so a
	// log can tell a model that thought long from one that wrote a lot.
	ReplyRunes     int `json:"reply_runes,omitempty"`
	ReasoningRunes int `json:"reasoning_runes,omitempty"`
	// FirstToken is how long the model took to send its first words, so a
	// slow start can be told apart from a long answer.
	FirstToken time.Duration `json:"first_token_ns,omitempty"`
	// FinishReason is the completion's own word for why it stopped: "length"
	// means it ran into the output cap, "stop" means it chose to stop.
	FinishReason string `json:"finish_reason,omitempty"`
	// Outcomes is one clipped line per tool call, in order, so a log shows
	// what each call returned without carrying the full result.
	Outcomes []string `json:"outcomes,omitempty"`
	// Deferred is the reason a done call was pushed back into another round.
	// Empty when the round was not paused.
	Deferred string `json:"deferred,omitempty"`
	// Resampled is set when no call in the round had JSON arguments, so the
	// round was dropped from the conversation and asked for again.
	Resampled bool `json:"resampled,omitempty"`
	// Stalled is set when the round was thrown away because its stream went
	// quiet or ended without a finish reason, and asked for again. Its token
	// counts are zero because they are unknown.
	Stalled bool `json:"stalled,omitempty"`
	// Trace is how the stream looked from the client. See RoundTrace.
	Trace *RoundTrace `json:"trace,omitempty"`
}

// Run asks the model to rewrite the site in response to one trigger. The
// returned Site is the original when nothing changed, so callers can write a
// new version only when Changed is true.
func (m *ChangesetRunner) Run(
	ctx context.Context,
	current Site,
	room Room,
	trigger Post,
) (Result, error) {
	return m.RunPosts(ctx, current, room, []Post{trigger})
}

// RunPosts is Run for a burst that was coalesced into one rewrite. The
// prompt credits every poster instead of pretending one person wrote it all.
func (m *ChangesetRunner) RunPosts(
	ctx context.Context,
	current Site,
	room Room,
	triggers []Post,
) (Result, error) {
	if len(triggers) == 0 {
		triggers = []Post{{Author: "admin"}}
	}
	room.Limits = room.Limits.orDefault()
	maxRounds := m.maxRounds
	if room.Model.MaxRounds > 0 {
		maxRounds = room.Model.MaxRounds
	}
	outputTokens := maxOutputTokens
	if room.Model.MaxOutputTokens > 0 {
		outputTokens = room.Model.MaxOutputTokens
	}
	effort := m.effort
	if room.Model.ReasoningEffortSet {
		effort = shared.ReasoningEffort(room.Model.ReasoningEffort)
	}
	ed := newEditor(current)
	ed.limits = room.Limits
	if m.OnSay != nil {
		ed.say = func(text string) error { return m.OnSay(ctx, text) }
	}
	sys := systemPrompt(room.Limits)
	usr, sections := userPromptSections(current, room, triggers)

	res := Result{Site: current}
	m.record(&res, Message{Role: "system", Content: sys})
	m.record(&res, Message{Role: "user", Content: usr, Sections: sections})

	messages := []openai.ChatCompletionMessageParamUnion{
		openai.SystemMessage(sys),
		openai.UserMessage(usr),
	}

	warned := map[string]bool{}
	// Rounds that arrived entirely as unparseable arguments. They are
	// resampled, never appended to the conversation; the cap is a backstop.
	brokenArgumentRounds := 0
	stoppedBadArguments := false
	// Where the loop stopped when it did not stop on done. A model that
	// answers without a tool call ends the turn in one round no matter how
	// large the budget is, so the reason has to name the round, not the budget.
	proseRound := 0
	truncatedRound := 0
	emptyRound := 0
	// work counts rounds the model got to act on. A resampled or stalled
	// round does not use one up; attempt numbers every request, and the
	// resample and stall caps bound the retries.
	work, attempt, stallStreak := 0, 0, 0
	// toolChoice starts at required. A provider that rejects it outright
	// (some accept only auto) gets the same round resent with auto, and the
	// turn stays on auto from there.
	toolChoice := toolChoiceRequired
	choiceFellBack := false
	// promptSize counts the runes of the text the request carries, so prompt
	// tokens over it is the provider's real ratio.
	promptSize := utf8.RuneCountInString(sys) + utf8.RuneCountInString(usr)
	for work < maxRounds {
		attempt++
		if m.OnRound != nil {
			m.OnRound(attempt)
		}
		roundStart := time.Now()
		params := openai.ChatCompletionNewParams{
			Model:      openai.ChatModel(m.model),
			Messages:   messages,
			Tools:      toolParams(),
			ToolChoice: toolChoice,
			// Without include_usage a stream reports no tokens at all.
			StreamOptions: openai.ChatCompletionStreamOptionsParam{
				IncludeUsage: openai.Bool(true),
			},
			MaxTokens:       openai.Int(int64(outputTokens)),
			Temperature:     openai.Float(0.8),
			ReasoningEffort: effort,
		}
		reply, err := m.complete(ctx, params, attempt)
		if err != nil && !choiceFellBack && toolChoiceRejected(err) {
			choiceFellBack = true
			toolChoice = toolChoiceAuto
			params.ToolChoice = toolChoice
			reply, err = m.complete(ctx, params, attempt)
		}
		stats := RoundStats{
			Round:      attempt,
			Elapsed:    time.Since(roundStart),
			FirstToken: reply.FirstToken,
			Trace:      reply.Trace,
		}
		if stats.Trace != nil {
			stats.Trace.PromptRunes = promptSize
		}
		if err != nil {
			m.reportRound(&res, stats)
			return res, fmt.Errorf("chat completion: %w", err)
		}
		if reply.Stalled || endedWithoutFinish(reply) {
			// The stream went quiet or closed early. Nothing it sent is used,
			// and nothing goes in the conversation: the same request is sent
			// again after a pause, which may land on a healthy backend.
			stats.Stalled = true
			stats.FinishReason = "stalled"
			if !reply.Stalled {
				stats.FinishReason = "no finish reason"
			}
			m.reportRound(&res, stats)
			m.record(&res, Message{Role: "assistant", Stats: &stats})
			stallStreak++
			if stallStreak >= maxStallStreak {
				return res, fmt.Errorf(
					"the model stream failed %d rounds in a row (last: %s)",
					stallStreak, stallCause(reply),
				)
			}
			if err := pause(ctx, m.stallPause); err != nil {
				return res, fmt.Errorf("chat completion: %w", err)
			}
			continue
		}
		stallStreak = 0
		stats.PromptTokens = reply.Usage.PromptTokens
		stats.CachedTokens = cachedTokens(reply.Usage)
		stats.CompletionTokens = reply.Usage.CompletionTokens
		if !reply.Choices {
			emptyRound = attempt
			m.reportRound(&res, stats)
			break
		}

		stats.FinishReason = reply.FinishReason
		entry := Message{
			Role:      "assistant",
			Content:   reply.Content,
			Reasoning: reply.Reasoning,
		}
		stats.ReplyRunes = utf8.RuneCountInString(strings.TrimSpace(reply.Content))
		stats.ReasoningRunes = utf8.RuneCountInString(reply.Reasoning)
		if len(reply.Calls) == 0 {
			proseRound = attempt
			if stats.FinishReason == "length" {
				truncatedRound = attempt
			}
			m.reportRound(&res, stats)
			entry.Stats = &stats
			m.record(&res, entry)
			break
		}

		content := reply.Content
		if strings.Contains(content, providerToolMarkup) {
			// The model's prose can leak the same native markup as its
			// arguments. Keep it in the stored message, but not in the next
			// prompt.
			content = ""
		}
		assistant := openai.ChatCompletionAssistantMessageParam{
			Content: openai.ChatCompletionAssistantMessageParamContentUnion{
				OfString: openai.String(content),
			},
		}
		if reply.HasReasoning {
			// A provider that returns reasoning_content needs it back beside
			// every tool call; DeepSeek's thinking mode rejects the next
			// request without it. Providers that do not return it never see
			// the field.
			assistant.SetExtraFields(map[string]any{"reasoning_content": reply.Reasoning})
		}
		ed.rejected = 0
		ed.badArguments = 0
		// A call cut off by the output cap is not a broken sample: resampling
		// would truncate the same way. It is rejected like any other call, with
		// a message that points at smaller writes.
		truncated := stats.FinishReason == "length"
		for _, record := range reply.Calls {
			assistant.ToolCalls = append(assistant.ToolCalls, toolCallParam(record))
			if truncated && !json.Valid([]byte(record.Arguments)) {
				record.Result = callTruncated
				ed.rejected++
			} else {
				record.Result = ed.run(record.Name, record.Arguments)
			}
			entry.ToolCalls = append(entry.ToolCalls, record)
			stats.Tools = append(stats.Tools, record.Name)
		}
		stats.Rejected = ed.rejected
		allBroken := ed.badArguments == len(entry.ToolCalls)
		stats.Resampled = allBroken
		entry.Stats = &stats

		// A response that calls done next to a rejected call would end the
		// turn before the model sees the rejection. While rounds remain, the
		// turn stays open for one fix. The reason and notes from this done
		// stay as the fallback if the next response never calls done.
		//
		// A page whose posts this turn's edits hid behind an unclosed tag
		// gets the same pause, once. Calling done again keeps the page.
		deferred := ""
		if ed.done && work+1 < maxRounds {
			if ed.rejected > 0 {
				deferred = doneDeferred
			} else {
				problems, _ := ShipProblems(ctx, current, ed.site)
				for _, problem := range problems {
					if warned[problem.check] {
						continue
					}
					warned[problem.check] = true
					deferred = "not finished: " + problem.Message +
						". Fix it and call done again, or call done again to keep the page as it is."
					break
				}
			}
		}
		if deferred != "" {
			ed.done = false
			stats.Deferred = deferred
			for i := range entry.ToolCalls {
				if entry.ToolCalls[i].Name == "done" {
					entry.ToolCalls[i].Result = deferred
				}
			}
		}
		for _, call := range entry.ToolCalls {
			stats.Outcomes = append(stats.Outcomes, outcomeLine(call))
		}
		m.reportRound(&res, stats)

		m.record(&res, entry)
		// A completion where no call parsed is not an edit to fix. Do not put
		// it in the conversation: the next request repeats the one before it,
		// with a fresh sample. The turn's own record keeps the broken round so
		// the admin still shows what arrived.
		if allBroken {
			brokenArgumentRounds++
			if brokenArgumentRounds >= maxBrokenArgumentRounds {
				stoppedBadArguments = true
				break
			}
			continue
		}
		messages = append(
			messages,
			openai.ChatCompletionMessageParamUnion{OfAssistant: &assistant},
		)
		promptSize += utf8.RuneCountInString(content)
		if reply.HasReasoning {
			promptSize += utf8.RuneCountInString(reply.Reasoning)
		}
		for _, call := range entry.ToolCalls {
			messages = append(messages, openai.ToolMessage(call.Result, call.ID))
			promptSize += utf8.RuneCountInString(call.Name) +
				utf8.RuneCountInString(call.Arguments) +
				utf8.RuneCountInString(call.Result)
		}

		if ed.done {
			res.DoneRound = attempt
			break
		}
		work++
	}

	LogScopeFindings(ctx, slog.Default(), introducedScopeFindings(ctx, current, ed.site))

	res.Site = ed.site
	res.Done = ed.done
	res.Notes = ed.notes
	res.Reason = ed.reason
	res.Reply = ed.reply
	// Calls that cancel each other out leave the editor dirty but the page
	// as it was. Only a real difference writes a version.
	if ed.dirty {
		res.Changes = DescribeChanges(current, ed.site)
		if rejected := rejectedCalls(res.Rounds); rejected > 0 && res.Changes != "" {
			// The model does not see its own rejected calls next turn unless
			// the room line counts them.
			res.Changes += fmt.Sprintf(", %d rejected", rejected)
		}
	}
	res.Changed = res.Changes != ""
	if stoppedBadArguments && res.Reason == "" {
		res.Reason = fmt.Sprintf(
			"the model kept sending tool arguments that were not JSON, so the turn stopped after %d broken rounds",
			brokenArgumentRounds,
		)
	}
	// A reply that ran into the output cap is usually half a thought, so the
	// cap is worth naming even when some prose made it out.
	if res.Reason == "" && truncatedRound > 0 {
		res.Reason = fmt.Sprintf(
			"the model hit the %d token output cap in round %d without calling done",
			outputTokens, truncatedRound,
		)
	}
	if res.Reason == "" {
		// A prose reply is the model trying to talk. Keep the last thing it
		// said rather than a mechanical error line.
		for i := len(res.Messages) - 1; i >= 0; i-- {
			message := res.Messages[i]
			if message.Stats != nil && (message.Stats.Resampled || message.Stats.Stalled) {
				// A dropped round can carry the provider's tool markup.
				continue
			}
			content := strings.TrimSpace(message.Content)
			if message.Role == "assistant" && content != "" {
				res.Reason = clip(content, 200)
				break
			}
		}
	}
	if res.Reason == "" {
		switch {
		case proseRound > 0:
			res.Reason = fmt.Sprintf("no tool call in round %d", proseRound)
		case emptyRound > 0:
			res.Reason = fmt.Sprintf("the model returned no choices in round %d", emptyRound)
		default:
			res.Reason = fmt.Sprintf("no done call after %d rounds", work)
		}
	}
	return res, nil
}

// scopeLogLimit is how many scope findings one turn logs. A rewrite can
// introduce many at once, and a record per name would flood the log.
const scopeLogLimit = 20

// callTruncated is the result of a call the output cap cut off.
const callTruncated = "rejected: the reply hit the output cap and this call was cut off. " +
	"Send smaller pieces: use edit for part of a field instead of set_site for all of it."

// endedWithoutFinish reports a stream that closed cleanly with no finish
// reason and nothing usable: no calls, or a call whose arguments are not
// JSON. A round that carries complete calls is kept even if only the finish
// chunk is missing.
func endedWithoutFinish(r reply) bool {
	if !r.Choices {
		// A stream with no chunk at all is broken. One that reports usage but
		// no choices is a provider answering with nothing, handled apart.
		return r.Usage.PromptTokens == 0 && r.Usage.CompletionTokens == 0
	}
	if r.FinishReason != "" {
		return false
	}
	if len(r.Calls) == 0 {
		return true
	}
	for _, call := range r.Calls {
		if !json.Valid([]byte(call.Arguments)) {
			return true
		}
	}
	return false
}

// stallCause says why a round was dropped, for the error that ends a turn.
func stallCause(r reply) string {
	if r.Stalled && r.Trace != nil {
		return fmt.Sprintf("quiet for over %s while %s", r.Trace.StallLimit, r.Trace.StallPhase)
	}
	return "the stream ended empty or with no finish reason"
}

// pause waits for the stall pause plus jitter, or until ctx ends.
func pause(ctx context.Context, base time.Duration) error {
	if base <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(base + time.Duration(rand.Int64N(int64(base))))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// toolChoiceRequired makes every response a tool call. The model's only way
// to talk is done, so a prose reply is always a lost turn. It is safe on every
// round: done ends the loop. toolChoiceAuto is the fallback for providers
// that reject required outright: the round is resent once with it.
var toolChoiceRequired = openai.ChatCompletionToolChoiceOptionUnionParam{
	OfAuto: openai.String(string(openai.ChatCompletionToolChoiceOptionAutoRequired)),
}

var toolChoiceAuto = openai.ChatCompletionToolChoiceOptionUnionParam{
	OfAuto: openai.String(string(openai.ChatCompletionToolChoiceOptionAutoAuto)),
}

// toolChoiceRejected reports whether the provider refused the request over
// tool_choice itself, as opposed to any other bad request.
func toolChoiceRejected(err error) bool {
	var apiErr *openai.Error
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		return false
	}
	return strings.Contains(apiErr.RawJSON(), "tool_choice")
}

// doneDeferred is the result of a done call that shared its response with a
// rejected call.
const doneDeferred = "not finished: a call above was rejected. Fix it, then call done again."

// ShipProblem is a page problem a caller can override.
type ShipProblem struct {
	check   string
	Message string
}

// ShipProblems checks the final page and schemas for both done and publish.
// It also returns all introduced scope findings for the server log.
func ShipProblems(ctx context.Context, current, next Site) ([]ShipProblem, []ScopeFinding) {
	var problems []ShipProblem
	if next.HTML != current.HTML {
		if what := PostsSwallowedBy(next); what != "" && PostsSwallowedBy(current) == "" {
			problems = append(problems, ShipProblem{
				check:   "posts",
				Message: what + " before {{posts}} hides every post",
			})
		}
	}
	if missing := newKeys(MissingJournalKeys(current), MissingJournalKeys(next)); len(missing) > 0 {
		problems = append(problems, ShipProblem{
			check: "journal",
			Message: fmt.Sprintf(
				"no script opens journal key %s with a quoted literal. "+
					"Open it with bd.journal(\"KEY\") or omit it from the schema; its rows remain stored",
				strings.Join(missing, ", "),
			),
		})
	}
	if next.HTML != current.HTML {
		if scripts := CheckPage(next.HTML); len(scripts) > 0 {
			problems = append(
				problems,
				ShipProblem{"scripts", "page scripts: " + strings.Join(scripts, "\n")},
			)
		}
	}
	if problem := schemaPairProblem(current, next); problem != "" {
		problems = append(problems, ShipProblem{"state", problem})
	}
	findings := introducedScopeFindings(ctx, current, next)
	if names := scopeDeferProblem(findings); names != "" {
		problems = append(
			problems,
			ShipProblem{"scope", "the page introduced scope errors: " + names},
		)
	}
	return problems, findings
}

func introducedScopeFindings(ctx context.Context, current, next Site) []ScopeFinding {
	if current.HTML == next.HTML &&
		NormalizeSchema(current.JournalSchema) == NormalizeSchema(next.JournalSchema) {
		return nil
	}
	return NewScopeFindings(ctx, current, next)
}

// LogScopeFindings reports both gating and advisory findings on a shipped page.
func LogScopeFindings(ctx context.Context, logger *slog.Logger, findings []ScopeFinding) {
	for i, finding := range findings {
		if i == scopeLogLimit {
			logger.WarnContext(
				ctx,
				"Page scope problems not shown",
				slog.Int("count", len(findings)-i),
			)
			break
		}
		logger.WarnContext(ctx, "Page scope problem",
			slog.String("rule", finding.Rule),
			slog.String("name", finding.Name),
			slog.Int("line", finding.Line),
		)
	}
}

// scopeDeferLimit is how many introduced findings a deferred done names. The
// log still keeps the rest.
const scopeDeferLimit = 5

// The calls and bindings that name a state key. The patterns ask for the
// literal key, because the runtime needs a literal to open it.
var (
	stateCallOpen = regexp.MustCompile(
		`bd\.state\.(?:add|spend|trade|live|price)\(\s*["']([a-z0-9_-]+)["']`,
	)
	stateMarkOpen  = regexp.MustCompile(`(?:\$shared|\$mine|\$tops)\.([a-z0-9_-]+)`)
	stateRouteOpen = regexp.MustCompile(`\bstate/([a-z0-9_-]+)`)
)

// schemaPairProblem names the state keys this turn's page uses without a
// declaration behind them. It compares against the page the turn started from,
// so a key the page already probed on purpose stays quiet. Journal keys are
// the scope check's journal-key rule, which skips a probe inside a try/catch.
func schemaPairProblem(current, next Site) string {
	keys := newKeys(undeclaredStateKeys(current), undeclaredStateKeys(next))
	if len(keys) == 0 {
		return ""
	}
	return fmt.Sprintf(
		"the page uses state key(s) %s, which the state schema does not declare",
		strings.Join(keys, ", "),
	)
}

// undeclaredStateKeys lists the state keys the page names that the state
// schema does not declare.
func undeclaredStateKeys(site Site) []string {
	declared := ParseStateSchema(site.StateSchema)
	seen := map[string]bool{}
	for _, re := range []*regexp.Regexp{stateCallOpen, stateMarkOpen, stateRouteOpen} {
		for _, key := range openedKeys(re, site.HTML) {
			if _, ok := declared[key]; !ok {
				seen[key] = true
			}
		}
	}
	keys := make([]string, 0, len(seen))
	for key := range seen {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// openedKeys lists the first group of every match, once each and sorted, so a
// message reads the same whatever order the page names its keys.
func openedKeys(re *regexp.Regexp, page string) []string {
	seen := map[string]bool{}
	var keys []string
	for _, match := range re.FindAllStringSubmatch(page, -1) {
		if seen[match[1]] {
			continue
		}
		seen[match[1]] = true
		keys = append(keys, match[1])
	}
	sort.Strings(keys)
	return keys
}

// newKeys returns the names in next that old did not carry.
func newKeys(old, next []string) []string {
	had := make(map[string]bool, len(old))
	for _, key := range old {
		had[key] = true
	}
	var keys []string
	for _, key := range next {
		if !had[key] {
			keys = append(keys, key)
		}
	}
	return keys
}

// scopeDeferProblem names the findings this turn introduced under the rules
// that gate done: an unbound name, a startup read before its declaration, or a
// journal key the schema does not declare. The journal rule skips a probe
// inside a try/catch. time-text and startup-var stay in the log only.
func scopeDeferProblem(findings []ScopeFinding) string {
	var names []string
	more := 0
	for _, finding := range findings {
		switch finding.Rule {
		case scopeNoUndef, scopeStartupTDZ, scopeJournalKey:
		default:
			continue
		}
		if len(names) == scopeDeferLimit {
			more++
			continue
		}
		names = append(names, finding.Rule+" "+finding.Name)
	}
	if len(names) == 0 {
		return ""
	}
	if more > 0 {
		names = append(names, fmt.Sprintf("and %d more", more))
	}
	return strings.Join(names, ", ")
}

// reportRound records one finished completion on the result and tells the
// listener.
func (m *ChangesetRunner) reportRound(res *Result, stats RoundStats) {
	res.Rounds = append(res.Rounds, stats)
	if m.OnRoundDone != nil {
		m.OnRoundDone(stats)
	}
}

// rejectedCalls is how many tool calls the editor refused over the whole
// turn. The room line carries it so the next prompt reports the failure.
func rejectedCalls(rounds []RoundStats) int {
	total := 0
	for _, round := range rounds {
		total += round.Rejected
	}
	return total
}

// record adds one entry to the turn's conversation and tells the listener.
func (m *ChangesetRunner) record(res *Result, message Message) {
	res.Messages = append(res.Messages, message)
	if m.OnMessage != nil {
		m.OnMessage(message)
	}
}

// MaxRounds is the round budget this ChangesetRunner was built with.
func (m *ChangesetRunner) MaxRounds() int { return m.maxRounds }

// Effort is the reasoning effort this ChangesetRunner was built with.
func (m *ChangesetRunner) Effort() string { return string(m.effort) }

// Model is the model id this ChangesetRunner was built with.
func (m *ChangesetRunner) Model() string { return m.model }

// outcomeLine is one tool call as a single log line: the name, then what the
// editor said back, flattened and clipped so the log stays readable. A call
// with broken arguments also shows the start of what arrived, since the
// provider's markup is the clue.
func outcomeLine(call ToolCall) string {
	result := strings.Join(strings.Fields(call.Result), " ")
	line := call.Name + ": " + clip(result, 120)
	if strings.HasPrefix(call.Result, "rejected: arguments") ||
		strings.Contains(call.Result, "tool markup") {
		arguments := strings.Join(strings.Fields(call.Arguments), " ")
		line += " arguments=" + clip(arguments, 60)
	}
	return line
}

// cachedTokens reads the prompt cache hits. OpenAI reports them under
// prompt_tokens_details; DeepSeek's own field is prompt_cache_hit_tokens, which
// the SDK keeps as an extra field.
func cachedTokens(usage openai.CompletionUsage) int64 {
	if cached := usage.PromptTokensDetails.CachedTokens; cached > 0 {
		return cached
	}
	field, ok := usage.JSON.ExtraFields["prompt_cache_hit_tokens"]
	if !ok {
		return 0
	}
	var hits int64
	if err := json.Unmarshal([]byte(field.Raw()), &hits); err != nil {
		return 0
	}
	return hits
}

// toolCallParam rebuilds a tool call for the assistant message that precedes
// its results. Built from the accumulated fields rather than the raw JSON,
// which some OpenAI-compatible servers leave empty.
func toolCallParam(call ToolCall) openai.ChatCompletionMessageToolCallUnionParam {
	arguments := call.Arguments
	if !json.Valid([]byte(arguments)) || strings.Contains(arguments, providerToolMarkup) {
		// A provider can return its native tool markup here instead of JSON.
		// Replaying that text would put the markup in the next prompt, where
		// the model copies it and the turn spirals. The result still says the
		// call was rejected, and the stored call keeps what really arrived.
		arguments = "{}"
	}
	return openai.ChatCompletionMessageToolCallUnionParam{
		OfFunction: &openai.ChatCompletionMessageFunctionToolCallParam{
			ID: call.ID,
			Function: openai.ChatCompletionMessageFunctionToolCallFunctionParam{
				Name:      call.Name,
				Arguments: arguments,
			},
		},
	}
}

// historyPostLen keeps old posts from crowding out the current site in the
// prompt. The trigger post is always sent whole.
const historyPostLen = 280

// clip shortens a string to limit runes, marking the cut.
func clip(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit]) + "..."
}
