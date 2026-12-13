package harness

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

type modelFunc func(context.Context, Request) (Turn, error)

func (f modelFunc) Next(ctx context.Context, req Request) (Turn, error) {
	return f(ctx, req)
}

func configForTest() Config {
	return Config{Task: "Fix retries", Check: "retry-counter", Limits: DefaultLimits()}
}

func checkCall(id string) Call {
	return Call{ID: id, Name: ToolCheck, Args: []byte(`{"name":"retry-counter"}`)}
}

func TestRunOrderedObservations(t *testing.T) {
	var trace []string
	var requests, runs int
	first := Turn{Text: "Start", Calls: []Call{checkCall("first"), checkCall("second")}}
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		requests++
		trace = append(trace, fmt.Sprintf("model:%d", requests))
		if req.Task != "Fix retries" || req.Check != "retry-counter" || req.MaxOutputTokens != 4096 {
			t.Fatalf("request configuration: %+v", req)
		}
		switch requests {
		case 1:
			if len(req.History) != 0 {
				t.Fatalf("initial history: %+v", req.History)
			}
			return first, nil
		case 2, 3:
			if len(req.History) != requests-1 || !reflect.DeepEqual(req.History[0].Turn, first) {
				t.Fatalf("request %d history: %+v", requests, req.History)
			}
			results := req.History[0].Results
			want := []Result{
				{CallID: "first", Check: &CheckResult{ExitCode: 1, Output: "failure"}},
				{CallID: "second", Check: &CheckResult{Output: "pass"}},
			}
			if !reflect.DeepEqual(results, want) {
				t.Fatalf("model observations = %+v, want failed and passed checks in call order", results)
			}
			if requests == 2 {
				req.History[0].Turn.Calls[0].Args[0] = 'x'
				results[0].Check.ExitCode = 99
				return Turn{Text: "Recheck", Calls: []Call{checkCall("third")}}, nil
			}
			if got := req.History[1].Results; len(got) != 1 || got[0].CallID != "third" || got[0].Check == nil || got[0].Check.Output != "pass" {
				t.Fatalf("second exchange results: %+v", got)
			}
			return Turn{Text: "Finish"}, nil
		default:
			t.Fatal("model called after finish")
			return Turn{}, nil
		}
	})
	fake := ScriptedRunner([]CheckResult{{ExitCode: 1, Output: "failure"}, {Output: "pass"}, {Output: "pass"}})
	runner := func(ctx context.Context, args CheckArgs) (CheckResult, error) {
		runs++
		trace = append(trace, fmt.Sprintf("run:%d", runs))
		if args.Name != "retry-counter" {
			t.Fatalf("runner args: %+v", args)
		}
		return fake(ctx, args)
	}
	journal := func(event Event) error {
		switch event.Kind {
		case EventTurn:
			trace = append(trace, "turn:"+event.Turn.Text)
		case EventIntent:
			trace = append(trace, "intent:"+event.Call.ID)
		case EventResult:
			trace = append(trace, "result:"+event.Result.CallID)
		default:
			t.Fatalf("unexpected event: %+v", event)
		}
		return nil
	}
	outcome, err := Run(context.Background(), configForTest(), model, runner, journal)
	if err != nil || outcome.LastCheck == nil || outcome.LastCheck.ExitCode != 0 {
		t.Fatalf("run outcome = %+v, %v", outcome, err)
	}
	want := []string{"model:1", "turn:Start", "intent:first", "run:1", "result:first",
		"intent:second", "run:2", "result:second",
		"model:2", "turn:Recheck", "intent:third", "run:3", "result:third",
		"model:3", "turn:Finish"}
	if !reflect.DeepEqual(trace, want) {
		t.Fatalf("run trace = %v, want %v", trace, want)
	}
}

