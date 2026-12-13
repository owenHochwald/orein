package acceptance

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owenHochwald/orein/test/fixture"
)

func TestNoninteractiveBashDenied(t *testing.T) {
	bin := buildCLI(t)
	repo := fixture.NewRepo(t)
	before := repo.Git(t, "worktree", "list", "--porcelain")
	cmd := repo.Command(bin, "run", "--script", "../fixtures/proposed-bash.json", "--trusted-fixture", repo.Dir,
		"--check", "printf changed > counter.txt")
	cmd.Stdin = strings.NewReader("yes\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(stderr.String(), "denied") {
		t.Fatalf("want denial (exit 1), got %v, stdout %s, stderr %s", err, out, &stderr)
	}
	if bytes.Contains(out, []byte(`"kind":"intent"`)) || bytes.Contains(out, []byte(`"kind":"result"`)) {
		t.Fatalf("denied call emitted an intent or result: %s", out)
	}
	if after := repo.Git(t, "worktree", "list", "--porcelain"); after != before {
		t.Fatalf("worktree registration changed: before %q, after %q", before, after)
	}
	data, err := os.ReadFile(filepath.Join(repo.Dir, "counter.txt"))
	if err != nil || string(data) != "original\n" || repo.Git(t, "status", "--porcelain") != "" {
		t.Fatalf("original checkout changed: %q, %v", data, err)
	}
}

func TestVerificationUsesDetachedFixture(t *testing.T) {
	bin := buildCLI(t)
	repo := fixture.NewRepo(t)
	base := repo.Git(t, "rev-parse", "HEAD")
	branch := repo.Git(t, "symbolic-ref", "HEAD")
	registered := repo.Git(t, "worktree", "list", "--porcelain")
	beforeIndex, err := os.ReadFile(filepath.Join(repo.Dir, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}

	// The effect must succeed in the worktree for this script to finish.
	command := `set -eu
test "$(git rev-parse HEAD)" = "` + base + `"
test -z "$(git symbolic-ref -q HEAD)"
test -z "$(git status --porcelain)"
test "$(cat counter.txt)" = original
test -d "$HOME" && test "$HOME" != "` + repo.Home + `"
test -z "${OREIN_TEST_PARENT_ONLY:-}"
if read -r line; then exit 91; fi
printf changed > counter.txt
cat counter.txt
printf 'stderr marker' >&2`
	cmd := repo.Command(bin, "run", "--script", "../fixtures/failed-check.json", "--trusted-fixture", repo.Dir, "--check", command)
	cmd.Env = append(cmd.Env, "OREIN_TEST_PARENT_ONLY=parent-value")
	cmd.Stdin = strings.NewReader("do not forward this\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 {
		t.Fatalf("want unverified finish, got %v, stdout %s, stderr %s", err, out, &stderr)
	}

	type fixtureEvent struct {
		Kind    string
		Session struct{ Base, Directory, Verification string }
		Action  struct{ Command, Directory string }
		Result  struct {
			CallID string `json:"call_id"`
			Check  struct {
				ExitCode int `json:"exit_code"`
				Output   string
				Stderr   string
			}
		}
	}
	var events []fixtureEvent
	for _, line := range bytes.Split(bytes.TrimSpace(out), []byte("\n")) {
		var event fixtureEvent
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatalf("decode event %s: %v", line, err)
		}
		events = append(events, event)
	}
	if len(events) != 5 || events[0].Kind != "session" || events[1].Kind != "turn" || events[2].Kind != "intent" ||
		events[3].Kind != "result" || events[4].Kind != "turn" {
		t.Fatalf("unexpected trace: %s", out)
	}
	session := events[0].Session
	action := events[2].Action
	result := events[3].Result
	if session.Base != base || session.Directory == "" || session.Directory == repo.Dir || session.Verification != command ||
		action.Command != command || action.Directory != session.Directory ||
		result.CallID != "retry-1" || result.Check.ExitCode != 0 || result.Check.Output != "changed" || result.Check.Stderr != "stderr marker" {
		t.Fatalf("unexpected session, action or result: %s", out)
	}
	if _, err := os.Stat(session.Directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary worktree remains: %v", err)
	}
	afterIndex, err := os.ReadFile(filepath.Join(repo.Dir, ".git", "index"))
	if err != nil || !bytes.Equal(afterIndex, beforeIndex) {
		t.Fatalf("original index changed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(repo.Dir, "counter.txt"))
	if err != nil || string(data) != "original\n" || repo.Git(t, "status", "--porcelain") != "" ||
		repo.Git(t, "rev-parse", "HEAD") != base || repo.Git(t, "symbolic-ref", "HEAD") != branch ||
		repo.Git(t, "worktree", "list", "--porcelain") != registered {
		t.Fatalf("source checkout changed: %q, %v", data, err)
	}
}

func TestDirtyCheckoutRejected(t *testing.T) {
	bin := buildCLI(t)
	for _, kind := range []string{"tracked", "staged", "untracked"} {
		t.Run(kind, func(t *testing.T) {
			repo := fixture.NewRepo(t)
			name := "counter.txt"
			if kind == "untracked" {
				name = "untracked.txt"
			}
			path := filepath.Join(repo.Dir, name)
			if err := os.WriteFile(path, []byte("local change\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if kind == "staged" {
				repo.Git(t, "add", name)
			}
			status := repo.Git(t, "status", "--porcelain")
			registered := repo.Git(t, "worktree", "list", "--porcelain")
			cmd := repo.Command(bin, "run", "--script", "../fixtures/failed-check.json", "--trusted-fixture", repo.Dir, "--check", "printf ran")
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(stderr.String(), "dirty checkout") || len(out) != 0 {
				t.Fatalf("want dirty checkout refusal, got %v, stdout %s, stderr %s", err, out, &stderr)
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != "local change\n" || repo.Git(t, "status", "--porcelain") != status ||
				repo.Git(t, "worktree", "list", "--porcelain") != registered {
				t.Fatalf("dirty source checkout changed: %q, %v", data, err)
			}
		})
	}
}
