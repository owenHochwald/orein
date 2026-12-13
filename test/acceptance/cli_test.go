package acceptance

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func buildCLI(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "orein")
	build := exec.Command("go", "build", "-o", bin, "../../cmd/orein")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

func TestCLI(t *testing.T) {
	bin := buildCLI(t)
	for _, tc := range []struct {
		arg      string
		code     int
		contains string
	}{
		{"help", 0, "Usage: orein"},
		{"version", 0, "0.0.0-dev"},
		{"run", 2, "unsupported arguments"},
	} {
		t.Run(tc.arg, func(t *testing.T) {
			out, err := exec.Command(bin, tc.arg).CombinedOutput()
			var exit *exec.ExitError
			code := 0
			if errors.As(err, &exit) {
				code = exit.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			if code != tc.code || !strings.Contains(string(out), tc.contains) {
				t.Fatalf("got exit %d and %q", code, out)
			}
		})
	}
}

func TestScriptedRun(t *testing.T) {
	bin := buildCLI(t)
	out, err := exec.Command(bin, "run", "--script", "../fixtures/failed-check.json").Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("want check-failed exit 3, got %v, stdout %s", err, out)
	}
	want := []string{
		`"kind":"turn","turn":{"text":"Run the retry counter check."`,
		`"kind":"intent","call":{"id":"retry-1"`,
		`"kind":"result","result":{"call_id":"retry-1","check":{"exit_code":1,"output":"first-attempt success counted as a retry"}}`,
		`"kind":"turn","turn":{"text":"The retry counter check failed."`,
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != len(want) {
		t.Fatalf("want %d events, got %s", len(want), out)
	}
	for i, fragment := range want {
		if !strings.Contains(lines[i], fragment) {
			t.Errorf("event %d = %s, want %s", i, lines[i], fragment)
		}
	}
}

func TestRejectsInvalidScriptInput(t *testing.T) {
	bin := buildCLI(t)
	for _, tc := range []struct {
		name      string
		makeFile  func(string) error
		wantError string
	}{
		{
			name:      "FIFO with no writer",
			makeFile:  func(path string) error { return syscall.Mkfifo(path, 0o600) },
			wantError: "script must be a regular file",
		},
		{
			name: "invalid UTF-8 in regular file",
			makeFile: func(path string) error {
				data := []byte("{\"task\":\"\xff\",\"check\":\"retry-counter\",\"turns\":[{}]}")
				return os.WriteFile(path, data, 0o600)
			},
			wantError: "script must be valid UTF-8",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "script.json")
			if err := tc.makeFile(path); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var stderr bytes.Buffer
			cmd := exec.CommandContext(ctx, bin, "run", "--script", path)
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if ctx.Err() != nil {
				t.Fatalf("CLI did not reject the script promptly: %v", ctx.Err())
			}
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(stderr.String(), tc.wantError) || len(out) != 0 {
				t.Fatalf("want exit 1 with %q and no events, got %v, stdout %q, stderr %q", tc.wantError, err, out, stderr.String())
			}
		})
	}
}
