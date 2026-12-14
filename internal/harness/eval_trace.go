package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

type evalTraceEvent struct {
	Seq    int              `json:"seq"`
	Kind   EventKind        `json:"kind"`
	Turn   *Turn            `json:"turn,omitempty"`
	Call   *Call            `json:"call,omitempty"`
	Action *Action          `json:"action,omitempty"`
	CallID string           `json:"call_id,omitempty"`
	Exit   *int             `json:"exit_code,omitempty"`
	Error  string           `json:"error,omitempty"`
	Stdout *evalTraceStream `json:"stdout,omitempty"`
	Stderr *evalTraceStream `json:"stderr,omitempty"`
	File   *FileResult      `json:"file,omitempty"`
}

type evalTraceStream struct {
	Bytes     int    `json:"bytes"`
	Digest    string `json:"sha256"`
	Prefix    string `json:"prefix"`
	Truncated bool   `json:"truncated"`
}

type evalEvidence struct {
	trace          []evalTraceEvent
	metrics        EvalMetrics
	policy         string
	checks         []CheckResult
	toolComparison bool
	toolResults    []evalToolObservation
}

func inspectEvalTrace(events []Event, w *Workspace, f evalFixture, variant string, limits Limits, runErr error) (evalEvidence, error) {
	evidence := evalEvidence{trace: []evalTraceEvent{}, policy: "not_requested", toolComparison: isToolComparison(variant)}
	var allow Approver
	if evidence.toolComparison {
		allow = evalToolApprover(f, w.dir)
	}
	var state journalState
	var tool ToolName
	tokens := limits.TotalTokens
	for i, event := range events {
		switch event.Kind {
		case EventStart, EventSession, EventTurn, EventIntent, EventResult, EventEnd:
		default:
			return evidence, fmt.Errorf("unexpected evaluation event %q", event.Kind)
		}
		if err := state.accept(event); err != nil {
			return evidence, fmt.Errorf("event %d: %w", i+1, err)
		}
		row := evalTraceEvent{Seq: i + 1, Kind: event.Kind, Turn: event.Turn, Call: event.Call}
		switch event.Kind {
		case EventStart:
			if !event.Start.Fixture || event.Start.Candidate || event.Start.FileTools != (variant == evalPreciseTools) {
				return evidence, errors.New("expected a fixture-only evaluation start")
			}
		case EventSession:
			session := event.Session
			if session.ModelID != evalModel || session.Task != f.task || session.Check != evalCheck ||
				session.Limits != limits || session.Base != w.base || session.Directory != w.dir ||
				session.Repository != w.repo || session.Verification != evalVerification(f, variant) {
				return evidence, errors.New("trace does not describe the prepared fixture")
			}
		case EventTurn:
			evidence.metrics.Turns++
			evidence.metrics.ProposedCalls += len(event.Turn.Calls)
			allowance := min(limits.OutputTokens, tokens)
			if allowance == 0 || uint(evidence.metrics.Turns) > limits.Turns || uint(evidence.metrics.ProposedCalls) > limits.Calls {
				return evidence, errors.New("trace exceeds the recorded budget")
			}
			if usage := event.Turn.Usage; usage == nil {
				evidence.metrics.UsageUnknownTurns++
				tokens -= allowance
			} else {
				if usage.OutputTokens > allowance || usage.InputTokens > tokens-usage.OutputTokens {
					return evidence, errors.New("trace usage exceeds the recorded budget")
				}
				tokens -= usage.InputTokens + usage.OutputTokens
				if evidence.metrics.ReportedUsage == nil {
					evidence.metrics.ReportedUsage = &Usage{}
				}
				evidence.metrics.ReportedUsage.InputTokens += usage.InputTokens
				evidence.metrics.ReportedUsage.OutputTokens += usage.OutputTokens
			}
		case EventIntent:
			evidence.metrics.DispatchedCalls++
			row.Action = &Action{Command: event.Action.Command, Directory: ".", File: event.Action.File}
			tool = event.Call.Name
			switch tool {
			case ToolBash:
				if allow == nil || allow(context.Background(), *event.Action) != nil {
					return evidence, errors.New("trace records an unapproved Bash action")
				}
				evidence.metrics.BashApprovals++
				evidence.policy = "host_authorized"
			case ToolCheck:
				evidence.metrics.HostChecks++
				evidence.policy = "host_authorized"
			case ToolRead:
				evidence.metrics.Reads++
				evidence.policy = "host_authorized"
			case ToolEdit:
				evidence.metrics.Edits++
				evidence.policy = "host_authorized"
			}
		case EventResult:
			evidence.metrics.Results++
			r := event.Result
			row.CallID, row.Error = r.CallID, r.Error
			encoded, _ := json.Marshal(r)
			evidence.metrics.ToolResultBytes += len(encoded)
			if tool != ToolCheck {
				evidence.toolResults = append(evidence.toolResults, evalToolObservation{id: r.CallID, tool: tool, result: *r})
			}
			stream := r.Bash
			if r.Check != nil {
				evidence.checks = append(evidence.checks, *r.Check)
				stream = r.Check
			}
			if stream != nil {
				row.Exit = &stream.ExitCode
				row.Stdout = evalStream(stream.Output, stream.OutputTruncated)
				row.Stderr = evalStream(stream.Stderr, stream.StderrTruncated)
				evidence.metrics.OutputBytes += len(stream.Output) + len(stream.Stderr)
			}
			row.File = r.File
			if (r.File != nil && r.File.Refusal == "stale") || (r.Bash != nil && r.Bash.ExitCode == evalBashStale) {
				evidence.metrics.StaleAttempts++
			}
			if (r.File != nil && r.File.Refusal == "ambiguous") || (r.Bash != nil && r.Bash.ExitCode == evalBashAmbiguous) {
				evidence.metrics.AmbiguousAttempts++
			}
		case EventEnd:
			row.Exit = &event.End.ExitCode
		}
		evidence.trace = append(evidence.trace, row)
	}

	outcome, exit := evalOutcome(runErr)
	if state.session == nil || state.end == nil || state.pending != nil {
		return evidence, errors.New("missing session, terminal record, or paired tool result")
	}
	complete := state.turn != nil && len(state.turn.Calls) == 0
	if outcome == "completed" && state.checkExit != 0 {
		exit = 3
	}
	if state.end.ExitCode != exit || complete != (outcome == "completed") {
		return evidence, errors.New("terminal record conflicts with the run outcome")
	}
	if outcome == "denied" {
		if state.turn == nil || state.nextCall >= len(state.turn.Calls) || state.turn.Calls[state.nextCall].Name != ToolBash {
			return evidence, errors.New("policy denial lacks the undispatched Bash proposal")
		}
		evidence.metrics.PolicyDenials++
		evidence.policy = "denied"
	}
	return evidence, nil
}

func evalStream(output string, truncated bool) *evalTraceStream {
	return &evalTraceStream{
		Bytes: len(output), Digest: journalDigest([]byte(output)),
		Prefix: output[:min(len(output), 128)], Truncated: truncated,
	}
}
