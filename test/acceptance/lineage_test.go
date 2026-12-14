package acceptance

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/owenHochwald/orein/internal/harness"
	"github.com/owenHochwald/orein/test/fixture"
)

func TestLineageRequiresAnExplicitCheckpoint(t *testing.T) {
	bin, repo := buildCLI(t), fixture.NewRepo(t)
	dir := t.TempDir()
	parent := filepath.Join(dir, "parent.jsonl")
	out, err := repo.Command(bin, "run", "--script", "../fixtures/failed-check.json", "--trusted-fixture", repo.Dir,
		"--check", fixture.CandidateCheck, "--candidate", "--journal", parent).CombinedOutput()
	if exitCode(err) != 0 {
		t.Fatalf("parent fixture: %v, %s", err, out)
	}
	parentView := inspectCandidate(t, bin, repo, parent)
	if !parentView.Verified || parentView.Digest == "" {
		t.Fatal("the parent fixture must have a verified candidate")
	}
	out, err = repo.Command(bin, "run", "--script", "../fixtures/failed-check.json", "--trusted-fixture", repo.Dir,
		"--check", "false", "--parent-journal", parent, "--journal", filepath.Join(dir, "child.jsonl")).CombinedOutput()
	if exitCode(err) != 2 || !bytes.Contains(out, []byte("explicit checkpoint")) {
		t.Fatalf("expected an explicit checkpoint diagnostic: %v, %s", err, out)
	}
	before, err := os.ReadFile(parent)
	if err != nil {
		t.Fatal(err)
	}
	old := repo.Git(t, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(repo.Dir, "counter.txt"), []byte("new checkpoint\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo.Git(t, "add", "counter.txt")
	repo.Git(t, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "Explicit new checkpoint")
	checkpoint := repo.Git(t, "rev-parse", "HEAD")
	child := filepath.Join(dir, "child.jsonl")
	args := []string{"run", "--script", "../fixtures/failed-check.json", "--trusted-fixture", repo.Dir,
		"--check", "cat counter.txt", "--parent-journal", parent, "--journal", child, "--checkpoint"}
	out, err = repo.Command(bin, append(args, old)...).CombinedOutput()
	if exitCode(err) != 1 || !bytes.Contains(out, []byte("match the clean source HEAD")) {
		t.Fatalf("old checkpoint was accepted: %v, %s", err, out)
	}
	out, err = repo.Command(bin, append(args, checkpoint)...).CombinedOutput()
	if exitCode(err) != 2 || !bytes.Contains(out, []byte(`"output":"new checkpoint\n"`)) {
		t.Fatalf("child did not use the explicit checkpoint: %v, %s", err, out)
	}
	out, err = repo.Command(bin, "inspect", child).CombinedOutput()
	var view harness.Inspection
	if err != nil || json.Unmarshal(out, &view) != nil || view.Lineage == nil || view.Base != checkpoint ||
		view.Lineage.ParentBase != old || view.Lineage.Checkpoint != checkpoint ||
		view.Lineage.ParentSHA256 != fmt.Sprintf("%x", sha256.Sum256(before)) || view.Verified {
		t.Fatalf("child inspection lost lineage or inherited verification: %v, %s", err, out)
	}
	out, err = repo.Command(bin, "apply", "--repo", repo.Dir, "--digest", parentView.Digest, child).CombinedOutput()
	if exitCode(err) != 1 || !bytes.Contains(out, []byte("journal has no candidate")) {
		t.Fatalf("parent candidate authorized child application: %v, %s", err, out)
	}
	if after, err := os.ReadFile(parent); err != nil || !bytes.Equal(before, after) || repo.Git(t, "status", "--porcelain") != "" {
		t.Fatalf("lineage rewrote the parent or source: %v", err)
	}
}
