package acceptance

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLI(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "orein")
	build := exec.Command("go", "build", "-o", bin, "../../cmd/orein")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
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
	bin := filepath.Join(t.TempDir(), "orein")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/orein").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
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
