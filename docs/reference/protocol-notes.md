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
