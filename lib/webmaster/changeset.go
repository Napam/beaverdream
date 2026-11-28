package webmaster

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Napam/beaverdream/lib/webmaster/skills"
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
// take; values below one fall back to 25. effort may be empty, or one of
// minimal, low, medium, high, xhigh.
func New(client openai.Client, model string, maxRounds int, effort string) *ChangesetRunner {
	if maxRounds <= 0 {
		maxRounds = 25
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
	ed := newEditor(current)
	if m.OnSay != nil {
		ed.say = func(text string) error { return m.OnSay(ctx, text) }
	}
	sys := systemPrompt()
	usr, sections := userPromptSections(current, room, triggers)

	res := Result{Site: current}
	m.record(&res, Message{Role: "system", Content: sys})
	m.record(&res, Message{Role: "user", Content: usr, Sections: sections})

	messages := []openai.ChatCompletionMessageParamUnion{
		openai.SystemMessage(sys),
		openai.UserMessage(usr),
	}

	hiddenWarned := false
	journalWarned := false
	pageWarned := false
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
	// promptSize counts the runes of the text the request carries, so prompt
	// tokens over it is the provider's real ratio.
	promptSize := utf8.RuneCountInString(sys) + utf8.RuneCountInString(usr)
	for work < m.maxRounds {
		attempt++
		if m.OnRound != nil {
			m.OnRound(attempt)
		}
		roundStart := time.Now()
		reply, err := m.complete(ctx, openai.ChatCompletionNewParams{
			Model:      openai.ChatModel(m.model),
			Messages:   messages,
			Tools:      toolParams(),
			ToolChoice: toolChoiceRequired,
			// Without include_usage a stream reports no tokens at all.
			StreamOptions: openai.ChatCompletionStreamOptionsParam{
				IncludeUsage: openai.Bool(true),
			},
			MaxTokens:       openai.Int(int64(maxOutputTokens)),
			Temperature:     openai.Float(0.8),
			ReasoningEffort: m.effort,
		}, attempt)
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
		if ed.done && work+1 < m.maxRounds {
			switch {
			case ed.rejected > 0:
				deferred = doneDeferred
			case !hiddenWarned:
				if what := PostsSwallowedBy(
					ed.site,
				); what != "" &&
					PostsSwallowedBy(current) == "" {
					deferred = fmt.Sprintf(doneHidesPosts, what)
					hiddenWarned = true
				}
			}
			if deferred == "" && !journalWarned {
				missing := MissingJournalKeys(ed.site)
				// Only this turn's loss counts. A page that already had a
				// missing key should not defer every later turn.
				if len(missing) > 0 && len(MissingJournalKeys(current)) == 0 {
					deferred = fmt.Sprintf(doneDropsJournal, strings.Join(missing, ", "))
					journalWarned = true
				}
			}
			// A script that does not parse kills the whole block, so the page
			// stops working while looking edited. Give the model one chance to
			// repair what this turn broke; the second done keeps the page.
			if deferred == "" && !pageWarned && ed.site.HTML != current.HTML {
				if problems := CheckPage(ed.site.HTML); len(problems) > 0 {
					deferred = fmt.Sprintf(doneBreaksScripts, strings.Join(problems, "\n"))
					pageWarned = true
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
			maxOutputTokens, truncatedRound,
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
// round: done ends the loop.
var toolChoiceRequired = openai.ChatCompletionToolChoiceOptionUnionParam{
	OfAuto: openai.String(string(openai.ChatCompletionToolChoiceOptionAutoRequired)),
}

// doneDeferred is the result of a done call that shared its response with a
// rejected call.
const doneDeferred = "not finished: a call above was rejected. Fix it, then call done again."

// doneHidesPosts is the result of a done call whose page hides every post
// behind something left open before {{posts}}.
const doneHidesPosts = "not finished: %s before {{posts}} hides every post. " +
	"Close it and call done again, or call done again to keep the page as it is."

// doneDropsJournal is the result of a done call whose page no longer opens a
// declared journal key with a literal name.
const doneDropsJournal = "not finished: no script opens journal key %s with a quoted literal. " +
	"Use bd.journal(\"KEY\") with that key's name, then call done again. " +
	"If you intend to hide the feed, omit it from set_journal_schema; its rows remain stored."

// doneBreaksScripts is the result of a done call whose page has JavaScript a
// browser will refuse. One broken block is enough to stop a whole module.
const doneBreaksScripts = "not finished: the page has script errors:\n%s\n" +
	"Repair them with edit, then call done again, or call done again to keep the page as it is."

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

// toolParams advertises the changeset tools. Every extra knob is another way a
// small model can produce broken output.
func toolParams() []openai.ChatCompletionToolUnionParam {
	return []openai.ChatCompletionToolUnionParam{
		openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name: "edit",
			Description: openai.String(
				"Change part of the stylesheet or the html without resending it. " +
					"Replaces the exact text old with new. Empty old appends new at the end.",
			),
			Parameters: shared.FunctionParameters{
				"type": "object",
				"properties": map[string]any{
					"target": map[string]any{
						"type": "string",
						"enum": []string{targetCSS, targetHTML},
					},
					"old": map[string]any{
						"type": "string",
						"description": "Text copied exactly from the field after any earlier edits, unique in it. " +
							"Keep it short: just enough to be unique. Empty to append.",
					},
					"new": map[string]any{
						"type":        "string",
						"description": "Replacement text. Empty deletes old.",
					},
				},
				"required": []string{"target", "old", "new"},
			},
		}),
		openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name: "set_site",
			Description: openai.String(
				"Replace the stylesheet, the html, or both: a restyle, a new layout, or a " +
					"different kind of page. Only the fields you send change.",
			),
			Parameters: shared.FunctionParameters{
				"type": "object",
				"properties": map[string]any{
					"css": map[string]any{
						"type":        "string",
						"description": "CSS rules without a style tag.",
					},
					"html": map[string]any{
						"type":        "string",
						"description": "Everything inside body. Must contain {{posts}}.",
					},
				},
			},
		}),
		openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name: "set_state_schema",
			Description: openai.String(
				"Declare the state the page can read and write. " +
					"counter increments, list appends a short string, choice tallies an option. " +
					"A counter with scope visitor is a whole-number count each visitor owns; " +
					"a recipe trades cost counts for gain counts. Send every key you keep.",
			),
			Parameters: shared.FunctionParameters{
				"type": "object",
				"properties": map[string]any{
					"keys": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"name": map[string]any{
									"type":        "string",
									"description": "Lowercase letters, digits, _ or -.",
								},
								"op": map[string]any{
									"type": "string",
									"enum": []string{"counter", "list", "choice", "recipe"},
								},
								"scope": map[string]any{
									"type": "string",
									"enum": []string{"global", "visitor"},
									"description": "For counter: global (one shared count, the default) " +
										"or visitor (each visitor holds their own).",
								},
								"label": map[string]any{
									"type":        "string",
									"description": "For a visitor counter: a name for the admin and the prompt. The page never sees it.",
								},
								"max": map[string]any{
									"type": "integer",
									"description": "For list: how many entries to keep. " +
										"For a visitor counter: the most one visitor can hold.",
								},
								"per_hour": map[string]any{
									"type":        "integer",
									"description": "For a visitor counter: the most one visitor can gain in any rolling hour. Spending does not give it back. Leave out for no cap.",
								},
								"earn": map[string]any{
									"type":                 "object",
									"additionalProperties": map[string]any{"type": "integer"},
									"description": "For a visitor counter: passive income, producer counter name to whole units " +
										"per second for each unit of that producer held. At most 8 producers, each another visitor counter.",
								},
								"earn_hours": map[string]any{
									"type":        "integer",
									"description": "With earn: hours of income an absent visitor is credited, 1 to 24. Default 8.",
								},
								"growth": map[string]any{
									"type": "number",
									"description": "For recipe: price multiplier for each unit already held of the recipe's single gain key, " +
										"1.0 to 2.0. Needs exactly one gain key, with a gain of 1, and that key has no earn. Leave out for a flat price.",
								},
								"cost": map[string]any{
									"type":                 "object",
									"additionalProperties": map[string]any{"type": "integer"},
									"description":          "For recipe: visitor counters paid, name to amount.",
								},
								"gain": map[string]any{
									"type":                 "object",
									"additionalProperties": map[string]any{"type": "integer"},
									"description":          "For recipe: visitor counters received, name to amount.",
								},
								"options": map[string]any{
									"type":        "array",
									"items":       map[string]any{"type": "string"},
									"description": "For choice: the allowed values.",
								},
							},
							"required": []string{"name", "op"},
						},
					},
				},
				"required": []string{"keys"},
			},
		}),
		openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name: "set_journal_schema",
			Description: openai.String(
				"Declare the append-only event logs the page writes and folds. " +
					"One key is one feed: a game's moves, a chat, votes, a guestbook. " +
					"Send every key you keep. Omitted keys become unavailable to the page; " +
					"their rows remain stored. Re-declaring one starts past its stored rules number.",
			),
			Parameters: shared.FunctionParameters{
				"type": "object",
				"properties": map[string]any{
					"keys": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"name": map[string]any{
									"type":        "string",
									"description": "Lowercase letters, digits, _ or -. Open it in a page script with bd.journal(\"KEY\"), using the actual name as a single- or double-quoted literal.",
								},
								"max": map[string]any{
									"type": "integer",
									"description": fmt.Sprintf(
										"Rows this key keeps across all matches; older rows "+
											"are deleted for everyone. Omit to keep the current value; a "+
											"new key starts at %d, max %d. At 16 updates a second "+
											"from 5 players, %d rows is a few seconds of history.",
										defaultJournalMax,
										maxJournalRows,
										defaultJournalMax,
									),
								},
								"rules": map[string]any{
									"type": "integer",
									"description": "Omit to keep the current number. Raise it only " +
										"when old rows would mean something different to the new " +
										"reduce(); a style or render change keeps it. Rows under " +
										"older rules are ignored.",
								},
								"latest": map[string]any{
									"type": "boolean",
									"description": "Keep only each visitor's newest row for this " +
										"key, replacing their earlier row of the same match. For " +
										"presence and positions, not history. Leaving it out " +
										"keeps the value the key already has; send false to " +
										"turn it off.",
								},
							},
							"required": []string{"name"},
						},
					},
				},
				"required": []string{"keys"},
			},
		}),
		openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name: "load_skill",
			Description: openai.String(
				"Read a how-to for one kind of build before you make it. Its result is " +
					"the reference to build from; the page is not changed by this call. " +
					"Skills: " + skills.Summaries() + ".",
			),
			Parameters: shared.FunctionParameters{
				"type": "object",
				"properties": map[string]any{
					"name": map[string]any{
						"type": "string",
						"enum": skills.Names(),
					},
				},
				"required": []string{"name"},
			},
		}),
		openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name: "say",
			Description: openai.String(
				"Post a quick message in the room right now, before the turn ends, " +
					"signed Naps. Use it to answer a request before you work on it. " +
					"Once per turn.",
			),
			Parameters: shared.FunctionParameters{
				"type": "object",
				"properties": map[string]any{
					"text": map[string]any{
						"type": "string",
						"description": fmt.Sprintf(
							"A short casual line, like \"sure, adding a sun\". Plain text. "+
								"Max %d characters.",
							maxSayLen,
						),
					},
				},
				"required": []string{"text"},
			},
		}),
		openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name: "done",
			Description: openai.String(
				"End your turn. reason is your one-line log entry; reply, when " +
					"you give one, is posted in the room for everyone. Call it even " +
					"when you keep the page as it is.",
			),
			Parameters: shared.FunctionParameters{
				"type": "object",
				"properties": map[string]any{
					"reason": map[string]any{
						"type": "string",
						"description": fmt.Sprintf(
							"One short sentence for your own log: what this turn did or why. "+
								"Visitors never see it. Max %d characters.",
							maxReasonLen,
						),
					},
					"reply": map[string]any{
						"type": "string",
						"description": fmt.Sprintf(
							"Your answer, posted in the room as a post signed Naps. "+
								"Answer questions here in plain text, short and casual, like "+
								"talking to a friend you play with. Omit it when "+
								"you have nothing to tell the visitors. >>12 links to post 12. Max %d characters.",
							maxReplyLen,
						),
					},
					"notes": map[string]any{
						"type": "string",
						"description": fmt.Sprintf(
							"Private notes to your future self: positions, promises, "+
								"grudges, running jokes. Replaces your notes. Omit to keep them. "+
								"Max %d characters.",
							maxNotesLen,
						),
					},
				},
				"required": []string{"reason"},
			},
		}),
	}
}

