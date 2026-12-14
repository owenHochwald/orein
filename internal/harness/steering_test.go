package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestSteeringWaitsForWholeDurableExchange(t *testing.T) {
	for _, withSteering := range []bool{false, true} {
		t.Run(fmt.Sprintf("queued=%t", withSteering), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			dir := t.TempDir()
			var source SteeringSource
			mailboxPath := filepath.Join(dir, "mailbox.jsonl")
			if withSteering {
				queue, err := CreateSteeringMailbox(mailboxPath, nil)
				if err != nil {
					t.Fatal(err)
				}
				source = queue.Poll
			}
			config := Config{Task: "Inspect retry results", Check: "retry", Limits: DefaultLimits(), Steering: source}
			path := filepath.Join(dir, "run.jsonl")
			log, err := CreateJournal(path, JournalStart{Task: config.Task, Check: config.Check, Limits: config.Limits, Steering: withSteering})
			if err != nil {
				t.Fatal(err)
			}
			defer log.Close()
			entered, release := make(chan struct{}), make(chan struct{})
			done := make(chan error, 1)
			var requests, effects int
			var events []EventKind
			first := testBranchCheck("initial-check")
			second := testBranchCheck("paired-check")
			first.Calls = append(first.Calls, second.Calls[0])
			model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
				requests++
				if requests == 1 {
					return first, nil
				}
				if req.Task != config.Task || req.Check != config.Check || req.Pins.CallsRemaining != config.Limits.Calls-2 ||
					len(req.History) != 1 || !completeContextExchange(req.History[0]) || len(req.History[0].Results) != 2 {
					return Turn{}, errors.New("operator input changed active policy, budgets or result pairing")
				}
				var want []SteeringMessage
				if withSteering {
					want = []SteeringMessage{{Sequence: 1, Kind: Steer, Text: "Keep the retry diagnostic"},
						{Sequence: 2, Kind: FollowUp, Text: "Mention the second check"}}
				}
				if !reflect.DeepEqual(req.Steering, want) {
					return Turn{}, fmt.Errorf("wrong operator order: %+v", req.Steering)
				}
				if withSteering {
					return Turn{Text: "Follow-up: both retry checks completed."}, nil
				}
				return Turn{Text: "Both retry checks completed."}, nil
			})
			go func() {
				_, err := Run(ctx, config, model, func(ctx context.Context, _ CheckArgs) (CheckResult, error) {
					effects++
					if effects == 1 {
						close(entered)
						select {
						case <-ctx.Done():
							return CheckResult{}, ctx.Err()
						case <-release:
						}
					}
					return CheckResult{Output: "retry observation"}, nil
				}, func(event Event) error {
					events = append(events, event.Kind)
					return log.Append(event)
				})
				done <- err
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("first durable check did not start")
			}
			var submitErr error
			if withSteering {
				_, one := SubmitSteering(mailboxPath, Steer, "Keep the retry diagnostic")
				_, two := SubmitSteering(mailboxPath, FollowUp, "Mention the second check")
				submitErr = errors.Join(one, two)
			}
			close(release)
			if err := errors.Join(submitErr, <-done); err != nil {
				t.Fatal(err)
			}
			if err := log.Finish(2); err != nil {
				t.Fatal(err)
			}
			want := []EventKind{EventTurn, EventIntent, EventResult, EventIntent, EventResult}
			if withSteering {
				want = append(want, EventSteering, EventSteering)
				if _, err := SubmitSteering(mailboxPath, Steer, "Late"); err == nil {
					t.Fatal("finished run accepted steering")
				}
			}
			want = append(want, EventTurn)
			if effects != 2 || requests != 2 || !reflect.DeepEqual(events, want) {
				t.Fatalf("effect interrupted, repeated or delivered early: %d effects, %d requests, %v", effects, requests, events)
			}
			t.Logf("%d effects, %d requests, journal order %v", effects, requests, events)
		})
	}
}

