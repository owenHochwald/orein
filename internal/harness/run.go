package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrLimit       = errors.New("run budget exhausted")
	ErrInvalidTurn = errors.New("invalid model turn")
)

type Limits struct {
	Turns        uint          `json:"turns"`
	Calls        uint          `json:"calls"`
	ActiveTime   time.Duration `json:"active_time_ns"`
	CheckTime    time.Duration `json:"check_time_ns"`
	OutputTokens uint          `json:"output_tokens"`
	TotalTokens  uint          `json:"total_tokens"`
}

func DefaultLimits() Limits {
	return Limits{
		Turns: 20, Calls: 50,
		ActiveTime: 10 * time.Minute, CheckTime: time.Minute,
		OutputTokens: 4096, TotalTokens: 120_000,
	}
}

type Config struct {
	Task        string
	Check       string
	ModelID     string
	Limits      Limits
	Fixture     *FixtureExecution
	JournalPath string
	Context     ContextOptions
	Parent      *ParentHistory
	Steering    SteeringSource
}

type Outcome struct {
	LastCheck *CheckResult
	Context   *ContextStats
}

type EventKind string

const (
	EventStart          EventKind = "start"
	EventSession        EventKind = "session"
	EventSteering       EventKind = "steering"
	EventFinishDeferred EventKind = "finish_deferred"
	EventTurn           EventKind = "turn"
	EventIntent         EventKind = "intent"
	EventResult         EventKind = "result"
	EventCandidate      EventKind = "candidate"
	EventVerifyIntent   EventKind = "verify_intent"
	EventVerification   EventKind = "verification"
	EventEnd            EventKind = "end"
)

type Event struct {
	Kind         EventKind              `json:"kind"`
	Start        *JournalStart          `json:"start,omitempty"`
	Session      *FixtureSession        `json:"session,omitempty"`
	Turn         *Turn                  `json:"turn,omitempty"`
	Call         *Call                  `json:"call,omitempty"`
	Action       *Action                `json:"action,omitempty"`
	Result       *Result                `json:"result,omitempty"`
	Candidate    *Candidate             `json:"candidate,omitempty"`
	Verification *CandidateVerification `json:"verification,omitempty"`
	End          *JournalEnd            `json:"end,omitempty"`
	Steering     *SteeringMessage       `json:"steering,omitempty"`
}

// Journal appends events synchronously in run order. An error stops the run.
type Journal func(Event) error

