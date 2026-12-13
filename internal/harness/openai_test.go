package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/owenHochwald/orein/test/fixture"
)

type openAITransport func(*http.Request) (*http.Response, error)

func (f openAITransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type openAIReply struct {
	status     int
	body       string
	retryAfter string
	location   string
	err        error
	readErr    error
}

type openAIReadError struct{ error }

func (r openAIReadError) Read([]byte) (int, error) { return 0, r.error }

func scriptedOpenAI(t *testing.T, replies ...openAIReply) (*openAIModel, *[][]byte) {
	t.Helper()
	requests := new([][]byte)
	model := newOpenAIModel("", openAITransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.URL.Scheme != "https" || req.URL.Host != "api.openai.com" ||
			req.URL.Path != "/v1/responses" || req.Header.Get("Content-Type") != "application/json" ||
			req.Header.Get("Authorization") != "" || req.GetBody != nil {
			t.Error("unexpected fake provider request envelope")
		}
		defer req.Body.Close()
		data, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		i := len(*requests)
		*requests = append(*requests, data)
		if i >= len(replies) {
			t.Errorf("unexpected HTTP attempt %d", i+1)
			return nil, errors.New("fake transport exhausted")
		}
		reply := replies[i]
		if reply.err != nil {
			return nil, reply.err
		}
		header := make(http.Header)
		if reply.retryAfter != "" {
			header.Set("Retry-After", reply.retryAfter)
		}
		if reply.location != "" {
			header.Set("Location", reply.location)
		}
		var body io.Reader = strings.NewReader(reply.body)
		if reply.readErr != nil {
			body = io.MultiReader(body, openAIReadError{reply.readErr})
		}
		return &http.Response{StatusCode: reply.status, Header: header, Body: io.NopCloser(body)}, nil
	}))
	model.wait = func(ctx context.Context, _ time.Duration) error { return context.Cause(ctx) }
	return model, requests
}

const openAIExampleCheck = `{"type":"function_call","id":"fc_item_01","status":"completed","call_id":"call_verify_01","name":"check","arguments":"{\"name\":\"retry-counter\"}"}`
const openAIExampleBash = `{"type":"function_call","id":"fc_item_02","call_id":"call_bash_02","name":"bash","arguments":"{\"command\":\"printf example\"}"}`
const openAIExampleReasoning = `{"type":"reasoning","id":"rs_fixture_01","summary":[],"encrypted_content":"opaque-fixture-item"}`
const openAIExampleText = `{"type":"message","id":"msg_fixture_01","role":"assistant","content":[{"type":"output_text","text":"Checking. "}]}`
const openAIExampleFinish = `{"type":"message","id":"msg_fixture_02","role":"assistant","content":[{"type":"output_text","text":"Done."}]}`

func completeOpenAIResponse(id, output, usage string) string {
	return fmt.Sprintf(`{"id":%q,"status":"completed","output":[%s]%s}`, id, output, usage)
}

func openAITestRequest() Request {
	return Request{Task: "Check retries", Check: "retry-counter", MaxOutputTokens: 256}
}

func TestOpenAIProductionTransportUsesHTTP1(t *testing.T) {
	model := newOpenAIModel("", nil)
	transport, ok := model.client.Transport.(*http.Transport)
	if !ok || transport.Protocols == nil {
		t.Fatal("provider must configure its production HTTP protocols explicitly")
	}
	protocols := transport.Protocols
	if !protocols.HTTP1() || protocols.HTTP2() || protocols.UnencryptedHTTP2() {
		t.Fatalf("provider must use HTTP/1 to keep Authorization out of HTTP/2 debug logs, got %v", protocols)
	}
}