func TestFollowUpDefersFinishWithoutRefundingBudget(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mailbox.jsonl")
	mailbox, err := CreateSteeringMailbox(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	config := Config{Task: "Explain a flag default", Check: "flags", Limits: DefaultLimits(), Steering: mailbox.Poll}
	config.Limits.Turns = 2
	log, err := CreateJournal(filepath.Join(dir, "run.jsonl"), JournalStart{Task: config.Task, Check: config.Check, Limits: config.Limits, Steering: true})
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	var seen int
	var kinds []EventKind
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		seen++
		if seen == 1 {
			_, err := SubmitSteering(path, FollowUp, "Mention the explicit default")
			return Turn{Text: "Tentative finish", Usage: &Usage{InputTokens: 2, OutputTokens: 1}}, err
		}
		if req.Pins.TurnsRemaining != 0 || req.Pins.TokensRemaining != config.Limits.TotalTokens-3 ||
			len(req.Steering) != 1 || req.Steering[0].Kind != FollowUp || len(req.History) != 0 {
			return Turn{}, errors.New("follow-up lost its text or reset the budget")
		}
		return Turn{Text: "The flag explicitly defaults to three"}, nil
	})
	_, err = Run(t.Context(), config, model, nil, func(event Event) error {
		kinds = append(kinds, event.Kind)
		return log.Append(event)
	})
	if err != nil || seen != 2 || !reflect.DeepEqual(kinds, []EventKind{EventFinishDeferred, EventSteering, EventTurn}) {
		t.Fatalf("follow-up failed to defer the finish: %v, %d requests, %v", err, seen, kinds)
	}
	if err := log.Finish(2); err != nil {
		t.Fatal(err)
	}
	t.Log("1 finish deferred, 1 follow-up delivered, original budgets charged")
}

func TestFollowUpStopsAtTheOriginalTurnLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mailbox.jsonl")
	mailbox, err := CreateSteeringMailbox(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	limits := DefaultLimits()
	limits.Turns = 1
	model := modelFunc(func(_ context.Context, _ Request) (Turn, error) {
		_, err := SubmitSteering(path, FollowUp, "Review the flag default")
		return Turn{Text: "finish"}, err
	})
	var kinds []EventKind
	_, err = Run(t.Context(), Config{Task: "Flags", Limits: limits, Steering: mailbox.Poll}, model, nil, func(e Event) error {
		kinds = append(kinds, e.Kind)
		return nil
	})
	if !errors.Is(err, ErrLimit) || !reflect.DeepEqual(kinds, []EventKind{EventFinishDeferred}) {
		t.Fatalf("follow-up was admitted without an available turn: %v, %v", err, kinds)
	}
}

func TestSteeringJournalRejectsAnIncompleteTurnOrSkippedSequence(t *testing.T) {
	var state journalState
	start := JournalStart{Task: "Retry", Check: "retry", Steering: true}
	turn := testBranchCheck("one")
	turn.Calls = append(turn.Calls, testBranchCheck("two").Calls[0])
	for _, event := range []Event{
		{Kind: EventStart, Start: &start},
		{Kind: EventTurn, Turn: &turn},
		{Kind: EventIntent, Call: &turn.Calls[0]},
		{Kind: EventResult, Result: &Result{CallID: "one", Check: &CheckResult{}}},
	} {
		if err := state.accept(event); err != nil {
			t.Fatal(err)
		}
	}
	message := SteeringMessage{Sequence: 1, Kind: Steer, Text: "Keep the observations"}
	if err := state.accept(Event{Kind: EventSteering, Steering: &message}); err == nil {
		t.Fatal("steering entered between calls of one turn")
	}
	if err := state.accept(Event{Kind: EventIntent, Call: &turn.Calls[1]}); err != nil {
		t.Fatal(err)
	}
	if err := state.accept(Event{Kind: EventSteering, Steering: &message}); err == nil {
		t.Fatal("steering entered across a pending durable intent")
	}
	if err := state.accept(Event{Kind: EventResult, Result: &Result{CallID: "two", Check: &CheckResult{}}}); err != nil {
		t.Fatal(err)
	}
	message.Sequence = 2
	if err := state.accept(Event{Kind: EventSteering, Steering: &message}); err == nil {
		t.Fatal("journal accepted skipped operator sequence")
	}
}

func TestSteeringMailboxRejectsReplacedOrTornInputs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mailbox.jsonl")
	mailbox, err := CreateSteeringMailbox(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.WriteString("{")
	if err := errors.Join(writeErr, file.Close()); err != nil {
		t.Fatal(err)
	}
	if _, err := SubmitSteering(path, Steer, "Valid operator text"); err == nil {
		t.Fatal("append accepted a torn mailbox")
	}
	if _, err := mailbox.Poll(t.Context(), 0, false); err == nil {
		t.Fatal("poll accepted a torn mailbox")
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateSteeringMailbox(path, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := mailbox.Poll(t.Context(), 0, false); err == nil {
		t.Fatal("run accepted a substituted mailbox")
	}
}
