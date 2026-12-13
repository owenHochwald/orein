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
