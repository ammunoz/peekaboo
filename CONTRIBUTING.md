# Contributing to Peekaboo

Contributions are welcome: bug reports, fixes, new modules, docs and examples.

## Pull requests

- Open a pull request against `main` and fill in the template. Describe **what** changes, **why**,
  and **how you checked it**.
- Keep each pull request focused. Unrelated cleanups are easier to review separately.
- By contributing, you agree that your contribution is licensed under the [MIT License](LICENSE)
  and that you have the right to submit it.
- Run `make check` before opening a pull request. It covers gofmt, the web build and typecheck,
  `go vet`, shellcheck, actionlint, docs links, the hook, update, release and addon script tests,
  the addon version check and `go test`.
- Run `make verify` when your change touches the Go service, addon, example game or deploy
  scripts. It adds `test-race`, the Godot addon tests, `conformance`, `govulncheck` and
  `gitleaks`. Say in the description what you could not run (for example if you do not have
  Godot installed).
- Required tools: Go, Node/npm, shellcheck 0.12.0 or newer, Python 3, git, jq and unzip for `make check`; gcc
  (for `test-race`), Godot 4.5+ and curl for `make verify`. `make image-test` needs Docker with
  Compose. Missing tools fail with `error: <tool> not found`.
- Install the git hooks with `make hooks` (`core.hooksPath .githooks`). The pre-commit hook runs
  `make check`; the pre-push hook runs `scripts/private-names.sh`.

### Private-name check

The pre-push hook blocks a push that contains a name from your local private-name list. The
list path is `$PEEKABOO_PRIVATE_NAMES`, else `git config peekaboo.privateNames`, else
`${XDG_CONFIG_HOME:-$HOME/.config}/peekaboo/private-names`. One name per line; blank lines and
lines starting with `#` are ignored. Matching is case-insensitive fixed-string across ref names,
commit and tag messages, author and committer, file names, added lines and binary blobs. Case
folding covers ASCII letters only, so list each spelling of a name with other letters. If the
list is missing the hook warns and passes; set
`git config --bool peekaboo.requirePrivateNames true` to make a missing list block. Never put
real private names in the repository, including tests.

### Releasing (maintainers)

1. Bump `version` in `addons/peekaboo/plugin.cfg` and commit.
2. Tag the commit `vX.Y.Z` matching that version and push the tag. A pre-release tag
   `vX.Y.Z-suffix` is also accepted when its base `X.Y.Z` matches the addon version. CI runs
   `make release-check TAG=...`, builds and pushes the image, and creates or updates the GitHub
   release with the archives, addon zip and `SHA256SUMS`.
3. Published image tags are `X.Y.Z`, `X.Y`, `latest` and, for `main` builds, `edge` and
   `sha-<short>`. `latest` and `X.Y` move only when the tag is the highest full release; a
   pre-release tag or an older release line never moves them. Pre-release tags publish only
   their versioned tags (for example `0.2.0-rc1`) and a pre-release GitHub release; a full
   release that is not the highest is still published but is not marked latest. `edge` moves
   only when the run's commit is still the tip of `main`; `sha-<short>` is always pushed on
   `main`. `edge` can migrate the database irreversibly, so use it on test servers only.

## AI-assisted contributions

AI-assisted contributions are welcome, including code written entirely by an LLM. The rules are
about understanding and accountability, not about which tools you use:

- **The pull request description, issue text and your review replies must be written by you**, in
  your own words. They should explain what changes, why, and how you checked it. Using AI to
  translate, fix spelling or tighten your own wording is fine.
- **You are responsible for everything you submit.** Read, understand and test the code before
  asking for review, and be able to answer questions about it.
- **Do not open pull requests or post review comments with unattended agents.** A human must
  submit and take part in the discussion.
- Pull requests whose author cannot explain the change, or that were opened or answered
  automatically, may be closed without review.

Tell us which AI tools you used if you like; it is not required.

## Code conventions

- Peekaboo's core is game-agnostic. Game names, modes and rules belong in that game's manifest
  and adapter, never in the core.
- Use "activity" for a game's modes, in code and display text (the default label is
  "Activity"). A game's manifest may set its own label.
- Never edit an existing database migration in `internal/store/migrations/`; add a new one.
- When you change a public API, wire message or manifest field, update the matching page in
  `docs/reference/` and the JSON Schemas in `contracts/` in the same pull request.
- The admin UI shows only what helps someone act on or understand the data.
- Keep secrets and personal data out of logs, fixtures and examples.

## Reporting security issues

Please do not open a public issue for security problems. Contact the maintainer privately through
GitHub instead.

Only one tag workflow runs at a time, and a newer tag push replaces a queued one; push tags one at a time and check the Actions run for each release.
