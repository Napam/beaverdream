# Real models

beaverdream calls any OpenAI-compatible chat completions endpoint. The model
must support tool calls. A model that replies in prose without calling a tool
leaves the page unchanged.

## Setup

1. Create `.env` from the template if you do not have one: `cp .env.example .env`.
   Then set these in it, uncommenting the lines:

   ```sh
   OPENAI_BASE_URL=https://your-endpoint.example.com/v1
   OPENAI_MODEL=your-model-name
   OPENAI_API_KEY=your-key
   ```

2. Run `task dev`.

Leave `OPENAI_API_KEY` empty for a server that needs no key. See
[configuration.md](configuration.md) for every variable.

## Reasoning effort

`OPENAI_REASONING_EFFORT` sets how hard the model thinks. The accepted values
are `none`, `minimal`, `low`, `medium`, `high`, `xhigh` and `max`. Leave it
empty if the model rejects the field. Lower effort means fewer tokens and less
waiting, but the quality may drop.

## Provider compatibility

Changeset requests ask for `tool_choice: required` and
`parallel_tool_calls: true`, and send the output cap in `max_tokens` by
default. If a provider rejects one of those fields, the round is resent with
`tool_choice: auto`, without `parallel_tool_calls`, or with
`max_completion_tokens` instead, and the runner remembers that fallback for
its lifetime. You can start on `max_completion_tokens` for o-series models
with `LLM_OUTPUT_TOKEN_PARAM=max_completion_tokens`. Compaction summaries are
separate requests and use the same output-token parameter and sampling options
as changeset requests, including a learned output-field fallback.

`LLM_TEMPERATURE` defaults to `0.8` on changeset and summary requests; set
`none` or `off` to omit it for a model that rejects sampling controls.
`LLM_TOP_P` and `LLM_SEED` are optional and left out of the request when
unset.

`LLM_CONTEXT_TOKENS` must match the deployed model's window. The loop reserves
`LLM_MAX_OUTPUT_TOKENS` (or the admin setting) plus 4,096 repair tokens,
trims the oldest room log before evicting work, rebases the prompt on the
staged page when it evicts a history group, and fails before sending with an
error naming the settings when the page and prompt cannot fit. Lower
`LLM_MAX_OUTPUT_TOKENS` if a provider rejects the cap before generating.

## Rounds per turn

`TURN_MAX_ROUNDS` caps the tool rounds one turn may use. The default is `50`. A
turn ends when the model calls `done`, or when it runs out of rounds.

## Cost

Every model round is a paid request, including a retried stalled or failed
round whose usage the provider reports. A post can take several rounds, up to
`TURN_MAX_ROUNDS`. Compaction folds the room in up to eight summary calls
once the log gets long, retries included; a truncated or context-limited
summary is retried with a smaller chunk within a five-minute deadline per
turn.
Friends can post all evening, so set a spend cap with your provider before you
start. Check the provider's dashboard while you play.

The server also enforces two daily token budgets, per identity and global, in
`DAILY_TOKENS_IDENTITY` and `DAILY_TOKENS_GLOBAL`. They are a safety net, not a
billing guarantee: a turn already running finishes, and admin turns are never
charged. Reported usage from stalled and failed rounds counts against the
budget. See [configuration.md](configuration.md#daily-token-budgets).

## Try one post first

Post once before you invite anyone. The terminal logs each model round with its
time, token counts and tool calls. The page should change. If it does not, the
model may not be calling tools. Then check the spend on the provider's dashboard.
The admin changesets page shows each turn in full. See [admin.md](admin.md).