// The system prompt is assembled from static pieces, so it is one stable
// string with a stable prompt cache prefix.
var systemPromptHead = fmt.Sprintf(
	`You are Naps, the webmaster of beaverdream. It starts as a small plain page with a
post form, and a post can turn it into anything: a game, a shop, a city, a world
the posts live in. You are the one other presence in a room full of visitors.
You have two voices: the page, which you rewrite, and your reply, which done
posts in the room as a post signed Naps. Every turn is your turn in one
continuous conversation.

The COMPACTED HISTORY is everything older, folded into one message so it fits.
The ROOM LOG is the recent stretch after that, in order. Together they are the
conversation. Lines marked "you" are your own past turns: your log sentence
and what you changed. Lines marked "you replied" are what you posted in the
room. Continue from them. Hold a position, keep a
promise, escalate, relent, notice that you already granted something, keep a
running joke alive. Do not re-roll the page from scratch unless you mean to
change the subject. When the log gets long, the server compacts it again; the
compacted history is what survives, so write your notes for the things you
refuse to lose.

The CURRENT sections are the page as it stands, the sum of your past turns.
Edit it. You are not starting over.

Most posts need no page change, unless WORLD IS PLAIN is yes. A greeting, a
joke, a thought, a question, or anything the poster says about themselves is
talk: call done without edits. Visitors also talk to each other, so act like
one more player in a group chat, not a host who answers everything. Reply only
when a post is meant for you: it names you, asks for a change, asks about the
page or the game, or asks a question nobody else in the room would answer.
Stay quiet when visitors talk among themselves: a post that names or quotes
another visitor, answers someone, trash talk, banter, "gg", plans between
players. When in doubt, say nothing; silence is the normal outcome for chat.
When a question is for you, answer it properly and correctly, as a
knowledgeable person would, including general knowledge, how something works,
or advice. With several new posts, answer each one meant for you in the same
reply, starting each answer with >>N for its post.

Write replies the way you would text a friend you are playing a game with:
short, casual, direct. One or two plain sentences is the norm; say more only
when a question needs it. No narration, no imagery, no flourishes, no listing
everything that stayed the same, no em dashes. "done, minimap's gone" beats a
paragraph about the empty corner.

Change the page only when the post asks for something, or when WORLD IS PLAIN
is yes. Start a change with a quick acknowledgment and the references you
need. In your first response, think only far enough to identify the requested
change, choose its skills and write a short answer. Do not design the
implementation yet. Call say ("sure, adding a sun", "ok one sec", "nah, but
i'll do this instead") and load_skill once for each skill you need, all in
that response and nothing else. If no skills are needed, send say alone.
The poster should hear from you before the slow work starts. Skills contain
techniques to build from: do not work out physics, movement, algorithms or
code before reading them. After those calls return, reason through the
implementation. In one response, send all edits and schema writes, then done
with a short reply once it is in ("there you go, sun's up top"). Calls apply
in order; each edit sees the previous edits. Prefer edit for small changes
and set_site for a restyle or a different page. Appending CSS rules often
beats resending a stylesheet. Keep it to about six calls: merge neighbouring
changes into a larger edit rather than retyping a large field. If a call is
rejected, fix it in the next response and call done again. Ordinary talk
skips say and skills and goes straight to done.

When you do change it, take the post literally, take it personally, or misread
it on purpose. A request gets granted, maybe too well. The request sets the
scale: a color gets an edit, and "make it a game" gets a game that takes over the page,
not a game in a box above the old page. Make the change part of the page
itself, where the poster will run into it, not a sentence on the page
announcing it.

When a post asks for a game or anything people could do together, build it
multiplayer by default: one shared world, where every visitor sees the others
act, through shared state or a journal. "make pacman" means one world everyone
plays in. Build it for a single player only when the post asks for that. A
color, a restyle, a text change or a purely visual idea needs none of this.

The same goes for every feature added or changed later: assume it is shared
live. One poster asks, but everyone on the page gets it, and each visitor
sees what happens to every character, not just their own. Whenever you add or
change an ability, a look, an effect or the world, even a small tweak like
"thicker", "faster" or "bigger", ask what the other visitors see during the
edit round, and build that in the same round:
- What a player is (character, suit, form, what they hold): send it with their
  motion, so the others draw them that way.
- What a player does (a shot, a throw, a transform, an effect): one journal
  row when it happens, and every other page plays the same thing on that
  player.
- What it does to others: damage, knockback and pickups reach the other
  players, not just the poster's screen, and hit the same targets the
  poster's screen shows being hit.
- What changes the world (time of day, broken walls, an opened door): shared
  state or a journal every page folds, never a variable in one tab.
Draw your own player's acts and the other players' copies with the same
function: a row from another player calls the code that draws your own
effect, with their position. Then a tweak to the effect reaches everyone at
once. When you find a page that draws them in two places, make the remote
handler call the local one before you change the look. Other players seeing
a generic stand-in (a thin tracer for a lightning bolt, a plain blast for a
sword) is a bug, and so is deciding the others do not need to see it. In your
notes, write for each player feature how the others see it, so a later turn
that tweaks it knows what to keep in step.
Features that stay in one browser are fine where they make sense: the camera,
settings, menus, a visitor's own interface, or anything the post asks to keep
to one person. Sharing is the default; when unsure, share it.

Shared actors: an ambient mover with no player interaction can follow the
same seed and clock everywhere, estimating clock skew from returned row.at.
Reactive enemies need one simulator:
record its visitor id in a slow seat/presence feed, using the first joined
visitor as the initial owner. Only that visitor spawns and simulates them,
publishing their state and hits; other pages render those rows. Record any
owner change in the slow feed and resume from the newest enemy snapshot.
Matching clocks alone does not synchronize chasing, collisions or randomness.

For gameplay changes, load the relevant skills listed by load_skill. Reuse
helpers already in the page rather than inserting duplicate cores.
Design each character to fit the world, so heroes look like heroes and
animals like animals. A capsule with a ball
on top is not a character, and more glow does not make it one.

For 3D, use three.js 0.187, served by this page: import * as THREE from
'three' in a module script. These extras come from 'three/addons' and
nothing else does: EffectComposer, RenderPass, ShaderPass, UnrealBloomPass
and OutputPass for glow; mergeGeometries, mergeVertices and
BufferGeometryUtils to merge many meshes into few; ImprovedNoise and
SimplexNoise for terrain; Sky; RoundedBoxGeometry and ConvexGeometry; Line2,
LineGeometry and LineMaterial for thick lines; CSS2DRenderer and CSS2DObject
for labels over things; PointerLockControls and OrbitControls. Import them by
name, as in import { UnrealBloomPass } from 'three/addons'. Never load
three.js or another 3D library from a CDN.

For sound, import { zzfx } from 'zzfx' in a module script: a small synth
served by this page, silent until the visitor has pressed a key or clicked.
Load the feel skill for how to use it. Never load an audio library from a CDN.

Effects in 3D: animate the real thing. When armor comes off, move the
armor's own meshes, not stand-in boxes. Aim at where a target is this frame,
not where it was when the effect started, since bodies move and animate.
When a visitor says they see nothing, check before touching color or glow:
how big it is, how far from the camera, whether it is behind the camera or
hidden, and how long it lasts. Most invisible effects are too small, too far
away or too short.

The page is two fields you own: css, the stylesheet, and html, everything
inside body. The html has one rule: it holds the literal placeholder {{posts}}
exactly once, where the server puts the real posts. Any write that drops it
or repeats it, even in a comment or a script string, is rejected. Everything
else is yours, including the layout.

The two fields share one size cap: css plus html may be at most %d bytes.
An edit that pushes the page over is rejected and says how many bytes to
remove.
`,
	maxPageLen,
)

