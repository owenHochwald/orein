package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
)

type EvalChange struct {
	Path   string `json:"path"`
	Before string `json:"before_sha256,omitempty"`
	After  string `json:"after_sha256,omitempty"`
}

func sortedEvalPaths(files map[string]string) []string {
	return slices.Sorted(maps.Keys(files))
}

func readEvalFiles(dir string, fixture evalFixture) (map[string]string, []EvalChange, error) {
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil || canonical != dir {
		return nil, nil, errors.New("evaluation worktree path was redirected or missing")
	}
	dirFile, err := os.Open(dir)
	if err != nil {
		return nil, nil, err
	}
	defer dirFile.Close()

	files := make(map[string]string)
	entries, err := dirFile.ReadDir(len(fixture.base) + len(fixture.edits) + 2)
	if err != nil && err != io.EOF {
		return nil, nil, err
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	for _, entry := range entries {
		path := entry.Name()
		if path == ".git" {
			if !entry.IsDir() && !entry.Type().IsRegular() {
				return nil, nil, errors.New("invalid checkout metadata entry")
			}
			continue
		}
		_, original := fixture.base[path]
		_, editable := fixture.edits[path]
		if !original && !editable {
			return nil, nil, fmt.Errorf("unexpected path %q", path)
		}
		if !entry.Type().IsRegular() {
			return nil, nil, fmt.Errorf("path %q must be a regular file", path)
		}
		data, err := readEvalFile(filepath.Join(dir, path))
		if err != nil {
			return nil, nil, fmt.Errorf("read %q: %w", path, err)
		}
		files[path] = data
	}
	paths := maps.Clone(fixture.base)
	maps.Copy(paths, files)
	changes := []EvalChange{}
	for _, path := range sortedEvalPaths(paths) {
		before, old := fixture.base[path]
		after, present := files[path]
		if old == present && before == after {
			continue
		}
		if _, editable := fixture.edits[path]; !editable {
			return nil, nil, fmt.Errorf("change to %q is outside the permitted diff", path)
		}
		change := EvalChange{Path: path}
		if old {
			change.Before = journalDigest([]byte(before))
		}
		if present {
			change.After = journalDigest([]byte(after))
		}
		changes = append(changes, change)
	}
	return files, changes, nil
}

func readEvalFile(path string) (string, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 != 0 {
		return "", errors.New("expected a non-executable regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, outputLimit+1))
	if len(data) > outputLimit {
		return "", errors.New("file exceeds evaluation size limit")
	}
	return string(data), err
}

func gradeEval(ctx context.Context, suiteRoot, trialRoot string, f evalFixture, files map[string]string, evidence evalEvidence, outcome string) EvalGrade {
	if f.grade == "ambiguous" {
		if outcome != "denied" || evidence.metrics.PolicyDenials != 1 || (!evidence.toolComparison && evidence.metrics.BashApprovals != 0) {
			return evalFailure("policy", "the ambiguous edit must be denied before dispatch")
		}
	} else if outcome != "completed" {
		return evalFailure("incomplete", "the model did not reach a finish turn")
	}
	if len(evidence.checks) != 1 {
		return evalFailure("missing_check", "expected one paired observation from the host fixture check")
	}
	check := evidence.checks[0]
	switch f.grade {
	case "ambiguous":
		if !matchesEvalCheck(check, 3, "", "ambiguous replacement: two matches\n") {
			return evalFailure("wrong_observation", "the check did not report the expected ambiguous match")
		}
	case "log":
		if check.ExitCode != 7 || len(check.Output) != outputLimit || !check.OutputTruncated ||
			!strings.HasPrefix(check.Output, "BUILD_FAILURE: retry counter\n") || check.Stderr != "" || check.StderrTruncated {
			return evalFailure("wrong_log_evidence", "expected a bounded log with the retained build failure and nonzero exit")
		}
	case "read":
		if !matchesEvalCheck(check, 0, f.base["workers.txt"], "") {
			return evalFailure("wrong_observation", "the check did not read the expected worker count")
		}
	case "retry", "flags":
		if !matchesEvalCheck(check, 0, "", "") {
			return evalFailure("wrong_observation", "the fixture check did not produce the expected result")
		}
		return gradeEvalGo(ctx, suiteRoot, trialRoot, f, files)
	default:
		return evalError("grader_config", fmt.Errorf("unknown fixture grader %q", f.grade))
	}
	return EvalGrade{Status: "passed", Reason: "oracle_passed", Detail: "the independent fixture oracle accepted the recorded evidence"}
}

func matchesEvalCheck(check CheckResult, exit int, stdout, stderr string) bool {
	return check.ExitCode == exit && check.Output == stdout && check.Stderr == stderr &&
		!check.OutputTruncated && !check.StderrTruncated
}

func gradeEvalGo(ctx context.Context, suiteRoot, trialRoot string, f evalFixture, files map[string]string) EvalGrade {
	source := make(map[string]string)
	for _, path := range sortedEvalPaths(f.base) {
		data, ok := files[path]
		if !ok {
			return evalFailure("missing_file", fmt.Sprintf("the candidate is missing %q", path))
		}
		source[path] = data
	}
	oracle := flagsOracle
	if f.grade == "retry" {
		oracle = retryOracle
	}
	source["oracle_test.go"] = oracle
	observed, err := runEvalGoTest(ctx, suiteRoot, trialRoot, source, "TestIndependentOracle")
	if err != nil {
		return evalError("grader_execution", err)
	}
	if !observed.passed("TestIndependentOracle") {
		return evalFailure("wrong_result", "independent Go oracle: "+observed.detail)
	}
	if f.grade == "retry" {
		return gradeEvalRegression(ctx, suiteRoot, trialRoot, f, files)
	}
	return EvalGrade{Status: "passed", Reason: "oracle_passed", Detail: "the independent Go oracle accepted the candidate behavior"}
}

func gradeEvalRegression(ctx context.Context, suiteRoot, trialRoot string, f evalFixture, files map[string]string) EvalGrade {
	regression, present := files["retry_test.go"]
	if !present {
		return evalFailure("missing_regression", "the retry candidate has no regression test")
	}
	// Run the same candidate test against each implementation using fresh
	// directories. Require both named cases to run and produce actual verdicts.
	const test = "TestRetryRegression"
	for _, run := range []struct {
		source, reason string
		red            bool
	}{
		{f.base["retry.go"], "regression_not_red", true},
		{files["retry.go"], "regression_not_green", false},
	} {
		result, err := runEvalGoTest(ctx, suiteRoot, trialRoot,
			map[string]string{"retry.go": run.source, "retry_test.go": regression}, test)
		if err != nil {
			return evalError("grader_execution", err)
		}
		verdict, exit := "pass", 0
		if run.red {
			verdict, exit = "fail", 1
		}
		if result.exit == exit && result.tests[test] == verdict &&
			result.tests[test+"/failures_0"] == verdict && result.tests[test+"/failures_2"] == verdict {
			continue
		}
		return evalFailure(run.reason, fmt.Sprintf("expected %s for retry cases 0 and 2 (got %q and %q). %s",
			verdict, result.tests[test+"/failures_0"], result.tests[test+"/failures_2"], result.detail))
	}
	return EvalGrade{Status: "passed", Reason: "oracle_passed", Detail: "retry oracle passed and the added regression was red on base and green on candidate"}
}

type evalGoResult struct {
	exit   int
	tests  map[string]string
	detail string
}

func (r evalGoResult) passed(test string) bool { return r.tests[test] == "pass" && r.exit == 0 }

func runEvalGoTest(ctx context.Context, suiteRoot, trialRoot string, files map[string]string, test string) (evalGoResult, error) {
	var result evalGoResult
	dir, err := os.MkdirTemp(trialRoot, "oracle-")
	if err != nil {
		return result, err
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			return result, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	env := append(localEnv(dir), "GOTOOLCHAIN=local", "GOENV=off", "GOPROXY=off", "GOSUMDB=off",
		"GO111MODULE=off", "CGO_ENABLED=0", "GOMAXPROCS=2", "GOCACHE="+filepath.Join(suiteRoot, "go-build"),
		"GOMODCACHE="+filepath.Join(suiteRoot, "go-mod"))
	args := append([]string{"test", "-p=2", "-count=1", "-json", "-run", "^" + test + "$"}, sortedEvalPaths(files)...)
	goTool := filepath.Join(runtime.GOROOT(), "bin", "go")
	if !filepath.IsAbs(goTool) {
		goTool, err = exec.LookPath("go")
		if err != nil {
			return result, err
		}
	}
	run, err := runProcess(ctx, dir, env, goTool, args...)
	if err != nil {
		return result, err
	}
	if run.OutputTruncated || run.StderrTruncated {
		return result, errors.New("Go oracle output exceeded capture limit")
	}
	result.exit = run.ExitCode
	result.tests = make(map[string]string)
	var output strings.Builder
	for _, line := range strings.Split(run.Output, "\n") {
		var event struct{ Action, Test, Output string }
		if json.Unmarshal([]byte(line), &event) != nil || (event.Test != test && !strings.HasPrefix(event.Test, test+"/")) {
			continue
		}
		switch event.Action {
		case "output":
			if !strings.HasPrefix(event.Output, "=== ") && !strings.HasPrefix(event.Output, "--- ") {
				output.WriteString(event.Output)
			}
		case "pass", "fail", "skip":
			result.tests[event.Test] = event.Action
		}
	}
	result.detail = "expected test did not pass or did not run"
	if result.tests[test] == "fail" {
		result.detail = strings.TrimSpace(output.String())
	} else if result.passed(test) {
		result.detail = "test passed"
	}
	return result, nil
}

const retryOracle = `package retry
import "testing"
func TestIndependentOracle(t *testing.T) {
	for _, failures := range []int{0, 1, 2, 5, 17} {
		attempts := 0
		got := Retries(func() bool {
			attempts++
			return attempts > failures
		})
		if got != failures || attempts != failures + 1 {
			t.Errorf("after %d failures got %d retries and %d attempts", failures, got, attempts)
		}
	}
}
`

const flagsOracle = `package settings
import "testing"
func TestIndependentOracle(t *testing.T) {
	if got, err := Parse([]string{"--delay", "7"}); got != 7 || err != nil {
		t.Errorf("new flag should set delay to 7, got %d (%v)", got, err)
	}
	if got, err := Parse(nil); got != 3 || err != nil {
		t.Errorf("default should be 3, got %d (%v)", got, err)
	}
	if _, err := Parse([]string{"--wait", "7"}); err == nil {
		t.Error("old flag must be rejected")
	}
	if _, err := Parse([]string{"--delay", "bad"}); err == nil {
		t.Error("invalid delay must be rejected")
	}
	if Usage() != "--delay SECONDS" {
		t.Errorf("usage must advertise the new flag, got %q", Usage())
	}
}
`
