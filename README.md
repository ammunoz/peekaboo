# Peekaboo

Self-hosted LiveOps dashboard for any Godot game: telemetry, live state, player statistics,
crash reports and admin actions, on the same VPS as the game server.

- **Docs:** [docs/README.md](docs/README.md)
- **Quickstart (under 15 minutes):** [docs/quickstart.md](docs/quickstart.md)
- **Deploy guide:** [docs/guides/deployment.md](docs/guides/deployment.md)
- **Worked example:** [docs/guides/worked-example.md](docs/guides/worked-example.md)

Quick checks from a checkout:

```sh
make test          # Go, web build, Godot addon tests
make conformance   # example game against a real throwaway service
make docs-check    # relative link check
```

Layout: `cmd/peekaboo` (service), `cmd/peekaboo-ctl` (root helper), `internal/` (Go packages),
`web/` (admin UI), `addons/peekaboo/` (Godot addon, static API `LiveOps`), `examples/minimal-game/`,
`deploy/`, `contracts/`, `docs/`.

## Contributing

Contributions are welcome, including AI-assisted ones. See [CONTRIBUTING.md](CONTRIBUTING.md)
for the rules, especially the requirement that pull request descriptions and review replies are
written by a person.

## License

[MIT](LICENSE).
