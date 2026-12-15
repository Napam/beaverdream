package webmaster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/ssestream"
)

// Draft is the round the model is writing, as far as it has arrived. Calls
// carry their name and the arguments so far, and no result yet.
type Draft struct {
	Round     int
	Reasoning string
	Content   string
	Calls     []ToolCall
	// Updated is when the stream last added anything, so the admin panel can
	// say how long a round has been quiet.
	Updated time.Time
}

// reply is one round's answer once its stream has ended.
type reply struct {
	Draft
	// HasReasoning is true when the provider sent reasoning_content at all,
	// even empty, because its thinking mode wants the field back.
	HasReasoning bool
	FinishReason string
	Usage        openai.CompletionUsage
	// Choices is false when no chunk carried a choice.
	Choices bool
	// FirstToken is how long the model took to send its first words.
	FirstToken time.Duration
	// Stalled is true when the watchdog cut the stream or the transport
	// broke it. Whatever arrived is partial and must not be used.
	Stalled bool
	// TransportErr names the transport error behind a stalled stream.
	TransportErr string
	Trace        *RoundTrace
}

// complete runs one round as a stream. OnDraft hears the answer as it grows,
// so the admin panel can follow a long round; the turn only acts on the whole
// reply. A stream that adds nothing for longer than the idle limit is cut and
// comes back as Stalled with no error.
func (m *ChangesetRunner) complete(
	ctx context.Context,
	params openai.ChatCompletionNewParams,
	round int,
) (reply, error) {
	start := time.Now()
	roundCtx, cancelRound := context.WithCancelCause(ctx)
	defer cancelRound(nil)
	limits := m.idle
	dog := newWatchdog(func() { cancelRound(errStalled) })
	defer dog.stop()
	// armed is the limit the watchdog is running now, and armedPhase the phase
	// that chose it, so a stall reports what actually fired.
	armed, armedPhase := limits.First, "waiting"
	trace := &RoundTrace{}

	// The middleware sees every HTTP attempt, so retries and the time to the
	// response headers are on record. It runs on this goroutine.
	observe := func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
		trace.Attempts++
		res, err := next(req)
		if err == nil && res != nil {
			trace.Headers = time.Since(start)
			trace.Status = res.StatusCode
			trace.RequestID = res.Header.Get("X-Request-Id")
		}
		return res, err
	}
	dog.reset(limits.First)
	stream := m.client.Chat.Completions.NewStreaming(
		roundCtx, params, option.WithMiddleware(observe),
	)
	defer func() { _ = stream.Close() }()

	out := reply{Draft: Draft{Round: round}, Trace: trace}
	var reasoning, content strings.Builder

	type callKey struct {
		synthetic bool
		seq       int
		index     int64
	}
	type partialCall struct {
		key   callKey
		order int
		call  ToolCall
		args  strings.Builder
	}
	byKey := make(map[callKey]*partialCall)
	var partials []*partialCall
	var openMissing *partialCall
	syntheticSeq := 0
	// Enter a call for a delta. An index the provider gave keeps its own key;
	// a missing index gets a synthetic key so calls never collapse into zero.
	enterCall := func(call openai.ChatCompletionChunkChoiceDeltaToolCall) *partialCall {
		if call.JSON.Index.Valid() {
			key := callKey{index: call.Index}
			if pc := byKey[key]; pc != nil {
				return pc
			}
			pc := &partialCall{key: key, order: len(partials)}
			byKey[key] = pc
			partials = append(partials, pc)
			return pc
		}
		// Missing indices: continue by matching id, then the open synthetic
		// call while its name or arguments can still continue, else start a
		// new synthetic call. A late id joins the open call when it has none.
		if call.ID != "" {
			for _, pc := range partials {
				if pc.key.synthetic && pc.call.ID == call.ID {
					return pc
				}
			}
		}
		canExtendName := openMissing != nil && openMissing.args.Len() == 0 &&
			(openMissing.call.Name == "" || !isCompleteToolName(openMissing.call.Name))
		if call.ID != "" {
			if openMissing != nil && openMissing.call.ID == "" &&
				(call.Function.Name == "" || canExtendName) {
				return openMissing
			}
		} else if call.Function.Name != "" {
			if canExtendName {
				return openMissing
			}
		} else if openMissing != nil {
			return openMissing
		}
		key := callKey{synthetic: true, seq: syntheticSeq}
		syntheticSeq++
		pc := &partialCall{key: key, order: len(partials)}
		byKey[key] = pc
		partials = append(partials, pc)
		openMissing = pc
		return pc
	}

	phase := "waiting"
	// prev is the phase the stream was in when the current gap began.
	prev := "waiting"
	lastGrow := time.Duration(0)
	chunks := 0
	unknown := make(map[string]bool)
	gap := func(now time.Duration, during string) {
		if g := now - lastGrow; g > trace.LongestGap {
			trace.LongestGap = g
			trace.GapPhase = during
		}
	}
	var reuseErr error
	for stream.Next() {
		chunk := stream.Current()
		trace.keep(chunks, chunk.RawJSON())
		chunks++
		if chunk.Model != "" {
			trace.Model = chunk.Model
		}
		//nolint:staticcheck // the fingerprint is how a backend swap shows
		if chunk.SystemFingerprint != "" {
			trace.Fingerprint = chunk.SystemFingerprint //nolint:staticcheck // as above
		}
		if chunk.ID != "" {
			trace.ChunkID = chunk.ID
		}
		// Usage arrives on its own chunk at the end, and some providers
		// repeat a running total; the last one counts.
		hasUsage := chunk.Usage.PromptTokens > 0 || chunk.Usage.CompletionTokens > 0
		finishHere := false
		if hasUsage {
			out.Usage = chunk.Usage
			trace.ReasoningTokens = chunk.Usage.CompletionTokensDetails.ReasoningTokens
			if len(chunk.Choices) == 0 {
				trace.Events.UsageOnly++
			}
		}
		grew := false
		for _, choice := range chunk.Choices {
			if choice.Index != 0 {
				trace.OtherChoices++
				continue
			}
			out.Choices = true
			if choice.FinishReason != "" {
				out.FinishReason = choice.FinishReason
				trace.Finished = true
				finishHere = true
			}
			delta := choice.Delta
			//nolint:staticcheck // a provider that still sends function_call is what this counts
			if delta.FunctionCall.Name != "" || delta.FunctionCall.Arguments != "" {
				trace.FunctionCalls++
			}
			for name := range delta.JSON.ExtraFields {
				if name != "reasoning_content" {
					unknown[name] = true
				}
			}
			if text, ok := reasoningDelta(delta); ok {
				out.HasReasoning = true
				reasoning.WriteString(text)
				if text != "" {
					grew = true
					trace.Events.Reasoning++
					phase = "reasoning"
				}
			}
			if delta.Content != "" {
				content.WriteString(delta.Content)
				grew = true
				trace.Events.Content++
				phase = "content"
			}
			for _, call := range delta.ToolCalls {
				if call.ID == "" && call.Function.Name == "" && call.Function.Arguments == "" {
					// Empty tool deltas are keepalive noise, not growth.
					continue
				}
				pc := enterCall(call)
				if call.ID != "" {
					if pc.call.ID != "" && pc.call.ID != call.ID {
						reuseErr = fmt.Errorf(
							"provider reused tool call index %d for different calls",
							call.Index,
						)
						break
					}
					if pc.call.ID == "" {
						pc.call.ID = call.ID
						grew = true
					}
				}
				if call.Function.Name != "" {
					if pc.call.Name != "" &&
						(pc.args.Len() > 0 || isCompleteToolName(pc.call.Name)) {
						reuseErr = fmt.Errorf(
							"provider reused tool call index %d for different calls",
							call.Index,
						)
						break
					}
					trace.Events.ToolName++
					if trace.Name == 0 {
						trace.Name = time.Since(start)
					}
					pc.call.Name += call.Function.Name
					grew = true
					phase = "call"
				}
				if call.Function.Arguments != "" {
					trace.Events.ToolArgs++
					pc.args.WriteString(call.Function.Arguments)
					pc.call.Arguments = pc.args.String()
					grew = true
					phase = "call"
				}
			}
			if reuseErr != nil {
				break
			}
		}
		if reuseErr != nil {
			break
		}
		if !grew {
			if !finishHere && (!hasUsage || len(chunk.Choices) > 0) {
				trace.Events.Empty++
			}
			continue
		}
		now := time.Since(start)
		if out.FirstToken == 0 {
			out.FirstToken = now
			trace.FirstEvent = now
		}
		gap(now, prev)
		prev = phase
		lastGrow = now
		trace.LastEvent = now
		if len(partials) > 0 {
			armed, armedPhase = limits.Call, "call"
		} else {
			armed, armedPhase = limits.Think, phase
		}
		dog.reset(armed)
		out.Reasoning = reasoning.String()
		out.Content = content.String()
		if m.OnDraft != nil {
			draft := out.Draft
			draft.Calls = make([]ToolCall, len(partials))
			for i, pc := range partials {
				draft.Calls[i] = pc.call
			}
			draft.Updated = time.Now()
			m.OnDraft(draft)
		}
	}
	// The stream is over. Stop the watchdog before reading the cause, so a
	// stall that fires as a clean stream ends cannot discard a finished round.
	dog.stop()
	trace.Total = time.Since(start)
	gap(trace.Total, prev)
	out.Reasoning = reasoning.String()
	out.Content = content.String()
	for name := range unknown {
		trace.UnknownFields = append(trace.UnknownFields, name)
	}
	sort.Strings(trace.UnknownFields)

	err := stream.Err()
	if reuseErr != nil {
		err = reuseErr
	} else if err != nil && ctx.Err() == nil {
		if errors.Is(context.Cause(roundCtx), errStalled) {
			trace.Stalled = true
			trace.StallPhase = armedPhase
			trace.StallLimit = armed
			out.Stalled = true
			err = nil
		} else {
			var apiErr *openai.Error
			if !errors.As(err, &apiErr) && (trace.Status != 0 || chunks > 0) &&
				retryableStreamError(err) {
				// A stream cut by the transport is retried like a clean
				// premature close. Cancellation, provider HTTP errors,
				// in-band provider errors and broken event JSON stay
				// immediate.
				trace.Stalled = true
				trace.StallPhase = "transport"
				out.Stalled = true
				out.TransportErr = err.Error()
				err = nil
			}
		}
	}

	// Normalize IDs in dispatch order: every call needs a unique id because
	// each tool result names the call it answers. Providers can omit ids or
	// repeat one across calls.
	sort.SliceStable(partials, func(i, j int) bool {
		a, b := partials[i], partials[j]
		if a.key.synthetic != b.key.synthetic {
			return !a.key.synthetic
		}
		if !a.key.synthetic && a.key.index != b.key.index {
			return a.key.index < b.key.index
		}
		if a.key.synthetic && a.key.seq != b.key.seq {
			return a.key.seq < b.key.seq
		}
		return a.order < b.order
	})
	used := make(map[string]bool, len(partials))
	out.Calls = make([]ToolCall, 0, len(partials))
	for i, pc := range partials {
		id := pc.call.ID
		if id == "" {
			id = fmt.Sprintf("call_%d_%d", round, i)
		}
		base := id
		for n := 1; used[id]; n++ {
			id = fmt.Sprintf("%s_%d", base, n)
		}
		used[id] = true
		out.Calls = append(out.Calls, ToolCall{
			ID:        id,
			Name:      pc.call.Name,
			Arguments: pc.call.Arguments,
		})
	}
	return out, err
}

// retryableStreamError reports whether a midstream error is a transport
// interruption. Protocol errors, in-band provider errors and malformed event
// JSON are deterministic and must surface instead of being replayed.
func retryableStreamError(err error) bool {
	var streamErr *ssestream.StreamError
	if errors.As(err, &streamErr) {
		return false
	}
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) {
		return false
	}
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, syscall.EPIPE) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

// isCompleteToolName reports whether a name equals one of the advertised
// tools, so a second name on the same provider index is index reuse rather
// than another name chunk.
func isCompleteToolName(name string) bool {
	switch name {
	case "edit", "set_site", "set_state_schema", "set_journal_schema",
		"load_skill", "say", "done":
		return true
	}
	return false
}

// reasoningDelta pulls "reasoning_content" out of one streamed delta. ok is
// true when the field is present, even as null: a provider that sends it
// expects it back.
func reasoningDelta(delta openai.ChatCompletionChunkChoiceDelta) (string, bool) {
	field, ok := delta.JSON.ExtraFields["reasoning_content"]
	if !ok {
		return "", false
	}
	var text string
	if err := json.Unmarshal([]byte(field.Raw()), &text); err != nil {
		return "", false
	}
	return text, true
}
