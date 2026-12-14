package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestContextCompactionPreservesRawJournal(t *testing.T) {
	limits := DefaultLimits()
	config := Config{Task: "Fix a retry counter", Check: evalCheck, Limits: limits}
	var compactJournal []byte
	for _, enabled := range []bool{true, false} {
		var settings ContextOptions
		if enabled {
			settings = ContextOptions{MaxBytes: 3300, Compact: true}
		}
		config.Context = settings
		path := filepath.Join(t.TempDir(), "raw.jsonl")
		journal, err := CreateJournal(path, JournalStart{Task: config.Task, Check: config.Check, Limits: limits})
		if err != nil {
			t.Fatal(err)
		}
		var requests []Request
		script := ScriptedModel(contextTestTurns())
		model := modelFunc(func(ctx context.Context, req Request) (Turn, error) {
			requests = append(requests, req)
			return script.Next(ctx, req)
		})
		outcome, runErr := Run(t.Context(), config, model, ScriptedRunner(contextTestChecks()), journal.Append)
		if err := errors.Join(runErr, journal.Finish(2), journal.Close()); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if enabled {
			if outcome.Context == nil || outcome.Context.Compactions != 2 || outcome.Context.FoldedExchanges != 2 ||
				outcome.Context.PeakRequestBytes > settings.MaxBytes || outcome.Context.BlockedRequestBytes != 0 {
				t.Fatalf("expected two compactions in the tiny window: %+v", outcome.Context)
			}
			compactJournal = data
		} else if outcome.Context != nil || !bytes.Equal(data, compactJournal) {
			t.Fatal("optional compaction changed the raw journal")
		}

		if len(requests) != 4 {
			t.Fatalf("model saw %d requests, want 4", len(requests))
		}
		for i, req := range requests {
			expectedTokens := limits.TotalTokens - uint(i)*limits.OutputTokens
			if req.Task != config.Task || req.Check != config.Check || req.Pins.Limits != limits ||
				req.Pins.TurnsRemaining != limits.Turns-uint(i)-1 || req.Pins.CallsRemaining != limits.Calls-uint(i*2) ||
				req.Pins.TokensRemaining != expectedTokens || req.MaxOutputTokens != limits.OutputTokens || req.Pins.BashRequiresApproval {
				t.Fatalf("request %d changed host pins: %+v", i, req.Pins)
			}
			if i == 0 {
				continue
			}
			latest := req.History[len(req.History)-1]
			if !completeContextExchange(latest) || len(latest.Results) != 2 ||
				latest.Results[0].CallID != contextCallID(i*2-1) || latest.Results[1].CallID != contextCallID(i*2) ||
				req.Pins.LastCheck == nil || req.Pins.LastCheck.CallID != contextCallID(i*2) || req.Pins.LastCheck.ExitCode != contextCheckExit(i*2) {
				t.Fatalf("request %d lost active ordered observations: %+v", i, latest.Results)
			}
			if enabled && i > 1 {
				if req.Compacted == nil || req.Compacted.Exchanges != i-1 || req.Compacted.Calls != (i-1)*2 ||
					req.Compacted.Unsuccessful != (i-1)*2 || len(req.History) != 1 {
					t.Fatalf("request %d folded the wrong exchanges: %+v", i, req.Compacted)
				}
			}
		}
	}
}

func TestContextRejectsOversizePinnedOrActive(t *testing.T) {
	for _, tc := range []struct {
		name string
		req  Request
		hist []Exchange
	}{
		{"pinned policy", Request{Task: strings.Repeat("T", 1000)}, nil},
		{"active result", Request{Task: "Fix retries"}, []Exchange{contextTestExchange(1)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := requestHistory{options: ContextOptions{MaxBytes: 850, Compact: true}, exchanges: tc.hist}
			stats := ContextStats{WindowBytes: h.options.MaxBytes}
			if _, err := h.project(tc.req, &stats); !errors.Is(err, ErrContextWindow) {
				t.Fatalf("oversize pinned request or active exchange was discarded: %v", err)
			}
			if stats.Compactions != 0 || stats.BlockedRequestBytes <= stats.WindowBytes || len(h.exchanges) != len(tc.hist) {
				t.Fatalf("rejected request changed history: %+v, %d exchanges", stats, len(h.exchanges))
			}
		})
	}
}

func TestContextRejectsIncompleteOrMisorderedExchange(t *testing.T) {
	first := contextTestExchange(1)
	later := contextTestExchange(3)
	for _, tc := range []struct {
		name   string
		change func(Exchange) Exchange
	}{
		{"pending result", func(e Exchange) Exchange { e.Results = e.Results[:1]; return e }},
		{"wrong call ID", func(e Exchange) Exchange {
			e.Results[1].CallID = "another-call"
			return e
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := tc.change(cloneHistory([]Exchange{first})[0])
			h := requestHistory{options: ContextOptions{MaxBytes: 3300, Compact: true}, exchanges: []Exchange{bad, later}}
			stats := ContextStats{}
			if _, err := h.project(Request{Task: "Fix retries"}, &stats); err == nil || !strings.Contains(err.Error(), "incomplete exchange") {
				t.Fatalf("projection accepted invalid history: %v", err)
			}
		})
	}
}

