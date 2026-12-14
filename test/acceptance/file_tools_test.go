package acceptance

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/owenHochwald/orein/internal/harness"
	"github.com/owenHochwald/orein/test/fixture"
)

func TestFileToolComparisonRejectsAmbiguity(t *testing.T) {
	bin, repo := buildCLI(t), fixture.NewRepo(t)
	out, err := repo.Command(bin, "eval", "--variant", "tools", "--fixture", "ambiguous-edit").CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte(`"passed":6`)) || !bytes.Contains(out, []byte(`"ambiguous_attempts":1`)) {
		t.Fatalf("expected both tool variants to refuse the ambiguous edit: %v, %.1800s", err, out)
	}
}

func TestFileToolComparisonMatchesDiffAndDetectsStaleEdits(t *testing.T) {
	bin, repo := buildCLI(t), fixture.NewRepo(t)
	out, err := repo.Command(bin, "eval", "--variant", "tools", "--fixture", "multi-file-flags", "--seed", "7").CombinedOutput()
	var report harness.EvalReport
	if err != nil || json.Unmarshal(out, &report) != nil || report.Passed != 6 || len(report.Pairs) != 3 {
		t.Fatalf("expected six scored trials in three pairs: %v, %.2000s", err, out)
	}
	for _, pair := range report.Pairs {
		if pair.Bash == 0 || pair.Precise == 0 || pair.Divergence == nil {
			t.Fatalf("missing paired trace evidence: %+v", pair)
		}
		bash, precise := report.Trials[pair.Bash-1], report.Trials[pair.Precise-1]
		if bash.Base != precise.Base || bash.Task != precise.Task || bash.CheckDigest != precise.CheckDigest ||
			len(bash.Changes) != 2 || !reflect.DeepEqual(bash.Changes, precise.Changes) {
			t.Fatal("paired tool surfaces did not grade the same two-file edit")
		}
		if bash.Metrics.StaleAttempts != 1 || precise.Metrics.StaleAttempts != 1 ||
			bash.Metrics.BashApprovals != 5 || precise.Metrics.BashApprovals != 0 ||
			precise.Metrics.Reads != 2 || precise.Metrics.Edits != 3 || bash.Metrics.ToolResultBytes == 0 || precise.Metrics.ToolResultBytes == 0 {
			t.Fatalf("unexpected comparison evidence: bash=%+v, precise=%+v", bash.Metrics, precise.Metrics)
		}
	}
}

func TestScriptedFileToolsLeaveAnInspectableCandidate(t *testing.T) {
	bin, repo := buildCLI(t), fixture.NewRepo(t)
	area := t.TempDir()
	script := filepath.Join(area, "edit.json")
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte("original\n")))
	program := fmt.Sprintf(`{"task":"Edit the synthetic counter","check":"verify","turns":[
		{"calls":[{"id":"read","name":"read","args":{"path":"counter.txt","start":1,"lines":1}}]},
		{"calls":[{"id":"edit","name":"edit","args":{"path":"counter.txt","sha256":%q,"old":"original","new":"changed"}}]},
		{"text":"Candidate ready"}]}`, hash)
	if err := os.WriteFile(script, []byte(program), 0o600); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(area, "file-tools.jsonl")
	args := []string{"run", "--script", script, "--trusted-fixture", repo.Dir, "--candidate",
		"--journal", journal, "--check", `test "$(cat counter.txt)" = changed`}
	out, err := repo.Command(bin, append(args, "--file-tools")...).CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte(`"output":"1\toriginal\n"`)) || !bytes.Contains(out, []byte(`"call_id":"edit","file":{"sha256"`)) {
		t.Fatalf("expected numbered read and recorded edit: %v, %.3000s", err, out)
	}
	view := inspectCandidate(t, bin, repo, journal)
	patch, err := repo.Command(bin, "inspect", "--patch", journal).CombinedOutput()
	if !view.Verified || err != nil || !bytes.Contains(patch, []byte("-original\n+changed\n")) {
		t.Fatalf("expected a verified, inspectable candidate: %+v, %v, %s", view, err, patch)
	}
	if repo.Git(t, "status", "--porcelain") != "" {
		t.Fatal("file tools changed the source checkout before explicit apply")
	}
	args[7] = filepath.Join(area, "denied.jsonl")
	out, err = repo.Command(bin, args...).CombinedOutput()
	if exitCode(err) != 1 || !bytes.Contains(out, []byte("unknown tool for call")) || bytes.Contains(out, []byte(`"kind":"intent"`)) {
		t.Fatalf("file tools worked without opt-in: %v, %.1800s", err, out)
	}
	out, err = repo.Command(bin, "run", "--openai", "--task", "fixture", "--trusted-fixture", repo.Dir, "--candidate", "--file-tools").CombinedOutput()
	if exitCode(err) != 2 || !bytes.Contains(out, []byte("unsupported arguments")) {
		t.Fatalf("provider run accepted the scripted opt-in: %v, %.1800s", err, out)
	}
	out, err = repo.Command(bin, "run", "--script", "../fixtures/proposed-bash.json", "--trusted-fixture", repo.Dir,
		"--candidate", "--file-tools", "--journal", filepath.Join(area, "bash.jsonl")).CombinedOutput()
	if exitCode(err) != 1 || !bytes.Contains(out, []byte("action denied")) || bytes.Contains(out, []byte(`"kind":"intent"`)) {
		t.Fatalf("file tools widened Bash approval: %v, %.1800s", err, out)
	}
}
