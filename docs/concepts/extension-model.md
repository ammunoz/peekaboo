# Extension model: core, modules, per-game layer

Peekaboo supports many Godot games with one service binary and one addon. It does that by keeping
three layers strictly apart and making the per-game layer **declarative and owned by the game
repository**.

## Ownership

| Layer | Owns | Lives in | Who changes it |
|---|---|---|---|
| **Core** | Transport (`peekaboo.v1` auth, hello, declarations, heartbeat, batches, acks, commands), build/run identity, health, gauges, error/crash capture and grouping, alerts (dashboard plus one optional alert webhook), audit, Explore, the shell UI and admin auth. | `cmd/peekaboo`, `internal/{agentws,crash,alerts,audit,admin,hub,config,store,...}`, `addons/peekaboo/core/`, `addons/peekaboo/live_ops.gd`, `web/` shell | Peekaboo maintainers |
| **Optional modules** | One capability each: `rooms` (live snapshots), `players` (joins/departures/player views), `matches` (matches/rounds), `scores` (score/stats series), `participation` (per-player round classification), `custom_events` (declared `game.*` events + Explore). Plus `commands`. | GDScript helper in `addons/peekaboo/modules/<module>.gd`, Go projector in `internal/project`, admin endpoints in `internal/admin/modules*.go`, UI screen in `web/src/screens/` | Peekaboo maintainers; enabled per game |
| **Per-game layer** | Vocabulary (`labels`), activities and scoring rules, typed room/player fields, custom events, commands, client consent/screens/funnel, and the adapter code that calls `LiveOps` at game lifecycle points. | **The game's own repository**: `peekaboo.json` plus a script such as `server/liveops/adapter.gd` (name is yours) | The game's developers |

Consequences:

- **No game id, game term or game rule appears in `internal/`, `web/` or `addons/peekaboo/`.** The
  only places that name concrete games are `examples/`, `testdata/`, tests and documentation
  (notably the worked example). (There is currently no automated vocabulary test in the repo;
  this is a maintained design rule, checked by review.)
- **One install, many games and servers.** Every stored record is keyed by `(game_id, server_id)`.
  A game can have several servers (`prod`, `staging`, `eu`), each with its own key and optional
  operations adapter.
- **Modules are opt-in through the manifest.** A module's data is accepted only when the manifest
  declares its capability, and the UI shows only the screens for capabilities of the game's
  current manifest. `scores` deliberately does not depend on `matches` (persistent worlds without
  rounds); `participation` requires `matches` and `players`.
- **The dashboard is generic.** Screens render from declared fields/events/commands and labels;
  it provides a generic Scores screen and a closed, parameterised Explore screen
  grammar.

## Manifest lifecycle

`peekaboo.json` is a closed JSON object (unknown fields rejected, max 256 KiB) validated against
the rules in [reference/manifest.md](../reference/manifest.md) (schema:
`contracts/manifest.schema.json`). The **hash** is `sha256:<hex>` of the canonical JSON (sorted
keys, no insignificant whitespace).

### Two ways a manifest enters the service

1. **Automatic, from an authenticated game server.** After auth and `hello_ok`, the addon sends
   its manifest in a `declarations` message. The connection is already mutually authenticated
   with the server's HMAC key for that `(game_id, server_id)`, so a manifest from that server is
   accepted automatically when it validates:
   - parse/validate whole; anything invalid is rejected whole with an `error` message
     `code:"invalid_declaration"`, non-fatal, and `ref` set to a JSON pointer to the offending
     field (e.g. `/activities/0/rules_version` or `/game_id`). The connection stays open but
     cannot send batches until a valid manifest is declared (`declarations_ok` never arrives;
     the addon stays in state `declarations` and reports `last_error`).
   - `game_id` in the manifest must equal the connection's `game_id` (otherwise
     `invalid_declaration` at `/game_id`).
   - the game row is auto-created with the manifest's `display_name` if it does not exist (so an
     operator only needs `game add` for serverless/CLI flows; `server add` still requires the game
     row, so in practice create the game first).
   - the manifest body is stored immutably under its hash (`manifests` table, insert-once);
     `activity_rules` records `(game, activity, rules_version) -> definition hash`.
   - the server's session is pinned to this hash: batches from this connection are validated
     against the manifest it declared, even if the game's "current" manifest later changes.
2. **CLI, for serverless games and pre-registration.**
   `peekaboo manifest add --game GAME FILE [--config PATH] [--db PATH]` requires the game row to
   exist (`peekaboo game add --id GAME --name NAME`), requires `manifest.game_id == --game`,
   validates, canonicalises, hashes, stores immutably, registers activity rules, sets the
   manifest current and audits `manifest.add` (actor `cli`, role `cli`, params hash/file/inserted).
   It is the right path for client-telemetry-only / single-player games with no server, and for
   publishing a new manifest before servers roll.

