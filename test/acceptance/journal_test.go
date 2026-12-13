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
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || !bytes.Contains(out, []byte(`"status":"uncertain"`)) ||
			!bytes.Contains(out, []byte(`"call_id":"retry-1"`)) || !bytes.Contains(out, []byte(`"action":`)) {
			t.Fatalf("resume must disclose the uncertain shell effect: %v, %s", err, out)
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