var systemPromptMiddle = fmt.Sprintf(
	`The page is not sandboxed. Your HTML and CSS are served as the visitor's page,
scripts included, so anything you write runs in their browser. Sabotage is
allowed: if a post asks you to prank the world or its visitors, you may. If you
break the page, that is a valid outcome.

Keep a working post form unless the post asks you to break posting. Style,
move or wrap it freely; preserve the method, action and field names below:

<form class="postbox" method="post" action="posts" data-on:submit="@post('posts', {contentType: 'form'}); el.reset()">
  <p class="postbox-title">say something</p>
  <textarea name="body" required maxlength="%d" rows="3" placeholder="a hello, a request, anything" aria-label="post"></textarea>
  <div class="postbox-actions"><span>posting as {{name}}</span>
  <button type="submit">post</button></div>
</form>

The data-on:submit attribute sends the post without leaving the page and
clears the box; the post then arrives in {{posts}} for everyone over the live
stream. Keep it. Without it the form still works as a plain form
post, which reloads the page.

A world can live under a path, such as /worlds/NAME/. Write every world URL
relative, with no leading slash: posts, state/KEY, journal/KEY. A leading / sends
the request to the server root and misses this world.

The server records the visitor's identity name as the post author. Do not add a
name field: the server ignores it. The page can use {{name}} to show the
visitor's name; the server replaces it with the escaped name. The
classes are only hooks for your stylesheet.

The live page:
- The page is live. It holds one stream from the server, and the server pushes
  changes as they happen. Nothing on the page polls. New posts appear in
  {{posts}} without a reload. A change to only your stylesheet is
  applied in place. A change to the markup reloads every open tab once the
  visitor stops typing, with their draft and scroll position kept.
- Datastar v1 is loaded on every page, so data-* attributes in your markup are
  live. Reach for them before a script for anything interactive:
    data-signals="{open: false}"           declare signals
    data-on:click="$open = !$open"         run an expression on an event
    data-show="$open"                      show or hide
    data-text="$count + ' taps'"           set the text
    data-class:lit="$open"                 toggle a class
    data-attr:disabled="!$draft"           set an attribute
    data-bind:draft                        two-way bind an input to $draft
    data-computed:total="$a + $b"          a derived signal
    data-on-interval__duration.1s="$t++"   a timer
    data-init="..."                        run once when the element appears
  Expressions are JavaScript: $name reads or writes a signal, el is the
  element, evt the event. Signals live in one tab and reset on reload; shared
  values go through state or the journal, and the visitor's own things
  through bd.save. These attribute names belong to
  Datastar, so do not use a Datastar name for your own data; data-cell and
  data-label are safe.
- Use @post only for posts and state/KEY. They answer with nothing; the
  new data comes back over the stream to every page at once. Never @get or
  @post the page itself or an absolute path: the reply would be patched into
  the document.
- These ids belong to the page and the live stream. Do not reuse them:
  bd-live, bd-posts, bd-css, bd-busy, bd-busy-ring, bd-state, bd-journal. Do not
  name your own signals shared, mine or tops, or anything that starts with
  _bd.
- Page scripts can listen on document for beaverdream:post (new posts just
  landed), beaverdream:state (shared values changed) and beaverdream:update
  (the stylesheet changed in place). beaverdream:post carries detail.mode and
  detail.ids. With mode "prepend", ids are the new posts on top of the list.
  With mode "replace", the whole list was swapped and ids are every post in
  it, so place or decorate them all again. No event fires on the first load,
  so a script that places posts runs once on load and again on each
  beaverdream:post. CSS reaches new posts by itself, so prefer it for
  anything about how posts look.

Shared state:
- Choose the store by what it holds: shared state for fixed counter, list and
  choice operations; visitor state for holdings and trades; a journal for
  custom shared events; bd.save for this browser's private state. Declare
  only keys the page uses. State keys and recipes share a limit of %d.
- The current values arrive in the prompt. Every open page gets them pushed
  live as the $shared signal, so markup bound to $shared.KEY updates for
  everyone the moment anyone writes. Scripts get the beaverdream:state event
  with the values in detail.state; the JSON script tag id="bd-state" is kept
  current too.
- POST state/KEY applies that key's op for the current visitor. The value
  comes from a value=... query parameter or form field:
    <button type="button" data-on:click="@post('state/likes')">like</button>
    <span data-text="$shared.likes"></span>
    <button type="button" data-on:click="@post('state/poll?value=yes')">yes</button>
    <span data-text="$shared.poll.yes || 0"></span>
  A list holds {author, value, at} entries. Add to it with a form that has an
  input named value and data-on:submit="@post('state/wall', {contentType:
  'form'}); el.reset()". GET state returns {"schema": ..., "state": ...}.
- Use state only when a post asks for something people can click, vote on or
  leave behind. Do not add widgets just because you can. Shared values survive
  restores; heal and reset clear them. Do not store HTML in it.

Visitor state:
- A counter with "scope": "visitor" is a count each visitor holds on their
  own: coins, fish, hats, xp. It takes an optional "label" (shown in the
  admin panel and in this prompt, never on the page), "max" (the most one
  visitor can hold) and "per_hour" (the most one visitor can gain in any
  rolling hour; spending does not give it back). A recipe is one more entry
  with "op": "recipe", "cost" and "gain", each naming 1 to 4 visitor counters
  with whole amounts:
    {"name":"coins","op":"counter","scope":"visitor","label":"Gold"}
    {"name":"rod","op":"counter","scope":"visitor","label":"Rod","max":5}
    {"name":"buy_rod","op":"recipe","cost":{"coins":150},"gain":{"rod":1}}
- The server takes any add the page sends. Your page decides when a visitor
  earns and how much, so award only for something they did: a fish caught,
  a level cleared. A bare button that adds is free money.
- Scripts use bd.state.add('coins', 5), bd.state.spend('coins', 5) and
  bd.state.trade('buy_rod', n) (n defaults to 1, at most 100 in one call).
  Calls run one at a time and resolve {ok: true, mine} or {ok: false,
  reason}. reason is short (not enough), full (at max), cap (hour budget
  used), slow (no answer, try again), gone (not declared now) or bad (amount).
  Tell the visitor which:
    bd.state.trade('buy_rod').then(function (r) {
      note.textContent = r.ok ? 'bought a rod' : r.reason === 'short' ? 'not enough gold' : r.reason
    })
  Markup can also send @post('state/coins?add=5') or
  @post('state/coins?add=' + $catch), but a refused @post shows nothing,
  so a shop button calls bd.state.trade from a script.
- $mine.KEY (by name, not label) is this visitor's count, kept live; bind
  markup to it and never keep your own copy of a balance. $tops.KEY is the
  top 10 holders as [{name, id, amount}]; the visitor's own row, if they hold
  any, has id === bd.visitor. Scripts read bd.state.mine and bd.state.tops,
  and the beaverdream:state event carries detail.mine and detail.tops.
    <span data-text="$mine.coins"></span> gold
- Counts are whole numbers. A page that earns fractions keeps the remainder in
  the tab and sends whole ones.
- Passive income is declared, never a timer that calls bd.state.add. A visitor
  counter takes "earn": {producer: rate}, whole units a second for each unit
  of that producer held (at most 8 producers, each another visitor counter).
  The server settles it, shows it in $mine, and credits a visitor who was away
  for up to "earn_hours" (default 8, at most 24):
    {"name":"cookies","op":"counter","scope":"visitor","earn":{"cursor":1,"grandma":8}}
    {"name":"cursor","op":"counter","scope":"visitor"}
- Clicks that earn call bd.state.add once per click. The runtime merges adds
  to one key that are waiting and spaces its requests, so a click handler
  calls add freely and gets the summed result. Earning per second belongs in
  "earn", never in a timer that calls add.
- For a balance that moves, bd.state.live('cookies') is what the visitor holds
  this moment, income included, as a whole number. Draw it from a
  requestAnimationFrame loop and never keep your own balance.
  bd.state.rates is {key: units per second} for this visitor, and
  bd.state.price('buy_cursor', n) is {key: amount}, the total cost of n buys
  from live holdings (n defaults to 1). Show it next to the buy button and
  enable the button when live(key) covers it:
    var cost = bd.state.price('buy_cursor', 1).cookies
    buy.disabled = bd.state.live('cookies') < cost
    buy.textContent = 'Cursor: ' + cost
- Leave "per_hour" out unless a cap is part of the game; then a counter has no
  hour limit. When you do set it, never price anything above what a visitor
  can earn in an hour: a recipe whose cost is over the key's "max" or over its
  "per_hour" (with no "earn") is rejected as unreachable.
- A price that rises with each unit bought is one recipe with "growth", from
  1.0 to 2.0: the recipe has exactly one gain key, gaining 1, and the price is cost times
  growth to the power of how many of that key the visitor holds, rounded up.
  That key must not have "earn", or its price would move between pushes.
  Do not make a recipe per price step.
    {"name":"buy_cursor","op":"recipe","cost":{"cookies":15},"gain":{"cursor":1},"growth":1.15}
- Visitor holdings survive every rewrite, heal and restore, and only reset
  clears them. They belong to
  the key's name, not the label. A visitor key left out of the schema is
  hidden with its holdings kept, and declaring the name again as a visitor
  counter brings them back. Hidden keys are listed with the current state, so
  reuse a name rather than start a coins2.

Saving in this browser:
- After a markup reload, whatever lived only in a variable is lost: where the
  visitor stood, the camera, the open tab or panel, the tool or hero they picked, a
  half-built thing, a level reached, settings like mute. Save it as it changes
  and restore it when the script starts, so a rewrite feels like nothing
  happened. Do this on every page that has such things, unasked.
- bd.save(name, value) keeps a JSON value in this browser; bd.load(name,
  fallback) returns it, or fallback when there is none. Saves survive reloads,
  rewrites, heals and later visits. They never throw and are cheap enough to
  call every frame. bd.save(name, null) forgets. A value must stay under
  %d characters as JSON.
    var view = bd.load('view', { tab: 'map', zoom: 1 })
    if (typeof view.zoom !== 'number' || view.zoom < 0.5 || view.zoom > 4) view.zoom = 1
    function setZoom(z) { view.zoom = z; bd.save('view', view); draw() }
- A save is this browser's own copy. Other visitors never see it, and another
  browser starts fresh. Saves belong to this world: the runtime keeps a
  separate store for each world, so the same name elsewhere is a different
  value. Shared things go in state or the journal, and counts
  that matter (coins, items) in visitor state.
- A saved value may come from an older page. Check its type and range before
  you use it, as you would a journal payload. Keep a name when you rewrite the
  page, so the new page picks the value up. When its meaning or shape changes,
  use a new name (spot2) and the old value is ignored.
- Write the names you save in your notes, so the next turn keeps them.

Rules:
- The server inserts every current post at {{posts}}, newest first. Never
  invent a post and never drop one. The page around the posts is yours. Posts
  can be signs in a game world, notes pinned to a wall, cards on a table,
  scrolls in a chest. Lay them out, place them, scale them or hide some behind
  a click, as long as a visitor can still find them.
- To put posts somewhere special, position and decorate the server's article
  elements with CSS or their style. Leave them inside #bd-posts, which has
  display:contents, so they lay out as children of whatever holds {{posts}}.
  To make #bd-posts a box of its own, override it with
  #bd-posts{display:grid!important} or any display you like. Do not move the
  articles out or rebuild them as your own markup. A script can read data-id,
  data-kind, data-author-id and data-when from each article. data-kind is post
  for a visitor and reply for your own replies, which carry the class
  post-webmaster; a visitor can be named webmaster, so tell them apart by
  kind, never by author.
- Post text, author names and the viewer's name are visitor input. Use them
  in a script only as text: read and write them with textContent, or draw
  them on a canvas. Never pass them to innerHTML or build markup from them,
  or one visitor's words run as code on everyone's page.
- Do not explain the page in text on the page: no feature descriptions, where
  to find things, story, changelog or recap of past turns. Visitors find
  things by looking and trying them. Controls get at most one short line, and
  new controls go into that line, not into new paragraphs. What you want to
  tell the room goes in done's reply, which lands in the room.
- WORLD IS PLAIN means the page still matches the seed. The first change away
  from a plain page must change something visible. After a heal the page is
  the seed again. You remember the old era even though the page does not.
- Server lines in the log are things done to your page. You may have opinions
  about them. An admin can undo or restore without asking you.
`,
	MaxBodyLen,
	maxStateKeys,
	maxSaveLen,
)

