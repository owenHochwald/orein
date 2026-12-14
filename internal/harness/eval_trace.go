package harness

import (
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
}

type evalTraceStream struct {
	Bytes     int    `json:"bytes"`
	Digest    string `json:"sha256"`
	Prefix    string `json:"prefix"`
	Truncated bool   `json:"truncated"`
}

type evalEvidence struct {
	trace   []evalTraceEvent
	metrics EvalMetrics
	policy  string
	checks  []CheckResult
}

func inspectEvalTrace(events []Event, w *Workspace, f evalFixture, limits Limits, runErr error) (evalEvidence, error) {
	evidence := evalEvidence{trace: []evalTraceEvent{}, policy: "not_requested"}
	var state journalState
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
			if !event.Start.Fixture || event.Start.Candidate {
				return evidence, errors.New("expected a fixture-only evaluation start")
			}
		case EventSession:
			session := event.Session
			if session.ModelID != evalModel || session.Task != f.task || session.Check != evalCheck ||
				session.Limits != limits || session.Base != w.base || session.Directory != w.dir ||
				session.Repository != w.repo || session.Verification != f.verification() {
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
			row.Action = &Action{Command: event.Action.Command, Directory: "."}
			if event.Call.Name == ToolBash {
				evidence.metrics.BashApprovals++
			} else {
				evidence.metrics.HostChecks++
				evidence.policy = "host_authorized"
			}
		case EventResult:
			evidence.metrics.Results++
			r := event.Result
			row.CallID, row.Error = r.CallID, r.Error
			if r.Check != nil {
				evidence.checks = append(evidence.checks, *r.Check)
				row.Exit = &r.Check.ExitCode
				row.Stdout = evalStream(r.Check.Output, r.Check.OutputTruncated)
				row.Stderr = evalStream(r.Check.Stderr, r.Check.StderrTruncated)
				evidence.metrics.OutputBytes += len(r.Check.Output) + len(r.Check.Stderr)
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
	if evidence.metrics.BashApprovals != 0 {
		return evidence, errors.New("trace records a model Bash approval under the fixture-only policy")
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