func TestOpenAIOrderedContinuation(t *testing.T) {
	first := completeOpenAIResponse("resp_first",
		strings.Join([]string{openAIExampleReasoning, openAIExampleText, openAIExampleCheck, openAIExampleFinish, openAIExampleBash}, ","),
		`,"usage":{"input_tokens":95,"output_tokens":17,"total_tokens":112}`)
	finish := completeOpenAIResponse("resp_finish", openAIExampleFinish, "")
	model, requests := scriptedOpenAI(t, openAIReply{status: 200, body: first}, openAIReply{status: 200, body: finish})
	req := openAITestRequest()
	req.BashAvailable = true
	turn, err := model.Next(context.Background(), req)
	want := Turn{
		ResponseID: "resp_first", Text: "Checking. Done.", Usage: &Usage{InputTokens: 95, OutputTokens: 17},
		Calls: []Call{
			{ID: "call_verify_01", Name: ToolCheck, Args: json.RawMessage(`{"name":"retry-counter"}`)},
			{ID: "call_bash_02", Name: ToolBash, Args: json.RawMessage(`{"command":"printf example"}`)},
		},
	}
	if err != nil || !reflect.DeepEqual(turn, want) {
		t.Fatalf("turn = %+v, %v; want %+v", turn, err, want)
	}
	encoded, err := json.Marshal(turn)
	if err != nil || bytes.Contains(encoded, []byte("opaque-fixture-item")) || bytes.Contains(encoded, []byte("fc_item_")) {
		t.Fatalf("provider continuation leaked into the turn: %s, %v", encoded, err)
	}

	results := []Result{
		{CallID: "call_verify_01", Check: &CheckResult{Output: "failed check", ExitCode: 7}},
		{CallID: "call_bash_02", Bash: &CommandResult{Output: "example"}},
	}
	req.History = []Exchange{{Turn: turn, Results: results}}
	next, err := model.Next(context.Background(), req)
	if err != nil || next.ResponseID != "resp_finish" || next.Text != "Done." || next.Usage != nil || len(next.Calls) != 0 {
		t.Fatalf("finish = %+v, %v", next, err)
	}

	var wire struct {
		Model      string            `json:"model"`
		MaxTokens  uint              `json:"max_output_tokens"`
		Store      *bool             `json:"store"`
		Stream     *bool             `json:"stream"`
		Include    []string          `json:"include"`
		Input      []json.RawMessage `json:"input"`
		Tools      []openAITool      `json:"tools"`
		PreviousID string            `json:"previous_response_id"`
	}
	if err := json.Unmarshal((*requests)[1], &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Model != OpenAIModelID || wire.MaxTokens != req.MaxOutputTokens || wire.PreviousID != "" ||
		wire.Store == nil || *wire.Store || wire.Stream == nil || *wire.Stream ||
		!reflect.DeepEqual(wire.Include, []string{"reasoning.encrypted_content"}) {
		t.Fatalf("unexpected response configuration: %+v", wire)
	}
	if len(wire.Tools) != 2 || wire.Tools[0].Name != ToolCheck || wire.Tools[1].Name != ToolBash ||
		!wire.Tools[0].Strict || !wire.Tools[1].Strict ||
		!reflect.DeepEqual(wire.Tools[0].Parameters.Properties["name"].Enum, []string{"retry-counter"}) {
		t.Fatalf("unexpected function schemas: %+v", wire.Tools)
	}
	prior := []string{`{"role":"user","content":"Check retries"}`, openAIExampleReasoning, openAIExampleText, openAIExampleCheck, openAIExampleFinish, openAIExampleBash}
	if len(wire.Input) != len(prior)+len(results) {
		t.Fatalf("unexpected continuation length: %s", (*requests)[1])
	}
	for i, item := range prior {
		var got, want any
		if json.Unmarshal(wire.Input[i], &got) != nil || json.Unmarshal([]byte(item), &want) != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("continuation item %d = %s, want %s", i, wire.Input[i], item)
		}
	}
	for i, expected := range results {
		var item openAIResult
		var observation Result
		if json.Unmarshal(wire.Input[len(prior)+i], &item) != nil || item.Type != "function_call_output" ||
			item.CallID != expected.CallID || json.Unmarshal([]byte(item.Output), &observation) != nil ||
			!reflect.DeepEqual(observation, expected) {
			t.Errorf("wrong paired result: %s", wire.Input[len(prior)+i])
		}
	}
}