// Run drives one model in order. Model and runner calls must honor their contexts.
// A recorded intent always gets a result append attempt, including on cancellation.
func Run(ctx context.Context, config Config, model Model, runner Runner, journal Journal) (Outcome, error) {
	limits := config.Limits
	ctx, cancel := context.WithTimeoutCause(ctx, limits.ActiveTime, ErrLimit)
	defer cancel()

	turns := NewBudget(limits.Turns)
	calls, tokens := limits.Calls, limits.TotalTokens
	ids := make(map[string]struct{})
	var outcome Outcome
	if config.Context.MaxBytes < 0 || (config.Context.Compact && config.Context.MaxBytes == 0) {
		return outcome, errors.New("compaction requires a positive context window")
	}
	if config.Context.MaxBytes > 0 {
		outcome.Context = &ContextStats{WindowBytes: config.Context.MaxBytes}
	}
	history := requestHistory{options: config.Context}
	steering := runSteering{source: config.Steering}
	parent := config.Parent.clone()
	var lastCheck ContextCheck
	fixture := config.Fixture
	if parent != nil && (fixture == nil || fixture.Workspace == nil || !parent.Link.valid() ||
		parent.Link.Checkpoint != fixture.Workspace.checkpoint) {
		return outcome, errors.New("parent history requires the selected fixture checkpoint")
	}
	if fixture != nil {
		configured := *fixture
		fixture = &configured
		if err := context.Cause(ctx); err != nil {
			return outcome, err
		}
		session, err := fixture.session(config)
		if err != nil {
			return outcome, err
		}
		if err := appendEvent(journal, Event{Kind: EventSession, Session: &session}); err != nil {
			return outcome, err
		}
	}
	for {
		if err := context.Cause(ctx); err != nil {
			return outcome, err
		}
		allowance := min(limits.OutputTokens, tokens)
		if !turns.Take() {
			return outcome, fmt.Errorf("%w: turns", ErrLimit)
		}
		if allowance == 0 {
			return outcome, fmt.Errorf("%w: tokens", ErrLimit)
		}
		pending, err := steering.poll(ctx, false)
		if err != nil {
			return outcome, err
		}
		pins := ContextPins{Limits: limits, TurnsRemaining: turns.remaining, CallsRemaining: calls, TokensRemaining: tokens}
		if fixture != nil {
			pins.FixtureVerification = fixture.Verification
			pins.BashRequiresApproval = true
			pins.BashApprovalConfigured = fixture.Approve != nil
		}
		if lastCheck.CallID != "" {
			snapshot := lastCheck
			pins.LastCheck = &snapshot
		}
		request, err := history.project(Request{
			Task: config.Task, Check: config.Check, MaxOutputTokens: allowance,
			BashAvailable:      fixture != nil,
			FileToolsAvailable: fixture != nil && fixture.FileTools,
			Pins:               pins,
			Parent:             parent.clone(),
			Steering:           append(slices.Clone(steering.delivered), pending...),
		}, outcome.Context)
		if err != nil {
			return outcome, err
		}
		if err := steering.deliver(pending, journal); err != nil {
			return outcome, err
		}
		turn, err := model.Next(ctx, request)
		if cause := context.Cause(ctx); cause != nil {
			return outcome, cause
		}
		if err != nil {
			return outcome, fmt.Errorf("model: %w", err)
		}
		turn = cloneTurn(turn)
		spent := allowance
		if usage := turn.Usage; usage != nil {
			if usage.OutputTokens > allowance || usage.InputTokens > tokens-usage.OutputTokens {
				return outcome, fmt.Errorf("%w: reported tokens", ErrLimit)
			}
			spent = usage.InputTokens + usage.OutputTokens
		}
		tokens -= spent

		if uint(len(turn.Calls)) > calls {
			return outcome, fmt.Errorf("%w: calls", ErrLimit)
		}
		args, err := validateCalls(turn.Calls, config.Check, fixture != nil, fixture != nil && fixture.FileTools, ids)
		if err != nil {
			return outcome, err
		}
		calls -= uint(len(turn.Calls))
		if len(turn.Calls) == 0 {
			pending, err := steering.poll(ctx, true)
			if err != nil {
				return outcome, err
			}
			if len(pending) != 0 {
				if err := appendEvent(journal, Event{Kind: EventFinishDeferred, Turn: &turn}); err != nil {
					return outcome, err
				}
				continue
			}
		}
		if err := appendEvent(journal, Event{Kind: EventTurn, Turn: &turn}); err != nil {
			return outcome, err
		}
		if len(turn.Calls) == 0 {
			return outcome, context.Cause(ctx)
		}

		exchange := Exchange{Turn: turn}
		for i, call := range turn.Calls {
			if err := context.Cause(ctx); err != nil {
				return outcome, err
			}
			if isFileTool(call.Name) {
				result, err := runFileCall(ctx, fixture, call, args[i].file, journal)
				if err != nil {
					return outcome, err
				}
				exchange.Results = append(exchange.Results, result)
				continue
			}
			intent := Event{Kind: EventIntent, Call: &call}
			selectedRunner := runner
			if fixture != nil {
				action, err := fixture.authorize(ctx, call.Name, args[i].command)
				if err != nil {
					return outcome, err
				}
				recorded := action
				intent.Action = &recorded
				selectedRunner = func(ctx context.Context, _ CheckArgs) (CheckResult, error) {
					return fixture.Workspace.bash(ctx, action)
				}
			}
			if err := appendEvent(journal, intent); err != nil {
				return outcome, err
			}
			check, runErr := runCheck(ctx, limits.CheckTime, selectedRunner, args[i].check)
			result := Result{CallID: call.ID}
			switch {
			case runErr != nil:
				result.Error = runErr.Error()
			case call.Name == ToolBash:
				result.Bash = &check
			default:
				result.Check = &check
			}
			if err := appendEvent(journal, Event{Kind: EventResult, Result: &result}); err != nil {
				return outcome, err
			}
			if runErr != nil {
				return outcome, fmt.Errorf("%s %q: %w", call.Name, call.ID, runErr)
			}
			if result.Check != nil {
				outcome.LastCheck = result.Check
				lastCheck = ContextCheck{CallID: call.ID, ExitCode: result.Check.ExitCode}
			}
			exchange.Results = append(exchange.Results, result)
		}
		history.exchanges = append(history.exchanges, exchange)
	}
}

