package harness

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestEvalRejectsUnpermittedFiles(t *testing.T) {
	f := evalFixtureNamed(t, "read-only")
	for _, tc := range []struct {
		name, want string
		change     func(string) error
	}{
		{"extra path", "unexpected path", func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "ignored.tmp"), []byte("extra"), 0o600)
		}},
		{"changed read-only file", "outside the permitted diff", func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "workers.txt"), []byte("workers=4\n"), 0o600)
		}},
		{"symlink", "regular file", func(dir string) error {
			path := filepath.Join(dir, "workers.txt")
			if err := os.Remove(path); err != nil {
				return err
			}
			return os.Symlink("missing", path)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "workers.txt"), []byte(f.base["workers.txt"]), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := tc.change(dir); err != nil {
				t.Fatal(err)
			}
			if _, _, err := readEvalFiles(dir, f); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want rejection mentioning %q", err, tc.want)
			}
		})
	}
}

func TestEvalRequiresCorrectObservation(t *testing.T) {
	f := evalFixtureNamed(t, "read-only")
	for _, tc := range []struct {
		name, want string
		checks     []CheckResult
	}{
		{"correct", "oracle_passed", []CheckResult{{Output: "workers=3\n"}}},
		{"missing", "missing_check", nil},
		{"wrong result with zero exit", "wrong_observation", []CheckResult{{Output: "workers=4\n"}}},
		{"truncated", "wrong_observation", []CheckResult{{Output: "workers=3\n", OutputTruncated: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grade := gradeEval(t.Context(), "", "", f, f.base, evalEvidence{checks: tc.checks}, "completed")
			if grade.Reason != tc.want || (grade.Status == "passed") != (tc.want == "oracle_passed") {
				t.Fatalf("grade %+v, want %q", grade, tc.want)
			}
		})
	}
}

func TestEvalRequiresKnownGrader(t *testing.T) {
	f := evalFixtureNamed(t, "read-only")
	f.grade = "unknown"
	grade := gradeEval(t.Context(), "", "", f, f.base, evalEvidence{checks: []CheckResult{{}}}, "completed")
	if grade.Status != "error" || grade.Reason != "grader_config" {
		t.Fatalf("a fixture without an oracle must fail closed: %+v", grade)
	}
}

func TestEvalValidatesTraceEvidence(t *testing.T) {
	f := evalFixtureNamed(t, "ambiguous-edit")
	root := t.TempDir()
	w, err := openEvalWorkspace(t.Context(), root, f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := w.Close(); err != nil {
			t.Error(err)
		}
	})
	limits := DefaultLimits()
	events, requests, _, runErr, recordErr := runEvalModel(t.Context(), root, w, f, "reference", limits)
	if !errors.Is(runErr, ErrDenied) || recordErr != nil || requests != 2 {
		t.Fatalf("unexpected fixture run: %v, %v, %d requests", runErr, recordErr, requests)
	}
	evidence, err := inspectEvalTrace(events, w, f, "reference", limits, runErr)
	if err != nil || evidence.policy != "denied" || evidence.metrics.DispatchedCalls != 1 ||
		evidence.metrics.Results != 1 || evidence.metrics.ReportedUsage == nil || evidence.metrics.UsageUnknownTurns != 1 {
		t.Fatalf("unexpected validated evidence: %+v, %v", evidence, err)
	}
	for _, tc := range []struct {
		name string
		edit func([]Event) []Event
	}{
		{"missing terminal record", func(events []Event) []Event { return events[:len(events)-1] }},
		{"missing check result", func(events []Event) []Event {
			return slices.DeleteFunc(events, func(event Event) bool { return event.Kind == EventResult })
		}},
		{"wrong call pairing", func(events []Event) []Event {
			for i, event := range events {
				if event.Kind == EventResult {
					result := *event.Result
					result.CallID = "other-call"
					events[i].Result = &result
				}
			}
			return events
		}},
		{"wrong fixture base", func(events []Event) []Event {
			session := *events[1].Session
			session.Base = "wrong-base"
			events[1].Session = &session
			return events
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := inspectEvalTrace(tc.edit(slices.Clone(events)), w, f, "reference", limits, runErr); err == nil {
				t.Fatal("graded invalid evidence")
			}
		})
	}
}

