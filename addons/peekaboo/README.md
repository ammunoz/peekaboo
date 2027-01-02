# Peekaboo Godot addon

Self-hosted LiveOps reporting for Godot games. The static API is `class_name LiveOps`.

## Install

1. Download `peekaboo-addon-<version>.zip` from the
   [latest release](https://github.com/ammunoz/peekaboo/releases/latest) (or the release matching
   your service).
2. Unzip it into your Godot project root, next to `project.godot`. It creates `addons/peekaboo/`:

   ```sh
   unzip peekaboo-addon-0.3.1.zip -d /path/to/project
   ```

3. Let Godot import once so the global class cache is rebuilt (needed for headless runs):

   ```sh
   godot --headless --path /path/to/project --import
   ```

4. Add `peekaboo.json` to the project and call `LiveOps.install_server(...)` or
   `LiveOps.install_client(...)` on the main thread.

From a checkout of this repository, copy `addons/peekaboo/` into the project instead. To update,
replace the whole `addons/peekaboo/` folder; see [CHANGELOG.md](CHANGELOG.md).

## Supported Godot versions

- **Godot 4.5+**: tested, including automatic error capture.
- **Godot 4.2**: best-effort and untested; automatic error capture is unavailable.
- **Godot 3**: unsupported.

## Documentation

- Addon package and install details: <https://github.com/ammunoz/peekaboo/blob/main/docs/reference/addon.md>
- GDScript API: <https://github.com/ammunoz/peekaboo/blob/main/docs/reference/api-gdscript.md>
- Quickstart: <https://github.com/ammunoz/peekaboo/blob/main/docs/quickstart.md>

## License

MIT; see [LICENSE](LICENSE).