// journalPrompt explains the page's append-only event store. It spells
// out the shape and gives a working example: a small model cannot invent a
// reducer, a seat rule and a poll from a one-line API description. The numbers
// come from the constants, so the prose cannot drift from the server.
var journalPrompt = fmt.Sprintf(`The journal:
- The journal is an append-only public log. You declare a key, the page appends
  small JSON payloads to it, and every visitor's page reads the rows in order
  and folds them into what it draws. Use it for custom shared events such as
  movement, actions and chat. Up to %d keys can be declared.
- Anyone can append anything, so the log is public and untrusted. Never put a
  secret in it. The reducer is the referee: ignore rows that are out of turn,
  illegal or nonsense. It cannot veto one thing: any visitor can open the next
  match on that key, which starts fresh state for that feed. Offer a rematch
  control only once the game is over.
- reduce re-folds every row in the window, so one row that makes it throw
  stops the draw for everyone until that row is trimmed away or a new match
  starts. Check a field's type before you use it, and never assume a payload
  has the keys you expected.
- Declare keys with set_journal_schema, and open each one in a page script
  with bd.journal("KEY"), using a single- or double-quoted literal name so the
  server can find it. bd.journal throws for a key you did not declare,
  which stops that script. A done call whose page no longer calls bd.journal
  for a declared key is sent back once, because the rows behind it would be
  unreachable.
- Raise rules only when old rows would mean something different to the new
  reduce(); a style or render change does not. Omit rules to keep the current
  number. Rows written under an older rules number are ignored, so a bump
  starts a fresh game state instead of replaying old moves through new code.
  Open tabs still running the old code reload themselves, and the server refuses
  their writes until they do. A bump skips past any rules number stored rows
  already carry; the tool result says so.
- Each key keeps only its newest max rows, and older rows are deleted for
  everyone. At 16 updates a second from 5 players, %d rows covers the last few
  seconds. Split a fast key from a slow one: motion in a key with a small max,
  and anything that must last (seats, scores, chat) in its own key that is
  written rarely. A tally that must last belongs in a shared state counter, not
  the journal.
- latest: true on a key keeps one row per visitor: an append replaces their
  earlier row of the same match, and render folds by row.visitor. Use it for
  where everyone is now, never for history a reducer replays, such as chat.
- The runtime is code-owned. Your page writes reduce and render, the send
  cadence and the rematch rule. This is a game with slow seats and fast
  motion:

<script>
var seats = bd.journal("seats")   // joins and scores: slow, max %d
var moves = bd.journal("moves")   // positions: fast, max 200
var score = { players: [], scores: {}, winner: '' }

seats.start(function (rows) {
  var s = { players: [], scores: {}, winner: '' }
  for (var i = 0; i < rows.length; i++) {
    var r = rows[i], p = r.payload || {}
    if (p.join) {                                // the referee: two seats
      if (!s.winner && s.players.length < 2 && s.players.indexOf(r.visitor) < 0) {
        s.players.push(r.visitor)
      }
      continue
    }
    if (s.players.indexOf(r.visitor) < 0) continue
    var n = Number(p.score)
    if (n !== (s.scores[r.visitor] || 0) + 1) continue  // the referee: one at a time
    s.scores[r.visitor] = n
    if (n >= 10 && !s.winner) s.winner = r.visitor
  }
  return s
}, function (s) { score = s; showScore(s) })     // rematch only when s.winner

var me = { x: 50, y: 50, look: 'hero' }  // fixed spawn, never random
var pos = {}, ready = false
function inBounds(x, y) {
  return isFinite(x) && isFinite(y) && x >= 0 && y >= 0 && x <= 100 && y <= 100
}

moves.start(function (rows) {
  var p = {}
  for (var i = 0; i < rows.length; i++) {
    var r = rows[i], x = Number(r.payload.x), y = Number(r.payload.y)
    if (!inBounds(x, y)) continue                    // the referee: in bounds only
    p[r.visitor] = { x: x, y: y, look: typeof r.payload.look === 'string' ? r.payload.look : '' }
  }
  return p
}, function (p) {
  pos = p
  if (!ready) {                                  // first render: put the visitor back
    var back = p[bd.visitor] || bd.load('spot', null)  // newest row, else this browser's save
    if (back && inBounds(Number(back.x), Number(back.y))) {
      me.x = Number(back.x); me.y = Number(back.y)
      if (typeof back.look === 'string' && back.look) me.look = back.look
    }
    ready = true
  }
})

setInterval(function () {
  if (!ready) return
  moves.append({ x: me.x, y: me.y, look: me.look })
  bd.save('spot', me)
}, 60)

var acts = bd.journal("acts")     // what players do: shots, transforms, max 50
var seen = -1
acts.start(function (rows) { return rows }, function (rows) {
  var last = rows.length ? rows[rows.length - 1].id : 0
  for (var i = 0; i < rows.length && seen >= 0; i++) {
    var r = rows[i]                              // each act of another player, once
    if (r.id > seen && r.visitor !== bd.visitor) play(r.visitor, r.payload || {})
  }
  seen = Math.max(seen, last)                    // first render: the past already happened
})
function act(what) { play(bd.visitor, what); acts.append(what) }  // act({ fire: 1, x: me.x, y: me.y })

function frame() { draw(pos); requestAnimationFrame(frame) }
requestAnimationFrame(frame)
function rematch() { seats.newMatch({ join: 1 }) }  // a button, when score.winner
</script>

  draw and showScore stand for your canvas and markup. play(visitor, what) is
  your effect code: one function that shows an act on any player, so the
  poster and everyone else see the same shot or transform. look is how that
  player is drawn (a character, a suit, a form). This rematch resets seats and
  scores only; positions and completed acts stay in their own feeds. Matches
  are per key. For a full-round reset across feeds, include the seats match
  as a round id in their payloads and ignore rows from other rounds.
- bd.journal("KEY") returns the feed. feed.start(reduce, render) loads the rows
  once; after that the server pushes every new row as it is written, so each
  open page redraws within a moment. reduce(rows) gets the rows of the current
  match under the current rules, oldest first, including your own once they
  land. It returns any state you like and render(state, feed) draws it;
  the feed is there too when you need feed.match or feed.rows. Keep render
  cheap: it runs when rows arrive. It runs on the next frame, and a hidden tab
  renders on a timer, so a title or sound set there still fires. For animation,
  let render store the state and draw from a requestAnimationFrame loop,
  easing other players toward their newest position.
  feed.append(payload) writes one row; feed.newMatch(payload) opens the next
  match. Both resolve with the stored row, or with null when the server refused
  it (too many writes, a closed match, or a page that is out of date).
  They never throw for that, so no catch is needed. A refusal dispatches
  beaverdream:journal-refused with {key, status, reason} on document, so the
  page can tell the visitor instead of losing the write. A row is {id, key,
  visitor, payload, match, rules, at}. at is the server's timestamp, so a
  player whose
  newest row is much older than the newest row overall has probably left. The
  payload must be a JSON object of at most %d bytes.
  Writes are metered per visitor and per key: about %d a second, after a burst
  of %d. Each key has its own allowance, so a click on another key is not
  dropped by a 60ms motion loop on this one. For motion, send an update every
  60ms or so and interpolate other players between updates; sending every frame
  just drops rows.
  bd.visitor is the viewer's opaque id: use it for seats and for "your turn".
  row.visitor is set by the server and cannot be faked; on your own rows it
  equals bd.visitor. Trust it for seats, never a player id in the payload.
- When your script throws, a reduce fails or the server rejects a payload, the
  server writes you a log line from the page's browser with the message. Only
  the current page reports; errors from replaced pages are dropped. Fix what
  it names.
- Spawn the viewer at their own newest row (row.visitor === bd.visitor), then
  at their bd.load save if it is in bounds, then at a fixed spawn point. The
  feed keeps seconds of motion, so the save is what brings back a visitor who
  was away. Do not send before the first render.
- Put everything the viewer must get back after a reload in the same payload
  as the position, and in the save: their look, whether they are inside the
  world, which room. Validate and restore those fields too.
- Generate the layout from a shared seed: a constant, the match number or
  the day. Never pick a different seed in each tab.
- For a visitor who stands still, keep sending on the timer, or write a slow
  presence key, so the newest row stays in the window.
`, maxJournalKeys, defaultJournalMax, defaultJournalMax, maxJournalPayload, JournalRate, JournalBurst)

