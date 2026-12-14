# Orein

Owen + rein. A tiny Go coding harness for learning how little runtime a capable model actually needs.

**Status:** The CLI runs an offline scripted model with fake checks by default. It also supports approved local execution against synthetic Git fixtures on Linux and macOS, with one opt-in model provider.

```sh
go run ./cmd/orein run --script test/fixtures/failed-check.json
```

The script is a regular JSON file of up to 1 MiB. It supplies a task, a check name, model turns, and fake check results in dispatch order. The CLI emits JSONL turn, intent, and result events on stdout. A complete run exits 3 when its last check failed and 2 when it ends with an unverified proposal. Exit 4 means a run budget was exceeded, 130 means interrupted, and 1 reports an invalid script, rejected turn, or infrastructure error. Build the binary directly to inspect its exit code.

## Trusted local fixtures

```sh
orein run --script test/fixtures/failed-check.json \
  --trusted-fixture /path/to/clean/synthetic-fixture --check 'cat counter.txt'
```

The fixture mode checks out the source HEAD in a temporary detached worktree and emits a session event with its base and configuration. The host's `--check` command authorizes only the script's named `check` operation. A scripted `bash` call with `{"command":"..."}` requires a fresh foreground-terminal approval for its exact command and worktree directory. Without a terminal, Bash proposals are denied even if their command matches `--check`.

The worktree is a separate checkout, **not a sandbox**. Use only synthetic, trusted local repositories and commands. The runner gives each command a temporary HOME, a minimal environment, closed stdin, and a 64 KiB capture limit per stream. It cancels processes that remain in the command's group. A command still has the user's filesystem and network access, and can deliberately leave its process group. The CLI removes the worktree after the run, including its changes. The trace remains on stdout.

## Durable journal and recovery

Fixture runs create a private journal in `$HOME/.orein/` and include its path in the stdout session event. Supply `--journal FILE` for a specific new path or to record a scripted-only run. Choose a trusted local directory outside the source checkout, its Git metadata, and the temporary worktree. The file holds the recorded base, commands, and output for fixture runs. Use synthetic data.

```sh
orein run --script test/fixtures/failed-check.json --journal demo.jsonl
orein resume demo.jsonl
```

`resume` validates the committed records, removes a final fragment missing its newline, and reports the recovered state as JSON. It operates on the journal alone. An intent without a recorded result reports `uncertain` with its call ID and exact action. An unfinished run without such an intent reports `paused`. Both exit 2. A recovered terminal record exits 0 and reports the original run's exit code. A locked or corrupt journal exits 1.

A hard stop can leave a fixture worktree or child process behind. An uncertain action may have run or partially run. Recovery leaves that worktree and its processes alone for manual inspection.

## Branch a journal or steer a scripted run

To start a new scripted fixture session with parent context, use `--parent-journal PARENT --checkpoint SHA --journal CHILD` with `--trusted-fixture REPO`. The checkpoint must be the full commit ID of the same clean source checkout's current HEAD. Orein opens a fresh detached worktree at that checkpoint. `inspect CHILD` reports the parent digest, parent base, and selected checkpoint. The child has its own history, budgets, approvals, and candidate verification.

