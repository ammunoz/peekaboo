# Changelog

The version matches `plugin.cfg` and `core/wire.gd`; release tags are `vX.Y.Z`.
Each entry states which Peekaboo service version it needs.

## 0.3.1

No service changes needed; works with any 0.3.x service.

- Ships Godot `.uid` files for every addon script, so projects keep the same script ids across
  machines and releases instead of generating their own.
- Minimum Godot version remains 4.5.

## 0.3.0

Needs the upgraded Peekaboo service that accepts `device_snapshot`. Older services reject that
record individually (the client drops rejected records); the rest of telemetry keeps working.

- New `device_snapshot` diagnostic record, sent once per app run when diagnostics is enabled and
  not persisted: OS version, device model, CPU name and cores, RAM bucket, GPU name/vendor/type
  and API version, graphics API and renderer, screen/window sizes, DPI, scale, refresh rate and
  V-Sync. Empty, `GenericDevice`, zero and negative values are omitted. No unique device ID or
  slow video-adapter driver query is used.
- New `device_snapshot_hook` client install option: a test seam Callable returning a raw hardware
  Dictionary, like `transport_hook` and `clock`.
- The dashboard's Audience performance tab can group by GPU and OS version (with the upgraded
  service).

## 0.2.0

First public release. Needs Peekaboo service 0.2.0 or newer for the full feature set; the wire
protocol stays `peekaboo.v1`, and older services ignore the new optional `hello.addon.commit`
field.

- Breaking changes: none from a released addon (`0.1.0` was never released).
- Server error capture scrubs configured secrets and accepts an optional `error_filter` callback;
  `redact()` also scrubs errors already queued or in flight. See
  [api-gdscript.md](https://github.com/ammunoz/peekaboo/blob/main/docs/reference/api-gdscript.md).
- `hello.addon.commit` and `status().addon_commit` report the addon build commit. A working copy
  or source archive reports `dev`; a release zip carries the commit hash.
- Server details in the dashboard show the addon version and short commit.
- The package includes `LICENSE`, `README.md` and this changelog.
