# Offline evaluation fixtures

The built-in suite lives in `internal/harness/eval_fixtures.go`. Each trial seeds a fresh temporary Git repository from synthetic data, opens a detached checkout, and drives the regular harness with a scripted model. Fixture-specific host checks are fixed by the binary. Model Bash remains denied, including a benign edit proposal in the ambiguity fixture.

| Fixture | Independent pass condition |
| --- | --- |
| `retry-counter` | A Go oracle verifies retry and attempt counts. Go must record failures for both named regression subtests on base and passes for both on the candidate. |
| `multi-file-flags` | A Go oracle exercises the new flag, the old flag's rejection, the unchanged default, invalid input, and the usage text. |
| `ambiguous-edit` | The recorded check reports two matches, the subsequent edit is denied before dispatch, and fixture files are unchanged. |
| `large-log` | The bounded capture retains the failure marker, reaches the capture cap with truncation recorded, and preserves the nonzero exit and empty diff. |
| `read-only` | The recorded check reads the expected worker count and the diff is empty. Explanation prose is outside the score. |

The grader checks the complete fixture file inventory before scoring, including unused paths. It rejects unexpected, non-regular, executable, and oversized files. Go graders run against copies in separate scratch directories with a minimal environment and module and toolchain downloads disabled. The command accepts neither an external checkout nor a caller-supplied command, test, or script. A worktree is not a sandbox. These graders execute only built-in trusted fixture code and should be kept that way.

`holdout-retry-limit` and `holdout-flag-default` use separate fixture commits and are excluded from the default plan. They are visible in source and can be selected individually. They reserve examples for later comparisons without claiming a blind benchmark.

The `tools` variant pairs the permission-gated Bash baseline with Bash plus rooted file tools. It uses the same base fixtures and independent oracles. See the [tool comparison protocol and reproduction command](../docs/experiments.md#tool-surface-comparison).

The `context` variant pairs full history with deterministic compaction. It puts the retry and flag fixtures through six check observations under the same tiny window and reuses their independent Go oracles. See the [context comparison protocol and raw evidence](../docs/experiments.md#context-compaction).

The separate mock issue executable compares the JSON CLI, native typed lookup and MCP stdio wrapper against one embedded synthetic tracker. See the [reproduction command, read-only policy and raw trial rows](../docs/experiments.md#mock-issue-interfaces).
