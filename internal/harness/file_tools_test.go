package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owenHochwald/orein/test/fixture"
)

func TestExactEditRefusesStaleAndOverlappingPreimages(t *testing.T) {
	repo := fixture.NewRepo(t)
	w := testCandidateWorkspace(t, repo)
	name := filepath.Join(w.dir, "counter.txt")
	original := "aaa\n"
	if err := os.WriteFile(name, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	before := journalDigest([]byte(original))
	for _, test := range []struct{ hash, old, want string }{
		{journalDigest([]byte("different")), "aaa", "stale"},
		{before, "aa", "ambiguous"},
		{before, "xxxxx", "no_match"},
	} {
		action := FileAction{Path: "counter.txt", SHA256: test.hash, Old: test.old, New: "changed"}
		result, err := w.fileTool(t.Context(), ToolEdit, action)
		if err != nil || result.Refusal != test.want {
			t.Fatalf("edit = %+v, %v, want %s", result, err, test.want)
		}
		assertFileToolBytes(t, name, original)
	}
	action := FileAction{Path: "counter.txt", SHA256: before, Old: "aaa", New: "changed"}
	if err := os.Chmod(name, 0o640); err != nil {
		t.Fatal(err)
	}
	result, err := w.fileTool(t.Context(), ToolEdit, action)
	if err != nil || result.Refusal != "" || result.SHA256 != journalDigest([]byte("changed\n")) {
		t.Fatalf("exact edit = %+v, %v", result, err)
	}
	assertFileToolBytes(t, name, "changed\n")
	info, err := os.Stat(name)
	if err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("edit must preserve ordinary file permissions: %v", err)
	}
	assertFileToolBytes(t, filepath.Join(repo.Dir, "counter.txt"), "original\n")
}

