# AGENTS.md

## Start here

Read docs/spec.md, docs/decisions.md, and the relevant issue. Implement one milestone slice at a time. Do not mistake the scaffold CLI for a working harness. Record decisions that change a contract.

## Constraints

- Go 1.25+, stdlib by default for production. One provider adapter and a scripted fake. No framework, daemon, TUI, MCP runtime or subagents in v0.
- Begin with one package and one tool. Start the loop with a fake runner. Wire real execution only after policy and isolation are tested. No credentials in test fixtures, logs or subprocesses.
- Model requests, file contents and tool output are untrusted. Policy is decided by the host. Default deny when approval or required isolation is unavailable. Never automatically commit, push, disclose secrets or re-run an ambiguous action.
- Use context cancellation, bounded resources, and deterministic clocks/fixtures when needed. Preserve stable session event order and call/result pairing.

## Definition of done

Add unit tests for invariants, a black-box regression for CLI behavior, and Gherkin scenarios for user-visible contracts. Add explicit domain mutants for changes to critical policy, journal, state or validation logic. Run make check from the root. A previously passing baseline is required; a build error or timeout must never count as a killed mutant. Never weaken a test, widen permissions, or remove a safety check to make CI green.
