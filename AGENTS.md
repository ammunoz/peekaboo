# AGENTS.md

## Build and test

- `make test` builds the web UI and runs the Go and Godot addon tests.
- `make conformance` runs the example game against a throwaway service.
- `make docs-check` checks relative links in the docs.
- Needs Go, Node and Godot (4.5 or newer). `scripts/docs-check.sh` also needs Python 3.
- The web UI is compiled into `web/dist` and embedded in the Go binary, so rebuild `make web`
  after changing `web/src` before building or running the server.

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
