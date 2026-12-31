# Changelog

The version matches `plugin.cfg` and `core/wire.gd`; release tags are `vX.Y.Z`.
Each entry states which Peekaboo service version it needs.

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
