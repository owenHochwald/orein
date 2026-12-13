package acceptance

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
)

func TestOpenAIRequiresParentCredential(t *testing.T) {
	bin := buildCLI(t)
	// Provider selection must fail before opening a workspace or a network connection.
	cmd := exec.Command(bin, "run", "--openai", "--task", "Inspect the fixture", "--trusted-fixture", t.TempDir())
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), "OPENAI_API_KEY is required") ||
		strings.Contains(string(out), `"kind":`) {
		t.Fatalf("want configuration error (exit 1) before session or dispatch, got %v and %q", err, out)
	}
}

func TestOpenAICannotCombineModelModes(t *testing.T) {
	bin := buildCLI(t)
	cmd := exec.Command(bin, "run", "--openai", "--task", "Inspect the fixture", "--trusted-fixture", t.TempDir(),
		"--script", "../fixtures/failed-check.json")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(string(out), "unsupported arguments") {
		t.Fatalf("want usage error (exit 2) for conflicting model modes, got %v and %q", err, out)
	}
}