func TestRunRejectsInvalidTurnBeforeDispatch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		prior []Turn
		call  Call
	}{
		{name: "duplicate in turn", call: checkCall("valid")},
		{name: "duplicate across turns", prior: []Turn{{Calls: []Call{checkCall("earlier")}}}, call: checkCall("earlier")},
		{name: "empty ID", call: checkCall("")},
		{name: "whitespace ID", call: checkCall("a b")},
		{name: "unknown tool", call: Call{ID: "bad", Name: "other", Args: checkCall("bad").Args}},
		{name: "different check", call: Call{ID: "bad", Name: ToolCheck, Args: []byte(`{"name":"other"}`)}},
		{name: "partial JSON", call: Call{ID: "bad", Name: ToolCheck, Args: []byte(`{"name":"retry-counter"`)}},
		{name: "extra field", call: Call{ID: "bad", Name: ToolCheck, Args: []byte(`{"name":"retry-counter","extra":true}`)}},
		{name: "duplicate field", call: Call{ID: "bad", Name: ToolCheck, Args: []byte(`{"name":"retry-counter","name":"retry-counter"}`)}},
		{name: "missing name", call: Call{ID: "bad", Name: ToolCheck, Args: []byte(`{}`)}},
		{name: "nonobject", call: Call{ID: "bad", Name: ToolCheck, Args: []byte(`["retry-counter"]`)}},
		{name: "wrong type", call: Call{ID: "bad", Name: ToolCheck, Args: []byte(`{"name":3}`)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turns := append(tc.prior, Turn{Calls: []Call{checkCall("valid"), tc.call}})
			var dispatched, recorded int
			_, err := Run(context.Background(), configForTest(), ScriptedModel(turns), func(context.Context, CheckArgs) (CheckResult, error) {
				dispatched++
				return CheckResult{}, nil
			}, func(Event) error {
				recorded++
				return nil
			})
			if dispatched != len(tc.prior) || recorded != 3*len(tc.prior) || !errors.Is(err, ErrInvalidTurn) {
				t.Fatalf("invalid turn: dispatched %d, recorded %d, error %v", dispatched, recorded, err)
			}
		})
	}
}

func TestRunCheckArgumentEncoding(t *testing.T) {
	for _, tc := range []struct {
		name      string
		args      string
		wantError error
		wantKinds []EventKind
	}{
		{"invalid UTF-8", "{\"name\":\"\xff\"}", ErrInvalidTurn, nil},
		{"literal replacement character", "{\"name\":\"\uFFFD\"}", nil, []EventKind{EventTurn, EventIntent, EventResult, EventTurn}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := configForTest()
			cfg.Check = "\uFFFD"
			call := Call{ID: "encoding", Name: ToolCheck, Args: []byte(tc.args)}
			model := ScriptedModel([]Turn{{Calls: []Call{call}}, {}})
			var kinds []EventKind
			var dispatched []CheckArgs
			_, err := Run(context.Background(), cfg, model, func(_ context.Context, args CheckArgs) (CheckResult, error) {
				dispatched = append(dispatched, args)
				return CheckResult{}, nil
			}, func(event Event) error {
				kinds = append(kinds, event.Kind)
				return nil
			})
			var wantDispatched []CheckArgs
			if tc.wantError == nil {
				wantDispatched = []CheckArgs{{Name: cfg.Check}}
			}
			if !errors.Is(err, tc.wantError) || !reflect.DeepEqual(kinds, tc.wantKinds) || !reflect.DeepEqual(dispatched, wantDispatched) {
				t.Fatalf("run with check args %q: error %v, events %v, dispatched %v", tc.args, err, kinds, dispatched)
			}
		})
	}
}