The CLI and the server path use the same validator and the same rules-version check.

### Immutability by hash and "current"

- Manifest bodies are never updated in place. A changed manifest is a new hash and a new row.
- The **current** manifest (per game) is the one whose capabilities drive the dashboard's
  `/nav` screens and labels; Explore validates `game.*` events against the current manifest; the
  ingest validates client screens/funnel/events against the current manifest. Each server
  session's telemetry is validated against the manifest that session declared.
- When a server declares a manifest whose hash differs from current, it becomes current, and
  **all other servers of that game are marked drifted** (`drift = true`). An audit entry
  `manifest.changed` records `from`, `to`, `server_id` and `diff` (a list of JSON pointer paths
  that differ between the two canonical bodies, capped at 200; `/` when one side is empty or
  unparseable). The declaring server's own drift flag is cleared.
- `peekaboo manifest add` with a changed hash also sets the new manifest current and marks every
  server that has a role (has a key id) as drifted; it writes `manifest.add` audit with
  `inserted: true/false` (false if the exact hash was already stored).
- Drift is cleared for a server when that server reconnects and declares the current manifest (or
  when the new manifest is accepted from it). `GET /api/v1/games/{g}/servers` and `/overview`
  expose both `manifest_hash` (last declared) and `current_manifest_hash`, and compute
  `drift = storedDriftFlag || (haveSnap && manifest_hash != "" && current_manifest_hash != "" &&
  manifest_hash != current_manifest_hash)`.
- Because old bodies are kept, changing the current manifest never rewrites history: old
  sessions, scores, and rounds still reference the hash/version they were recorded under.

### `rules_version` immutability

An activity declaration is `{id, label?, rules_version, score_direction?, stats?[]}`. The service
computes a definition hash for each activity declaration and records
`(game_id, activity_id, rules_version) -> definition_hash`.

- Registering the same `(activity, rules_version)` with a **different** definition is rejected
  whole:
  - in `manifest add`: `peekaboo manifest add: manifest: activity "X" rules_version "Y" already
    registered with a different definition` (exit 1);
  - over the agent socket: `error` `code:"invalid_declaration"` with `ref:"/activities"`.
- Registering the same pair with the same definition again is fine (same manifest or another
  manifest with identical definition).
- To change scoring semantics (a stat, its type/values, `score_direction`, label-only changes are
  also part of the current definition hash) register a **new** `rules_version`, for example
  `"gather-1"` → `"gather-2"`. The addon must then send that version in `record_scores`; old
  data stays under the old version. The Scores API/UI groups by `(activity, rules_version)` and
  never merges versions.
- The addon also enforces this locally: `record_scores` checks the activity's declared
  `rules_version` and rejects with `rules_version_mismatch`, and the service's batch validation
  checks it too.
- Events carry a `version` (default 1) in the manifest. Changing an event's props incompatibly
  should bump the event's `version`; the stored event payload keeps its manifest version. (The
  service does not refuse a changed event definition under the same name+version the way it does
  activities; treat bumping `version` as required discipline.)
- Deleting an activity from a later manifest is allowed (it is a new manifest); its old data
  remains queryable by `activity`/`rules_version` filters.

### Rolling a manifest out

1. Update `peekaboo.json` in the game repo (new `rules_version` or activity/event/field/command
   changes), validate locally with `peekaboo doctor --project <game-dir>`.
2. Deploy game servers with the updated addon/manifest (they declare it on connect).
3. Or publish first with `peekaboo manifest add` (CLI) so the game is "current" before servers
   roll; servers still on the old manifest show `drift = true` until they update, and their data
   continues to validate against their own declared manifest.
