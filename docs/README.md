# Docs

Start with the [README](../README.md). These pages go deeper.

## Guides

- [Worlds and invites](worlds.md): accounts, invites, worlds and daily budgets.
- [LAN play](lan-play.md): share a running world with friends on your network.
- [Configuration](configuration.md): every environment variable and its default,
  plus how to run the binary.
- [Admin panel](admin.md): the bootstrap password, sessions and the admin pages.
- [Real models](real-models.md): OpenAI-compatible endpoints, reasoning effort
  and the cost.
- [Docker](docker.md): build and run the production image.
- [Development](development.md): the `task` commands, tests, logs, the mock
  model and the git hook.

## Internals

- [Architecture](architecture.md): the code map, where to find things, storage,
  migrations, the world lifecycle and the frontend stack.
- [The model loop](model-loop.md): turns, the prompt, edits, streaming,
  compaction, skills, the queue, retries and the daily budget.
- [The play page](play-page.md): the document, posts, the live stream, the
  progress popup, built-in page modules, state, visitor counters, the journal
  and browser saves.
- [Auth](auth.md): identities, sessions, the play handoff, the admin identity,
  CSRF, API tokens and invite redemption.

## Analysis

Dated reports on the live deployment, kept as a record. They describe the
system on their date, not now.

- [Where the model fails at building worlds](analysis/2026-11-19-worlds.md),
  2026-11-19.