func TestRunBudgets(t *testing.T) {
	for _, tc := range []struct {
		name       string
		configure  func(*Limits)
		turns      []Turn
		allowances []uint
		dispatches int
		wantErr    error
	}{
		{"turn bound before model", func(l *Limits) { l.Turns = 1 },
			[]Turn{{Calls: []Call{checkCall("one")}}}, []uint{4096}, 1, ErrLimit},
		{"call bound before any dispatch", func(l *Limits) { l.Calls = 1 },
			[]Turn{{Calls: []Call{checkCall("one"), checkCall("two")}}}, []uint{4096}, 0, ErrLimit},
		{"call bound across turns", func(l *Limits) { l.Calls = 1 },
			[]Turn{{Calls: []Call{checkCall("one")}}, {Calls: []Call{checkCall("two")}}}, []uint{4096, 4096}, 1, ErrLimit},
		{"finish after using last call", func(l *Limits) { l.Calls = 1 },
			[]Turn{{Calls: []Call{checkCall("one")}}, {}}, []uint{4096, 4096}, 1, nil},
		{"active time before model", func(l *Limits) { l.ActiveTime = 0 },
			nil, nil, 0, ErrLimit},
		{"check deadline before runner", func(l *Limits) { l.CheckTime = 0 },
			[]Turn{{Calls: []Call{checkCall("one")}}}, []uint{4096}, 0, context.DeadlineExceeded},
		{"known usage reconciled", func(l *Limits) { l.TotalTokens, l.OutputTokens = 5, 4 },
			[]Turn{{Calls: []Call{checkCall("one")}, Usage: &Usage{InputTokens: 1, OutputTokens: 2}}, {}}, []uint{4, 2}, 1, nil},
		{"unknown usage debits allowance", func(l *Limits) { l.TotalTokens = 4 },
			[]Turn{{Calls: []Call{checkCall("one")}}}, []uint{4}, 1, ErrLimit},
		{"output usage exceeds reservation", func(l *Limits) { l.OutputTokens = 1 },
			[]Turn{{Calls: []Call{checkCall("one")}, Usage: &Usage{OutputTokens: 2}}}, []uint{1}, 0, ErrLimit},
		{"total usage exceeds reservation", func(l *Limits) { l.TotalTokens = 4 },
			[]Turn{{Calls: []Call{checkCall("one")}, Usage: &Usage{InputTokens: ^uint(0), OutputTokens: 1}}}, []uint{4}, 0, ErrLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := configForTest()
			tc.configure(&cfg.Limits)
			fake := ScriptedModel(tc.turns)
			var allowances []uint
			model := modelFunc(func(ctx context.Context, req Request) (Turn, error) {
				allowances = append(allowances, req.MaxOutputTokens)
				return fake.Next(ctx, req)
			})
			var runs int
			_, err := Run(context.Background(), cfg, model, func(context.Context, CheckArgs) (CheckResult, error) {
				runs++
				return CheckResult{}, nil
			}, func(Event) error { return nil })
			if !errors.Is(err, tc.wantErr) || runs != tc.dispatches || !reflect.DeepEqual(allowances, tc.allowances) {
				t.Fatalf("budget: dispatched %d, allowances %v, error %v; want %d, %v, %v",
					runs, allowances, err, tc.dispatches, tc.allowances, tc.wantErr)
			}
		})
	}
}

