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
