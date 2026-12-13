# Design notes

- **D001: Bash-first baseline, Pi features as experiments.** The original design sketched multiple file tools; later discussion prioritized the smallest Freehand-like runtime. Start with one tool. Bring in bounded read/edit, structured compaction, session branching and steering as separate, measurable changes.
- **D002: Policy is separate from isolation.** Approval controls authorization; the runner controls containment. Do not call a Git worktree a sandbox. Default to no unattended execution until the isolated runner is proven.
- **D003: One provider, complete turns, fake-first.** Keep dependencies and output format small. Provider API integration cannot be required in CI.
- **D004: No silent effect replay.** Keep intent and outcome distinct. A retry is fine for transient model transport errors, not for unclear shell effects.
- **D005: GitHub backlog and local docs.** The spec defines behavior; issues define work. Preserve official sources and results, not private chat transcripts. Each new abstraction gets a failing trace, expected benefit and test.
- **D006: Test plumbing counts now; runtime gates grow with each slice.** Seeded suites test help/version and budget only. Passing CI must not be presented as evidence of agent readiness.

## References

- [Pi source](https://github.com/earendil-works/pi-mono)
- [A Visual Guide to Agent Harnesses](https://newsletter.maartengrootendorst.com/p/a-visual-guide-to-agent-harnesses)
- [Godog](https://github.com/cucumber/godog)