func TestRunCancellation(t *testing.T) {
	for _, point := range []string{"before model", "in model", "after turn", "after intent", "in runner", "after result"} {
		t.Run(point, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if point == "before model" {
				cancel()
			}
			var requested, dispatched int
			model := modelFunc(func(_ context.Context, _ Request) (Turn, error) {
				requested++
				if point == "in model" {
					cancel()
				}
				return Turn{Calls: []Call{checkCall("first"), checkCall("second")}}, nil
			})
			runner := func(ctx context.Context, _ CheckArgs) (CheckResult, error) {
				dispatched++
				if point == "in runner" {
					cancel()
				}
				return CheckResult{}, ctx.Err()
			}
			var kinds []EventKind
			var result *Result
			journal := func(e Event) error {
				kinds = append(kinds, e.Kind)
				if e.Kind == EventResult {
					result = e.Result
				}
				if point == "after "+string(e.Kind) {
					cancel()
				}
				return nil
			}
			_, err := Run(ctx, configForTest(), model, runner, journal)
			wantRequests, wantRuns := 1, 0
			var wantKinds []EventKind
			switch point {
			case "before model":
				wantRequests = 0
			case "after turn":
				wantKinds = []EventKind{EventTurn}
			case "after intent", "in runner", "after result":
				wantKinds = []EventKind{EventTurn, EventIntent, EventResult}
				if point != "after intent" {
					wantRuns = 1
				}
				if result == nil || result.CallID != "first" || (point != "after result" && (result.Error == "" || result.Check != nil)) {
					t.Fatalf("intent needs exactly one paired outcome: %+v", result)
				}
			}
			if !errors.Is(err, context.Canceled) || requested != wantRequests || dispatched != wantRuns || !reflect.DeepEqual(kinds, wantKinds) {
				t.Fatalf("cancellation: requests %d, dispatches %d, events %v, error %v", requested, dispatched, kinds, err)
			}
		})
	}
}

func TestRunJournalFailureStopsEffects(t *testing.T) {
	for i, kind := range []EventKind{EventTurn, EventIntent, EventResult} {
		t.Run(string(kind), func(t *testing.T) {
			var requested, dispatched int
			model := modelFunc(func(_ context.Context, _ Request) (Turn, error) {
				requested++
				return Turn{Calls: []Call{checkCall("first"), checkCall("second")}}, nil
			})
			var attempts []EventKind
			_, err := Run(context.Background(), configForTest(), model, func(context.Context, CheckArgs) (CheckResult, error) {
				dispatched++
				return CheckResult{}, nil
			}, func(event Event) error {
				attempts = append(attempts, event.Kind)
				if event.Kind == kind {
					return errors.New("disk failure")
				}
				return nil
			})
			wantRuns := 0
			if kind == EventResult {
				wantRuns = 1
			}
			want := []EventKind{EventTurn, EventIntent, EventResult}[:i+1]
			if err == nil || err.Error() != fmt.Sprintf("journal %s: disk failure", kind) || requested != 1 || dispatched != wantRuns || !reflect.DeepEqual(attempts, want) {
				t.Fatalf("journal failure: requests %d, dispatched %d, attempts %v, error %v", requested, dispatched, attempts, err)
			}
		})
	}
}

func TestRunDistinguishesInfrastructureFailure(t *testing.T) {
	for _, point := range []string{"model", "runner"} {
		t.Run(point, func(t *testing.T) {
			failure := errors.New(point + " unavailable")
			var events []Event
			var requests, runs int
			model := modelFunc(func(_ context.Context, _ Request) (Turn, error) {
				requests++
				if point == "model" && requests > 1 {
					return Turn{}, failure
				}
				return Turn{Calls: []Call{checkCall("first")}}, nil
			})
			_, err := Run(context.Background(), configForTest(), model, func(context.Context, CheckArgs) (CheckResult, error) {
				runs++
				if point == "runner" {
					return CheckResult{ExitCode: 1}, failure
				}
				return CheckResult{ExitCode: 1}, nil
			}, func(event Event) error {
				events = append(events, event)
				return nil
			})
			wantRequests := 2
			if point == "runner" {
				wantRequests = 1
			}
			if !errors.Is(err, failure) || len(events) != 3 || requests != wantRequests || runs != 1 {
				t.Fatalf("infrastructure failure: error %v, events %v, requests %d, runs %d", err, events, requests, runs)
			}
			result := events[2].Result
			if result == nil || result.CallID != "first" || (point == "runner" && (result.Check != nil || result.Error != failure.Error())) ||
				(point == "model" && (result.Check == nil || result.Check.ExitCode != 1 || result.Error != "")) {
				t.Fatalf("unexpected check result: %+v", result)
			}
		})
	}
}