func TestOpenAIRejectsInvalidTurns(t *testing.T) {
	for _, tc := range []struct {
		name     string
		body     string
		wantCode error
	}{
		{"partial response", `{"id":"resp_bad","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[` + openAIExampleCheck + `]}`, ErrLimit},
		{"partial call", completeOpenAIResponse("resp_bad", strings.Replace(openAIExampleCheck, "completed", "incomplete", 1), ""), nil},
		{"duplicated call", completeOpenAIResponse("resp_bad", openAIExampleCheck+","+openAIExampleCheck, ""), nil},
		{"missing call ID", completeOpenAIResponse("resp_bad", strings.Replace(openAIExampleCheck, "call_verify_01", "", 1), ""), nil},
		{"unsupported tool", completeOpenAIResponse("resp_bad", openAIExampleBash, ""), nil},
		{"malformed arguments", completeOpenAIResponse("resp_bad", strings.Replace(openAIExampleCheck, `{\"name\":\"retry-counter\"}`, `{`, 1), ""), nil},
		{"partial usage", completeOpenAIResponse("resp_bad", openAIExampleCheck, `,"usage":{"input_tokens":123}`), nil},
		{"unknown late item", completeOpenAIResponse("resp_bad", openAIExampleCheck+`,{"type":"unknown"}`, ""), nil},
		{"malformed response", completeOpenAIResponse("resp_bad", openAIExampleCheck, "") + " trailing", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model, requests := scriptedOpenAI(t, openAIReply{status: 200, body: tc.body})
			got, err := model.Next(context.Background(), openAITestRequest())
			if err == nil || (tc.wantCode != nil && !errors.Is(err, tc.wantCode)) ||
				!reflect.DeepEqual(got, Turn{}) || len(model.turns) != 0 || len(*requests) != 1 {
				t.Fatalf("invalid response published a turn or retried: %+v, %v, attempts %d", got, err, len(*requests))
			}
		})
	}
}

func TestOpenAIBoundsTransientRetries(t *testing.T) {
	ok := openAIReply{status: http.StatusOK, body: completeOpenAIResponse("resp_ok", openAIExampleFinish, `,"usage":null`)}
	transient := openAIReply{status: http.StatusServiceUnavailable, body: "private provider response"}
	for _, tc := range []struct {
		name    string
		replies []openAIReply
		waits   []time.Duration
		passes  bool
	}{
		{"recover", []openAIReply{transient, {status: 429, retryAfter: "2"}, ok}, []time.Duration{250 * time.Millisecond, 2 * time.Second}, true},
		{"exhaust", []openAIReply{transient, transient, transient}, []time.Duration{250 * time.Millisecond, 500 * time.Millisecond}, false},
		{"connection reset", []openAIReply{{err: syscall.ECONNRESET}, ok}, []time.Duration{250 * time.Millisecond}, true},
		{"truncated wire body", []openAIReply{{status: 200, body: openAIExampleCheck, readErr: io.ErrUnexpectedEOF}, ok}, []time.Duration{250 * time.Millisecond}, true},
		{"bad credentials", []openAIReply{{status: 401, body: "private provider response"}}, nil, false},
		{"quota exhausted", []openAIReply{{status: 429, body: `{"error":{"code":"insufficient_quota"}}`}}, nil, false},
		{"server wait outside budget", []openAIReply{{status: 429, retryAfter: "60"}}, nil, false},
		{"refuse redirect", []openAIReply{{status: 302, location: "https://redirect.example.invalid/"}}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model, requests := scriptedOpenAI(t, tc.replies...)
			var waits []time.Duration
			model.wait = func(ctx context.Context, delay time.Duration) error {
				waits = append(waits, delay)
				return context.Cause(ctx)
			}
			turn, err := model.Next(context.Background(), openAITestRequest())
			if (err == nil) != tc.passes || len(*requests) != len(tc.replies) || !reflect.DeepEqual(waits, tc.waits) {
				t.Fatalf("turn %+v, err %v, attempts %d, waits %v", turn, err, len(*requests), waits)
			}
			if err != nil && strings.Contains(err.Error(), "private provider response") {
				t.Fatal("provider body leaked into an error")
			}
			if err == nil && turn.Usage != nil {
				t.Fatalf("null usage should be unknown, got %+v", turn.Usage)
			}
			for _, request := range (*requests)[1:] {
				if !bytes.Equal(request, (*requests)[0]) {
					t.Fatal("retry request changed")
				}
			}
		})
	}
}

