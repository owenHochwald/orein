# Implementation backlog

Complete the core slices in order, then run experiments. Every slice inherits the gates in AGENTS.md. Ticket order is a dependency guide, not a reason to bundle unrelated changes.

## OR-01 · Fake-model run loop and budget contract

Implement Model.Next, typed turns/results, scripted fake, injectable runner, and ordered loop. No real shell or provider.

**Acceptance:** A scripted failed check reaches the model as a result; duplicate function IDs or malformed args never dispatch; every accepted call gets exactly one result; loop stops on budget, cancellation, and journal error. Add a budget/dispatch mutant.

## OR-02 · Approval policy and isolated fixture execution

Add host-owned decisions, clean detached Git worktree, bounded subprocess output and cancellation. Use trusted local fixtures only.

**Acceptance:** A denied or noninteractive request has no effect; cancellation cleans descendants; pipe-heavy output is drained while capture stays bounded; the original checkout stays unchanged.

## OR-03 · Integrate one model provider

Translate complete turns with one replaceable adapter. Keep provider credentials only in parent; use fake transport in CI.

**Acceptance:** Preserve response IDs and usage, bound transient transport retries, honor cancellation, and prove model transport retries cannot duplicate tool effects.

## OR-04 · Durable session and resume

Versioned JSONL, append-before-effect, lock and replay; distinguish unknown shell outcome from failure.

**Acceptance:** Torn tail recoverable, interior corruption fails closed, duplicate writer refused; interrupted shell never retries silently; replay has no effects. Add crash-boundary acceptance and journal mutants.

## OR-05 · Candidate verification, inspect and explicit apply

Export diff with permitted new files; run verification in fresh base+candidate workspace and bind results to the patch hash.

**Acceptance:** Reject changed HEAD, dirty destination, tampered digest and failed git apply --check; fresh isolated retry fixture checks expected cases; original checkout changes only on explicit apply.

## OR-06 · Independent offline eval runner

Create local synthetic retry, multi-file flags, ambiguous edit, large-log and read-only fixtures; capture exact metadata in JSON.

**Acceptance:** Fixture grader is outside worktree, rejects unexpected paths and catches false success. No keys/network in default runs. Match the protocol in docs/experiments.md.

## OR-07 · Measure Bash-only versus precise file tools

Add an opt-in rooted read/exact edit variant with bounded numbered lines and preimage hash checks.

**Acceptance:** Stale hash, ambiguity, symlink or traversal refuse without modifying bytes. Publish raw comparable results; defer write/search unless data justifies them.

## OR-08 · Measure context compaction under pressure

Implement pinned context and deterministic compaction as an optional variant.

**Acceptance:** A tiny-window fixture forces two compactions while preserving task/check/limits and complete call/result pairs; raw journal unchanged. Compare with no compaction.

## OR-09 · Add journal branches and steering as separate experiments

Add optional parent-linked history and safe-boundary steering/follow-ups. No implicit filesystem rewind.

**Acceptance:** Tests show independent branch history, explicit workspace checkpoint, stable queue order and an in-flight durable effect not repeated or interrupted by steering.

## OR-10 · Compare mock issue CLI, native tool and MCP

Same synthetic issue payload and local fixture for every adapter. Keep MCP outside core.

**Acceptance:** Measure latency, context overhead, success and failure modes under the same permission limits; no live third-party integrations. Record reason to keep or discard variant.
