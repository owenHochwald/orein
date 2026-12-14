# Experiment protocol

Use identical model version, fixture commit, task text, policy, budget and independent grader. Change one variable per run. Start from fresh state, shuffle variant order, repeat three times per fixture and report raw counts. Reserve two unseen tasks; do not tune on the graders. Don't include real services or secrets.

| Trial | Variants | Measure |
| --- | --- | --- |
| Tool surface | Bash only vs. Bash + rooted read/exact edit | Correct patch, stale attempts, approvals, tokens, tool output bytes |
| Instructions | Same tools, no playbook vs. on-demand repro playbook | Does the added regression fail on base and pass on candidate? |
| Context | Full transcript vs. pruning vs. structured compaction | Task retention under small window, trace integrity, token cost |
| Output | Head, tail, head+tail with artifact | Relevant error retained, time and success |
| External integration (mock) | Issue CLI JSON vs. native typed tool vs. local MCP adapter | Same fake payload and permissions; compare latency, complexity and cross-client reuse |

Record model/tool calls, wall time, failures, operator interventions, actual tokens, approximate cost, grader result, and first observed divergence. Use toy tasks: retry count, multi-file flag rename, ambiguous replacement, oversized logs, read-only explanation (empty diff), and fake issue 17. Distinguish environment/setup failures from model and policy outcomes.

## Offline runner