func TestOpenAICancellation(t *testing.T) {
	for _, point := range []string{"before request", "in transport", "waiting to retry"} {
		t.Run(point, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			interrupted := errors.New("test run interrupted")
			attempts := 0
			model := newOpenAIModel("", openAITransport(func(req *http.Request) (*http.Response, error) {
				attempts++
				defer req.Body.Close()
				if point == "in transport" {
					cancel(interrupted)
					<-req.Context().Done()
					return nil, req.Context().Err()
				}
				return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader(""))}, nil
			}))
			model.wait = func(ctx context.Context, delay time.Duration) error {
				if point == "waiting to retry" {
					cancel(interrupted)
				}
				return waitForOpenAIRetry(ctx, delay)
			}
			wantAttempts := 1
			if point == "before request" {
				cancel(interrupted)
				wantAttempts = 0
			}
			turn, err := model.Next(ctx, openAITestRequest())
			if attempts != wantAttempts || !errors.Is(err, interrupted) || !reflect.DeepEqual(turn, Turn{}) || len(model.turns) != 0 {
				t.Fatalf("cancelled turn %+v, err %v, attempts %d", turn, err, attempts)
			}
		})
	}
}

func TestOpenAIRetryCannotReplayToolEffects(t *testing.T) {
	first := openAIReply{status: 200, body: completeOpenAIResponse("resp_check", openAIExampleCheck, "")}
	transient := openAIReply{status: 503, body: first.body}
	finish := openAIReply{status: 200, body: completeOpenAIResponse("resp_finish", openAIExampleFinish, "")}
	repeated := openAIReply{status: 200, body: completeOpenAIResponse("resp_repeated", openAIExampleCheck, "")}
	proposedBash := openAIReply{status: 200, body: completeOpenAIResponse("resp_proposal", openAIExampleBash, "")}
	for _, tc := range []struct {
		name   string
		suffix []openAIReply
		failed bool
		denied bool
	}{
		{"after failure", []openAIReply{transient, finish}, false, false},
		{"retry exhaustion", []openAIReply{transient, transient, transient}, true, false},
		{"duplicate call ID after retry", []openAIReply{transient, repeated}, true, false},
		{"Bash still needs explicit approval", []openAIReply{transient, proposedBash}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replies := append([]openAIReply{transient, first}, tc.suffix...)
			model, requests := scriptedOpenAI(t, replies...)
			repo := fixture.NewRepo(t)
			workspace, err := OpenWorkspace(context.Background(), repo.Dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := workspace.Close(); err != nil {
					t.Error(err)
				}
			})
			cfg := configForTest()
			cfg.Fixture = &FixtureExecution{
				Workspace: workspace, Verification: "printf x >> invocations; printf 'retry counter failed'; exit 1",
			}
			var phases []EventKind
			outcome, err := Run(context.Background(), cfg, model, nil, func(event Event) error {
				phases = append(phases, event.Kind)
				return nil
			})
			want := []EventKind{EventSession, EventTurn, EventIntent, EventResult}
			if !tc.failed || tc.denied {
				want = append(want, EventTurn)
			}
			if (err != nil) != tc.failed || errors.Is(err, ErrDenied) != tc.denied || !reflect.DeepEqual(phases, want) ||
				len(*requests) != len(replies) || outcome.LastCheck == nil || outcome.LastCheck.ExitCode != 1 {
				t.Fatalf("run err %v, phases %v, requests %d, outcome %+v", err, phases, len(*requests), outcome)
			}
			if effects, err := os.ReadFile(filepath.Join(workspace.dir, "invocations")); err != nil || string(effects) != "x" {
				t.Fatalf("want one verification effect, got %q, %v", effects, err)
			}
			if !bytes.Equal((*requests)[0], (*requests)[1]) ||
				bytes.Count((*requests)[2], []byte("function_call_output")) != 1 ||
				!bytes.Contains((*requests)[2], []byte("retry counter failed")) {
				t.Fatal("request did not carry exactly one prior tool observation")
			}
			for _, retry := range (*requests)[3:] {
				if !bytes.Equal((*requests)[2], retry) {
					t.Fatal("retry changed the observation history")
				}
			}
		})
	}
}
