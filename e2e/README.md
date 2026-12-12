# e2e: a world in two browsers

`task e2e` builds a local copy of the app from this tree, seeds an empty
world or starts from a copied world file, publishes the fixture page or a
candidate folder into it, and runs the two-browser gate. Everything a run
creates lives under `tmp/e2e/<run-id>/`, so simultaneous runs never share a
registry, world file, static build or port.

Nothing here talks to production and nothing writes to `web/static`.
The runner sets `DISABLE_ALERT_REPAIRS=1` on its local server so browser
alerts cannot start a repair turn and replace the published page mid-run.
The gate still reports those errors.

## One time install

    task e2e.install

It runs `npm ci` in this folder and installs Chromium through the pinned
Playwright CLI (`playwright` 1.49.1, Chromium 1148). `task e2e` refuses to
start when `e2e/node_modules/playwright` is missing and points back here. It
never downloads a browser inside a test run.

Both targets stay out of `task check` and `task init`.

## Run

    task e2e

| variable | meaning |
| --- | --- |
| `E2E_CANDIDATE` | candidate folder, absolute or relative to the repo root. Defaults to `e2e/fixtures/shared`. |
| `E2E_SLUG` | world slug. Defaults to the candidate folder basename, made safe. |
| `E2E_STEP` | explicit step module. Otherwise the candidate's `steps.mjs`, then `e2e/steps/<slug>.mjs`, then the transport probe. |
| `E2E_WORLD_DB` | copied world `.db` to start from instead of an empty world. The file name is the world id. `E2E_SLUG` is required with it. |
| `E2E_VISITOR` | visitor id for account A in a copied world. The visitor must have holdings or journal rows. |
| `E2E_KEEP=1` | leave the app and mock model running after the browser gate and keep credentials for manual play and republishing. |
| `E2E_PROBE_KEY` | journal key for a transport-only run. It must be declared in the candidate's `journal_schema.json` and must not be a `latest` feed. |
| `HEADFUL=1` | visible browser windows. |

Examples:

    task e2e
    E2E_CANDIDATE=~/work/heroes-candidate task e2e
    E2E_CANDIDATE=/tmp/cand E2E_SLUG=heroes E2E_STEP=/tmp/step.mjs task e2e
    E2E_WORLD_DB=/tmp/copies/dj-board/worlds/<id>.db E2E_SLUG=dj-board \
      E2E_CANDIDATE=/tmp/cand task e2e
    HEADFUL=1 E2E_CANDIDATE=/tmp/cand task e2e

Step resolution order:

1. `E2E_STEP`, absolute or relative to the repo root.
2. `<candidate>/steps.mjs`.
3. `e2e/steps/<slug>.mjs`.
4. `e2e/steps/default.mjs`, only when `E2E_PROBE_KEY` is set to a declared,
   non-`latest` journal key.

With no real step and no compatible probe key, the run fails and prints this
list. A real step must export `act` and `seen` for both directions and
`snapshot` with `restored` for the reloaded state. A missing export fails
before the build.

## Candidate folder

The rewrite workflow's layout, unchanged:

    html or page.html              required
    css or style.css               optional
    state_schema.json              optional, a JSON list of keys
    journal_schema.json            optional, a JSON list of keys
    reason.txt                     optional, the publish turn's reason
    notes.txt                      non-blank for a real publish

`notes.txt` replaces the webmaster's private notes. The dry run still runs
without it; the real publish is refused, because a publish without notes
leaves the next turn reading notes about the old page.

`publish.mjs` sends the same body twice: first with `dry_run: true`, then
without it, to `POST /admin/worlds/<slug>/publish` with the run's local bearer
token. It prints the returned warnings and the published version. The real
publish reply includes the stored state schema, which the runner uses for the
holdings check. The script never sends `force`.

To publish one candidate against a server you started yourself:

    ADMIN_TOKEN_PATH=<file> APP_URL=http://127.0.0.1:6930 \
      node e2e/publish.mjs <slug> <candidate-dir> [--dry-only]

## Step module

The gate calls the recon step interface:

    export async function setup(page, ctx)
    export async function returning(page, ctx)             // optional, returns true when saved data is visible
    export async function act(page, ctx, token)            // returns a result
    export async function seen(page, ctx, token, result)   // returns a boolean
    export async function snapshot(page, ctx)              // required for UI steps
    export async function restored(page, snapshot)
    export async function left(page, visitorId)            // optional
    export async function bodies(page)                     // optional, array of drawn visitor IDs
    export async function handoff(page, ctx)               // optional

`ctx` carries `slug`, `key` (the probe journal key), `probeAppend(page, token)`,
`probeSeen(page, token)` and `refusals(page)`. In a continuity run,
`ctx.returning` is `{ visitor, holdings }`, where `holdings` maps each saved
visitor counter declared by the published schema to its amount. In a fresh
run it is `null`.