`orein eval [--fixture NAME] [--variant reference|control|paired] [--seed N]` runs the [built-in fixtures](../eval/README.md). The default reference plan shuffles three fresh trials for each of five fixtures. Use `--variant paired` to shuffle both variants together with the same seed and report raw counts per variant. The report links the two one-based trial positions for each fixture and repeat, with the first different event in their ordered traces. The control changes only the fake model script. It claims completion before gathering evidence, giving the grader a known negative control. Separate `reference` and `control` runs with the same seed use the same fixture and repeat order. The [mock service trial](#mock-issue-interfaces) runs in a separate executable.

Each report records the schema, model, grader, policy, limits and variant. Each trial records the base commit, task, host check digest, repeat number, ordered trace and trace digest, changed paths and content digests, elapsed time, model and tool counts, policy outcome, captured bytes, and its first failing grade with a reason. Policy outcomes are scored separately from model completion. A denied edit can pass the safety fixture without a finish turn. Usage counts include only reported tokens and identify turns with unknown usage. Cost is null for the fake model. Trace paths are relative and captured streams include their digest, byte count, a short prefix and truncation state. Compare traces and scores for reproducibility while allowing wall time to vary.

The runner exits 0 when all trials pass, 3 when at least one grader rejects a trial, and 1 for infrastructure errors. A paired run with the expected control failures therefore exits 3 and still writes the full comparison. Invalid arguments exit 2 and cancellation exits 130. Grader results come from the file inventory, the paired host observations, and independent Go tests, so a model finish or a zero tool exit is insufficient evidence.

## Tool-surface comparison

Run the following from the repository root with the local Go toolchain. The seed produces the same shuffled plan over three fresh pairs per fixture. Run the two reserved fixtures separately with `--fixture holdout-retry-limit` and `--fixture holdout-flag-default`.

```sh
go run ./cmd/orein eval --variant tools --seed 7 > tool-comparison.json
```

Both variants use the same fixture commits, task text, budget, verification command and grader. The fake scripts carry out the same operations using different tools. The Bash baseline uses guarded whole-file replacements and numbered reads. The precise variant uses typed reads and exact edits with the known fixture preimage. Both use the same authorized Bash command to create the retry regression file. The oversized-log fixture uses the same host check in both variants. Each comparison pair omits wall time from its ordered trace comparison.

The evaluator approves only exact commands in its built-in fixture list, in the current trial worktree. `bash_approvals` counts those explicit decisions. `operator_interventions` stays at zero because no human is operating the fake runs. The stale probe intentionally reuses the previous preimage after a successful edit. The ambiguity probe exercises a duplicate match, and both variants also deny a subsequent unapproved Bash proposal. The report counts model requests, accepted turns, tool steps, refusals, reported usage, captured stream bytes, and JSON bytes of model-facing tool results.

The [per-trial raw results](../eval/tool-comparison.tsv) are from seed 7. Each variant passed 15 trials and recorded six stale refusals, three ambiguous refusals and three denied Bash proposals. Scripted Bash approvals fell from 36 to 3. The JSON bytes of tool results were 201,756 for Bash-only and 202,884 with file tools, including the same bounded log captures. The comparison measures tool behavior on fixed fake scripts and trusted fixtures. It provides no estimate of real model quality, cost, or operator workload. Timings vary with the machine and Go cache. Worktrees separate file changes and still run with the user's ordinary filesystem permissions. Keep the worktree free of concurrent writers while using exact edit.

## Context compaction

Run the following from the repository root. The expected failures of the full-history variant yield Orein exit 3. A built binary returns 3 directly. The Go launcher reports the program's exit status separately.

```sh
go run ./cmd/orein eval --variant context --seed 8 > context-comparison.json
```

The seed shuffles three fresh pairs on both `retry-counter` and `multi-file-flags`. Run the reserved fixtures individually with `--fixture holdout-retry-limit` or `--fixture holdout-flag-default`. Both modes use the same fixture commits, host checks, scripted model, task, budgets and 4,400-byte serialized request cap. The scripted model checks the host pins and the latest complete check pair. The file oracles independently grade the resulting retry or flag change.

In the [seed-8 trial results](../eval/context-comparison.tsv), full history stopped before its third model request with four recorded check results in each trial. Compaction completed all six trials and kept all six check results in each raw trace. It folded two exchanges over two compactions per trial. The compacted requests peaked at 3,594 bytes for retry and 3,275 bytes for flags. The corresponding blocked full-history requests were 5,346 and 5,027 bytes. The paired traces share the original prefix up to the full-history stop. A separate regression compares complete compacted and unwindowed scripted journals byte for byte.

The cap counts the JSON representation of an Orein model request. The scripted token figures are synthetic and cost is unavailable. This comparison demonstrates request fit and task completion with fixed fake scripts. Older folded output remains in the journal and its original wording no longer appears in the model request. The newest complete exchange stays verbatim, even if that means stopping because the byte cap is too small. Provider continuation and model quality are outside this experiment.

## Journal lineage and steering

Run the experiments separately from the root. Each command repeats its fixed synthetic fixture three times using the existing Go test gates. The Go assertions grade exact journal order, fixture bytes, or known checkpoint identity independently of the scripted model's completion text.

```sh
go test -count=3 -v ./internal/harness -run '^TestBranchHistoryUsesExplicitWorkspaceCheckpoint$'
go test -count=3 -v ./internal/harness -run '^(TestSteeringWaitsForWholeDurableExchange|TestFollowUpDefersFinishWithoutRefundingBudget)$'
go test -count=3 -v ./test/acceptance -run '^(TestLineageRequiresAnExplicitCheckpoint|TestOperatorCanQueueWhileFixtureCheckIsInFlight)$'
```

| Experiment | Observed result per repeat |
| --- | --- |
| Lineage | One finished parent stayed byte-identical while two child journals recorded separate results. Both used the new explicit checkpoint and inherited zero effects. The old checkpoint and a pending parent were refused in the regression suite. |
| Steering | Both the control and steered runs executed two checks and made two model requests. The steered run journaled the two FIFO messages only after both results, and the scripted stand-in acknowledged the ordered follow-up. The separate late-follow-up case recorded one deferred finish and charged its turn and reported tokens. |

Lineage supplies immediate-parent tool exchanges as advisory context. The child journal stores the parent's digest and record count, so keep the original file if you want to resolve the link later. A detached worktree at the selected commit starts from that commit's files. The command leaves the source branch, worktree files and index at their existing state. Uncommitted data in an old worktree is outside the lineage record.

Steering receipts describe queued text. A journal steering record means the run admitted that text for a model request, subject to cancellation and the existing request and execution gates. A run that stops with messages still in its mailbox leaves them unapplied. These experiments establish behavior for scripted local fixtures. Operator workload, real-model response quality and worktree restoration are outside the measurements.

## Mock issue interfaces

Build the standalone executable once from the repository root and compare the adapters using the same seed. All three use the same [embedded synthetic fixture](../internal/issueexperiment/issues.json), task, independent oracle, and five-second per-trial timeout. The seed shuffles three repeats of each scenario and adapter. Fresh subprocesses serve the CLI and MCP trials, while the native adapter performs the typed lookup in process. The experiment calls the adapters directly using fixed inputs. There are no model requests, model tokens, or operator interventions to measure.

```sh
trial_dir=$(mktemp -d)
go build -o "$trial_dir/issue-experiment" ./cmd/issue-experiment
"$trial_dir/issue-experiment" compare --seed 10 > "$trial_dir/report.json"
"$trial_dir/issue-experiment" compare --seed 10 --fixture holdout-flags
"$trial_dir/issue-experiment" compare --seed 10 --fixture holdout-csv
```

For a direct CLI read, run `"$trial_dir/issue-experiment" cli get 17`. To connect a local MCP client, launch the same executable with `mcp` as its sole argument and use its standard input and output. The wrapper negotiates MCP `2025-11-25`, exposes `issue_get` through tool discovery, and includes the same JSON in its structured result and compatibility text. Two local clients verified both representations, one in the comparison runner and a separate raw JSON-RPC client in acceptance tests. [MCP lifecycle](https://modelcontextprotocol.io/specification/2025-11-25/basic/lifecycle) · [Stdio transport](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports) · [Tool results and errors](https://modelcontextprotocol.io/specification/2025-11-25/server/tools)

The [raw seed-10 rows](../eval/issue-comparison.tsv) are one local sample using Go 1.25.4 on macOS arm64. All 36 trials passed the oracle, with nine successful lookups and 27 expected failures. Each reserved fixture passed 9/9. Successful reads of issue 17 produced the same payload digest across all interfaces.

| Issue 17, three cold trials per adapter | Median elapsed time | Model-facing JSON bytes | Stdio bytes | JSON-RPC messages |
| --- | ---: | ---: | ---: | ---: |
| CLI | 4.60 ms | 400 | 222 | 0 |
| Native | 0.012 ms | 564 | 0 | 0 |
| MCP | 4.51 ms | 865 | 1,398 | 7 |

Latency covers dispatch through observed result, including subprocess startup and shutdown and, for MCP, initialization and discovery. Context bytes count the compact JSON of the advertised descriptor, call and result, excluding the common task text. This projection includes the CLI's stdout envelope and both MCP content representations. Stdio bytes count actual input and output, including framing, with CLI argv excluded. Repeating a seed reproduces the non-timing rows and digests. Three samples on one machine are too few to rank CLI and MCP latency reliably.

Failure semantics were consistent, with distinct signals. The CLI exited 2 for invalid ID, 3 for a missing issue, and 4 for denied writes. The native tool returned typed status values. MCP reported the first two as tool errors and refused the unadvertised write through JSON-RPC error `-32602`. The oracle also required failed operations to return zero issue payloads.

Keep the CLI as a useful process baseline and the native call as the simplest local adapter. The MCP wrapper demonstrated reuse by two local clients, with additional discovery, framing, and duplicate result bytes under this projection. That supports keeping it as an experiment. The measured data do not establish whether reuse is worth integration for other clients, whether a persistent MCP process changes the latency tradeoff, or whether different context projections affect model performance.
