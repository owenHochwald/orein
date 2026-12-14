package issueexperiment

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestNativeLookupEnforcesReadOnly(t *testing.T) {
	before := fixtureDigest()
	for _, call := range scenarios() {
		got, err := runNative(t.Context(), call.request)
		if err != nil {
			t.Fatal(err)
		}
		if err := grade(call, got.observed); err != nil {
			t.Fatalf("%s: %v", call.name, err)
		}
	}
	issue, code, err := nativeCall(t.Context(), request{Name: "issue_update", Args: lookupArgs{ID: 17}})
	if err != nil || code != deniedIssue || issue.ID != 0 || fixtureDigest() != before {
		t.Fatalf("write proposal crossed the read-only gate: %+v, %s, %v", issue, code, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err = nativeCall(ctx, request{Name: getToolName, Args: lookupArgs{ID: 17}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled lookup dispatched: %v", err)
	}
}

func TestIndependentIssueGradeRejectsWrongEvidence(t *testing.T) {
	get := scenarios()[0]
	issue := get.issue
	issue.Body = "Count the successful attempt instead."
	cases := []struct {
		name   string
		trial  scenario
		actual observation
	}{
		{"wrong body after success", get, observation{okIssue, encode(issue)}},
		{"missing payload after success", get, observation{okIssue, nil}},
		{"expected error mislabeled", scenarios()[1], observation{invalidIssue, nil}},
		{"denial leaked issue data", scenarios()[3], observation{deniedIssue, encode(get.issue)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := grade(tc.trial, tc.actual); err == nil {
				t.Fatal("oracle accepted incorrect evidence")
			}
		})
	}
}

func TestTrialPlanPairsAllAdapters(t *testing.T) {
	one, err := trialPlan(10, "")
	two, otherErr := trialPlan(10, "")
	otherSeed, seedErr := trialPlan(11, "")
	if err != nil || otherErr != nil || seedErr != nil || !reflect.DeepEqual(one, two) || reflect.DeepEqual(one, otherSeed) ||
		len(one) != 36 {
		t.Fatalf("seed or plan mismatch: %d trials, %v, %v, %v", len(one), err, otherErr, seedErr)
	}
	type key struct {
		fixture string
		repeat  int
	}
	pairs := map[key]map[string]bool{}
	for _, trial := range one {
		p := key{trial.scenario.name, trial.repeat}
		if pairs[p] == nil {
			pairs[p] = map[string]bool{}
		}
		pairs[p][trial.adapter] = true
		if trial.scenario.holdout {
			t.Fatal("holdout appeared by default")
		}
	}
	if len(pairs) != 12 {
		t.Fatalf("unexpected number of groups: %d", len(pairs))
	}
	for _, adapters := range pairs {
		if len(adapters) != 3 {
			t.Fatalf("incomplete comparison: %v", adapters)
		}
	}
	held, err := trialPlan(10, "holdout-flags")
	if err != nil || len(held) != 9 || !held[0].scenario.holdout {
		t.Fatalf("holdout selection: %d, %v", len(held), err)
	}
}

func TestMCPRequiresCompletedInitialization(t *testing.T) {
	session := mcpSession{ids: make(map[string]bool)}
	call := `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"issue_get","arguments":{"id":17}}}`
	got := session.handle(t.Context(), []byte(call))
	if got == nil || got.Error == nil || got.Error.Code != -32002 || len(got.Result) != 0 {
		t.Fatalf("pre-initialization call got %+v", got)
	}
	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`
	if reply := session.handle(t.Context(), []byte(initialize)); reply == nil || reply.Error != nil {
		t.Fatalf("initialize got %+v", reply)
	}
	got = session.handle(t.Context(), []byte(strings.Replace(call, `"id":8`, `"id":9`, 1)))
	if got == nil || got.Error == nil || got.Error.Code != -32002 {
		t.Fatalf("call before notification got %+v", got)
	}
	if reply := session.handle(t.Context(), []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)); reply != nil {
		t.Fatal("notification emitted a response")
	}
	got = session.handle(t.Context(), []byte(strings.Replace(call, `"id":8`, `"id":10`, 1)))
	if got == nil || got.Error != nil || len(got.Result) == 0 {
		t.Fatalf("ready lookup got %+v", got)
	}
	got = session.handle(t.Context(), []byte(strings.Replace(call, `"id":8`, `"id":10`, 1)))
	if got == nil || got.Error == nil || got.Error.Code != -32600 {
		t.Fatalf("reused ID got %+v", got)
	}
}

func TestMCPMalformedPackets(t *testing.T) {
	// Bounds cover the real stdio reader, and duplicate argument keys cannot
	// silently choose a different issue.
	for _, input := range []string{strings.Repeat(" ", maxFrameBytes) + "\n", "{}"} {
		err := ServeMCP(t.Context(), strings.NewReader(input), &bytes.Buffer{})
		if err == nil {
			t.Fatalf("invalid frame with %d bytes was accepted", len(input))
		}
	}
	session := mcpSession{initialized: true, ready: true, ids: make(map[string]bool)}
	got := session.handle(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"issue_get","arguments":{"id":23,"id":17}}}`))
	if got == nil || got.Error != nil {
		t.Fatalf("bad arguments got %+v", got)
	}
	var body toolReply
	if json.Unmarshal(got.Result, &body) != nil || !body.IsError || len(body.Structured) != 0 {
		t.Fatalf("duplicate args were used: %s", got.Result)
	}
	if _, err := parseRPCReply([]byte(`{"jsonrpc":"2.0","id":14,"result":{}}`), 1); err == nil {
		t.Fatal("client accepted an unpaired response")
	}
	var capture boundedCapture
	_, _ = capture.Write(bytes.Repeat([]byte{'x'}, maxFrameBytes+1))
	if capture.buffer.Len() != maxFrameBytes || !capture.truncated {
		t.Fatal("child capture did not respect its limit")
	}
}

func TestMCPRefusesFailureEvidenceCarryingIssueData(t *testing.T) {
	for _, tc := range []struct{ name, reply string }{
		{"extra tool field", `{"jsonrpc":"2.0","id":3,"result":{"content":[{"type":"text","text":"not_found"}],"isError":true,"issue":{"id":17}}}`},
		{"extra content field", `{"jsonrpc":"2.0","id":3,"result":{"content":[{"type":"text","text":"not_found","issue":{"id":17}}],"isError":true}}`},
		{"duplicate content field", `{"jsonrpc":"2.0","id":3,"result":{"content":[{"type":"text","text":"ungraded","text":"not_found"}],"isError":true}}`},
		{"extra protocol error field", `{"jsonrpc":"2.0","id":3,"error":{"code":-32602,"message":"Unknown tool","data":"denied","issue":{"id":17}}}`},
		{"issue data in denial message", `{"jsonrpc":"2.0","id":3,"error":{"code":-32602,"message":"Unknown tool. Synthetic issue: Retry counter counts successful attempts","data":"denied"}}`},
		{"duplicate protocol error field", `{"jsonrpc":"2.0","id":3,"error":{"code":-32602,"message":"Unknown tool","data":{"id":17},"data":"denied"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply, err := parseRPCReply([]byte(tc.reply), 3)
			if err == nil {
				_, err = mcpObservation(reply)
			}
			if err == nil {
				t.Fatal("MCP failure evidence was normalized before its shape was validated")
			}
		})
	}
}
