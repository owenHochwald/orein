package acceptance

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/owenHochwald/orein/internal/issueexperiment"
)

func buildIssueExperiment(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "issue-experiment")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/issue-experiment").CombinedOutput(); err != nil {
		t.Fatalf("build issue experiment: %v\n%s", err, out)
	}
	return bin
}

func TestIssueExperimentComparesReadOnlyAdaptersAndFailureModes(t *testing.T) {
	bin := buildIssueExperiment(t)
	dir := t.TempDir()
	run := func(args ...string) issueexperiment.Report {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = dir
		cmd.Env = []string{"LANG=C"}
		out, err := cmd.CombinedOutput()
		var report issueexperiment.Report
		if err != nil || json.Unmarshal(out, &report) != nil {
			t.Fatalf("comparison failed: %v, %.2000s", err, out)
		}
		for i := range report.Trials {
			report.Trials[i].Latency = 0
		}
		return report
	}
	report := run("compare", "--seed", "10")
	if report.Passed != 36 || report.Failed != 0 || report.Errors != 0 || len(report.Trials) != 36 ||
		report.FixtureSHA256 == "" || !reflect.DeepEqual(report, run("compare", "--seed", "10")) {
		t.Fatal("same-seed comparison was incomplete or irreproducible")
	}
	var samePayload string
	var successes int
	outcomes := map[string]map[string]int{"cli": {}, "native": {}, "mcp": {}}
	for _, trial := range report.Trials {
		if trial.Holdout || trial.Grade != "passed" || trial.ContextBytes <= 0 || trial.ContextSHA256 == "" {
			t.Fatalf("missing trial evidence: %+v", trial)
		}
		outcomes[trial.Adapter][string(trial.Observed)]++
		if trial.Observed == "ok" {
			successes++
			if samePayload == "" {
				samePayload = trial.PayloadSHA256
			}
			if trial.PayloadSHA256 == "" || samePayload != trial.PayloadSHA256 {
				t.Fatalf("issue payload differs across adapters: %+v", trial)
			}
		} else if trial.PayloadSHA256 != "" {
			t.Fatalf("refusal exposed issue data: %+v", trial)
		}
		switch trial.Adapter {
		case "native":
			if trial.FromChildBytes != 0 || trial.ToChildBytes != 0 || trial.RPCMessages != 0 {
				t.Fatalf("native lookup unexpectedly crossed a process boundary: %+v", trial)
			}
		case "cli":
			if trial.FromChildBytes <= 0 || trial.ToChildBytes != 0 || trial.RPCMessages != 0 {
				t.Fatalf("CLI transport evidence was wrong: %+v", trial)
			}
		case "mcp":
			if trial.FromChildBytes <= 0 || trial.ToChildBytes <= 0 || trial.RPCMessages != 7 {
				t.Fatalf("MCP lifecycle evidence was wrong: %+v", trial)
			}
		}
	}
	for adapter, got := range outcomes {
		for _, outcome := range []string{"ok", "not_found", "invalid_id", "denied"} {
			if got[outcome] != 3 {
				t.Fatalf("%s returned %v", adapter, got)
			}
		}
	}
	if successes != 9 {
		t.Fatalf("got %d successful lookups, want 9", successes)
	}
	for _, fixture := range []string{"holdout-flags", "holdout-csv"} {
		if held := run("compare", "--fixture", fixture); held.Passed != 9 || held.Failed != 0 || held.Errors != 0 || !held.Trials[0].Holdout {
			t.Fatalf("holdout %q: %+v", fixture, held)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("read-only comparison changed caller directory: %v, %v", entries, err)
	}
}

func TestMockMCPWrapperSupportsIndependentStdioClient(t *testing.T) {
	bin := buildIssueExperiment(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "mcp")
	cmd.Env = []string{"LANG=C"}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = input.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	lines := bufio.NewScanner(output)
	send := func(line string) {
		t.Helper()
		if _, err := io.WriteString(input, line+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	receive := func(id string) map[string]json.RawMessage {
		t.Helper()
		var message map[string]json.RawMessage
		if !lines.Scan() || json.Unmarshal(lines.Bytes(), &message) != nil ||
			string(message["jsonrpc"]) != `"2.0"` || string(message["id"]) != `"`+id+`"` {
			t.Fatalf("unexpected MCP response for %q: %q, %v", id, lines.Text(), lines.Err())
		}
		return message
	}
	// This raw client intentionally uses string IDs and the compatibility
	// text result. The comparison client uses numeric IDs and structured data.
	send(`{"jsonrpc":"2.0","id":"start","method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"raw-test-client","version":"1"}}}`)
	start := receive("start")
	if !bytes.Contains(start["result"], []byte(`"protocolVersion":"2025-11-25"`)) ||
		!bytes.Contains(start["result"], []byte(`"tools":{}`)) {
		t.Fatalf("unexpected negotiation: %s", start["result"])
	}
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	send(`{"jsonrpc":"2.0","id":"list","method":"tools/list"}`)
	list := receive("list")
	if !bytes.Contains(list["result"], []byte(`"readOnlyHint":true`)) ||
		bytes.Count(list["result"], []byte(`"name":`)) != 1 {
		t.Fatalf("unexpected tool discovery: %s", list["result"])
	}
	send(`{"jsonrpc":"2.0","id":"write","method":"tools/call","params":{"name":"issue_update","arguments":{"id":17}}}`)
	denied := receive("write")
	if denied["result"] != nil || !bytes.Contains(denied["error"], []byte(`"code":-32602`)) {
		t.Fatalf("write did not receive protocol denial: %s", denied)
	}
	send(`{"jsonrpc":"2.0","id":"read","method":"tools/call","params":{"name":"issue_get","arguments":{"id":17}}}`)
	read := receive("read")
	var payload struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		Structured json.RawMessage `json:"structuredContent"`
	}
	if json.Unmarshal(read["result"], &payload) != nil || len(payload.Content) != 1 ||
		payload.Content[0].Text != string(payload.Structured) {
		t.Fatalf("text and structured results did not agree: %s", read["result"])
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	if lines.Scan() || lines.Err() != nil {
		t.Fatalf("unexpected MCP output during shutdown: %s, %v", lines.Text(), lines.Err())
	}
	if err := cmd.Wait(); err != nil || stderr.Len() != 0 {
		t.Fatalf("MCP shutdown: %v, %s", err, stderr.String())
	}
	out, err := exec.Command(bin, "cli", "get", "17").Output()
	if err != nil || strings.TrimSpace(string(out)) != payload.Content[0].Text {
		t.Fatalf("independent client did not read the CLI payload: %v, %s", err, out)
	}
}