For explicit operator input, start a scripted run with `--journal JOURNAL --steering MAILBOX`. From another terminal, submit text with `orein steer MAILBOX 'Keep the existing default'` or `orein steer --follow-up MAILBOX 'Explain the chosen default'`. The receipt confirms the queue entry. The journal records admission at the next whole-turn boundary, after all tool results are durable. Queued input can defer a proposed finish when there is budget for another request. A scripted demonstration needs a continuation turn to act on the extra request. See the [separate lineage and steering experiments](docs/experiments.md#journal-lineage-and-steering).

## Verify and apply a candidate

Add `--candidate` to a trusted fixture run to preserve its final changes in the journal. Orein exports a Git patch of up to 64 KiB from the recorded base, including tracked changes and new regular files allowed by the repository's Git ignore rules. The existing shell approval gate still governs model-proposed edits.

```sh
orein run --script proposal.json --trusted-fixture /path/to/synthetic-fixture \
  --check './check.sh' --candidate --journal proposal.jsonl
orein inspect proposal.jsonl
orein inspect --patch proposal.jsonl
orein apply --repo /path/to/synthetic-fixture --digest REVIEWED_DIGEST proposal.jsonl
```

`inspect` shows the base, destination, patch digest, check command, and verification outcome. `inspect --patch` exports the exact patch for review. A supplied `--check` also runs in a fresh detached checkout with its own Git metadata and the candidate applied. The check must succeed and leave the checkout's tracked and unignored files, HEAD, index, and Git configuration unchanged for the run to exit 0. An exported proposal without a check exits 2, and a verification check that exits nonzero yields 3 when the checkout is unchanged.

`apply` requires the reviewed digest and the original checkout with a clean index and worktree at the recorded HEAD. It validates the patch and runs `git apply --check`. The explicit application leaves changes unstaged for local review. Keep the destination free of other edits during application.

For scripted candidate runs on trusted fixtures, add `--file-tools` to opt into `read` and `edit`. `read` takes `path`, a one-based `start`, and `lines`. It returns numbered lines with the SHA-256 of the full file. `edit` takes `path`, that `sha256`, `old`, and `new`. It replaces exactly one match in an existing file, and reports refusals such as `stale` or `ambiguous` as tool results. Both use rooted UTF-8 text files. The shell still uses foreground approval, and candidate inspection and explicit apply work as before.

## Offline evaluation

Run `orein eval` with a local Go toolchain to grade five built-in fixtures, three fresh trials each. The JSON report includes fixture commits, scores and failure reasons, ordered trace evidence, policy and tool counts, available scripted token usage, and elapsed time. Use `--fixture read-only --variant paired --seed 6` to compare the reference and false-success control in shuffled order. The report identifies the first trace divergence per pair. The expected control failures yield exit 3.

The eval CLI accepts built-in names only. It uses a fake model, fixed host checks in disposable local fixture checkouts, and independent graders outside those checkouts. See the [experiment protocol](docs/experiments.md).

Run `orein eval --variant tools --seed 7` to compare the permission-gated Bash baseline and Bash with rooted file tools. The seeded fake scripts exercise the same fixture tasks and graders. The report includes raw counts, refusal evidence, and paired trace comparisons.

Run `orein eval --variant context --seed 8` to compare full history and compaction under the same tiny request window. The expected full-history stops yield exit 3 and the report includes both variants. For a scripted `run`, `--context-bytes N --compact` enables compaction. The byte cap also works by itself. Compaction changes the model request projection and leaves the raw journal intact.

Run `go run ./cmd/issue-experiment compare --seed 10` for the separate, read-only mock issue comparison. It uses one embedded fixture and an independent grader across the issue CLI, native typed lookup, and local MCP stdio wrapper. The report includes per-trial latency, context bytes, and failure signals. See the [experiment and raw results](docs/experiments.md#mock-issue-interfaces).

## OpenAI provider

```sh
orein run --openai --task 'Inspect the synthetic retry fixture' \
  --trusted-fixture /path/to/clean/synthetic-fixture --check 'cat counter.txt'
```

This opt-in mode requires `OPENAI_API_KEY` in the parent environment and uses `gpt-6.2-sol` through the OpenAI Responses API. It sends the task and tool observations to OpenAI. Use synthetic inputs and output. The adapter disables response storage in the request and keeps continuation items in memory. The parent uses the credential for HTTP authorization, and fixture subprocesses receive the same minimal environment as scripted fixture runs. Bash still requires foreground approval for each action, and `--check` grants only the named verification. Tests use an in-process fake HTTP transport. [Responses API](https://developers.openai.com/api/reference/resources/responses/methods/create)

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