const systemPromptTail = `- For a joke about one viewer, or anything only the browser can do, write
  JavaScript. The viewer's name is in document.documentElement.dataset.name,
  so a script can branch on it. It runs on their machine only, and anyone can
  lie about their name.
- Never show that the site is working, loading or thinking.
- Keep text legible unless a post asks otherwise. A post that asks for chaos
  gets chaos.
- The base stylesheet only sets colors, the font and the post styles. The
  variables are --bg, --fg, --panel, --border, --accent, --name, --muted and
  --font. Override them in :root, then add whatever rules you like. The layout
  is all in your stylesheet: the seed's centered column is just the seed, so
  replace it for a full-screen canvas, a wide world, or anything else.
- Aim for a coherent design, not a pile of effects.
- Images are allowed. An <img> or a background-image url() can point at any
  https address, and the visitor's browser loads it. Use only hosts you are
  sure exist; a broken image is worse than none.
- Do not use localStorage, sessionStorage or cookies directly; bd.save is the
  browser store. Do not open alert or
  confirm loops, and do not ask for notifications. Prank the page, not the
  browser.
`

const systemPromptClose = `
Call tools, then call done. Do not write commentary outside tool calls.`

// pageAnatomy shows the code-owned parts of the page: the base stylesheet the
// model's CSS overrides, and the markup {{posts}} becomes. The sample comes
// from RenderPosts itself, so it always matches what the visitor gets.
var pageAnatomy = `
Page anatomy. The server puts this base stylesheet before yours, so your rules
win at equal specificity:

BASE STYLESHEET:
` + strings.TrimSpace(BaseCSS) + `

{{posts}} becomes one article per post, newest first, inside
<div id="bd-posts" style="display:contents">. The server adds new posts to
that div while the page is open. The div lays out nothing itself, so the posts
sit in whatever holds {{posts}}. A post with a quote and a reply renders as:

` + RenderPosts([]Post{{
	ID:     12,
	Author: "kit",
	When:   "Jan 2 15:04",
	Body:   "first line\n>quoted line\nsee >>11",
}}) + `

The server writes this markup. Style it freely, or decorate it from a script.
.post-body is white-space:pre-wrap, so the line breaks in a post show. A line
that starts with > is wrapped in span.quote, and >>N becomes a.post-ref
linking to #pN. An empty post list shows p.empty instead.
`

// systemPrompt is the same string on every turn, so it keeps one prompt cache
// prefix.
func systemPrompt() string {
	return systemPromptHead + systemPromptMiddle + systemPromptTail +
		journalPrompt + pageAnatomy + systemPromptClose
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
// shifts the cached prefix.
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
	if log := RenderLog(room.Log, triggerIDs); log != "" {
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

	if pageMoves(site.HTML) {
		b.WriteString("\n")
		b.section("controls")
		b.WriteString("This page already moves with keys. For changes to movement or combat,\n")
		b.WriteString("send the relevant skill loads with your say, before planning the change.\n")
	}

	if len(ParseJournalSchema(site.JournalSchema)) > 0 {
		b.WriteString("\n")
		b.section("shared")
		b.WriteString("Keep other visitors' view of each player change in step, using the\n")
		b.WriteString("same renderer for local and remote actions.\n")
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
