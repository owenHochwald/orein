# Orein CLI guide

Start with the [offline candidate demo](../README.md#first-run). Run `orein help` for the supported command forms.

## Scripted runs and local checks

From the repository root, try a fake failed check with the built binary.

```sh
demo=$(mktemp -d "${TMPDIR:-/tmp}/orein-demo.XXXXXX")
go build -o "$demo/orein" ./cmd/orein
"$demo/orein" run --script test/fixtures/failed-check.json --journal "$demo/run.jsonl"
"$demo/orein" resume "$demo/run.jsonl"
```

The script supplies the task, check name, model turns, and fake check results in dispatch order. Use a regular JSON file up to 1 MiB. The example's `run` exits 3 and prints JSONL events. The subsequent `resume` exits 0 and reports the recorded run exit code of 3.

For `--trusted-fixture REPO`, start with a clean, committed synthetic Git repository. Orein opens a temporary detached worktree at the source HEAD and normally removes it at the end. The host's `--check COMMAND` authorizes the named check operation. Every model-proposed `bash` call needs separate foreground-terminal approval, including a proposal that happens to match the check command. The runner uses a minimal environment, temporary HOME, closed stdin, and a 64 KiB capture limit per stream. Commands still have the user's filesystem and network access.

### Exit codes

These are the exit codes of the built `orein run` binary. The Go launcher reports the program's exit status separately.

| Code | Meaning |
| --- | --- |
| 0 | Candidate verified successfully. |
| 1 | Invalid script, rejected action or turn, or infrastructure failure. |
| 2 | Run finished without verification, or invalid CLI usage. |
| 3 | Check failed. |
| 4 | Run budget exceeded. |
| 130 | Interrupted. |

## Journal and recovery

Fixture runs create a private journal in `$HOME/.orein/` by default and emit its path in the session event. Use `--journal FILE` for a new path or to save a scripted run without a Git fixture. Put the journal in a trusted local directory outside the source checkout, its Git metadata, and the temporary worktree. Fixture journals can contain commands, paths, and output. Use synthetic data.

`orein resume JOURNAL` validates complete journal records and removes a final record fragment that is missing its newline. It only operates on the journal. A terminal record yields exit 0 and reports the original run's exit code. An unmatched tool intent reports `uncertain` with its call ID and action. An unfinished run at a known boundary reports `paused`. Both states exit 2. A locked or corrupt journal exits 1.

A hard stop can leave a fixture worktree or child process behind. An uncertain action may have run partially or completed. Inspect any remaining checkout and processes manually before taking further action.

## Candidates and file tools

`--candidate` records a Git patch of up to 64 KiB with tracked changes and permitted new regular files. A host check verifies the patch in a fresh base-plus-patch checkout. The check must succeed and preserve the candidate's files, HEAD, index, and Git configuration. `inspect` shows the base, destination, verification command and outcome, and patch digest. `inspect --patch` prints the exact patch.

`orein apply --repo REPO --digest DIGEST JOURNAL` requires a verified journal, the reviewed digest, and the clean original checkout at the recorded HEAD. Orein runs `git apply --check` before applying unstaged changes. Keep other Git writes and manual edits out of the destination during apply.

In scripted candidate runs, `--file-tools` enables rooted `read` and `edit`. A read takes `path`, one-based `start`, and `lines`, and returns numbered text and a full-file SHA-256. An edit takes `path`, `sha256`, `old`, and `new`, and requires the current hash and exactly one matching byte sequence. See the [file-tool decision](decisions.md) and [tool comparison](experiments.md#tool-surface-comparison).

## Scripted experiments

- **Context compaction.** Use `--context-bytes N --compact` to fold older complete exchanges in the model projection. The byte cap also works by itself. See the [context comparison](experiments.md#context-compaction).
- **Journal lineage.** Start a scripted fixture run with `--parent-journal PARENT --checkpoint SHA --journal CHILD`. Use a finished parent journal and the full commit ID of the same clean source checkout's current HEAD. The child starts in a fresh worktree with its own approvals and budgets. `inspect CHILD` shows the link and checkpoint.
- **Steering.** Start a scripted run with `--journal JOURNAL --steering MAILBOX`. From another terminal, use `orein steer MAILBOX 'Keep the existing default'` or `orein steer --follow-up MAILBOX 'Explain the chosen default'`. The receipt confirms queuing. The journal records admission at the next whole-turn boundary. A scripted demo needs a continuation turn if steering defers finish. See the [lineage and steering experiments](experiments.md#journal-lineage-and-steering).
- **Offline evaluation.** Run `orein eval` with a local Go toolchain for the default five fixtures and three trials each. The [experiment protocol](experiments.md#offline-runner) gives the paired, tool, and context variants, report fields, and expected control failures.

## Opt-in provider

```sh
orein run --openai --task 'Inspect the synthetic retry fixture' \
  --trusted-fixture /path/to/clean/synthetic-fixture --check 'cat counter.txt'
```

The OpenAI adapter uses the fixed `gpt-6.2-sol` model ID and takes `OPENAI_API_KEY` from the parent environment. It sends the task and tool observations to the OpenAI Responses API with response storage disabled in the request. Fixture subprocesses receive the minimal runner environment. The same foreground Bash approval and named-check rules apply. Provider tests use a fake HTTP transport. See the [provider design notes](decisions.md).
