package acceptance

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/owenHochwald/orein/internal/harness"
	"github.com/owenHochwald/orein/test/fixture"
)

func TestTinyContextComparison(t *testing.T) {
	bin, repo := buildCLI(t), fixture.NewRepo(t)
	out, err := repo.Command(bin, "eval", "--variant", "context", "--seed", "8").CombinedOutput()
	var report harness.EvalReport
	if exitCode(err) != 3 || json.Unmarshal(out, &report) != nil || report.Passed != 6 || report.Failed != 6 ||
		report.Errors != 0 || report.Seed != 8 || len(report.Pairs) != 6 || len(report.Trials) != 12 {
		t.Fatalf("expected paired context runs with two compactions and a full-history limit: %v, %.1500s", err, out)
	}
	for _, pair := range report.Pairs {
		if pair.Full < 1 || pair.Compacted < 1 || pair.Full > len(report.Trials) || pair.Compacted > len(report.Trials) || pair.Divergence == nil {
			t.Fatalf("missing pair evidence: %+v", pair)
		}
		full, compact := report.Trials[pair.Full-1], report.Trials[pair.Compacted-1]
		if full.Base != compact.Base || full.Task != compact.Task || full.CheckDigest != compact.CheckDigest ||
			full.RunOutcome != "context_limit" || compact.RunOutcome != "completed" ||
			full.Context == nil || compact.Context == nil || full.Context.WindowBytes != compact.Context.WindowBytes ||
			full.Context.BlockedRequestBytes <= full.Context.WindowBytes ||
			compact.Context.Compactions != 2 || compact.Context.FoldedExchanges != 2 ||
			compact.Context.PeakRequestBytes > compact.Context.WindowBytes || len(full.Changes) != 0 || len(compact.Changes) != 2 ||
			full.Metrics.Results != 4 || compact.Metrics.Results != 6 {
			t.Fatalf("unequal paired settings or wrong pressure result for %s #%d: %+v, %+v", pair.Fixture, pair.Repeat, full.Context, compact.Context)
		}
		if len(full.Trace) < 2 || len(full.Trace) >= len(compact.Trace) ||
			!reflect.DeepEqual(full.Trace[:len(full.Trace)-1], compact.Trace[:len(full.Trace)-1]) {
			t.Fatalf("shared journal history differs before the full-context stop for %s #%d", pair.Fixture, pair.Repeat)
		}
	}
	if repo.Git(t, "status", "--porcelain") != "" {
		t.Fatal("context eval changed the caller's checkout")
	}
	out, err = repo.Command(bin, "run", "--openai", "--task", "fixture", "--trusted-fixture", repo.Dir,
		"--context-bytes", "4400", "--compact").CombinedOutput()
	if exitCode(err) != 2 || !bytes.Contains(out, []byte("unsupported arguments")) {
		t.Fatalf("provider run accepted the scripted context flag: %v, %.1500s", err, out)
	}
}
