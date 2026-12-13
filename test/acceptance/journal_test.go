package acceptance

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/owenHochwald/orein/test/fixture"
)

func TestResumeRecoversTornTail(t *testing.T) {
	bin := buildCLI(t)
	path := filepath.Join(t.TempDir(), "session.jsonl")
	cmd := exec.Command(bin, "run", "--script", "../fixtures/failed-check.json", "--journal", path)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("want recorded failed check (exit 3), got %v, output %s", err, out)
	}
	prefix, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(prefix, []byte(`"kind":"result"`)) {
		t.Fatalf("journal missing outcome: %v, %s", err, prefix)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.WriteString(`{"version":1,"seq":`)
	if err := errors.Join(err, file.Close()); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command(bin, "resume", path)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}
	out, err = cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), `"status":"finished"`) ||
		!strings.Contains(string(out), `"exit_code":3`) || !strings.Contains(string(out), `"recovered_tail":true`) {
		t.Fatalf("want recovered finish, got %v, output %s", err, out)
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, prefix) {
		t.Fatalf("recovery did not preserve the committed prefix: %v", err)
	}
}

func TestFixtureRejectsJournalInOriginalCheckout(t *testing.T) {
	bin := buildCLI(t)
	for _, tc := range []struct {
		name        string
		path        string
		aliasParent bool
		caseAlias   bool
		defaultHome bool
		separateGit bool
		linkedGit   bool
	}{
		{name: "direct path", path: "run.jsonl"},
		{name: "symlinked parent", path: "run.jsonl", aliasParent: true},
		{name: "case alias", path: "run.jsonl", caseAlias: true},
		{name: "Git metadata", path: ".git/run.jsonl"},
		{name: "separate Git metadata", path: "run.jsonl", separateGit: true},
		{name: "linked checkout common Git metadata", path: "run.jsonl", linkedGit: true},
		{name: "default home", path: ".orein", defaultHome: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := fixture.NewRepo(t)
			originalPath := filepath.Join(repo.Dir, tc.path)
			if tc.separateGit {
				metadata := filepath.Join(t.TempDir(), "metadata")
				repo.Git(t, "init", "--quiet", "--separate-git-dir", metadata)
				originalPath = filepath.Join(metadata, tc.path)
			}
			if tc.linkedGit {
				linked := filepath.Join(t.TempDir(), "linked")
				repo.Git(t, "worktree", "add", "--detach", linked)
				originalPath = filepath.Join(repo.Dir, ".git", tc.path)
				repo.Dir = linked
			}
			registered := repo.Git(t, "worktree", "list", "--porcelain")
			args := []string{"run", "--script", "../fixtures/failed-check.json", "--trusted-fixture", repo.Dir, "--check", "cat counter.txt"}
			if !tc.defaultHome {
				journalPath := originalPath
				switch {
				case tc.aliasParent:
					alias := filepath.Join(t.TempDir(), "checkout")
					if err := os.Symlink(repo.Dir, alias); err != nil {
						t.Fatal(err)
					}
					journalPath = filepath.Join(alias, tc.path)
				case tc.caseAlias:
					parent := filepath.Dir(repo.Dir)
					alias := filepath.Join(filepath.Dir(parent), strings.ToLower(filepath.Base(parent)), filepath.Base(repo.Dir))
					if _, err := os.Stat(alias); errors.Is(err, os.ErrNotExist) {
						t.Skip("fixture filesystem is case sensitive")
					} else if err != nil {
						t.Fatal(err)
					}
					journalPath = filepath.Join(alias, tc.path)
				}
				args = append(args, "--journal", journalPath)
			}
			cmd := repo.Command(bin, args...)
			if tc.defaultHome {
				cmd.Env = append(cmd.Env, "HOME="+repo.Dir)
			}
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 || !bytes.Contains(out, []byte("journal must be outside")) ||
				bytes.Contains(out, []byte(`"kind":"intent"`)) {
				t.Errorf("expected a journal path refusal, got %v, %s", err, out)
			}
			if _, err := os.Lstat(originalPath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("journal created a path in the source checkout: %q, %v", originalPath, err)
			}
			if status := repo.Git(t, "status", "--porcelain", "--untracked-files=all"); status != "" {
				t.Errorf("original checkout changed: %s", status)
			}
			if after := repo.Git(t, "worktree", "list", "--porcelain"); after != registered {
				t.Errorf("worktree registration changed: before %q, after %q", registered, after)
			}
		})
	}
}

func TestResumeNeverReplaysAnInterruptedShellEffect(t *testing.T) {
	bin := buildCLI(t)
	repo := fixture.NewRepo(t)
	gate := filepath.Join(t.TempDir(), "complete")
	if err := syscall.Mkfifo(gate, 0o600); err != nil {
		t.Fatal(err)
	}
	control, err := os.OpenFile(gate, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = control.WriteString("release\n")
		_ = control.Close()
	}()

	command := "printf x >> counter.txt; read -r release < '" + strings.ReplaceAll(gate, "'", "'\\''") + "'"
	cmd := repo.Command(bin, "run", "--script", "../fixtures/failed-check.json", "--trusted-fixture", repo.Dir, "--check", command)
	cmd.Env = append(cmd.Env, "TMPDIR="+t.TempDir())
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	ctx := startFixtureCLI(t, cmd)
	var first struct {
		Kind    string
		Session struct {
			Directory string
			Journal   string
		}
	}
	if err := json.NewDecoder(stdout).Decode(&first); err != nil || first.Kind != "session" || first.Session.Journal == "" {
		t.Fatalf("fixture session did not expose a durable journal: %+v, %v", first, err)
	}
	file := filepath.Join(first.Session.Directory, "counter.txt")
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if data, err := os.ReadFile(file); err == nil && string(data) == "original\nx" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("verification did not perform its first effect")
		case <-ticker.C:
		}
	}
	path := first.Session.Journal
	before, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(before, []byte(`"kind":"intent"`)) || bytes.Contains(before, []byte(`"kind":"result"`)) {
		t.Fatalf("expected committed intent while the effect is in flight: %v, %s", err, before)
	}
	locked, err := repo.Command(bin, "resume", path).CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !bytes.Contains(locked, []byte("journal is locked")) {
		t.Fatalf("resume should refuse an active writer, got %v, %s", err, locked)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); !errors.As(err, &exit) {
		t.Fatalf("expected killed fixture process, got %v", err)
	}

	for i := 0; i < 2; i++ {
		out, err := repo.Command(bin, "resume", path).CombinedOutput()
		if !errors.As(err, &exit) || exit.ExitCode() != 2 {
			t.Fatalf("resume must disclose the uncertain shell effect: %v, %s", err, out)
		}
		var view struct {
			Status  string
			Pending struct {
				CallID string `json:"call_id"`
				Tool   string
				Action struct {
					Command   string
					Directory string
				}
			}
		}
		if err := json.Unmarshal(out, &view); err != nil {
			t.Fatalf("decode recovery: %v, %s", err, out)
		}
		if view.Status != "uncertain" || view.Pending.CallID != "retry-1" || view.Pending.Tool != "check" ||
			view.Pending.Action.Command != command || view.Pending.Action.Directory != first.Session.Directory {
			t.Fatalf("resume did not identify the exact uncertain check: %s", out)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("resume modified the complete journal prefix: %v", err)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "original\nx" {
		t.Fatalf("resume replayed or removed the worktree effect: %v, %q", err, data)
	}
	data, err = os.ReadFile(filepath.Join(repo.Dir, "counter.txt"))
	if err != nil || string(data) != "original\n" {
		t.Fatalf("original checkout changed: %v, %q", err, data)
	}
}
