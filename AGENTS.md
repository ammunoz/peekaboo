# AGENTS.md

## Build and test

- `make check` before considering work done: gofmt, web build/typecheck, `go vet`,
  shellcheck, actionlint, docs-check, hook/update/release/addon script tests and `go test`.
- `make verify` before pushing: `check`, `test-race` (needs gcc), Godot addon tests and
  `conformance` (needs Godot 4.5+), `govulncheck` and `gitleaks`.
- `make hooks` installs the git hooks (`pre-commit` runs `make check`; `pre-push` runs the
  private-name check from `$PEEKABOO_PRIVATE_NAMES`, `git config peekaboo.privateNames`, or
  `${XDG_CONFIG_HOME:-$HOME/.config}/peekaboo/private-names`, one name per line with `#`
  comments; tests use made-up names only).
- Needs Go, Node/npm, shellcheck 0.12.0+, Python 3, git, jq and unzip; gcc, Godot and curl for `verify`.
  `make test` builds the web UI and runs the Go and Godot addon tests.
- `make docs-check` checks relative links in the docs.
- The web UI is compiled into `web/dist` and embedded in the Go binary, so rebuild `make web`
  after changing `web/src` before building or running the server.
- `peekaboo version` prints the build version.

## Rules

- Keep the core game-agnostic. Game names and concepts belong in a game's manifest and adapter.
- Use "activity" for a game's modes, in code and display text (the default label is
  "Activity"). A game's manifest may set its own label.
- Never edit an existing database migration; add a new one in `internal/store/migrations/`.
- When a public API, wire message or manifest field changes, update `docs/reference/` and
  `contracts/` in the same change.
- Keep admin UI text to what helps someone act on or understand the data.
- Do not commit secrets, personal data, local paths or private project names.

## Contributions

- Read `CONTRIBUTING.md` before preparing a pull request.
- Do not write pull request descriptions, issue text or review replies for the user, and do not
  open pull requests or post comments on your own. The explanation must be the user's own words;
  only help with translation or spelling if they ask. If their explanation is missing, ask them
  for it.
- Tell the user what you changed, what you tested, and what you could not verify.
