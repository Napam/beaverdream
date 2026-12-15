package webmaster

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/shared"
)

// ErrSummaryTruncated reports a summary that hit the output cap, so the
// caller can retry a smaller chunk instead of storing half a memory.
var ErrSummaryTruncated = errors.New("summary was truncated")

// PromptOverheadRunes is the fixed part of a request that neither the room
// log nor the page accounts for: the system prompt, the tool definitions and
// a small message framing allowance.
func PromptOverheadRunes(limits Limits) int {
	return utf8.RuneCountInString(systemPrompt(limits)) + ToolsRunes() + 64
}

// The summarizer is the only extra model call the server makes. It runs once
// per chunk of old turns, never per changeset, and it writes prose only. The
// page stays the artifact; this is Naps's memory of it.
var summarySystemText = fmt.Sprintf(`You are the memory of Naps, the webmaster of beaverdream, a
world builder that starts as a small plain page with a post form. Naps answers
in two ways: by rewriting the page, and by replies it posts in the room.
Merge the previous summary and the new turns into one replacement memory.
Keep still-relevant facts from the previous summary; it will be discarded.
In the room log, "you" and "you replied" mean Naps.

Write third person, past tense, plain prose. Keep what still matters: what
visitors asked for, the questions they asked and the gist of what Naps
answered, what it granted or refused, positions it took,
promises, grudges, running jokes, what changed on the page and why,
and any server events. Drop small talk and duplicate detail. No
markup, no quotes, no lists, no headings. Under %d characters.`, summaryMaxLen)

// Summarize folds a chunk of old turns, plus the previous summary, into one
// compact memory. A failed summary is not fatal: the room log still works, and
// the same turns are retried on the next changeset.
func (m *ChangesetRunner) Summarize(
	ctx context.Context,
	previous string,
	turns []Turn,
	limits Limits,
	model TurnModel,
) (string, error) {
	effort := m.effort
	if model.ReasoningEffortSet {
		effort = shared.ReasoningEffort(model.ReasoningEffort)
	}
	maxTokens := int64(summaryMaxTokens)
	if model.MaxOutputTokens > 0 && int64(model.MaxOutputTokens) < maxTokens {
		maxTokens = int64(model.MaxOutputTokens)
	}
	m.providerMu.Lock()
	outputParam := m.outputParam
	m.providerMu.Unlock()
	if outputParam == "" {
		outputParam = configuredOutputTokenParam
	}
	outputTried := map[string]bool{outputParam: true}
	messages := []openai.ChatCompletionMessageParamUnion{
		openai.SystemMessage(summarySystemText),
		openai.UserMessage(summaryPrompt(previous, turns, limits.orDefault().LogRunes)),
	}
	contextWindow := m.contextTokens
	if contextWindow <= 0 {
		contextWindow = contextWindowTokens
	}
	promptTokens := estimatePromptTokens(serializedRunes(messages), 0, 0)
	if promptTokens > int64(contextWindow)-maxTokens {
		return "", fmt.Errorf(
			"%w: summary request needs about %d prompt tokens and %d output tokens, "+
				"over the %d context window",
			ErrSummaryTruncated, promptTokens, maxTokens, contextWindow,
		)
	}
	var resp *openai.ChatCompletion
	for {
		params := openai.ChatCompletionNewParams{
			Model:           openai.ChatModel(m.model),
			Messages:        messages,
			ReasoningEffort: effort,
		}
		if outputParam == outputTokenParamMaxCompletionTokens {
			params.MaxCompletionTokens = openai.Int(maxTokens)
		} else {
			params.MaxTokens = openai.Int(maxTokens)
		}
		if m.temperature != nil {
			params.Temperature = openai.Float(*m.temperature)
		}
		if m.topP != nil {
			params.TopP = openai.Float(*m.topP)
		}
		if m.seed != nil {
			params.Seed = openai.Int(*m.seed)
		}
		var err error
		resp, err = m.client.Chat.Completions.New(ctx, params)
		if err == nil {
			break
		}
		if contextLimitError(err) {
			return "", fmt.Errorf("%w: %w", ErrSummaryTruncated, err)
		}
		next := outputTokenParamAlternate(outputParam)
		if !outputTried[next] && outputParamRejected(err, outputParam) {
			outputTried[next] = true
			outputParam = next
			m.providerMu.Lock()
			m.outputParam = next
			m.providerMu.Unlock()
			continue
		}
		return "", fmt.Errorf("summary completion: %w", err)
	}
	if len(resp.Choices) == 0 {
		return "", errors.New("summary returned no choices")
	}
	if resp.Choices[0].FinishReason == "length" {
		return "", ErrSummaryTruncated
	}
	text := strings.TrimSpace(resp.Choices[0].Message.Content)
	if text == "" {
		return "", errors.New("summary was empty")
	}
	return truncateRunes(text, summaryMaxLen), nil
}

// contextLimitError reports a provider refusal because the request was larger
// than the model's context window.
func contextLimitError(err error) bool {
	var apiErr *openai.Error
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.StatusCode {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge,
		http.StatusUnprocessableEntity:
	default:
		return false
	}
	text := strings.ToLower(
		apiErr.RawJSON() + " " + apiErr.Message + " " + apiErr.Code + " " + apiErr.Param,
	)
	for _, marker := range []string{
		"context length", "context_length", "context window", "context_window",
		"maximum context", "too many tokens", "prompt is too long", "prompt too long",
		"input is too long", "reduce the length of the messages",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func summaryPrompt(previous string, turns []Turn, logRunes int) string {
	var b strings.Builder
	b.WriteString("PREVIOUS SUMMARY:\n")
	if notes := strings.TrimSpace(previous); notes != "" {
		b.WriteString(notes)
		b.WriteString("\n")
	} else {
		b.WriteString("(none yet)\n")
	}

	b.WriteString("\nNEW TURNS:\n")
	if log := RenderLog(turns, nil, logRunes); log != "" {
		b.WriteString(log)
	} else {
		b.WriteString("(nothing new)\n")
	}
	return b.String()
}