func runFileCall(ctx context.Context, fixture *FixtureExecution, call Call, args FileAction, journal Journal) (Result, error) {
	result := Result{CallID: call.ID}
	action, err := fixture.authorizeFile(ctx, args)
	if err != nil {
		return result, err
	}
	if err := appendEvent(journal, Event{Kind: EventIntent, Call: &call, Action: &action}); err != nil {
		return result, err
	}
	observation, err := fixture.Workspace.fileTool(ctx, call.Name, args)
	if err != nil {
		result.Error = err.Error()
	} else {
		result.File = &observation
	}
	if logErr := appendEvent(journal, Event{Kind: EventResult, Result: &result}); logErr != nil {
		return result, logErr
	}
	return result, err
}

func appendEvent(journal Journal, event Event) error {
	if err := journal(event); err != nil {
		// Storage failure is infrastructure failure, even during cancellation.
		return fmt.Errorf("journal %s: %v", event.Kind, err)
	}
	return nil
}

func runCheck(ctx context.Context, timeout time.Duration, runner Runner, args CheckArgs) (CheckResult, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := context.Cause(ctx); err != nil {
		return CheckResult{}, err
	}
	result, err := runner(ctx, args)
	if cause := context.Cause(ctx); cause != nil {
		return CheckResult{}, cause
	}
	return result, err
}

type callArgs struct {
	check   CheckArgs
	command string
	file    FileAction
}

// Preflight the entire turn before recording any intent or dispatching any call.
func validateCalls(calls []Call, check string, fixture, fileTools bool, ids map[string]struct{}) ([]callArgs, error) {
	args := make([]callArgs, 0, len(calls))
	for _, call := range calls {
		if !validID(call.ID) {
			return nil, fmt.Errorf("%w: invalid call ID", ErrInvalidTurn)
		}
		if _, seen := ids[call.ID]; seen {
			return nil, fmt.Errorf("%w: duplicate call ID %q", ErrInvalidTurn, call.ID)
		}
		ids[call.ID] = struct{}{}
		switch {
		case call.Name == ToolCheck:
			name, valid := parseStringArg(call.Args, "name")
			if !valid || name != check {
				return nil, fmt.Errorf("%w: expected configured check name for call %q", ErrInvalidTurn, call.ID)
			}
			args = append(args, callArgs{check: CheckArgs{Name: check}})
		case call.Name == ToolBash && fixture:
			command, valid := parseStringArg(call.Args, "command")
			if !valid || strings.TrimSpace(command) == "" || strings.ContainsRune(command, 0) {
				return nil, fmt.Errorf("%w: expected Bash command for call %q", ErrInvalidTurn, call.ID)
			}
			args = append(args, callArgs{command: command})
		case isFileTool(call.Name) && fixture && fileTools:
			action, valid := parseFileAction(call.Name, call.Args)
			if !valid {
				return nil, fmt.Errorf("%w: invalid rooted file arguments for call %q", ErrInvalidTurn, call.ID)
			}
			args = append(args, callArgs{file: action})
		default:
			return nil, fmt.Errorf("%w: unknown tool for call %q", ErrInvalidTurn, call.ID)
		}
	}
	return args, nil
}

func validID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func parseStringArg(raw json.RawMessage, key string) (string, bool) {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return "", false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	start, _ := d.Token()
	if start != json.Delim('{') {
		return "", false
	}
	field, _ := d.Token()
	if field != key {
		return "", false
	}
	var value string
	valid := d.Decode(&value) == nil && value != "" && !d.More()
	return value, valid
}
