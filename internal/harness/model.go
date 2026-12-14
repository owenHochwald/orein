package harness

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
)

type Model interface {
	Next(context.Context, Request) (Turn, error)
}

type Request struct {
	Task               string            `json:"task"`
	Check              string            `json:"check"`
	BashAvailable      bool              `json:"bash_available"`
	FileToolsAvailable bool              `json:"file_tools_available"`
	MaxOutputTokens    uint              `json:"max_output_tokens"`
	Pins               ContextPins       `json:"pins"`
	Compacted          *ContextSummary   `json:"compacted,omitempty"`
	History            []Exchange        `json:"history,omitempty"`
	Parent             *ParentHistory    `json:"parent,omitempty"`
	Steering           []SteeringMessage `json:"steering,omitempty"`
}

type Exchange struct {
	Turn    Turn
	Results []Result
}

type Turn struct {
	ResponseID string `json:"response_id,omitempty"`
	Text       string `json:"text"`
	Calls      []Call `json:"calls,omitempty"`
	Usage      *Usage `json:"usage"` // nil means usage is unknown.
}

type Usage struct {
	InputTokens  uint `json:"input_tokens"`
	OutputTokens uint `json:"output_tokens"`
}

type ToolName string

const (
	ToolCheck ToolName = "check"
	ToolBash  ToolName = "bash"
	ToolRead  ToolName = "read"
	ToolEdit  ToolName = "edit"
)

type Call struct {
	ID   string          `json:"id"`
	Name ToolName        `json:"name"`
	Args json.RawMessage `json:"args"`
}

type CheckArgs struct {
	Name string `json:"name"`
}

type CommandResult struct {
	ExitCode        int    `json:"exit_code"`
	Output          string `json:"output"`
	Stderr          string `json:"stderr,omitempty"`
	OutputTruncated bool   `json:"output_truncated,omitempty"`
	StderrTruncated bool   `json:"stderr_truncated,omitempty"`
}

type CheckResult = CommandResult

type Result struct {
	CallID string         `json:"call_id"`
	Check  *CheckResult   `json:"check,omitempty"`
	Bash   *CommandResult `json:"bash,omitempty"`
	File   *FileResult    `json:"file,omitempty"`
	Error  string         `json:"error,omitempty"`
}

type Runner func(context.Context, CheckArgs) (CheckResult, error)

// ScriptedModel and ScriptedRunner each provide a fresh, single-run cursor.
func ScriptedModel(turns []Turn) Model {
	return &scriptedModel{turns: slices.Clone(turns)}
}

type scriptedModel struct {
	turns []Turn
}

func (m *scriptedModel) Next(ctx context.Context, _ Request) (Turn, error) {
	if err := ctx.Err(); err != nil {
		return Turn{}, err
	}
	if len(m.turns) == 0 {
		return Turn{}, errors.New("script has no remaining turns")
	}
	turn := cloneTurn(m.turns[0])
	m.turns = m.turns[1:]
	return turn, nil
}

func ScriptedRunner(results []CheckResult) Runner {
	queue := slices.Clone(results)
	return func(ctx context.Context, _ CheckArgs) (CheckResult, error) {
		if err := ctx.Err(); err != nil {
			return CheckResult{}, err
		}
		if len(queue) == 0 {
			return CheckResult{}, errors.New("script has no remaining check results")
		}
		result := queue[0]
		queue = queue[1:]
		return result, nil
	}
}

func cloneTurn(turn Turn) Turn {
	turn.Calls = slices.Clone(turn.Calls)
	for i := range turn.Calls {
		turn.Calls[i].Args = slices.Clone(turn.Calls[i].Args)
	}
	if turn.Usage != nil {
		usage := *turn.Usage
		turn.Usage = &usage
	}
	return turn
}

func cloneHistory(history []Exchange) []Exchange {
	copy := slices.Clone(history)
	for i := range copy {
		copy[i].Turn = cloneTurn(copy[i].Turn)
		copy[i].Results = slices.Clone(copy[i].Results)
		for j := range copy[i].Results {
			if check := copy[i].Results[j].Check; check != nil {
				result := *check
				copy[i].Results[j].Check = &result
			}
			if bash := copy[i].Results[j].Bash; bash != nil {
				result := *bash
				copy[i].Results[j].Bash = &result
			}
			if file := copy[i].Results[j].File; file != nil {
				result := *file
				copy[i].Results[j].File = &result
			}
		}
	}
	return copy
}
