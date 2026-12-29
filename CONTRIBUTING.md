# Contributing to Peekaboo

Contributions are welcome: bug reports, fixes, new modules, docs and examples.

## Pull requests

- Open a pull request against `main` and fill in the template. Describe **what** changes, **why**,
  and **how you checked it**.
- Keep each pull request focused. Unrelated cleanups are easier to review separately.
- By contributing, you agree that your contribution is licensed under the [MIT License](LICENSE)
  and that you have the right to submit it.
- Run `make test`. Also run `make conformance` when your change touches the Go service, addon,
  example game or deploy scripts, and `make docs-check` when you change documentation. Say in
  the description what you could not run (for example if you do not have Godot installed).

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