The load check verifies that page A is signed in as the returning visitor and
that its initial `bd.state.mine` matches the saved amounts before page
scripts make any state changes. It allows zeroes for counters with no saved
row and skips saved keys that the published schema no longer declares as
visitor counters. A saved counter with passive income may read above its
persisted amount, up to its published cap.
A step can also export `returning` to verify the page shows
the saved data, for example by comparing HUD numbers with `ctx.returning.holdings`.
The gate calls it only on page A after setup, before the actions. It retries
until the hook returns `true` or the load check fails. The report says
`returning: not checked` when the UI hook did not run.

A raw journal row read is never proof that someone else's action drew on
screen. Real steps check the page's own UI or rendered state. In each
direction, check both visible pose updates and the world's shared action.
If the step exports `bodies`, return one visitor ID per drawn body, including
duplicates if present. The gate compares them with `bd.here()` on both pages
after join and reload, and on the remaining page after leave. `left` can
check removal when a step does not provide `bodies`.

## Gate module

`e2e/gate.mjs` exports `gate(config)`:

    {
      runDir,          // absolute run directory, already exists
      slug,
      appUrl,          // http://127.0.0.1:<port>
      playUrl,
      accounts,        // [{ username, password, display }] for two visitors
      returning,       // { visitor, holdings } for account A, otherwise null
      stateSchema,     // stored state schema from the publish response
      candidateDir,    // absolute candidate folder
      stepPath,        // resolved absolute path, including for the probe step
      probeKey,        // journal key for a transport-only run, otherwise null
      version,         // the version the publish appended
      headful,         // boolean
      coverage,        // 'fixture' | 'world ui' | 'transport only'
      publishWarnings  // warnings from the dry run and the real publish
    }

It returns the result, including `checks`, `passed` and `runError`, and
writes `report.md` and `result.json` into `runDir`. The runner prints the
verdict and exits 0 only when all ten checks pass. Failures before the gate
starts get a setup report from the runner.
Each gate `page.evaluate` and step hook has a 30-second timeout. A timeout
during a check reports `renderer stalled`, and the gate attempts the remaining checks.

## Run directory

    tmp/e2e/<slug>-<stamp>/
      data/registry.db          fresh registry
      data/worlds/<id>.db       world, seeded or copied then published
      db -> ../../../db         the repo's migration tree (noembed lookup)
      web/static/               this run's assets, built with OUTDIR
      serve, seed, mockllm      binaries built from this tree
      logs/                     build, web, tailwind, seed, mockllm, server
      creds/                    deleted at the end, or by the printed stop command with E2E_KEEP=1
      returning.json            copied world's selected visitor and raw holdings, when present
      report.md, result.json    kept
      *.png                     screenshots, when the gate takes them

`rel()` paths in the report are relative to the repo root. The app runs from
the run directory with explicit `APP_URL` and `PLAY_URL` on two loopback ports,
and with `OPENAI_BASE_URL` pointing at the run's own `cmd/mockllm`.

## Cleanup and exit

Children get a short environment allowlist, so the repo's `.env` never reaches
the app: no provider keys, TLS paths or foreign host URLs.

On success, failure or Ctrl+C the runner stops the app and mockllm, closes the
page contexts through the gate, and deletes `creds/`. Logs, binaries, the
world files and the report stay for inspection. With `E2E_KEEP=1` the browser
still closes, but once the gate returns the app and mockllm stay up even if
a browser check failed. The runner prints the app and play URLs, the
owner-only accounts file, and commands to republish the candidate or stop both
servers and delete `creds/`. Sign in at the app URL and enter the world from
the lobby. Setup failures and interrupts still clean up. The exit code is 0
only when the gate reports all ten checks passing.

Early failures (bad candidate path, missing step, missing Playwright) still
create the run directory and write `report.md` and `result.json`.

## Coverage labels

- `fixture`: the built-in `e2e/fixtures/shared` page.
- `world ui`: a candidate folder with its own step.
- `transport only`: the probe step, named by `E2E_PROBE_KEY`. It proves the
  server write and the live push, not that the page draws the row.

A fresh candidate run starts from the seed: empty history, journal, holdings
and saves. It proves new play, not stored data from the live world.

With `E2E_WORLD_DB`, the run starts from a copied world file instead: the seed
registers the copied world id and slug in its own fresh registry, copies the
file into the run's worlds folder, and runs the world migrations on open. The
candidate is then published on top of that world. Account A is bound to the
holder with the latest state op or journal activity. Holders with no activity
rows still qualify; if there are no holders, the newest journal visitor is
used. Set `E2E_VISITOR` to choose a specific holder or journal visitor.
Continuity needs at least one such visitor. Account B is new.

The file name must be the world id, as a read-only copy of
`<WORLDS_DIR>/<id>.db` gives it; `E2E_SLUG` names the world.
