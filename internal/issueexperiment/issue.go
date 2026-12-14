// Package issueexperiment implements the standalone offline adapter comparison.
// It is deliberately separate from Orein's harness.
package issueexperiment

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"unicode/utf8"
)

const getToolName = "issue_get"
const maxIssueID = 999999

//go:embed issues.json
var fixture string

type Issue struct {
	ID     int      `json:"id"`
	Title  string   `json:"title"`
	Body   string   `json:"body"`
	State  string   `json:"state"`
	Labels []string `json:"labels"`
}

type lookupArgs struct {
	ID int `json:"id"`
}

type request struct {
	Name string     `json:"name"`
	Args lookupArgs `json:"arguments"`
}

type outcome string

const (
	okIssue      outcome = "ok"
	missingIssue outcome = "not_found"
	invalidIssue outcome = "invalid_id"
	deniedIssue  outcome = "denied"
	failedIssue  outcome = "adapter_error"
)

type observation struct {
	outcome outcome
	payload json.RawMessage
}

func fixtureDigest() string { return digest([]byte(fixture)) }

func digest(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

// nativeCall is the sole policy and fixture access point. It receives a
// typed operation, never a command, path, account or external endpoint.
func nativeCall(ctx context.Context, req request) (Issue, outcome, error) {
	if cause := context.Cause(ctx); cause != nil {
		return Issue{}, failedIssue, cause
	}
	if req.Name != getToolName {
		return Issue{}, deniedIssue, nil
	}
	if id := req.Args.ID; id < 1 || id > maxIssueID {
		return Issue{}, invalidIssue, nil
	}
	var issues []Issue
	if err := json.Unmarshal([]byte(fixture), &issues); err != nil {
		return Issue{}, failedIssue, err
	}
	for _, issue := range issues {
		if issue.ID == req.Args.ID {
			return issue, okIssue, nil
		}
	}
	return Issue{}, missingIssue, nil
}

type errorBody struct {
	Error outcome `json:"error"`
}

// LookupCLI exposes one JSON command against the embedded fixture.
func LookupCLI(ctx context.Context, argv []string, stdout, stderr io.Writer) int {
	if len(argv) != 2 {
		return writeCLI(stdout, stderr, Issue{}, invalidIssue)
	}
	if argv[0] != "get" {
		return writeCLI(stdout, stderr, Issue{}, deniedIssue)
	}
	id, err := strconv.Atoi(argv[1])
	if err != nil || !decimalDigits(argv[1]) {
		return writeCLI(stdout, stderr, Issue{}, invalidIssue)
	}
	issue, code, err := nativeCall(ctx, request{Name: getToolName, Args: lookupArgs{ID: id}})
	if err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}
	return writeCLI(stdout, stderr, issue, code)
}

func decimalDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}

func writeCLI(stdout, stderr io.Writer, issue Issue, code outcome) int {
	var value any = errorBody{Error: code}
	if code == okIssue {
		value = issue
	}
	if err := json.NewEncoder(stdout).Encode(value); err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}
	return cliExit(code)
}

func cliExit(code outcome) int {
	switch code {
	case okIssue:
		return 0
	case invalidIssue:
		return 2
	case missingIssue:
		return 3
	case deniedIssue:
		return 4
	default:
		return 1
	}
}

// objectFields rejects duplicate keys at each control object we interpret.
func objectFields(raw []byte) (map[string]json.RawMessage, error) {
	if !utf8.Valid(raw) {
		return nil, errors.New("invalid UTF-8")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return nil, errors.New("expected a JSON object")
	}
	fields := make(map[string]json.RawMessage)
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] != nil {
			return nil, errors.New("invalid or repeated object key")
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return nil, err
		}
		fields[name] = value
	}
	if _, err := d.Token(); err != nil {
		return nil, err
	}
	if d.Decode(new(json.RawMessage)) != io.EOF {
		return nil, errors.New("unexpected trailing content")
	}
	return fields, nil
}

func encode(value any) json.RawMessage {
	data, err := json.Marshal(value)
	if err != nil {
		// Only constructed values and already validated RawMessages reach here.
		panic(err)
	}
	return data
}
