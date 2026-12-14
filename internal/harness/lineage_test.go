package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owenHochwald/orein/test/fixture"
)

func TestBranchHistoryUsesExplicitWorkspaceCheckpoint(t *testing.T) {
	repo := fixture.NewRepo(t)
	parentWorkspace := testCandidateWorkspace(t, repo)
	parentPath := filepath.Join(t.TempDir(), "parent.jsonl")
	config := Config{Task: "Check retry behavior", Check: "retry", Limits: DefaultLimits(),
		Fixture: &FixtureExecution{Workspace: parentWorkspace, Verification: "printf 'parent investigation'"}}
	journal, err := CreateJournal(parentPath, JournalStart{Task: config.Task, Check: config.Check, Limits: config.Limits, Fixture: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = Run(t.Context(), config, ScriptedModel([]Turn{testBranchCheck("parent-check"), {Text: "parent finished"}}), nil, journal.Append)
	if err != nil {
		_ = journal.Close()
		t.Fatal(err)
	}
	if err := journal.Finish(2); err != nil {
		_ = journal.Close()
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	parentBefore, err := os.ReadFile(parentPath)
	if err != nil {
		t.Fatal(err)
	}

	// The operator makes a new checkpoint deliberately. Opening a child must
	// use these bytes rather than restore the parent's old worktree/base.
	if err := os.WriteFile(filepath.Join(repo.Dir, "counter.txt"), []byte("checkpoint\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo.Git(t, "add", "counter.txt")
	repo.Git(t, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "Explicit retry checkpoint")
	checkpoint := repo.Git(t, "rev-parse", "HEAD")
	if wrong, err := OpenCheckpointWorkspace(t.Context(), repo.Dir, parentWorkspace.base); err == nil {
		_ = wrong.Close()
		t.Fatal("the old parent base was accepted as the current checkout")
	}
	for _, name := range []string{"branch-a", "branch-b"} {
		w, err := OpenCheckpointWorkspace(t.Context(), repo.Dir, checkpoint)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := w.Close(); err != nil {
				t.Error(err)
			}
		})
		history, err := LoadParentHistory(parentPath, w)
		if err != nil || history.Link.ParentSHA256 != journalDigest(parentBefore) ||
			history.Link.Checkpoint != checkpoint || history.Link.ParentBase != parentWorkspace.base {
			t.Fatalf("wrong verified parent link: %+v, %v", history, err)
		}
		child := Config{Task: name, Check: config.Check, Limits: config.Limits, Parent: history,
			Fixture: &FixtureExecution{Workspace: w, Verification: "cat counter.txt"}}
		var seen int
		model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
			seen++
			if req.Task != name || req.Parent == nil || len(req.Parent.Exchanges) != 1 ||
				req.Parent.Exchanges[0].Results[0].Check.Output != "parent investigation" ||
				len(req.History) != seen-1 || req.Pins.CallsRemaining != child.Limits.Calls-uint(seen-1) {
				return Turn{}, fmt.Errorf("incorrect inheritance or active history on request %d", seen)
			}
			req.Parent.Exchanges[0].Results[0].Check.Output = "model tampering"
			if seen == 1 {
				return testBranchCheck(name), nil
			}
			return Turn{Text: name + " done"}, nil
		})
		path := filepath.Join(t.TempDir(), "child.jsonl")
		log, err := CreateJournal(path, JournalStart{Task: child.Task, Check: child.Check, Limits: child.Limits, Fixture: true, Lineage: &history.Link})
		if err != nil {
			t.Fatal(err)
		}
		outcome, err := Run(t.Context(), child, model, nil, log.Append)
		if err != nil || outcome.LastCheck == nil || outcome.LastCheck.Output != "checkpoint\n" {
			_ = log.Close()
			t.Fatalf("child ran at wrong checkpoint: %+v, %v", outcome.LastCheck, err)
		}
		if err := log.Finish(2); err != nil {
			_ = log.Close()
			t.Fatal(err)
		}
		if err := log.Close(); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil || !bytes.Contains(raw, []byte(name+" done")) || bytes.Contains(raw, []byte("parent investigation")) {
			t.Fatalf("child journal was not independent: %v", err)
		}
		view, err := RecoverJournal(path)
		if err != nil || view.Lineage == nil || *view.Lineage != history.Link || view.Status != "finished" {
			t.Fatalf("durable child lineage is missing: %+v, %v", view, err)
		}
	}
	after, err := os.ReadFile(parentPath)
	if err != nil || !bytes.Equal(parentBefore, after) || repo.Git(t, "status", "--porcelain") != "" {
		t.Fatalf("branch creation changed the parent or source: %v", err)
	}
	t.Log("1 parent journal, 2 independent child journals, 0 inherited effects replayed, 0 parent bytes changed")
}

func TestBranchRejectsUncertainOrUncheckpointedParent(t *testing.T) {
	repo := fixture.NewRepo(t)
	w := testCandidateWorkspace(t, repo)
	path := filepath.Join(t.TempDir(), "uncertain.jsonl")
	_, err := LoadParentHistory(path, w)
	if err == nil || !strings.Contains(err.Error(), "explicit clean workspace checkpoint") {
		t.Fatalf("missing explicit checkpoint was accepted: %v", err)
	}
	child, err := OpenCheckpointWorkspace(t.Context(), repo.Dir, w.base)
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	limits := DefaultLimits()
	start := JournalStart{Task: "retry", Check: "retry", Fixture: true, Limits: limits}
	journal, err := CreateJournal(path, start)
	if err != nil {
		t.Fatal(err)
	}
	session := FixtureSession{Repository: w.repo, Base: w.base, Directory: w.dir, Task: start.Task, Check: start.Check,
		Verification: "printf 'retry'", Limits: limits}
	turn := testBranchCheck("pending")
	for _, event := range []Event{
		{Kind: EventSession, Session: &session},
		{Kind: EventTurn, Turn: &turn},
		{Kind: EventIntent, Call: &turn.Calls[0], Action: &Action{Command: session.Verification, Directory: w.dir}},
	} {
		if err := journal.Append(event); err != nil {
			_ = journal.Close()
			t.Fatal(err)
		}
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadParentHistory(path, child); err == nil || !strings.Contains(err.Error(), "uncertain effect") {
		t.Fatalf("uncertain parent was accepted: %v", err)
	}
	view, err := RecoverJournal(path)
	if err != nil || view.Pending == nil || view.Pending.CallID != "pending" || view.Status != "uncertain" {
		t.Fatalf("parent recovery state changed: %+v, %v", view, err)
	}
}

func testBranchCheck(id string) Turn {
	return Turn{Calls: []Call{{ID: id, Name: ToolCheck, Args: json.RawMessage(`{"name":"retry"}`)}}}
}
