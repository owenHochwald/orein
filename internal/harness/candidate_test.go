package harness

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/owenHochwald/orein/test/fixture"
)

func TestCandidatePathValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode string
		path string
	}{
		{"outside worktree", "100644", "../outside.txt"},
		{"absolute", "100644", "/outside.txt"},
		{"Git metadata", "100644", "folder/.Git/config"},
		{"symlink", "120000", "local-link"},
		{"submodule", "160000", "nested"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := ":000000 " + tc.mode + " 0000000 2222222 A\x00" + tc.path + "\x00"
			if err := validateCandidatePaths(raw); err == nil {
				t.Fatalf("unsafe candidate path accepted: %s", tc.path)
			}
		})
	}
	if err := validateCandidatePaths(":000000 100644 0000000 2222222 A\x00nested/regular.txt\x00"); err != nil {
		t.Fatal(err)
	}
}

func TestCandidateSnapshotRejectsNewSymlink(t *testing.T) {
	repo := fixture.NewRepo(t)
	w := testCandidateWorkspace(t, repo)
	if err := os.Symlink("counter.txt", filepath.Join(w.dir, "counter-link")); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshotCandidate(context.Background(), w); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("snapshot accepted a symlink: %v", err)
	}
}

func TestCandidateVerificationRejectsChangedFileMode(t *testing.T) {
	repo := fixture.NewRepo(t)
	w := testCandidateWorkspace(t, repo)
	if err := os.WriteFile(filepath.Join(w.dir, "counter.txt"), []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check := `if test -n "$(find counter.txt -perm 600)"; then chmod 644 counter.txt; else chmod 600 counter.txt; fi`
	var verification *CandidateVerification
	code, err := CompleteCandidate(context.Background(), w, check, 5*time.Second, 2, func(event Event) error {
		if event.Kind == EventVerification {
			verification = event.Verification
		}
		return nil
	})
	if code != 1 || err == nil || !strings.Contains(err.Error(), "files or Git state changed") {
		t.Fatalf("successful check that changed a file mode was accepted: %d, %v", code, err)
	}
	if verification == nil || verification.Error == "" || verification.Result == nil || verification.Result.ExitCode != 0 {
		t.Fatalf("expected a recorded zero exit with invalidated verification: %+v", verification)
	}
}

func TestCandidateJournalBindsPatchAndVerification(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func([]Event)
		want   string
	}{
		{"changed patch with valid envelope checksum", func(events []Event) {
			events[3].Candidate.Patch = []byte("changed candidate")
		}, "patch digest"},
		{"verification for a different digest", func(events []Event) {
			events[5].Verification.Digest = strings.Repeat("1", 64)
		}, "verification does not match"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			patch := []byte("fixture patch")
			events := testCandidateEvents("example checkout", "fixture-base", Candidate{Patch: patch, Digest: journalDigest(patch)}, true)
			tc.mutate(events)
			path := writeCandidateEvents(t, events)
			if _, _, err := InspectJournal(path); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("tampered candidate accepted: %v", err)
			}
		})
	}
}