func TestEvalGoOracleRejectsFalseSuccess(t *testing.T) {
	f := evalFixtureNamed(t, "retry-counter")
	root := t.TempDir()
	for _, tc := range []struct {
		name, want string
		edit       func(map[string]string)
	}{
		{"right implementation", "oracle_passed", func(map[string]string) {}},
		{"wrong computation", "wrong_result", func(files map[string]string) { files["retry.go"] = f.base["retry.go"] }},
		{"missing regression", "missing_regression", func(files map[string]string) { delete(files, "retry_test.go") }},
		{"vacuous regression", "regression_not_red", func(files map[string]string) {
			files["retry_test.go"] = "package retry\nimport \"testing\"\nfunc TestRetryRegression(t *testing.T) {}\n"
		}},
		{"a log line in place of the second case", "regression_not_red", func(files map[string]string) {
			files["retry_test.go"] = `package retry
import "testing"
func TestRetryRegression(t *testing.T) {
	t.Log("retry regression for 2: add this case")
	t.Run("failures_0", func(t *testing.T) {
		if got := Retries(func() bool { return true }); got != 0 {
			t.Errorf("retry regression for 0: got %d", got)
		}
	})
}
`
		}},
		{"broken regression", "regression_not_red", func(files map[string]string) {
			files["retry_test.go"] = "package retry\nimport \"testing\"\nfunc TestRetryRegression(t *testing.T) { undefined() }\n"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := maps.Clone(f.edits)
			tc.edit(files)
			evidence := evalEvidence{checks: []CheckResult{{ExitCode: 0}}}
			grade := gradeEval(t.Context(), root, t.TempDir(), f, files, evidence, "completed")
			if grade.Reason != tc.want || (grade.Status == "passed") != (tc.want == "oracle_passed") {
				t.Fatalf("grade %+v, want %q", grade, tc.want)
			}
		})
	}
}

func TestEvalPlanReservesHoldouts(t *testing.T) {
	options := EvalOptions{Variant: "reference", Seed: 14}
	first, err := planEval(options)
	if err != nil || len(first) != 15 {
		t.Fatalf("default plan: %+v, %v", first, err)
	}
	options.Variant = "control"
	second, err := planEval(options)
	if err != nil || len(second) != len(first) {
		t.Fatalf("control plan: %+v, %v", second, err)
	}
	for i, item := range first {
		if item.fixture.holdout || item.fixture.name != second[i].fixture.name || item.repeat != second[i].repeat {
			t.Fatalf("unexpected variant order or holdout at %d", i)
		}
	}
	options.Fixture = "holdout-retry-limit"
	held, err := planEval(options)
	if err != nil || len(held) != 3 || !held[0].fixture.holdout {
		t.Fatalf("holdout selection: %+v, %v", held, err)
	}
}

func TestEvalPairedShuffleAndDivergence(t *testing.T) {
	options := EvalOptions{Fixture: "read-only", Variant: "paired", Seed: 17}
	plan, err := planEval(options)
	if err != nil || len(plan) != 6 {
		t.Fatalf("paired plan: %+v, %v", plan, err)
	}
	var trials []EvalTrial
	for _, item := range plan {
		trace := []evalTraceEvent{{Seq: 1, Kind: EventStart}}
		if item.variant == "reference" {
			trace = append(trace, evalTraceEvent{Seq: 2, Kind: EventTurn})
		}
		trials = append(trials, EvalTrial{Fixture: item.fixture.name, Repeat: item.repeat, Variant: item.variant, Trace: trace})
	}
	pairs := pairEvalTrials(trials)
	if len(pairs) != 3 {
		t.Fatalf("expected three pairs, got %+v", pairs)
	}
	for i, pair := range pairs {
		if pair.Repeat != i+1 || pair.Divergence == nil || pair.Divergence.Seq != 2 || pair.Divergence.Control != nil ||
			pair.Divergence.Reference.Kind != EventTurn {
			t.Fatalf("expected the first missing control record, got %+v", pair)
		}
	}
	var referenceFirst, controlFirst bool
	for seed := range uint64(8) {
		options.Seed = seed
		shuffled, err := planEval(options)
		if err != nil {
			t.Fatal(err)
		}
		referenceFirst = referenceFirst || shuffled[0].variant == "reference"
		controlFirst = controlFirst || shuffled[0].variant == "control"
	}
	if !referenceFirst || !controlFirst {
		t.Fatal("changing the seed never changed which variant ran first")
	}
}

func evalFixtureNamed(t *testing.T, name string) evalFixture {
	t.Helper()
	for _, f := range evalFixtures() {
		if f.name == name {
			return f
		}
	}
	t.Fatalf("missing fixture %q", name)
	return evalFixture{}
}
