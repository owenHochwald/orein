# Orein

Owen + rein. A tiny Go coding harness for learning how little runtime a capable model actually needs.

**Status:** Codex-ready scaffold. The CLI exposes help and version; the agent runtime is not implemented yet.

## First build

1. Read [AGENTS.md](AGENTS.md) and [the spec](docs/spec.md).
2. Pick the first open implementation ticket from [the ordered backlog](docs/backlog.md).
3. Run the same gates as CI: `make check`. Go 1.25+, Git, Bash, and Make are needed; no model key is required.

| Command | Gate |
| --- | --- |
| `make typecheck` | Compile production and test packages |
| `make lint` | gofmt + go vet |
| `make unit` | Standard Go package tests |
| `make acceptance` | Black-box compiled CLI tests |
| `make gherkin` | Godog features exercising the compiled CLI |
| `make mutation` | Require the Go unit suite to kill every listed domain mutant |

The first usable demo will guide an agent through a harmless retry-counter bug in a disposable Git fixture, verify the proposed patch independently, and leave the original checkout untouched.

For the PR loop and review gates, see [agent-assisted development](docs/development.md).

## Map

- `cmd/orein`: CLI entry point.
- `internal/harness`: one small runtime package initially; split only when concrete boundaries earn it.
- `test/acceptance`, `test/bdd`: black-box and Gherkin tests; Go step definitions.
- `tools/mutation`: Go mutation runner, deliberately scoped to named invariants.
- `docs/`: specification, decisions, experiments and issue copies.
- `eval/`: protected fixtures and independent scoring, to be implemented after the first slice.

A worktree keeps normal changes reviewable; it is not a security sandbox. Model calls, repository files and tool output cannot authorize actions.