func TestCandidateApplyRequiresReviewedDigestAndVerification(t *testing.T) {
	repo := fixture.NewRepo(t)
	w := testCandidateWorkspace(t, repo)
	if err := os.WriteFile(filepath.Join(w.dir, "counter.txt"), []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	patch, err := snapshotCandidate(context.Background(), w)
	if err != nil {
		t.Fatal(err)
	}
	candidate := Candidate{Patch: patch, Digest: journalDigest(patch)}
	base := w.base
	canonical := w.repo
	verified := writeCandidateEvents(t, testCandidateEvents(canonical, base, candidate, true))
	unverified := writeCandidateEvents(t, testCandidateEvents(canonical, base, candidate, false))

	if err := ApplyCandidate(context.Background(), verified, repo.Dir, strings.Repeat("1", 64)); !errors.Is(err, ErrDenied) {
		t.Errorf("apply accepted the wrong digest: %v", err)
	}
	if err := ApplyCandidate(context.Background(), unverified, repo.Dir, candidate.Digest); err == nil || !strings.Contains(err.Error(), "verification") {
		t.Errorf("apply accepted an unverified candidate: %v", err)
	}
	source, err := os.ReadFile(filepath.Join(repo.Dir, "counter.txt"))
	if err != nil || string(source) != "original\n" {
		t.Fatalf("rejected apply changed source: %q, %v", source, err)
	}
}

func TestCandidateApplyExcludesConcurrentOreinApply(t *testing.T) {
	repo := fixture.NewRepo(t)
	w := testCandidateWorkspace(t, repo)
	if err := os.WriteFile(filepath.Join(w.dir, "counter.txt"), []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	patch, err := snapshotCandidate(context.Background(), w)
	if err != nil {
		t.Fatal(err)
	}
	journal := writeCandidateEvents(t, testCandidateEvents(w.repo, w.base, Candidate{Patch: patch, Digest: journalDigest(patch)}, true))
	lock, err := os.Open(w.gitDir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if err := ApplyCandidate(context.Background(), journal, repo.Dir, journalDigest(patch)); err == nil || !strings.Contains(err.Error(), "another Orein apply") {
		t.Fatalf("apply accepted a busy checkout: %v", err)
	}
}

func testCandidateWorkspace(t *testing.T, repo fixture.Repo) *Workspace {
	t.Helper()
	w, err := OpenWorkspace(context.Background(), repo.Dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := w.Close(); err != nil {
			t.Error(err)
		}
	})
	return w
}

func testCandidateEvents(repo, base string, candidate Candidate, verified bool) []Event {
	start := JournalStart{Task: "Candidate fixture", Check: "verification", Fixture: true, Candidate: true}
	events := []Event{
		{Kind: EventStart, Start: &start},
		{Kind: EventSession, Session: &FixtureSession{
			Task: start.Task, Check: start.Check, Repository: repo, Base: base,
			Directory: "proposal worktree", Verification: "test -f counter.txt",
		}},
		{Kind: EventTurn, Turn: &Turn{Text: "Finished"}},
		{Kind: EventCandidate, Candidate: &candidate},
	}
	if !verified {
		return append(events, Event{Kind: EventEnd, End: &JournalEnd{ExitCode: 2}})
	}
	return append(events,
		Event{Kind: EventVerifyIntent, Verification: &CandidateVerification{Digest: candidate.Digest},
			Action: &Action{Command: "test -f counter.txt", Directory: "fresh worktree"}},
		Event{Kind: EventVerification, Verification: &CandidateVerification{Digest: candidate.Digest, Result: &CommandResult{}}},
		Event{Kind: EventEnd, End: &JournalEnd{ExitCode: 0}},
	)
}

func writeCandidateEvents(t *testing.T, events []Event) string {
	t.Helper()
	var lines [][]byte
	for i, event := range events {
		lines = append(lines, testJournalLine(t, uint64(i+1), event))
	}
	path := filepath.Join(t.TempDir(), "candidate.jsonl")
	if err := os.WriteFile(path, bytes.Join(lines, nil), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCandidateInterruptedVerificationStaysUncertain(t *testing.T) {
	patch := []byte("fixture patch")
	candidate := Candidate{Patch: patch, Digest: journalDigest(patch)}
	events := testCandidateEvents("example checkout", "fixture-base", candidate, true)
	path := writeCandidateEvents(t, events[:5])
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	view, err := RecoverJournal(path)
	if err != nil || view.Status != "uncertain" || view.Pending == nil ||
		view.Pending.CallID != "candidate-verification" || view.Pending.Action == nil ||
		view.Pending.Action.Directory != "fresh worktree" {
		t.Fatalf("unexpected recovery boundary: %+v, %v", view, err)
	}
	if inspection, _, err := InspectJournal(path); err != nil || inspection.Verified {
		t.Fatalf("interrupted verification appeared verified: %+v, %v", inspection, err)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
		t.Fatalf("recovery or inspection modified the journal: %v", err)
	}
}

func TestCandidateSnapshotUsesRecordedBase(t *testing.T) {
	repo := fixture.NewRepo(t)
	w := testCandidateWorkspace(t, repo)
	if err := os.WriteFile(filepath.Join(w.dir, "counter.txt"), []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	proposal := repo
	proposal.Dir = w.dir
	proposal.Git(t, "add", "counter.txt")
	proposal.Git(t, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "Advance proposal")
	patch, err := snapshotCandidate(context.Background(), w)
	if err != nil || !bytes.Contains(patch, []byte("-original\n+changed\n")) {
		t.Fatalf("snapshot did not use the recorded base: %v, %s", err, patch)
	}
	if repo.Git(t, "rev-parse", "HEAD") != w.base || repo.Git(t, "status", "--porcelain") != "" {
		t.Fatal("source checkout changed")
	}
}

func TestCandidateRejectsScratchInsideSource(t *testing.T) {
	repo := fixture.NewRepo(t)
	t.Setenv("TMPDIR", repo.Dir)
	if w, err := newWorkspace(repo.Dir); err == nil || !strings.Contains(err.Error(), "outside the source checkout") {
		if w != nil {
			_ = w.Close()
		}
		t.Fatalf("temporary writes inside the fixture were not refused: %v", err)
	}
}

func TestCandidateSnapshotRejectsRedirectedWorktree(t *testing.T) {
	w := &Workspace{dir: filepath.Join(t.TempDir(), "worktree")}
	if err := os.Symlink(t.TempDir(), w.dir); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshotCandidate(context.Background(), w); err == nil || !strings.Contains(err.Error(), "workspace path was redirected") {
		t.Fatalf("snapshot accepted a redirected workspace: %v", err)
	}
	w.linked = true
	if err := w.Close(); err == nil || !strings.Contains(err.Error(), "cannot remove redirected") {
		t.Fatalf("cleanup accepted a redirected workspace: %v", err)
	}
}
