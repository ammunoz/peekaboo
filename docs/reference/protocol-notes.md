# Game-agent protocol notes

Implementation notes on the game-agent protocol. Existing peers remain compatible: unknown
fields and unknown non-fatal message types are ignored.

## Command handler reporting

- `hello` carries an optional `handlers` array of registered command names:
  `"handlers": ["kick", "message", "set_next"]`. Older addons that omit the field are treated as
  having no registered handlers, so no commands are offered for them.
- New message type `handlers` (game → service), sent after `register_command` /
  `unregister_command` while the session is ready:
  `{"v":1,"type":"handlers","game_id":"...","server_id":"...","id":"...","ts":...,"body":{"names":[...]}}`.
  Unknown fields in the body are ignored. The service updates the hub server state `handlers` list
  (sorted, de-duplicated, capped at 128 names). If the connection is not ready yet, the addon
  includes the current names in the next `hello` or sends `handlers` right after `declarations_ok`
  when the list changed between `hello` and readiness.
- `GET /api/v1/games/{g}/commands` returns the server's reported `handlers` along with the command
  catalog; availability is computed from the manifest declaration plus this list.

## Addon commit

- `hello.addon.commit` is optional and additive: 1–64 hex characters or `dev`. The addon sends
  the commit stamped into `core/build_info.gd` by `git archive`, or `dev` in a working copy.
- A newer service accepts an addon that omits it (empty commit). An invalid value (longer than
  64 characters or not hex/`dev`) is rejected with fatal `invalid_hello`.
- The service records the value as `addon_commit` in the live server snapshot next to
  `addon_version`; `/api/v1/games/{g}/servers` and `/overview` expose both, and the dashboard's
  server details show the addon version and short commit.
- Older services ignore the unknown field; this stays within `peekaboo.v1`.

## Command delivery and results

- `command` (service → game) body: `command_id, name, target, args, issued_at_ms, deadline_ms,
  timeout_ms, attempt`. `target` is `{}`, `{"room_id":...}` or `{"player_ref":..., "room_id"?:...}`.
- `command_result` (game → service) body: `command_id, status(ok|error|rejected), code, message,
  data?, finished_at_ms`.
- The service resends the same `command_id` every 2 seconds until `deadline_ms`, incrementing
  `attempt`. The addon caches the last 128 results and never invokes a handler twice for the same
  `command_id`: it replays cached terminal results, ignores duplicates while pending, and reports
  `rejected/expired` when a pending command passes its deadline.
- Result status mapping on the service: `ok` → `succeeded`, `error` → `failed`, `rejected` →
  `rejected`. The first terminal result wins; unknown ids and results from another server are
  ignored. Deadline expiry or a new `instance_id` in `hello` moves a non-terminal command to
  `unconfirmed` (never `failed`).

## Player feedback

- **Events lane.** `feedback.submitted` and `feedback.shown` are delivered inside `batch.events[]`
  and count toward the batch's event limit. They are not core event names (they do not appear in
  Explore or the `events` table). The service processes feedback only when the `events` lane is
  negotiated; if `events` is not negotiated, the event loop does not run and nothing is stored. A
  manifest without the `feedback` capability rejects them with `undeclared_capability`; when the
  manifest declares it but the `feedback` wire capability was not negotiated, they are skipped
  silently. The addon validates and queues server-side feedback in its `custom_events` lane so a
  burst of feedback cannot push out core events.
- **Idempotency.** Every feedback write is idempotent on `(game_id, record_id)`. Replaying a batch,
  resending an event with the same `submission_id`, or retrying a client record after it was stored
  adds nothing; deleting a response leaves a deletion tombstone, so a retry (including an
  unacknowledged batch) cannot bring the response or its matching prompts back. The same applies to
  "Forget this device" (`delete_install`) and moderator deletes.
- **Why `submission_id` exists.** Ordinary WebSocket events are stored as
  `srv:<server>:<batch>:<index>`, which ties a row to the batch containing the player's match and
  gameplay events. Feedback must not reuse that form. On the agent WebSocket the addon therefore
  makes a random 32-hex `submission_id` once, when the `feedback.*` event is built, and keeps it
  unchanged when the event is requeued or resent (including `prepend_events`). The service stores
  the record as `"srv:" + submission_id`; no batch id, run id or server id is part of that id. Over
  HTTP ingest the record already has a random `record_id`; `submission_id` is not accepted there (it
  is an unknown field). For anonymous forms the stored context is also scrubbed: run/install/player
  ids, room/match ids and round are blank/null, timestamps are floored to the hour, and only the
  server id, activity, release, platform, form version and prompt id remain (prompt id is not part
  of the API).
- **Form registration.** Manifests are registered by `declarations` (WebSocket) or
  `peekaboo manifest add` (CLI); both register every `feedback` form version before storing the
  manifest. The same `(game_id, form id, version)` with a different definition is rejected as
  `invalid_declaration` with ref `/feedback` over the WebSocket (or an error from the CLI), and the
  whole registration rolls back. A new `version` is accepted and both versions stay registered.
  Forms are only added: removing a form from the manifest does not unregister it, so old game builds
  keep working. HTTP-ingest submissions are validated against the registered form version, not
  against the current manifest; agent-WebSocket submissions are validated against the manifest
  the game declared (forms are registered before that manifest is stored).
- **Comments stay private.** Comment/answer text lives only in the `feedback_answers` table, never
  in `events`, `audit_log`, server logs, reject paths, SSE payloads or `batches.ack`. Feedback is
  excluded from the normal event projection and Explore.
