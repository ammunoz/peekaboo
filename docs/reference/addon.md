# Godot addon package

The Godot addon lives in `addons/peekaboo/` and exposes the static facade
`class_name LiveOps`. Version `0.3.0` is current (`0.2.0` was the first release); its change history and required
service versions are in [addons/peekaboo/CHANGELOG.md](../../addons/peekaboo/CHANGELOG.md).
The API reference is [api-gdscript.md](api-gdscript.md).

## Install

### From a release zip

1. Download `peekaboo-addon-<version>.zip` from the
   [latest release](https://github.com/ammunoz/peekaboo/releases/latest), or from the release that
   matches your service.
2. Extract it into the Godot project root (the folder containing `project.godot`). The archive
   has the prefix `addons/peekaboo/`, so it creates `addons/peekaboo/`:

   ```sh
   unzip peekaboo-addon-0.3.0.zip -d /path/to/game
   ```

3. Import once so Godot rebuilds the global class cache, especially for headless runs:

   ```sh
   godot --headless --path /path/to/game --import
   ```

The zip contains the addon scripts, `plugin.cfg`, `LICENSE` (MIT, identical to the repository
`LICENSE`), `README.md` and `CHANGELOG.md`. Releases also publish `SHA256SUMS` covering the zip.

### From the registry

The same zip is published as an OCI artifact at `ghcr.io/ammunoz/peekaboo-addon` for anonymous
pull. Each artifact holds the zip and its `.sha256` file with version, commit and checksum
annotations. Tags:

- `edge` and `sha-<short>` on every push to `main` (`edge` only while that commit is the tip of
  `main`).
- `X.Y.Z` on release tags, including pre-release tags such as `0.2.0-rc1`.
- `X.Y` and `latest` only for the highest full release, never for a pre-release or an older
  release line.

`scripts/fetch-addon.sh` needs only `curl`, `jq`, `unzip` and `sha256sum`. It gets an anonymous
token, reads the manifest, downloads the zip layer by digest, verifies its SHA-256, unpacks it
into the output directory (creating `addons/peekaboo/`) and prints one JSON object:

```sh
scripts/fetch-addon.sh --channel latest --out /path/to/game
# {"version":"0.3.0","commit":"<40-hex>","sha256":"<64-hex>"}
```

`--channel` accepts `latest`, `X.Y`, `X.Y.Z` or `edge`. `--repo OWNER/REPO` overrides
`ammunoz/peekaboo-addon`; `--registry URL` overrides `https://ghcr.io` (useful for a mirror or
tests). The package must be public in the registry's package settings for anonymous pulls to
work.

### From a checkout

Contributors working from a checkout can copy `addons/peekaboo/` into the game instead (and
`make example-sync` copies it into `examples/minimal-game`). When updating, replace the whole
`addons/peekaboo/` folder rather than merging old and new files by hand.

## Version and commit

- `plugin.cfg` and `core/wire.gd` (`ADDON_VERSION`) carry the same version. `make check` runs
  `scripts/addon-version-check.sh`, which checks that they agree, that `addons/peekaboo/LICENSE`
  matches the root `LICENSE`, and that the version was bumped when `addons/peekaboo` changed
  since the newest `v*` tag.
- `core/build_info.gd` holds `COMMIT := "$Format:%H$"`. `.gitattributes` marks the file
  `export-subst`, so `git archive` (and `make dist`) replaces the placeholder with the commit
  hash. In a working copy or a tree archive the value starts with `$` and reads as `dev`.
- `status().addon_version` and `status().addon_commit` report the values locally.
- `hello.addon.commit` sends the commit to the service (optional; `dev` or up to 64 hex
  characters). Older services ignore the unknown field. Newer services record it as
  `addon_commit` in the live server snapshot and show the addon version and short commit in the
  dashboard's server details.

## Supported Godot versions

- **Godot 4.5+**: tested, including automatic error capture.
- **Godot 4.2**: best-effort and untested; automatic error capture is unavailable.
- **Godot 3**: unsupported.

See [api-gdscript.md](api-gdscript.md#godot-version-support) for details.

## License

The addon is MIT licensed; the package includes `LICENSE`, identical to the repository root
`LICENSE`.
