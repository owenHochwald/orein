package bdd

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cucumber/godog"
	"github.com/owenHochwald/orein/test/fixture"
)

func TestFeatures(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "orein")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/orein").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	issueBin := filepath.Join(root, "issue-experiment")
	if out, err := exec.Command("go", "build", "-o", issueBin, "../../cmd/issue-experiment").CombinedOutput(); err != nil {
		t.Fatalf("build issue experiment: %v\n%s", err, out)
	}
	suite := godog.TestSuite{
		ScenarioInitializer: func(sc *godog.ScenarioContext) {
			var code int
			var output string
			invokeCommand := func(cmd *exec.Cmd) error {
				b, err := cmd.CombinedOutput()
				output, code = string(b), 0
				if err == nil {
					return nil
				}
				var exit *exec.ExitError
				if errors.As(err, &exit) {
					code = exit.ExitCode()
					return nil
				}
				return err
			}
			invoke := func(args ...string) error {
				return invokeCommand(exec.Command(bin, args...))
			}
			sc.Step(`^I invoke Orein with "([^"]*)"$`, func(arg string) error {
				return invoke(arg)
			})
			sc.Step(`^I run the retry-counter script$`, func() error {
				return invoke("run", "--script", "../fixtures/failed-check.json")
			})
			sc.Step(`^I evaluate the read-only fixture with the false-success control$`, func() error {
				return invoke("eval", "--fixture", "read-only", "--variant", "control")
			})
			sc.Step(`^I compare the tool surfaces on an ambiguous edit$`, func() error {
				return invoke("eval", "--fixture", "ambiguous-edit", "--variant", "tools", "--seed", "7")
			})
			sc.Step(`^I compare context modes on a tiny-window coding task$`, func() error {
				return invoke("eval", "--fixture", "retry-counter", "--variant", "context", "--seed", "8")
			})
			sc.Step(`^I request a journal branch without a checkpoint$`, func() error {
				fixtureRepo := fixture.NewRepo(t)
				root := t.TempDir()
				return invokeCommand(fixtureRepo.Command(bin, "run", "--script", "../fixtures/failed-check.json",
					"--trusted-fixture", fixtureRepo.Dir, "--parent-journal", filepath.Join(root, "parent.jsonl"),
					"--journal", filepath.Join(root, "child.jsonl")))
			})
			sc.Step(`^I compare mock issue write denials$`, func() error {
				return invokeCommand(exec.Command(issueBin, "compare", "--fixture", "write-denied", "--seed", "10"))
			})
			sc.Step(`^I resume a completed scripted run with a torn journal tail$`, func() error {
				path := filepath.Join(t.TempDir(), "run.jsonl")
				if err := invoke("run", "--script", "../fixtures/failed-check.json", "--journal", path); err != nil {
					return err
				}
				if code != 3 {
					return fmt.Errorf("scripted run did not record its failed check: exit %d", code)
				}
				file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
				if err != nil {
					return err
				}
				_, err = file.WriteString(`{"version":1`)
				if err := errors.Join(err, file.Close()); err != nil {
					return err
				}
				return invoke("resume", path)
			})
			sc.Step(`^I select the OpenAI provider with no credential in the parent$`, func() error {
				cmd := exec.Command(bin, "run", "--openai", "--task", "Inspect the fixture", "--trusted-fixture", t.TempDir())
				cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}
				return invokeCommand(cmd)
			})
			var repo fixture.Repo
			var candidateJournal string
			sc.Step(`^I verify a fixture candidate$`, func() error {
				repo = fixture.NewRepo(t)
				candidateJournal = filepath.Join(t.TempDir(), "run.jsonl")
				return invokeCommand(repo.Command(bin, "run", "--script", "../fixtures/failed-check.json",
					"--trusted-fixture", repo.Dir, "--check", fixture.CandidateCheck, "--candidate", "--journal", candidateJournal))
			})
			sc.Step(`^I inspect the candidate patch$`, func() error {
				return invokeCommand(repo.Command(bin, "inspect", "--patch", candidateJournal))
			})
			sc.Step(`^I run a fixture Bash proposal without a terminal$`, func() error {
				repo = fixture.NewRepo(t)
				return invokeCommand(repo.Command(bin, "run", "--script", "../fixtures/proposed-bash.json", "--trusted-fixture", repo.Dir))
			})
			sc.Step(`^the fixture counter is unchanged$`, func() error {
				data, err := os.ReadFile(filepath.Join(repo.Dir, "counter.txt"))
				if err != nil {
					return err
				}
				if string(data) != "original\n" || repo.Git(t, "status", "--porcelain") != "" {
					return fmt.Errorf("original fixture changed: %q", data)
				}
				return nil
			})
			sc.Step(`^the exit code is (\d+)$`, func(want int) error {
				if code != want {
					return fmt.Errorf("exit code %d, want %d", code, want)
				}
				return nil
			})
			sc.Step(`^the output contains "([^"]*)"$`, func(want string) error {
				if !strings.Contains(output, want) {
					return fmt.Errorf("output %q lacks %q", output, want)
				}
				return nil
			})
		},
		Options: &godog.Options{Format: "progress", Paths: []string{"features"}, TestingT: t, Strict: true},
	}
	if status := suite.Run(); status != 0 {
		t.Fatalf("Godog returned %d", status)
	}
}
