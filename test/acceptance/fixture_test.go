package acceptance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/owenHochwald/orein/test/fixture"
)

type fixtureEvent struct {
	Kind    string
	Session struct{ Base, Directory, Verification string }
	Action  struct{ Command, Directory string }
	Result  struct {
		CallID string `json:"call_id"`
		Error  string
		Check  struct {
			ExitCode int `json:"exit_code"`
			Output   string
			Stderr   string
		}
	}
}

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

func TestInterruptedVerificationCleansFixture(t *testing.T) {
	bin := buildCLI(t)
	repo := fixture.NewRepo(t)
	registered := repo.Git(t, "worktree", "list", "--porcelain")
	cmd := repo.Command(bin, "run", "--script", "../fixtures/failed-check.json", "--trusted-fixture", repo.Dir,
		"--check", "printf interrupted > counter.txt; exec sleep 20")
	cmd.Env = append(cmd.Env, "TMPDIR="+t.TempDir())
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	ctx := startFixtureCLI(t, cmd)

	trace := json.NewDecoder(stdout)
	readEvent := func(kind string) fixtureEvent {
		t.Helper()
		var event fixtureEvent
		if err := trace.Decode(&event); err != nil || event.Kind != kind {
			t.Fatalf("want %q event, got %+v, %v", kind, event, err)
		}
		return event
	}
	dir := readEvent("session").Session.Directory
	if dir == "" {
		t.Fatal("session did not record the worktree")
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if data, err := os.ReadFile(filepath.Join(dir, "counter.txt")); err == nil && string(data) == "interrupted" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("verification did not write to the worktree")
		case <-ticker.C:
		}
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	readEvent("turn")
	readEvent("intent")
	result := readEvent("result").Result
	if result.CallID != "retry-1" || result.Error != context.Canceled.Error() {
		t.Fatalf("want canceled verification result, got %+v", result)
	}
	if err := trace.Decode(new(fixtureEvent)); !errors.Is(err, io.EOF) {
		t.Fatalf("want end of trace after cancellation, got %v", err)
	}
	err = cmd.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 130 {
		t.Fatalf("want interruption (exit 130), got %v, stderr %s", err, &stderr)
	}
	if _, err := os.Stat(filepath.Dir(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary fixture directory remains: %v", err)
	}
	if after := repo.Git(t, "worktree", "list", "--porcelain"); after != registered {
		t.Fatalf("worktree registration changed: before %q, after %q", registered, after)
	}
	data, err := os.ReadFile(filepath.Join(repo.Dir, "counter.txt"))
	if err != nil || string(data) != "original\n" {
		t.Fatalf("original checkout changed: %q, %v", data, err)
	}
}

func TestInterruptedFixtureCleansUpWithStalledTrace(t *testing.T) {
	bin := buildCLI(t)
	repo := fixture.NewRepo(t)
	registered := repo.Git(t, "worktree", "list", "--porcelain")
	script := filepath.Join(t.TempDir(), "large-session.json")
	data := `{"task":"` + strings.Repeat("x", 768<<10) + `","check":"fixture","turns":[{}]}`
	if err := os.WriteFile(script, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	cmd := repo.Command(bin, "run", "--script", script, "--trusted-fixture", repo.Dir)
	cmd.Env = append(cmd.Env, "TMPDIR="+tmp)

	trace, sink, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer trace.Close()
	defer sink.Close()
	cmd.Stdout, cmd.Stderr = sink, sink
	ctx := startFixtureCLI(t, cmd)
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	deadline, _ := ctx.Deadline()
	if err := trace.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	raw, err := trace.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	// Let the poller wait for the first trace write without draining the pipe.
	waiting := false
	if err := raw.Read(func(uintptr) bool {
		ready := waiting
		waiting = true
		return ready
	}); err != nil {
		t.Fatalf("wait for the session trace: %v", err)
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		t.Fatal("interrupted fixture did not exit while its output pipe was stalled")
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 130 {
		t.Fatalf("want interruption (exit 130), got %v", err)
	}
	if entries, err := os.ReadDir(tmp); err != nil || len(entries) != 0 {
		t.Fatalf("temporary fixture directory remains: %v, %v", entries, err)
	}
	if after := repo.Git(t, "worktree", "list", "--porcelain"); after != registered {
		t.Fatalf("worktree registration changed: before %q, after %q", registered, after)
	}
}

func TestDeniedFixtureCleansUpWithStalledDiagnostics(t *testing.T) {
	bin := buildCLI(t)
	repo := fixture.NewRepo(t)
	registered := repo.Git(t, "worktree", "list", "--porcelain")
	tmp := t.TempDir()
	cmd := repo.Command(bin, "run", "--script", "../fixtures/proposed-bash.json", "--trusted-fixture", repo.Dir)
	cmd.Env = append(cmd.Env, "TMPDIR="+tmp)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout

	reader, sink, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer sink.Close()
	fillPipe(t, sink)
	cmd.Stderr = sink
	ctx := startFixtureCLI(t, cmd)
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		t.Fatal("fixture denial did not exit while the diagnostics pipe was stalled")
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !bytes.Contains(stdout.Bytes(), []byte(`"kind":"turn"`)) {
		t.Fatalf("want fixture denial (exit 1), got %v, stdout %s", err, &stdout)
	}
	if entries, err := os.ReadDir(tmp); err != nil || len(entries) != 0 {
		t.Fatalf("temporary fixture directory remains: %v, %v", entries, err)
	}
	if after := repo.Git(t, "worktree", "list", "--porcelain"); after != registered {
		t.Fatalf("worktree registration changed: before %q, after %q", registered, after)
	}
}

func fillPipe(t *testing.T, sink *os.File) {
	t.Helper()
	fd := int(sink.Fd())
	if err := syscall.SetNonblock(fd, true); err != nil {
		t.Fatal(err)
	}
	// Fill any space left after the larger writes so a short diagnostic blocks.
	for _, data := range [][]byte{make([]byte, 4096), {0}} {
		for {
			if _, err := syscall.Write(fd, data); errors.Is(err, syscall.EAGAIN) {
				break
			} else if err != nil && !errors.Is(err, syscall.EINTR) {
				t.Fatal(err)
			}
		}
	}
	if err := syscall.SetNonblock(fd, false); err != nil {
		t.Fatal(err)
	}
}

func startFixtureCLI(t *testing.T, cmd *exec.Cmd) context.Context {
	t.Helper()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	stop := context.AfterFunc(ctx, func() { _ = cmd.Process.Kill() })
	t.Cleanup(func() {
		stop()
		cancel()
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return ctx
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
