package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"
)

var (
	ErrLimit       = errors.New("run budget exhausted")
	ErrInvalidTurn = errors.New("invalid model turn")
)

type Limits struct {
	Turns        uint
	Calls        uint
	ActiveTime   time.Duration
	CheckTime    time.Duration
	OutputTokens uint
	TotalTokens  uint
}

func DefaultLimits() Limits {
	return Limits{
		Turns: 20, Calls: 50,
		ActiveTime: 10 * time.Minute, CheckTime: time.Minute,
		OutputTokens: 4096, TotalTokens: 120_000,
	}
}

type Config struct {
	Task   string
	Check  string
	Limits Limits
}

type Outcome struct {
	LastCheck *CheckResult
}

type EventKind string

const (
	EventTurn   EventKind = "turn"
	EventIntent EventKind = "intent"
	EventResult EventKind = "result"
)

type Event struct {
	Kind   EventKind `json:"kind"`
	Turn   *Turn     `json:"turn,omitempty"`
	Call   *Call     `json:"call,omitempty"`
	Result *Result   `json:"result,omitempty"`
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
	var history []Exchange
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
		turn, err := model.Next(ctx, Request{
			Task: config.Task, Check: config.Check, MaxOutputTokens: allowance,
			History: cloneHistory(history),
		})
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
		args, err := validateCalls(turn.Calls, config.Check, ids)
		if err != nil {
			return outcome, err
		}
		calls -= uint(len(turn.Calls))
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
			if err := appendEvent(journal, Event{Kind: EventIntent, Call: &call}); err != nil {
				return outcome, err
			}
			check, runErr := runCheck(ctx, limits.CheckTime, runner, args[i])
			result := Result{CallID: call.ID}
			if runErr == nil {
				result.Check = &check
			} else {
				result.Error = runErr.Error()
			}
			if err := appendEvent(journal, Event{Kind: EventResult, Result: &result}); err != nil {
				return outcome, err
			}
			if runErr != nil {
				return outcome, fmt.Errorf("check %q: %w", call.ID, runErr)
			}
			outcome.LastCheck = result.Check
			exchange.Results = append(exchange.Results, result)
		}
		history = append(history, exchange)
	}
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

// Preflight the entire turn before recording any intent or dispatching any call.
func validateCalls(calls []Call, check string, ids map[string]struct{}) ([]CheckArgs, error) {
	args := make([]CheckArgs, 0, len(calls))
	for _, call := range calls {
		if !validID(call.ID) {
			return nil, fmt.Errorf("%w: invalid call ID", ErrInvalidTurn)
		}
		if _, seen := ids[call.ID]; seen {
			return nil, fmt.Errorf("%w: duplicate call ID %q", ErrInvalidTurn, call.ID)
		}
		ids[call.ID] = struct{}{}
		if call.Name != ToolCheck {
			return nil, fmt.Errorf("%w: unknown tool for call %q", ErrInvalidTurn, call.ID)
		}
		if !validCheckArgs(call.Args, check) {
			return nil, fmt.Errorf("%w: expected configured check name for call %q", ErrInvalidTurn, call.ID)
		}
		args = append(args, CheckArgs{Name: check})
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

func validCheckArgs(raw json.RawMessage, check string) bool {
	if check == "" || !utf8.Valid(raw) || !json.Valid(raw) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	start, _ := d.Token()
	if start != json.Delim('{') {
		return false
	}
	key, _ := d.Token()
	if key != "name" {
		return false
	}
	var name string
	return d.Decode(&name) == nil && name == check && !d.More()
}
