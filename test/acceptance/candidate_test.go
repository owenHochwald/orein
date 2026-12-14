package acceptance

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owenHochwald/orein/test/fixture"
)

type candidateView struct {
	Digest       string
	Verified     bool
	Verification struct {
		Digest string
		Error  string
		Result struct {
			ExitCode int `json:"exit_code"`
			Output   string
		}
	}
}

func runCandidate(t *testing.T, bin string, repo fixture.Repo, command string, wantExit int) (string, []byte) {
	t.Helper()
	journal := filepath.Join(t.TempDir(), "run.jsonl")
	out, err := repo.Command(bin, "run", "--script", "../fixtures/failed-check.json", "--trusted-fixture", repo.Dir,
		"--check", command, "--journal", journal, "--candidate").CombinedOutput()
	if exitCode(err) != wantExit {
		t.Fatalf("candidate run want exit %d, got %v, %s", wantExit, err, out)
	}
	return journal, out
}

func inspectCandidate(t *testing.T, bin string, repo fixture.Repo, journal string) candidateView {
	t.Helper()
	out, err := repo.Command(bin, "inspect", journal).CombinedOutput()
	var view candidateView
	if err != nil || json.Unmarshal(out, &view) != nil || view.Digest == "" {
		t.Fatalf("expected inspectable candidate: %v, %s", err, out)
	}
	return view
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

func TestVerifiedCandidateLeavesSourceUnchanged(t *testing.T) {
	bin := buildCLI(t)
	repo, check := fixture.NewRetryRepo(t)
	before := repo.Git(t, "rev-parse", "HEAD")
	objects := repo.Git(t, "count-objects", "-v")
	indexPath := filepath.Join(repo.Dir, ".git", "index")
	index, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	journal, trace := runCandidate(t, bin, repo, check, 0)
	view := inspectCandidate(t, bin, repo, journal)
	patch, err := repo.Command(bin, "inspect", "--patch", journal).CombinedOutput()
	if err != nil || !bytes.Contains(patch, []byte("+			return attempts - 1")) ||
		!bytes.Contains(patch, []byte("+++ b/retry_test.go")) {
		t.Fatalf("expected patch containing the retry fix and its new test: %v, %s", err, patch)
	}
	var session fixtureEvent
	first := bytes.SplitN(trace, []byte("\n"), 2)[0]
	if err := json.Unmarshal(first, &session); err != nil || session.Session.Directory == "" {
		t.Fatalf("missing initial worktree: %v, %s", err, first)
	}
	if !view.Verified || view.Verification.Digest != view.Digest || view.Digest != fmt.Sprintf("%x", sha256.Sum256(patch)) ||
		!strings.Contains(view.Verification.Result.Output, "verified in ") || strings.Contains(view.Verification.Result.Output, session.Session.Directory) ||
		!strings.Contains(view.Verification.Result.Output, "common Git directory .git\n") ||
		view.Verification.Result.ExitCode != 0 {
		t.Fatalf("verification is not bound to the patch in a fresh worktree: %+v", view)
	}
	if out, err := repo.Command(bin, "apply", "--repo", repo.Dir, journal).CombinedOutput(); exitCode(err) != 2 {
		t.Fatalf("apply without digest must be denied: %v, %s", err, out)
	}
	if after, err := os.ReadFile(indexPath); err != nil || !bytes.Equal(index, after) || repo.Git(t, "count-objects", "-v") != objects {
		t.Fatalf("candidate run wrote the source index or object database: %v", err)
	}
	if repo.Git(t, "status", "--porcelain") != "" || repo.Git(t, "rev-parse", "HEAD") != before {
		t.Fatal("source changed before explicit application")
	}
	if out, err := repo.Command(bin, "apply", "--repo", repo.Dir, "--digest", view.Digest, journal).CombinedOutput(); err != nil {
		t.Fatalf("explicit apply failed: %v, %s", err, out)
	}
	data, err := os.ReadFile(filepath.Join(repo.Dir, "retry.go"))
	if err != nil || !bytes.Contains(data, []byte("return attempts - 1")) {
		t.Fatalf("retry fix missing: %v, %s", err, data)
	}
	if status := repo.Git(t, "status", "--porcelain"); status != " M retry.go\n?? retry_test.go" {
		t.Fatalf("apply should leave only the unstaged candidate changes: %q", status)
	}
	if repo.Git(t, "rev-parse", "HEAD") != before {
		t.Fatal("apply changed HEAD")
	}
}

func TestCandidateApplyRejectsUnsafeDestination(t *testing.T) {
	bin := buildCLI(t)
	for _, tc := range []struct {
		name string
		why  string
	}{
		{"wrong digest", "approve the exact candidate digest"},
		{"different repository", "destination differs"},
		{"stale base", "stale base"},
		{"dirty checkout", "dirty checkout"},
		{"ignored conflicting file", "git apply --check"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := fixture.NewRepo(t)
			journal, _ := runCandidate(t, bin, repo, fixture.CandidateCheck, 0)
			digest := inspectCandidate(t, bin, repo, journal).Digest
			destination := repo
			var notes string
			switch tc.name {
			case "wrong digest":
				digest = strings.Repeat("0", 64)
			case "different repository":
				destination = fixture.NewRepo(t)
			case "stale base":
				repo.Git(t, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-qm", "Advance the fixture")
			case "dirty checkout":
				notes = "existing local changes"
				if err := os.WriteFile(filepath.Join(repo.Dir, "notes.txt"), []byte(notes), 0o600); err != nil {
					t.Fatal(err)
				}
			case "ignored conflicting file":
				notes = "existing ignored file"
				if err := os.WriteFile(filepath.Join(repo.Dir, ".git", "info", "exclude"), []byte("notes.txt\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(repo.Dir, "notes.txt"), []byte(notes), 0o600); err != nil {
					t.Fatal(err)
				}
				if status := repo.Git(t, "status", "--porcelain"); status != "" {
					t.Fatalf("conflict fixture must pass the dirty status gate: %q", status)
				}
			}
			out, err := repo.Command(bin, "apply", "--repo", destination.Dir, "--digest", digest, journal).CombinedOutput()
			if exitCode(err) != 1 || !bytes.Contains(out, []byte(tc.why)) {
				t.Fatalf("expected %s, got %v, %s", tc.why, err, out)
			}
			for _, checkout := range []fixture.Repo{repo, destination} {
				data, err := os.ReadFile(filepath.Join(checkout.Dir, "counter.txt"))
				if err != nil || string(data) != "original\n" {
					t.Fatalf("rejected apply changed %s: %q, %v", checkout.Dir, data, err)
				}
			}
			data, err := os.ReadFile(filepath.Join(repo.Dir, "notes.txt"))
			if (notes == "" && !errors.Is(err, os.ErrNotExist)) || (notes != "" && (err != nil || string(data) != notes)) {
				t.Fatalf("rejected apply changed notes.txt: %q, %v", data, err)
			}
		})
	}
}

func TestCandidateVerificationFailurePreventsApply(t *testing.T) {
	bin := buildCLI(t)
	for _, tc := range []struct {
		name      string
		command   string
		exit      int
		checkExit int
		reason    string
	}{
		{"fresh check failure", `if test "$(cat counter.txt)" = original; then printf 'changed\n' > counter.txt; else exit 9; fi`, 3, 9, ""},
		{"verification edit", "printf x >> counter.txt", 1, 0, "does not match the candidate digest"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := fixture.NewRepo(t)
			journal, _ := runCandidate(t, bin, repo, tc.command, tc.exit)
			view := inspectCandidate(t, bin, repo, journal)
			if view.Verified || view.Verification.Result.ExitCode != tc.checkExit || !strings.Contains(view.Verification.Error, tc.reason) {
				t.Fatalf("expected unsuccessful verification: %+v", view)
			}
			out, err := repo.Command(bin, "apply", "--repo", repo.Dir, "--digest", view.Digest, journal).CombinedOutput()
			if exitCode(err) != 1 || !bytes.Contains(out, []byte("no completed successful verification")) {
				t.Fatalf("unverified candidate was not denied: %v, %s", err, out)
			}
			if status := repo.Git(t, "status", "--porcelain"); status != "" {
				t.Fatalf("source changed: %s", status)
			}
		})
	}
}
