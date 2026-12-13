# Design notes

- **D001: Bash-first baseline, Pi features as experiments.** The original design sketched multiple file tools; later discussion prioritized the smallest Freehand-like runtime. Start with one tool. Bring in bounded read/edit, structured compaction, session branching and steering as separate, measurable changes.
- **D002: Policy is separate from isolation.** Approval controls authorization; the runner controls containment. Do not call a Git worktree a sandbox. Default to no unattended execution until the isolated runner is proven.
- **D003: One provider, complete turns, fake-first.** Keep dependencies and output format small. Provider API integration cannot be required in CI.
- **D004: No silent effect replay.** Keep intent and outcome distinct. A retry is fine for transient model transport errors, not for unclear shell effects.
- **D005: GitHub backlog and local docs.** The spec defines behavior; issues define work. Preserve official sources and results, not private chat transcripts. Each new abstraction gets a failing trace, expected benefit and test.
- **D006: Test plumbing counts now; runtime gates grow with each slice.** Seeded suites test help/version and budget only. Passing CI must not be presented as evidence of agent readiness.
- **D007: Validate and reserve the full turn before dispatch.** The scripted run allows only the configured fake `check` name. Call IDs are 1–128 ASCII letters, digits, underscores, or hyphens and are unique within the run. The host validates every call and reserves capacity for the entire turn before appending its turn event. A call is accepted when its intent append succeeds. Cancellation or runner failure after that boundary gets a paired result append attempt. A failed append stops the run immediately. The CLI's JSONL stream is a synchronous trace. Durable storage and recovery belong to OR-04.
- **D008: Track reported token usage with a bounded output allowance.** Each model request reserves a turn and advertises the smaller of the output limit and remaining total tokens. The loop charges reported input and output tokens and rejects an overage before accepting the turn. Unknown usage appears as `null` and consumes the full output allowance. The total is approximate because the fake loop has no input tokenizer. Active time and per-check deadlines depend on cooperative cancellation at the model and runner boundaries.

## References

- [Pi source](https://github.com/earendil-works/pi-mono)
- [A Visual Guide to Agent Harnesses](https://newsletter.maartengrootendorst.com/p/a-visual-guide-to-agent-harnesses)
- [Godog](https://github.com/cucumber/godog)
