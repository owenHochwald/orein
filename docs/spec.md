# Orein v0 specification

**Goal:** Learn which parts of a coding harness improve outcomes with the same model. A plain CLI, one developer, one trusted repository, macOS/Linux. Start with a fake model and one tool. Aim for a readable core, not a feature count or a claim of parity.

## User journey and milestones

The target UX is orein run --check 'go test ./...' 'Fix the retry counter'; orein inspect RUN_ID; orein resume RUN_ID; orein apply RUN_ID. Only help and version exist in the scaffold. The first real task is a local synthetic retry fixture: first-attempt success means zero retries; two failures then success means two. Externally grade the resulting diff, including the new regression test.

1. Fake model, typed turns and budgets. A failing check is an observation, transport/storage failure is infrastructure failure. Assert event order and exactly one result per accepted call; validate IDs and args.
2. Approval and bounded Bash on trusted local fixtures, then one live provider with a fake transport in tests. Start from clean Git HEAD in a detached worktree, record base and session configuration. Interactive approves the exact command and directory. Non-interactive denies model shell commands unless a verified disposable isolation backend is enabled. A user-supplied verification check authorizes only the recorded verification operation, not arbitrary commands.
3. Durable journal, verified candidate patch, inspect/resume/apply. Add no implicit mutation on replay. Treat interruption as an ordinary workflow.
4. Independent offline grading, then Pi-inspired extensions and comparisons.

## Contracts

- Model.Next(ctx, Request) returns a complete ordered Turn with text, unique call IDs, typed names / JSON args and usage; a fake provides scripted turns. Preserve adapter-specific continuation items only within the provider boundary. Pin one model for experiments. Start without token streaming.
- Loop: accepted turn -> policy approval -> durable intent -> effect -> durable result. One writer. No effect after journal failure; never execute partial arguments or unknown tools. Treat no calls as a finish proposal. Emit progress events outside the model stream.
- Defaults once implemented: 20 turns, 50 calls, 10 min active time, 60 s per child, 4096 output tokens per turn, approximate 120k cumulative token cap. Reserve before requests; reconcile actual usage, flag unknown usage. Transient transport retries only, bounded with context; never retry a tool effect because the provider call failed.
- Child execution uses cancellable process groups, closed stdin, bounded output, minimal env and temporary HOME. Drain stdout and stderr concurrently even past the capture limit. Distinguish ordinary nonzero exit from timeouts, denial, or launch failure. Keep model secrets only in the parent. Host approval and worktree separation do not make Bash safe for untrusted repos. Automated experiments use disposable isolation with no secrets, external targets, outbound network or host mounts.
- Journal: versioned JSONL, monotonic seq, exclusive lock, private permissions, append-before-effect, result-after-effect. Keep context projection separate from raw history. Recover torn tail only, fail closed on interior corruption. On intent without result for shell, pause and disclose uncertainty. An exact-edit tool can reconcile by matching pre/post hashes once implemented.
- Candidate: snapshot from recorded base including permitted new files. Verify in a fresh workspace against the candidate digest; invalidate on any edit. Explicit apply only after review, current HEAD/clean status checks, digest match and git apply --check. Never auto-commit or push. Suggested exits: 0 verified, 2 proposed/unverified, 3 check failed, 4 limit reached, 1 infrastructure failure, 130 interrupted.
- Pi experiments: rooted read and exact edit with expected hash, collision/stale rejection and bounded output; consider write/search only after evidence. Context compaction pins rules/task/check/budget and retains complete call/result units. Branching history is additive and never rewinds the filesystem; require an explicit Git checkpoint/workspace for that. Steering/follow-up queues apply at deterministic safe boundaries; do not interrupt an in-flight durable effect.

## Scope exclusions

No background or offensive workflow, remote execution service, live third-party integrations, self-updating policy, vector DB, plugin loader, server, TUI, multi-agent or model-chaining layer in the core. Fixtures are local toy programs; the optional service experiment is a mock issue tracker.
