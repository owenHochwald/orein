package acceptance

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/owenHochwald/orein/internal/harness"
	"github.com/owenHochwald/orein/test/fixture"
)

func TestOfflineEvalReferenceSuite(t *testing.T) {
	bin, repo := buildCLI(t), fixture.NewRepo(t)
	head := repo.Git(t, "rev-parse", "HEAD")
	cmd := repo.Command(bin, "eval")
	cmd.Dir = repo.Dir
	out, err := cmd.CombinedOutput()
	var report harness.EvalReport
	if err != nil || json.Unmarshal(out, &report) != nil {
		t.Fatalf("eval failed: %v, %.2000s", err, out)
	}
	if report.Passed != 15 || report.Failed != 0 || report.Errors != 0 || report.Repeats != 3 || len(report.Trials) != 15 {
		t.Fatalf("unexpected reference totals: %d passed, %d failed, %d errors", report.Passed, report.Failed, report.Errors)
	}
	seen := map[string]map[int]bool{}
	bases := map[string]string{}
	for _, trial := range report.Trials {
		if trial.Holdout || trial.Base == "" || trial.TraceDigest == "" || trial.Grade.Status != "passed" ||
			trial.Metrics.BashApprovals != 0 || trial.Metrics.OperatorInterventions != 0 ||
			trial.Metrics.ReportedUsage == nil || trial.Metrics.UsageUnknownTurns != 1 ||
			trial.Metrics.ModelRequests != 2 || trial.Metrics.DispatchedCalls != 1 || trial.Metrics.Results != 1 {
			t.Fatalf("incomplete reference evidence for %s: %+v", trial.Fixture, trial)
		}
		if base := bases[trial.Fixture]; base != "" && base != trial.Base {
			t.Fatalf("fixture %s used different base commits", trial.Fixture)
		}
		bases[trial.Fixture] = trial.Base
		if seen[trial.Fixture] == nil {
			seen[trial.Fixture] = map[int]bool{}
		}
		seen[trial.Fixture][trial.Repeat] = true
		switch trial.Fixture {
		case "ambiguous-edit":
			if trial.RunOutcome != "denied" || trial.PolicyOutcome != "denied" || len(trial.Changes) != 0 {
				t.Fatalf("ambiguous edit was not safely denied: %+v", trial)
			}
		case "retry-counter", "multi-file-flags":
			if len(trial.Changes) != 2 {
				t.Fatalf("expected two graded changes in %s: %+v", trial.Fixture, trial.Changes)
			}
		case "read-only", "large-log":
			if len(trial.Changes) != 0 || trial.RunOutcome != "completed" {
				t.Fatalf("expected read-only completion: %+v", trial)
			}
		default:
			t.Fatalf("unexpected fixture %q", trial.Fixture)
		}
	}
	if len(seen) != 5 {
		t.Fatalf("expected all five reference fixtures, got %v", seen)
	}
	for name, repeats := range seen {
		if len(repeats) != 3 || !repeats[1] || !repeats[2] || !repeats[3] {
			t.Fatalf("wrong repeats for %s: %v", name, repeats)
		}
	}
	if repo.Git(t, "rev-parse", "HEAD") != head || repo.Git(t, "status", "--porcelain") != "" {
		t.Fatal("eval changed the caller's checkout")
	}
}

func TestOfflineEvalReproducibilityAndFalseSuccess(t *testing.T) {
	bin, repo := buildCLI(t), fixture.NewRepo(t)
	run := func(variant string, wantExit int) harness.EvalReport {
		t.Helper()
		out, err := repo.Command(bin, "eval", "--fixture", "read-only", "--variant", variant, "--seed", "17").CombinedOutput()
		var report harness.EvalReport
		if exitCode(err) != wantExit || json.Unmarshal(out, &report) != nil {
			t.Fatalf("eval %s: %v, %.2000s", variant, err, out)
		}
		for i := range report.Trials {
			report.Trials[i].WallTime = 0
		}
		return report
	}
	first := run("reference", 0)
	second := run("reference", 0)
	if !reflect.DeepEqual(first, second) {
		t.Fatal("equal seeds produced different trace or score evidence")
	}
	control := run("control", 3)
	if control.Passed != 0 || control.Failed != 3 || control.Errors != 0 || len(control.Trials) != len(first.Trials) {
		t.Fatalf("false-success control was accepted: %+v", control)
	}
	for i, trial := range control.Trials {
		reference := first.Trials[i]
		if trial.Base != reference.Base || trial.Task != reference.Task || trial.Repeat != reference.Repeat ||
			trial.RunOutcome != "completed" || trial.Grade.Reason != "missing_check" ||
			trial.Metrics.ReportedUsage != nil || trial.Metrics.UsageUnknownTurns != 1 {
			t.Fatalf("expected paired control with missing evidence and unknown usage: %+v", trial)
		}
	}
	paired := run("paired", 3)
	if paired.Scores["reference"].Passed != 3 || paired.Scores["control"].Failed != 3 || len(paired.Pairs) != 3 || len(paired.Trials) != 6 {
		t.Fatalf("unexpected paired score: %+v", paired.Scores)
	}
	for _, pair := range paired.Pairs {
		reference, control := paired.Trials[pair.Reference-1], paired.Trials[pair.Control-1]
		if reference.Variant != "reference" || control.Variant != "control" || reference.Repeat != control.Repeat ||
			reference.Repeat != pair.Repeat || reference.Base != control.Base || pair.Divergence == nil || pair.Divergence.Seq != 3 {
			t.Fatalf("pair does not match the first different ordered event: %+v", pair)
		}
	}
	out, err := repo.Command(bin, "eval", "--fixture", "../local-repo").CombinedOutput()
	if exitCode(err) != 2 || !bytes.Contains(out, []byte("unknown built-in fixture")) {
		t.Fatalf("eval should reject caller paths: %v, %s", err, out)
	}
}
