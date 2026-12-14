package acceptance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/owenHochwald/orein/internal/harness"
	"github.com/owenHochwald/orein/test/fixture"
)

func TestOperatorCanQueueWhileFixtureCheckIsInFlight(t *testing.T) {
	bin, repo := buildCLI(t), fixture.NewRepo(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "run.jsonl")
	mailbox := filepath.Join(dir, "mailbox.jsonl")
	ready, release := filepath.Join(dir, "ready"), filepath.Join(dir, "release")
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
	check := "set -eu\nprintf 'effect\\n' >> counter.txt\n: > " + quote(ready) +
		"\nwhile ! test -f " + quote(release) + "; do /bin/sleep 0.01; done\ncat counter.txt"

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "run", "--script", "../fixtures/failed-check.json",
		"--trusted-fixture", repo.Dir, "--check", check, "--journal", path, "--steering", mailbox)
	cmd.Env = repo.Command(bin).Env
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 3 * time.Second
	type runResult struct {
		out []byte
		err error
	}
	finished := make(chan runResult, 1)
	go func() {
		out, err := cmd.CombinedOutput()
		finished <- runResult{out, err}
	}()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		select {
		case early := <-finished:
			t.Fatalf("check did not stay in flight: %v, %s", early.err, early.out)
		case <-ctx.Done():
			t.Fatal("check did not reach its durable effect")
		case <-ticker.C:
		}
	}
	for i, args := range [][]string{
		{"steer", mailbox, "Keep the retry diagnostic"},
		{"steer", "--follow-up", mailbox, "Summarize the retry check"},
	} {
		out, err := repo.Command(bin, args...).CombinedOutput()
		var queued harness.SteeringMessage
		if err != nil || json.Unmarshal(out, &queued) != nil || queued.Sequence != uint64(i+1) {
			t.Fatalf("queue entry %d: %v, %s", i+1, err, out)
		}
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	result := <-finished
	if exitCode(result.err) != 2 || bytes.Count(result.out, []byte(`"output":"original\neffect\n"`)) != 1 {
		t.Fatalf("fixture effect was interrupted or repeated: %v, %s", result.err, result.out)
	}
	var order []harness.EventKind
	for line := range bytes.SplitSeq(bytes.TrimSpace(result.out), []byte{'\n'}) {
		var event harness.Event
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatalf("invalid event: %v, %s", err, line)
		}
		order = append(order, event.Kind)
	}
	want := []harness.EventKind{harness.EventSession, harness.EventTurn, harness.EventIntent,
		harness.EventResult, harness.EventSteering, harness.EventSteering, harness.EventTurn}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("durable effect was not completed before steering: %v", order)
	}
	out, err := repo.Command(bin, "resume", path).CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte(`"steering_delivered":2`)) || repo.Git(t, "status", "--porcelain") != "" {
		t.Fatalf("operator messages were not durable or fixture leaked: %v, %s", err, out)
	}
	out, err = repo.Command(bin, "steer", mailbox, "late").CombinedOutput()
	if exitCode(err) != 1 || !bytes.Contains(out, []byte("sealed")) {
		t.Fatalf("finished run accepted new messages: %v, %s", err, out)
	}
}