func TestRootedFileToolsRefuseRedirectedPaths(t *testing.T) {
	repo := fixture.NewRepo(t)
	w := testCandidateWorkspace(t, repo)
	external := t.TempDir()
	unsafe := filepath.Join(external, "sentinel.txt")
	if err := os.WriteFile(unsafe, []byte("sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"source-link": external, "inside-link": "safe", "leaf-link": "counter.txt"} {
		if err := os.Symlink(target, filepath.Join(w.dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(w.dir, "safe"), 0o700); err != nil {
		t.Fatal(err)
	}
	regular := filepath.Join(w.dir, "safe", "sentinel.txt")
	if err := os.WriteFile(regular, []byte("sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(w.dir, "counter.txt"), filepath.Join(w.dir, "hard-link")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../counter.txt", "safe/../counter.txt", "/counter.txt", ".GiT", "source-link/sentinel.txt",
		"inside-link/sentinel.txt", "leaf-link", "hard-link", "new.txt"} {
		for _, tool := range []ToolName{ToolRead, ToolEdit} {
			a := FileAction{Path: name, Start: 1, Lines: 3, SHA256: journalDigest([]byte("sentinel")), Old: "sentinel", New: "changed"}
			result, err := w.fileTool(t.Context(), tool, a)
			if err != nil || result.Refusal != "path" {
				t.Fatalf("%s %q = %+v, %v", tool, name, result, err)
			}
		}
	}
	assertFileToolBytes(t, unsafe, "sentinel")
	assertFileToolBytes(t, regular, "sentinel")
	assertFileToolBytes(t, filepath.Join(w.dir, "counter.txt"), "original\n")
	result, err := w.fileTool(t.Context(), ToolRead, FileAction{Path: "counter.txt", Start: 1, Lines: 1})
	// The shared inode remains out of scope by either name.
	if err != nil || result.Refusal != "path" {
		t.Fatalf("hard-linked file = %+v, %v", result, err)
	}
	if err := os.Remove(filepath.Join(w.dir, "hard-link")); err != nil {
		t.Fatal(err)
	}
	result, err = w.fileTool(t.Context(), ToolRead, FileAction{Path: "safe/sentinel.txt", Start: 1, Lines: 1})
	if err != nil || result.Output != "1\tsentinel\n" {
		t.Fatalf("nested read = %+v, %v", result, err)
	}
}

func TestRootedReadBoundsAndHashesFullFile(t *testing.T) {
	w := testCandidateWorkspace(t, fixture.NewRepo(t))
	name := filepath.Join(w.dir, "counter.txt")
	data := strings.Repeat("hello world\n", 150)
	if err := os.WriteFile(name, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	a := FileAction{Path: "counter.txt", Start: 3, Lines: 2}
	result, err := w.fileTool(t.Context(), ToolRead, a)
	if err != nil || result.Output != "3\thello world\n4\thello world\n" || result.SHA256 != journalDigest([]byte(data)) || !result.Truncated {
		t.Fatalf("incorrect page: %+v, %v", result, err)
	}
	data = strings.Repeat(strings.Repeat("x", 200)+"\n", 100)
	if err := os.WriteFile(name, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	a.Start, a.Lines = 1, fileLineLimit
	result, err = w.fileTool(t.Context(), ToolRead, a)
	if err != nil || len(result.Output) == 0 || len(result.Output) > fileReadLimit || !result.Truncated {
		t.Fatalf("unexpected capped read: %d bytes, truncated %t, %v", len(result.Output), result.Truncated, err)
	}
	if err := os.WriteFile(name, []byte(strings.Repeat("x", outputLimit+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err = w.fileTool(t.Context(), ToolRead, a)
	if err != nil || result.Refusal != "size" || result.SHA256 != "" || result.Output != "" {
		t.Fatalf("oversize file = %+v, %v", result, err)
	}
}

func TestFileEditRequiresDurableIntentAndOptIn(t *testing.T) {
	w := testCandidateWorkspace(t, fixture.NewRepo(t))
	a := FileAction{Path: "counter.txt", SHA256: journalDigest([]byte("original\n")), Old: "original", New: "changed"}
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	script := []Turn{{Calls: []Call{{ID: "edit", Name: ToolEdit, Args: raw}}}, {Text: "Done"}}
	config := Config{Task: "fixture", Limits: DefaultLimits(), Fixture: &FixtureExecution{Workspace: w}}
	journal := func(e Event) error {
		if e.Kind == EventIntent {
			return errors.New("simulated intent failure")
		}
		return nil
	}
	_, err = Run(t.Context(), config, ScriptedModel(script), nil, journal)
	if !errors.Is(err, ErrInvalidTurn) {
		t.Fatalf("file tool without opt-in: %v", err)
	}
	config.Fixture.FileTools = true
	_, err = Run(t.Context(), config, ScriptedModel(script), nil, journal)
	if err == nil || !strings.Contains(err.Error(), "simulated intent failure") {
		t.Fatalf("journal failure: %v", err)
	}
	assertFileToolBytes(t, filepath.Join(w.dir, "counter.txt"), "original\n")
}

func TestInterruptedFileEditJournalRetainsExactIntent(t *testing.T) {
	w := testCandidateWorkspace(t, fixture.NewRepo(t))
	a := FileAction{Path: "counter.txt", SHA256: journalDigest([]byte("original\n")), Old: "original", New: "changed"}
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	config := Config{Task: "fixture", Limits: DefaultLimits(), Fixture: &FixtureExecution{Workspace: w, FileTools: true}}
	start := JournalStart{Task: config.Task, Limits: config.Limits, Fixture: true, FileTools: true}
	path := filepath.Join(t.TempDir(), "edit.jsonl")
	journal, err := CreateJournal(path, start)
	if err != nil {
		t.Fatal(err)
	}
	model := ScriptedModel([]Turn{{Calls: []Call{{ID: "edit", Name: ToolEdit, Args: raw}}}})
	_, runErr := Run(t.Context(), config, model, nil, func(event Event) error {
		if event.Kind == EventIntent {
			wrong := a
			wrong.SHA256 = journalDigest([]byte("other"))
			forged := *event.Action
			forged.File = &wrong
			bad := event
			bad.Action = &forged
			if err := journal.state.accept(bad); err == nil {
				t.Fatal("accepted an edit intent with different authorized arguments")
			}
		}
		if event.Kind == EventResult {
			return errors.New("simulated interruption before result")
		}
		return journal.Append(event)
	})
	if err := journal.Close(); err != nil || runErr == nil || !strings.Contains(runErr.Error(), "simulated interruption") {
		t.Fatalf("interrupted edit: %v, %v", runErr, err)
	}
	for range 2 {
		view, err := RecoverJournal(path)
		if err != nil || view.Status != "uncertain" || view.Pending == nil || view.Pending.Tool != ToolEdit ||
			view.Pending.Action == nil || view.Pending.Action.File == nil || *view.Pending.Action.File != a {
			t.Fatalf("recovery lost the unresolved preimage: %+v, %v", view, err)
		}
	}
	assertFileToolBytes(t, filepath.Join(w.dir, "counter.txt"), "changed\n")
	assertFileToolBytes(t, filepath.Join(w.repo, "counter.txt"), "original\n")
}

func TestFileArgumentValidation(t *testing.T) {
	for _, raw := range []string{
		`{"path":"a","start":1,"lines":100,"path":"b"}`,
		`{"path":"a","start":1,"lines":101}`,
		`{"path":"a","start":null,"lines":1}`,
		`{"path":"../a","start":1,"lines":1}`,
	} {
		if _, ok := parseFileAction(ToolRead, json.RawMessage(raw)); ok {
			t.Fatalf("accepted invalid arguments %s", raw)
		}
	}
}

func TestExactEditDoesNotNormalizeMalformedUnicode(t *testing.T) {
	w := testCandidateWorkspace(t, fixture.NewRepo(t))
	name := filepath.Join(w.dir, "counter.txt")
	const original = "status: \uFFFD\n"
	if err := os.WriteFile(name, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, malformed := range []string{`\ud800`, `\udc00`, `\ud800\u0041`, `\ud800\\udc00`} {
		raw := json.RawMessage(fmt.Sprintf(`{"path":"counter.txt","sha256":%q,"old":"%s","new":"changed"}`, journalDigest([]byte(original)), malformed))
		turns := []Turn{{Calls: []Call{{ID: "edit", Name: ToolEdit, Args: raw}}}, {Text: "done"}}
		config := Config{Task: "fixture", Limits: DefaultLimits(), Fixture: &FixtureExecution{Workspace: w, FileTools: true}}
		_, err := Run(t.Context(), config, ScriptedModel(turns), nil, func(Event) error { return nil })
		if !errors.Is(err, ErrInvalidTurn) {
			t.Fatalf("malformed preimage %q was not rejected: %v", malformed, err)
		}
		assertFileToolBytes(t, name, original)
	}
	for raw, want := range map[string]string{`\ud83d\ude42`: "🙂", `\ufffd`: "\uFFFD", "\uFFFD": "\uFFFD", `\\ud800`: `\ud800`} {
		arg := json.RawMessage(fmt.Sprintf(`{"path":"counter.txt","sha256":%q,"old":"%s","new":"changed"}`, journalDigest([]byte(original)), raw))
		action, ok := parseFileAction(ToolEdit, arg)
		if !ok || action.Old != want {
			t.Fatalf("valid preimage %q decoded as %q, %t", raw, action.Old, ok)
		}
	}
}

func assertFileToolBytes(t *testing.T, file, want string) {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil || string(data) != want {
		t.Fatalf("%s = %q, %v, want %q", filepath.Base(file), data, err, want)
	}
}