4. Watch `/servers` (drift) and the audit log until all servers report the new hash. See
   [guides/upgrade.md](../guides/upgrade.md#4-rolling-manifest-changes).

A manifest change is **not** a service upgrade: no migration, no restart needed.

## Capability negotiation

Two different "capabilities" exist; do not confuse them.

1. **Wire capabilities** (transport-level, negotiated in the handshake). The addon sends
   `hello.capabilities = {core:1, gauges:1, events:1, commands:1, error_capture:1, rooms:1,
   players:1, matches:1, scores:1, participation:1}`. The service answers `hello_ok.capabilities`
   with the **intersection, lower version**. Only `core:1` is mandatory. A call for a
   non-negotiated capability is a counted no-op on the addon (`status().noops`). Unknown
   capabilities from either side are ignored. The service reports the negotiated set per server
   as `capabilities` on `/servers` (e.g. `["core","gauges",...]`).
2. **Manifest capabilities** (product-level, declared in `peekaboo.json`). One or more of
   `rooms`, `players`, `matches`, `scores`, `participation`, `custom_events`, `commands`.
   These decide what the service **accepts and stores** (events are checked against the session
   manifest; `custom_events` maps to the wire `events` capability; `rooms` require manifest
   `rooms`; commands require manifest `commands` plus declaration and handler) and what the
   dashboard **shows** (`/nav` screens). `participation` requires `matches` + `players`;
   `scores` has no dependency on `matches`.

So a module works only when the manifest declares it **and** both sides negotiate its wire
capability. Newer addons talking to an older service degrade by no-op for capabilities the
service does not offer; newer services accept older addons that omit newer message fields
(`handlers` in `hello`, for example) with conservative defaults.

The protocol version is `peekaboo.v1` (subprotocol string; envelope `v: 1`; auth transcript
`peekaboo-auth-v1`). The service refuses other subprotocols with `unsupported_protocol`.

## What is deliberately not extensible

Peekaboo loads **no third-party code from a game or at runtime**. The UI sets CSP
`default-src 'self'`. In particular there is no:

- **Plugin code** in the service or addon — the addon is a fixed GDScript codebase copied into the
  game; the per-game layer only calls its public API and supplies a manifest.
- **SQL / JavaScript / HTML injection points** — Explore is a closed grammar compiled to
  parameterised SQL over a fixed set of events/columns; manifest labels are rendered as text;
  there are no custom scripts, templates, iframes or expressions. Unknown Explore fields or
  operators return 400.
- **Custom report definitions** — `reports` is accepted only as an array and ignored in v1
  (doctor warns `PB010`).
- **Bans** — not a command, manifest field or server feature anywhere; `kick` removes a player
  from a room only. Unknown arguments (including ban-like fields) are rejected.
- **Runtime adapter code inside Peekaboo** — operations adapters are root-owned TOML files with
  fixed `argv` arrays executed by `peekaboo-ctl` (no shell, no caller-supplied paths/argv/units).
  Games cannot upload adapters through the admin API; operators install them with
  `peekaboo-ctl adapter add`.
- **Free-form admin queries or custom HTTP hooks** — the only outbound hook is one optional
  server-wide alert webhook configured in `peekaboo.toml` (its URL is a secret, and its JSON body
  carries only game/server/kind/severity/state/time, never player data or error text); there are
  no arbitrary webhooks, per-game notification settings, saved views, CSV export, consoles,
  per-game ingest tokens, or player-hosted live control in v1.

Also deliberately game-side: consent wording/prompts and privacy disclosures, player identity
choice (`seat` vs `persistent`), and whether gameplay analytics is opt-in or opt-out. Peekaboo
only stores and shows what the game declares and sends.

## Adding a module (for Peekaboo maintainers)

The module framework is registry-based so a new optional module is a set of parallel additions
rather than edits scattered through core code:

1. Contracts and manifest validation (`contracts/manifest.schema.json`, `internal/manifest`,
   `addons/peekaboo/core/schema.gd` LISTS plus manifest validation).
2. Addon helper under `addons/peekaboo/modules/<module>.gd` plus a facade method on `LiveOps` if
   needed; capability check first (`core.has_capability(cap)` → `mark_noop`), strict validation
   of ids/fields/reserved keys, then `core.queue_*`.
3. Service validation in `internal/agentws/batch.go` and projector in `internal/project` (event
   name → projector registry), aggregation in `internal/aggregate`, store queries in
   `internal/store` (game-scoped every time).
4. Admin endpoints in `internal/admin/modules_<name>.go` requiring role `viewer` and the game's
   manifest capability (404 otherwise), with fixtures/tests.
5. UI screen in `web/src/screens/` plus registration in the screen registry / `screensFor`.

Rules: no game names in these files; every query filtered by `game_id`; unknown/undeclared data
rejected at ingest rather than sanitised later; data remains valid against the manifest declared
by the server that sent it.

## Enforcement and verification

- Layering and vocabulary are reviewed; tests cover module behaviour (`internal/admin/modules_test.go`,
  `internal/project`, `internal/aggregate`, `tests/godot/tests/test_modules.gd`) and manifest
  validation with fixtures in `testdata/games/`.
- `make conformance` exercises the service with the example game across modules and commands.
- The golden transcripts in `contracts/golden/` pin wire/HMAC behaviour so Go and GDScript cannot
  drift silently.
- `scripts/docs-check.sh` verifies that relative Markdown links in `docs/` resolve to existing
  files; reference pages are hand-maintained against the code, so changing a public signature
  means updating its reference page in the same change.
