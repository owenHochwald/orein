// Command mutation verifies deliberately changed domain behavior against unit tests.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func test(overlay string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	args := []string{"test", "-count=1", "-json", "-timeout=30s", "-run", "^TestBudgetBoundaries$"}
	if overlay != "" {
		args = append(args, "-overlay="+overlay)
	}
	out, err := exec.CommandContext(ctx, "go", append(args, "./internal/harness")...).CombinedOutput()
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	return out, err
}

func run() error {
	out, err := test("")
	if err != nil || !hasEvent(out, "pass") {
		return fmt.Errorf("baseline failed or test did not run: %v\n%s", err, out)
	}
	src, err := filepath.Abs("internal/harness/budget.go")
	if err != nil {
		return err
	}
	original, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "orein-mutants-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	for _, mutant := range []struct{ name, before, after string }{
		{"reject_last_turn", "b.remaining == 0", "b.remaining <= 1"},
		{"never_spend_turn", "b.remaining--", "b.remaining += 0"},
	} {
		if strings.Count(string(original), mutant.before) != 1 {
			return fmt.Errorf("%s: stale mutation anchor", mutant.name)
		}
		target := filepath.Join(dir, mutant.name+".go")
		patched := strings.Replace(string(original), mutant.before, mutant.after, 1)
		if err := os.WriteFile(target, []byte(patched), 0o600); err != nil {
			return err
		}
		mapping, err := json.Marshal(map[string]any{"Replace": map[string]string{src: target}})
		if err != nil {
			return err
		}
		overlay := filepath.Join(dir, mutant.name+".json")
		if err := os.WriteFile(overlay, mapping, 0o600); err != nil {
			return err
		}
		out, err := test(overlay)
		if err == nil {
			return fmt.Errorf("mutant survived: %s", mutant.name)
		}
		if _, ok := err.(*exec.ExitError); !ok || !hasEvent(out, "fail") {
			return fmt.Errorf("invalid mutation result for %s: %w\n%s", mutant.name, err, out)
		}
		fmt.Println("killed:", mutant.name)
	}
	return nil
}

func hasEvent(out []byte, action string) bool {
	for _, line := range strings.Split(string(out), "\n") {
		var e struct{ Action, Test string }
		if json.Unmarshal([]byte(line), &e) == nil && e.Action == action && e.Test == "TestBudgetBoundaries" {
			return true
		}
	}
	return false
}
