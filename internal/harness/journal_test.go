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

type faultJournalOutput struct {
	file     *os.File
	kind     EventKind
	synced   map[EventKind]int
	short    EventKind
	failSync EventKind
}

func (out *faultJournalOutput) Write(line []byte) (int, error) {
	var envelope struct{ Event Event }
	if err := json.Unmarshal(line, &envelope); err != nil {
		return 0, err
	}
	out.kind = envelope.Event.Kind
	if out.kind == out.short {
		return out.file.Write(line[:len(line)/2])
	}
	return out.file.Write(line)
}

func (out *faultJournalOutput) Sync() error {
	if out.kind == out.failSync {
		return errors.New("injected sync failure")
	}
	if err := out.file.Sync(); err != nil {
		return err
	}
	out.synced[out.kind]++
	return nil
}

func journalStartForTest() JournalStart {
	config := configForTest()
	return JournalStart{Task: config.Task, Check: config.Check, Limits: config.Limits}
}

func TestJournalSyncBeforeDispatchAndStopOnFailure(t *testing.T) {
	for _, tc := range []struct {
		name     string
		short    EventKind
		failSync EventKind
		effects  int
		status   string
		torn     bool
	}{
		{name: "successful run", effects: 2, status: "finished"},
		{name: "short intent", short: EventIntent, status: "paused", torn: true},
		{name: "failed intent sync", failSync: EventIntent, status: "uncertain"},
		{name: "short result", short: EventResult, effects: 1, status: "uncertain", torn: true},
		{name: "failed result sync", failSync: EventResult, effects: 1, status: "paused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "run.jsonl")
			journal, err := CreateJournal(path, journalStartForTest())
			if err != nil {
				t.Fatal(err)
			}
			defer journal.Close()
			output := &faultJournalOutput{
				file: journal.file, short: tc.short, failSync: tc.failSync, synced: make(map[EventKind]int),
			}
			journal.output = output
			model := ScriptedModel([]Turn{{Calls: []Call{checkCall("one"), checkCall("two")}}, {Text: "finished"}})
			var effects int
			_, err = Run(context.Background(), configForTest(), model, func(context.Context, CheckArgs) (CheckResult, error) {
				if output.synced[EventIntent] != effects+1 || output.synced[EventResult] != effects {
					t.Error("runner was called before the current intent or prior results were synced")
				}
				effects++
				return CheckResult{}, nil
			}, journal.Append)
			if effects != tc.effects || (err == nil) != (tc.status == "finished") {
				t.Fatalf("effects %d, error %v", effects, err)
			}
			if err != nil {
				if err := journal.Append(Event{Kind: EventEnd, End: &JournalEnd{ExitCode: 1}}); err == nil {
					t.Fatal("failed journal accepted another append")
				}
			} else if output.synced[EventResult] != effects {
				t.Fatal("result was not synced")
			}
			if err := journal.Finish(2); err != nil {
				t.Fatal(err)
			}
			if err := journal.Close(); err != nil {
				t.Fatal(err)
			}
			view, err := RecoverJournal(path)
			if err != nil || view.Status != tc.status || view.RecoveredTail != tc.torn ||
				(view.Pending != nil) != (tc.status == "uncertain") {
				t.Fatalf("recovery %+v, %v", view, err)
			}
		})
	}
}

func TestJournalRefusesDuplicateWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.jsonl")
	journal, err := CreateJournal(path, journalStartForTest())
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	if _, err := RecoverJournal(path); !errors.Is(err, ErrJournalLocked) {
		t.Errorf("second writer should be refused, got %v", err)
	}
	if other, err := CreateJournal(path, journalStartForTest()); !errors.Is(err, os.ErrExist) {
		if other != nil {
			_ = other.Close()
		}
		t.Errorf("create should refuse overwriting a journal, got %v", err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	if view, err := RecoverJournal(path); err != nil || view.Status != "paused" || view.Events != 1 {
		t.Fatalf("released journal recovery %+v, %v", view, err)
	}
}

func testJournalLine(t *testing.T, seq uint64, event Event) []byte {
	t.Helper()
	line, err := encodeJournalRecord(seq, event)
	if err != nil {
		t.Fatal(err)
	}
	return line
}

func TestJournalRejectsInteriorCorruption(t *testing.T) {
	start := journalStartForTest()
	call := checkCall("one")
	prefix := testJournalLine(t, 1, Event{Kind: EventStart, Start: &start})
	turn := testJournalLine(t, 2, Event{Kind: EventTurn, Turn: &Turn{Text: "original", Calls: []Call{call}}})
	intent := testJournalLine(t, 3, Event{Kind: EventIntent, Call: &call})
	for _, tc := range []struct {
		name   string
		lines  [][]byte
		reason string
	}{
		{"changed JSON value", [][]byte{prefix, bytes.Replace(turn, []byte("original"), []byte("modified"), 1), intent}, "checksum"},
		{"invalid interior line before torn tail", [][]byte{prefix, []byte("{bad}\n"), []byte("{torn")}, "record 2"},
		{"invalid complete final line", [][]byte{prefix, turn, []byte("{bad}\n")}, "record 3"},
		{"gap", [][]byte{prefix, intent}, "sequence"},
		{"wrong result ID", [][]byte{prefix, turn, intent,
			testJournalLine(t, 4, Event{Kind: EventResult, Result: &Result{CallID: "different", Check: &CheckResult{}}})}, "pending intent"},
		{"second intent", [][]byte{prefix, turn, intent, testJournalLine(t, 4, Event{Kind: EventIntent, Call: &call})}, "unexpected tool intent"},
		{"end before result", [][]byte{prefix, turn, intent,
			testJournalLine(t, 4, Event{Kind: EventEnd, End: &JournalEnd{ExitCode: 1}})}, "journal end"},
		{"no complete header", [][]byte{[]byte("{torn")}, "no complete start record"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "run.jsonl")
			before := bytes.Join(tc.lines, nil)
			if err := os.WriteFile(path, before, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := RecoverJournal(path); err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("corruption accepted or misreported: %v", err)
			}
			if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
				t.Fatalf("corrupt journal was modified: %v", err)
			}
		})
	}
}

func TestJournalUsesPrivateFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "run.jsonl")
	journal, err := CreateJournal(path, journalStartForTest())
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("journal mode %o", info.Mode().Perm())
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := RecoverJournal(link); err == nil {
		t.Fatal("resume followed a journal symlink")
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RecoverJournal(path); err == nil {
		t.Fatal("resume accepted a journal readable by others")
	}
}

func TestJournalTruncatesOnlyAfterCompleteRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.jsonl")
	start := journalStartForTest()
	first := testJournalLine(t, 1, Event{Kind: EventStart, Start: &start})
	second := testJournalLine(t, 2, Event{Kind: EventTurn, Turn: &Turn{Text: "finish"}})
	// A complete JSON value without the final newline is an uncommitted fragment.
	before := append(bytes.Clone(first), bytes.TrimSuffix(second, []byte("\n"))...)
	if err := os.WriteFile(path, before, 0o600); err != nil {
		t.Fatal(err)
	}
	view, err := RecoverJournal(path)
	if err != nil || view.Events != 1 || !view.RecoveredTail || view.Status != "paused" {
		t.Fatalf("recovery %+v, %v", view, err)
	}
	if contents, err := os.ReadFile(path); err != nil || !bytes.Equal(contents, first) {
		t.Fatalf("committed prefix changed: %v", err)
	}
	if view, err := RecoverJournal(path); err != nil || view.RecoveredTail || view.Events != 1 {
		t.Fatalf("recovery was not idempotent: %+v, %v", view, err)
	}
}

func TestJournalRejectsDefaultStateDirectoryAsFixture(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo := filepath.Join(home, ".orein")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	gitDir := t.TempDir()
	workspace := &Workspace{repo: repo, root: t.TempDir(), gitDir: gitDir, gitCommon: gitDir}
	if path, err := JournalPath("", workspace); err == nil || !strings.Contains(err.Error(), "journal must be outside") {
		t.Fatalf("default journal accepted inside fixture: %q, %v", path, err)
	}
}
