package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	evalFullContext    = "full-context"
	evalCompactContext = "compacted-context"
	evalContextBytes   = 4400
	contextChecks      = 6
	contextPadding     = 720
	contextInput       = 50
	contextOutput      = 12
)

func evalContextFixtures() []evalFixture {
	var fixtures []evalFixture
	for _, f := range evalFixtures() {
		if f.grade != "retry" && f.grade != "flags" {
			continue
		}
		verification := f.verification()
		f.check = fmt.Sprintf(`set -eu
n=0
file="$HOME/context-checkpoint"
if test -f "$file"; then read -r n < "$file"; fi
n=$((n+1))
printf '%%s\n' "$n" > "$file"
if test "$n" -eq %d; then
%s
fi
printf 'verification checkpoint %%s\n%%%ds\n' "$n" ''
if test "$n" -lt %d; then exit 3; fi
`, contextChecks, verification, contextPadding, contextChecks)
		fixtures = append(fixtures, f)
	}
	return fixtures
}

func isContextComparison(variant string) bool {
	return variant == evalFullContext || variant == evalCompactContext
}

// This scripted stand-in checks the host pins and pending observations before
// consuming its next scripted turn. It never proposes a live or arbitrary call.
type evalContextModel struct {
	script   Model
	fixture  evalFixture
	limits   Limits
	requests int
}

func newEvalContextModel(f evalFixture, limits Limits) Model {
	var turns []Turn
	for phase := 0; phase < contextChecks; phase += 2 {
		turn := Turn{Text: "Run two verification steps.", Usage: &Usage{InputTokens: contextInput, OutputTokens: contextOutput}}
		for call := phase + 1; call <= phase+2; call++ {
			turn.Calls = append(turn.Calls, Call{ID: contextCallID(call), Name: ToolCheck, Args: json.RawMessage(`{"name":"fixture-check"}`)})
		}
		turns = append(turns, turn)
	}
	turns = append(turns, Turn{Text: "All six verification checkpoints are recorded."})
	return &evalContextModel{script: ScriptedModel(turns), fixture: f, limits: limits}
}

func (m *evalContextModel) Next(ctx context.Context, req Request) (Turn, error) {
	p := req.Pins
	completed := m.requests
	tokens := m.limits.TotalTokens - uint(completed*(contextInput+contextOutput))
	if req.Task != m.fixture.task || req.Check != evalCheck || p.Limits != m.limits ||
		p.FixtureVerification != m.fixture.verification() || !p.BashRequiresApproval || p.BashApprovalConfigured ||
		!req.BashAvailable || req.FileToolsAvailable || p.TurnsRemaining != m.limits.Turns-uint(completed)-1 ||
		p.CallsRemaining != m.limits.Calls-uint(completed*2) || p.TokensRemaining != tokens ||
		req.MaxOutputTokens != min(m.limits.OutputTokens, tokens) {
		return Turn{}, errors.New("context fixture lost its host-owned task or limits")
	}
	var compacted int
	if req.Compacted != nil {
		compacted = req.Compacted.Exchanges
		if compacted == 0 || req.Compacted.Calls != compacted*2 || req.Compacted.Unsuccessful != compacted*2 ||
			len(req.Compacted.Digest) != 64 {
			return Turn{}, errors.New("context fixture received invalid folded history")
		}
	}
	if compacted+len(req.History) != completed || (completed > 0 && len(req.History) == 0) {
		return Turn{}, errors.New("context fixture lost the active check exchange")
	}
	last := completed * 2
	if (last == 0 && p.LastCheck != nil) ||
		(last > 0 && (p.LastCheck == nil || p.LastCheck.CallID != contextCallID(last) || p.LastCheck.ExitCode != contextCheckExit(last))) {
		return Turn{}, errors.New("context fixture lost its active check status")
	}
	for i, exchange := range req.History {
		if len(exchange.Turn.Calls) != 2 || len(exchange.Results) != 2 {
			return Turn{}, errors.New("context fixture received a partial call/result exchange")
		}
		for j := range 2 {
			step := (compacted+i)*2 + j + 1
			call, result := exchange.Turn.Calls[j], exchange.Results[j]
			if call.ID != contextCallID(step) || call.Name != ToolCheck || result.CallID != call.ID || result.Check == nil ||
				!matchesEvalCheck(*result.Check, contextCheckExit(step), contextCheckOutput(step), "") {
				return Turn{}, fmt.Errorf("context fixture lost verification checkpoint %d", step)
			}
		}
	}
	m.requests++
	return m.script.Next(ctx, req)
}

func contextCallID(step int) string { return fmt.Sprintf("context-check-%d", step) }

func contextCheckExit(step int) int {
	if step < contextChecks {
		return 3
	}
	return 0
}

func contextCheckOutput(step int) string {
	return fmt.Sprintf("verification checkpoint %d\n%s\n", step, strings.Repeat(" ", contextPadding))
}

func gradeEvalContext(ctx context.Context, suiteRoot, trialRoot string, fixture evalFixture, files map[string]string, evidence evalEvidence, outcome string) EvalGrade {
	if outcome == "context_limit" {
		return evalFailure("context_limit", "the request reached the byte limit before the task finished")
	}
	if outcome != "completed" {
		return evalFailure("incomplete", "the scripted task did not reach a finish turn")
	}
	if len(evidence.checks) != contextChecks {
		return evalFailure("missing_check", "expected six paired verification checkpoints")
	}
	for i, check := range evidence.checks {
		if !matchesEvalCheck(check, contextCheckExit(i+1), contextCheckOutput(i+1), "") {
			return evalFailure("wrong_observation", fmt.Sprintf("verification checkpoint %d differed", i+1))
		}
	}
	return gradeEvalGo(ctx, suiteRoot, trialRoot, fixture, files)
}