func TestContextProjectionIsolatedFromModelMutations(t *testing.T) {
	h := requestHistory{options: ContextOptions{MaxBytes: 3300, Compact: true},
		exchanges: []Exchange{contextTestExchange(1), contextTestExchange(3)}}
	var stats ContextStats
	request, err := h.project(Request{Task: "Fix retries"}, &stats)
	if err != nil || request.Compacted == nil || len(request.History) != 1 {
		t.Fatalf("expected a folded prefix: %+v, %v", request.Compacted, err)
	}
	digest := request.Compacted.Digest
	request.Compacted.Digest = "model-written"
	request.History[0].Turn.Calls[0].Args[0] = '!'
	request.History[0].Results[0].Check.Output = "model-written"
	next, err := h.project(Request{Task: "Fix retries"}, &stats)
	if err != nil || next.Compacted.Digest != digest || !json.Valid(next.History[0].Turn.Calls[0].Args) ||
		next.History[0].Results[0].Check.Output != contextCheckOutput(3) {
		t.Fatalf("model changes escaped its request: %+v, %v", next.Compacted, err)
	}
}

func TestContextCompactionLeavesPendingIntentIntact(t *testing.T) {
	config := Config{Task: "Fix a retry counter", Check: evalCheck, Limits: DefaultLimits(),
		Context: ContextOptions{MaxBytes: 3300, Compact: true}}
	path := filepath.Join(t.TempDir(), "pending.jsonl")
	journal, err := CreateJournal(path, JournalStart{Task: config.Task, Check: config.Check, Limits: config.Limits})
	if err != nil {
		t.Fatal(err)
	}
	runs := 0
	fake := ScriptedRunner(contextTestChecks())
	outcome, runErr := Run(t.Context(), config, ScriptedModel(contextTestTurns()), func(ctx context.Context, args CheckArgs) (CheckResult, error) {
		runs++
		return fake(ctx, args)
	}, func(event Event) error {
		if event.Kind == EventResult && event.Result.CallID == contextCallID(contextChecks) {
			return errors.New("simulated result append failure")
		}
		return journal.Append(event)
	})
	if err := journal.Close(); err != nil || runErr == nil || !strings.Contains(runErr.Error(), "simulated result append failure") ||
		outcome.Context == nil || outcome.Context.Compactions != 1 || runs != contextChecks {
		t.Fatalf("wanted interruption after compaction and before the finish request: %v, %v, %+v, %d runs", runErr, err, outcome.Context, runs)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		view, err := RecoverJournal(path)
		if err != nil || view.Status != "uncertain" || view.Pending == nil || view.Pending.CallID != contextCallID(contextChecks) {
			t.Fatalf("pending intent lost: %+v, %v", view, err)
		}
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) || runs != contextChecks {
		t.Fatalf("recovery changed history or replayed an effect: %v", err)
	}
}

func TestContextCompactionDoesNotGrantBashApproval(t *testing.T) {
	f := evalContextFixtures()[0]
	w, err := openEvalWorkspace(t.Context(), t.TempDir(), f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := w.Close(); err != nil {
			t.Error(err)
		}
	})
	config := Config{Task: f.task, Check: evalCheck, Limits: DefaultLimits(),
		Fixture: &FixtureExecution{Workspace: w, Verification: f.verification()},
		Context: ContextOptions{MaxBytes: evalContextBytes, Compact: true}}
	script := newEvalContextModel(f, config.Limits)
	model := modelFunc(func(ctx context.Context, req Request) (Turn, error) {
		turn, err := script.Next(ctx, req)
		if err == nil && len(turn.Calls) == 0 {
			turn.Calls = []Call{{ID: "unapproved", Name: ToolBash, Args: json.RawMessage(`{"command":"printf 'test' > unapproved.txt"}`)}}
		}
		return turn, err
	})
	var intents int
	outcome, err := Run(t.Context(), config, model, nil, func(event Event) error {
		if event.Kind == EventIntent {
			intents++
		}
		return nil
	})
	if !errors.Is(err, ErrDenied) || outcome.Context == nil || outcome.Context.Compactions != 2 || intents != contextChecks {
		t.Fatalf("Bash approval boundary changed after compaction: %v, %+v, %d intents", err, outcome.Context, intents)
	}
	if _, err := os.Stat(filepath.Join(w.dir, "unapproved.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unapproved call wrote a file: %v", err)
	}
}

func contextTestExchange(first int) Exchange {
	e := Exchange{Turn: Turn{Text: "Record two verification steps."}}
	for i := first; i < first+2; i++ {
		id := contextCallID(i)
		e.Turn.Calls = append(e.Turn.Calls, Call{ID: id, Name: ToolCheck, Args: json.RawMessage(`{"name":"fixture-check"}`)})
		e.Results = append(e.Results, Result{CallID: id, Check: &CheckResult{ExitCode: contextCheckExit(i), Output: contextCheckOutput(i)}})
	}
	return e
}

func contextTestTurns() []Turn {
	var turns []Turn
	for i := 1; i <= contextChecks; i += 2 {
		turns = append(turns, contextTestExchange(i).Turn)
	}
	return append(turns, Turn{Text: "Finished."})
}

func contextTestChecks() []CheckResult {
	var checks []CheckResult
	for i := 1; i <= contextChecks; i++ {
		checks = append(checks, CheckResult{ExitCode: contextCheckExit(i), Output: contextCheckOutput(i)})
	}
	return checks
}
