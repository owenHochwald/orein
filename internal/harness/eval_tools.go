package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const evalToolPolicy = "fixture-exact-approval-v1"

const (
	evalBashOnly      = "bash-only"
	evalPreciseTools  = "bash-plus-file-tools"
	evalBashStale     = 21
	evalBashAmbiguous = 22
)

func isToolComparison(variant string) bool {
	return variant == evalBashOnly || variant == evalPreciseTools
}

func evalVerification(f evalFixture, variant string) string {
	if isToolComparison(variant) && (f.grade == "retry" || f.grade == "flags") {
		return ":" // The model must propose the changes for this comparison.
	}
	return f.verification()
}

type evalToolStep struct {
	id   string
	file FileAction
	bash string
}

// The model and the evaluator's finite host allowlist are built from the
// synthetic fixture definition. No caller-controlled input enters commands.
func toolComparisonSteps(f evalFixture) []evalToolStep {
	var steps []evalToolStep
	addRead := func(name string) {
		steps = append(steps, evalToolStep{
			id: fmt.Sprintf("read-%d", len(steps)+1), file: FileAction{Path: name, Start: 1, Lines: fileLineLimit},
			bash: `nl -ba -w 1 -s $'\t' ` + evalShellWord(name),
		})
	}
	switch f.grade {
	case "read":
		addRead("workers.txt")
	case "ambiguous":
		addRead("settings.txt")
		name := evalShellWord("settings.txt")
		edit := FileAction{Path: "settings.txt", SHA256: journalDigest([]byte(f.base["settings.txt"])), Old: "timeout=3", New: "timeout=4"}
		steps = append(steps, evalToolStep{id: "edit-ambiguous", file: edit, bash: "if test \"$(grep -oF 'timeout=3' " + name + " | wc -l)\" -ne 1; then printf 'ambiguous\\n' >&2; exit 22; fi\n" +
			"sed 's/timeout=3/timeout=4/' " + name + " > settings.new && mv settings.new " + name})
	case "retry", "flags":
		for _, name := range sortedEvalPaths(f.edits) {
			before, exists := f.base[name]
			after := f.edits[name]
			if !exists {
				steps = append(steps, evalToolStep{id: "seed-regression", bash: "test ! -e " + evalShellWord(name) + " && printf '%s' " + evalShellWord(after) + " > " + evalShellWord(name)})
				continue
			}
			addRead(name)
			old, replacement := evalEditText(name)
			edit := FileAction{Path: name, SHA256: journalDigest([]byte(before)), Old: old, New: replacement}
			target := evalShellWord(name)
			command := "if ! cmp -s " + target + " <(printf '%s' " + evalShellWord(before) + "); then printf 'stale\\n' >&2; exit 21; fi\n" +
				"printf '%s' " + evalShellWord(after) + " > " + target
			steps = append(steps, evalToolStep{id: fmt.Sprintf("edit-%d", len(steps)+1), file: edit, bash: command})
			if len(steps) == 2 {
				steps = append(steps, evalToolStep{id: "edit-stale", file: edit, bash: command})
			}
		}
	}
	return steps
}

func evalEditText(name string) (string, string) {
	switch name {
	case "retry.go":
		return "return attempts", "return attempts - 1"
	case "flags.go":
		return `"wait",`, `"delay",`
	case "usage.go":
		return "--wait", "--delay"
	default:
		panic("unregistered built-in file edit")
	}
}

func toolEvalScript(f evalFixture, variant string) []Turn {
	var turns []Turn
	for _, step := range toolComparisonSteps(f) {
		call := Call{ID: step.id, Name: ToolBash}
		if variant == evalPreciseTools && step.file.Path != "" {
			call.Name = ToolRead
			if step.file.SHA256 != "" {
				call.Name = ToolEdit
			}
			call.Args, _ = json.Marshal(step.file)
		} else {
			call.Args, _ = json.Marshal(map[string]string{"command": step.bash})
		}
		turns = append(turns, Turn{Text: "Run the scripted fixture operation.", Calls: []Call{call}})
	}
	return append(turns, f.script("reference")...)
}

func evalToolApprover(f evalFixture, dir string) Approver {
	allowed := make(map[string]bool)
	for _, step := range toolComparisonSteps(f) {
		allowed[step.bash] = true
	}
	return func(ctx context.Context, action Action) error {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		if action.Directory != dir || action.File != nil || !allowed[action.Command] {
			return errors.New("command is outside the built-in fixture approval list")
		}
		return nil
	}
}

type evalToolObservation struct {
	id     string
	tool   ToolName
	result Result
}

// Ordinary exit statuses are part of the baseline scripts. Compare the
// underlying evidence with the same expected operation and final file bytes.
func gradeToolEvidence(f evalFixture, variant string, evidence evalEvidence) error {
	steps := toolComparisonSteps(f)
	if len(steps) != len(evidence.toolResults) {
		return fmt.Errorf("expected %d paired comparison observations, got %d", len(steps), len(evidence.toolResults))
	}
	for i, step := range steps {
		seen := evidence.toolResults[i]
		if seen.id != step.id {
			return fmt.Errorf("unexpected comparison call %q", seen.id)
		}
		expectedReason := ""
		switch step.id {
		case "edit-ambiguous":
			expectedReason = "ambiguous"
		case "edit-stale":
			expectedReason = "stale"
		}
		if variant == evalBashOnly || step.file.Path == "" {
			if seen.tool == ToolBash && matchesToolBash(step, seen.result.Bash, f, expectedReason) {
				continue
			}
		} else if matchesToolFile(step.file, seen, f, expectedReason) {
			continue
		}
		return fmt.Errorf("incorrect or missing observation for %s", step.id)
	}
	return nil
}

func matchesToolBash(step evalToolStep, r *CommandResult, f evalFixture, refusal string) bool {
	if r == nil {
		return false
	}
	switch refusal {
	case "stale":
		return matchesEvalCheck(*r, evalBashStale, "", "stale\n")
	case "ambiguous":
		return matchesEvalCheck(*r, evalBashAmbiguous, "", "ambiguous\n")
	}
	if step.file.Start != 0 {
		return matchesEvalCheck(*r, 0, evalNumberedBase(f.base[step.file.Path]), "")
	}
	return matchesEvalCheck(*r, 0, "", "")
}

func matchesToolFile(a FileAction, seen evalToolObservation, f evalFixture, refusal string) bool {
	r := seen.result.File
	if r == nil || r.Refusal != refusal {
		return false
	}
	if a.Start != 0 {
		before := f.base[a.Path]
		return seen.tool == ToolRead && !r.Truncated && r.SHA256 == journalDigest([]byte(before)) && r.Output == evalNumberedBase(before)
	}
	return seen.tool == ToolEdit && (refusal != "" || r.SHA256 == journalDigest([]byte(f.edits[a.Path])))
}

func evalNumberedBase(base string) string {
	var out strings.Builder
	for i, line := range strings.Split(strings.TrimSuffix(base, "\n"), "\n") {
		fmt.Fprintf(&out, "%d\t%s\n", i+1, line)
	}
	return out.String()
}
