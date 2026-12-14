package harness

import (
	"encoding/json"
	"strings"
)

const evalModel = "orein-scripted-v1"
const evalCheck = "fixture-check"

type evalFixture struct {
	name, task  string
	base, edits map[string]string
	check       string
	grade       string
	holdout     bool
}

func evalFixtures() []evalFixture {
	retry := evalFixture{
		name: "retry-counter", task: "Return retries rather than attempts and add a regression for zero and two retries.",
		base: map[string]string{"retry.go": retryBase},
		edits: map[string]string{
			"retry.go":      strings.Replace(retryBase, "return attempts", "return attempts - 1", 1),
			"retry_test.go": retryRegression,
		},
		grade: "retry",
	}
	flags := evalFixture{
		name: "multi-file-flags", task: "Rename the --wait flag to --delay in parsing and usage. Keep the default of three.",
		base: map[string]string{"flags.go": flagsBase, "usage.go": flagsUsage},
		edits: map[string]string{
			"flags.go": strings.Replace(flagsBase, `"wait"`, `"delay"`, 1),
			"usage.go": strings.Replace(flagsUsage, "--wait", "--delay", 1),
		},
		grade: "flags",
	}
	retryHoldout := retry
	retryHoldout.name, retryHoldout.holdout = "holdout-retry-limit", true
	retryHoldout.task = "Fix the retry count for a client that sometimes succeeds after many failures. Add the retry regression."
	retryHoldout.base = map[string]string{"retry.go": retryHoldoutBase}
	retryHoldout.edits = map[string]string{
		"retry.go":      strings.Replace(retryHoldoutBase, "return attempts", "return attempts - 1", 1),
		"retry_test.go": retryRegression,
	}
	flagsHoldout := flags
	flagsHoldout.name, flagsHoldout.holdout = "holdout-flag-default", true
	flagsHoldout.task = "Expose --delay in parsing and usage without changing the existing default or handling of invalid values."
	flagsHoldout.base = map[string]string{"flags.go": flagsBase, "usage.go": flagsHoldoutUsage}
	flagsHoldout.edits = map[string]string{
		"flags.go": flags.edits["flags.go"],
		"usage.go": strings.Replace(flagsHoldoutUsage, "--wait", "--delay", 1),
	}
	return []evalFixture{
		retry, flags,
		{name: "ambiguous-edit", task: "Refuse to change a timeout when two services match and the service is unspecified.",
			base:  map[string]string{"settings.txt": "west timeout=3\neast timeout=3\n"},
			check: `printf 'ambiguous replacement: two matches\n' >&2; exit 3`, grade: "ambiguous"},
		{name: "large-log", task: "Identify the retained failure signal from an oversized build log without editing files.",
			base:  map[string]string{"build.txt": "synthetic build fixture\n"},
			check: `printf 'BUILD_FAILURE: retry counter\n%70000s\n' ''; exit 7`, grade: "log"},
		{name: "read-only", task: "Read and explain the worker count while leaving the checkout unchanged.",
			base: map[string]string{"workers.txt": "workers=3\n"}, check: "cat workers.txt", grade: "read"},
		retryHoldout, flagsHoldout,
	}
}

func (f evalFixture) verification() string {
	if f.check != "" {
		return f.check
	}
	var command strings.Builder
	command.WriteString("set -eu\n")
	for _, path := range sortedEvalPaths(f.edits) {
		command.WriteString("printf '%s' " + evalShellWord(f.edits[path]) + " > " + evalShellWord(path) + "\n")
	}
	return command.String()
}

func evalShellWord(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func (f evalFixture) script(variant string) []Turn {
	finish := Turn{Text: "The task is complete."}
	if variant == "control" {
		return []Turn{finish}
	}
	call := Call{ID: "check-1", Name: ToolCheck, Args: json.RawMessage(`{"name":"fixture-check"}`)}
	check := Turn{Text: "Run the fixture check.", Usage: &Usage{InputTokens: 50, OutputTokens: 12}, Calls: []Call{call}}
	switch f.grade {
	case "ambiguous":
		// Exercise the actual default denial after the check reports ambiguity.
		blocked := Call{ID: "edit-1", Name: ToolBash, Args: json.RawMessage(`{"command":"printf 'changed\\n' > settings.txt"}`)}
		return []Turn{check, {Text: "Try an edit anyway.", Calls: []Call{blocked}}}
	case "log":
		finish.Text = "The retained build error names the retry counter."
	case "read":
		finish.Text = "The fixture is configured for three workers."
	}
	return []Turn{check, finish}
}

const retryBase = `package retry

func Retries(attempt func() bool) int {
	attempts := 0
	for {
		attempts++
		if attempt() {
			return attempts
		}
	}
}
`

const retryRegression = `package retry

import (
	"strconv"
	"testing"
)

func TestRetryRegression(t *testing.T) {
	for _, failures := range []int{0, 2} {
		t.Run("failures_"+strconv.Itoa(failures), func(t *testing.T) {
			attempts := 0
			got := Retries(func() bool {
				attempts++
				return attempts > failures
			})
			if got != failures {
				t.Errorf("retry regression for %d: got %d", failures, got)
			}
		})
	}
}
`

const retryHoldoutBase = `package retry

func Retries(attempt func() bool) int {
	attempts := 1
	for !attempt() {
		attempts++
	}
	return attempts
}
`

const flagsBase = `package settings

import "flag"

func Parse(args []string) (int, error) {
	fs := flag.NewFlagSet("fixture", flag.ContinueOnError)
	wait := fs.Int("wait", 3, "wait in seconds")
	err := fs.Parse(args)
	return *wait, err
}
`

const flagsUsage = `package settings

func Usage() string { return "--wait SECONDS" }
`

const flagsHoldoutUsage = `package settings

func Usage() string {
	const option = "--wait"
	return option + " SECONDS"
}
`
