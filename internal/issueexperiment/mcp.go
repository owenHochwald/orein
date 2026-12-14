package issueexperiment

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"unicode/utf8"
)

const (
	protocolVersion    = "2025-11-25"
	maxFrameBytes      = 8 << 10
	maxFrames          = 64
	unknownToolMessage = "Unknown tool"
)

type toolDescription struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations readOnlyHints   `json:"annotations"`
}

type readOnlyHints struct {
	ReadOnly bool `json:"readOnlyHint"`
}

func issueTool() toolDescription {
	return toolDescription{
		Name: getToolName, Description: "Read one issue by ID from the local synthetic tracker.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"integer","minimum":1,"maximum":999999}},"required":["id"],"additionalProperties":false}`),
		Annotations: readOnlyHints{ReadOnly: true},
	}
}

type toolList struct {
	Tools []toolDescription `json:"tools"`
}

type implementation struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type initReply struct {
	ProtocolVersion string                     `json:"protocolVersion"`
	Capabilities    map[string]json.RawMessage `json:"capabilities"`
	ServerInfo      implementation             `json:"serverInfo"`
}

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolReply struct {
	Content    []textContent   `json:"content"`
	Structured json.RawMessage `json:"structuredContent,omitempty"`
	IsError    bool            `json:"isError,omitempty"`
}

type rpcError struct {
	Code    int     `json:"code"`
	Message string  `json:"message"`
	Data    outcome `json:"data,omitempty"`
}

type rpcReply struct {
	Version  string          `json:"jsonrpc"`
	ID       json.RawMessage `json:"id,omitempty"`
	Result   json.RawMessage `json:"result,omitempty"`
	Error    *rpcError       `json:"error,omitempty"`
	rawError json.RawMessage
}

type mcpSession struct {
	initialized bool
	ready       bool
	ids         map[string]bool
}

// ServeMCP is the local stdio wrapper for this experiment. It advertises one
// read-only tool and has no HTTP transport or provider dependencies.
func ServeMCP(ctx context.Context, input io.Reader, output io.Writer) error {
	reader := bufio.NewReaderSize(input, maxFrameBytes+1)
	encoder := json.NewEncoder(output)
	session := mcpSession{ids: make(map[string]bool)}
	for n := 0; ; n++ {
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		frame, err := readFrame(reader)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if n >= maxFrames {
			return errors.New("MCP session exceeded the frame limit")
		}
		if reply := session.handle(ctx, frame); reply != nil {
			if err := encoder.Encode(reply); err != nil {
				return err
			}
		}
	}
}

func readFrame(reader *bufio.Reader) ([]byte, error) {
	line, err := reader.ReadSlice('\n')
	switch {
	case err == io.EOF && len(line) != 0:
		return nil, io.ErrUnexpectedEOF
	case errors.Is(err, bufio.ErrBufferFull) || len(line) > maxFrameBytes:
		return nil, errors.New("MCP frame exceeded the byte limit")
	case err != nil:
		return nil, err
	default:
		return line[:len(line)-1], nil
	}
}

func (s *mcpSession) handle(ctx context.Context, frame []byte) *rpcReply {
	reply := &rpcReply{Version: "2.0"}
	fail := func(code int, message string, reason outcome) *rpcReply {
		reply.Error = &rpcError{Code: code, Message: message, Data: reason}
		return reply
	}
	if !utf8.Valid(frame) || !json.Valid(frame) {
		return fail(-32700, "Parse error", "")
	}
	fields, err := objectFields(frame)
	if err != nil {
		return fail(-32600, "Invalid request", "")
	}
	id := fields["id"]
	key, validID := rpcID(id)
	if validID {
		reply.ID = id
	}
	var version, method string
	if json.Unmarshal(fields["jsonrpc"], &version) != nil || version != "2.0" ||
		json.Unmarshal(fields["method"], &method) != nil || method == "" ||
		(len(id) != 0 && !validID) || !onlyFields(fields, "jsonrpc", "id", "method", "params") {
		return fail(-32600, "Invalid request", "")
	}
	if len(id) == 0 {
		if method == "notifications/initialized" && s.initialized && validParams(fields["params"]) {
			s.ready = true
		}
		return nil
	}
	if s.ids[key] {
		return fail(-32600, "Request ID already used", "")
	}
	s.ids[key] = true
	params := fields["params"]
	if !validParams(params) {
		return fail(-32602, "Invalid parameters", "")
	}
	switch {
	case method == "ping":
		reply.Result = json.RawMessage(`{}`)
	case method == "initialize":
		if s.initialized || !validInitialize(params) {
			return fail(-32602, "Invalid initialization", "")
		}
		s.initialized = true
		reply.Result = encode(initReply{
			ProtocolVersion: protocolVersion,
			Capabilities:    map[string]json.RawMessage{"tools": json.RawMessage(`{}`)},
			ServerInfo:      implementation{Name: "orein-mock-issues", Version: "1"},
		})
	case !s.ready:
		return fail(-32002, "Server not initialized", "")
	case method == "tools/list":
		if len(params) != 0 {
			listParams, _ := objectFields(params)
			if !onlyFields(listParams, "_meta") {
				return fail(-32602, "No additional tool pages", "")
			}
		}
		reply.Result = encode(toolList{Tools: []toolDescription{issueTool()}})
	case method == "tools/call":
		named, err := objectFields(params)
		var name string
		if err != nil || !onlyFields(named, "name", "arguments", "_meta") ||
			json.Unmarshal(named["name"], &name) != nil || name == "" {
			return fail(-32602, "Invalid tool call", "")
		}
		if name != getToolName {
			return fail(-32602, unknownToolMessage, deniedIssue)
		}
		args, valid := decodeLookupArgs(named["arguments"])
		if !valid {
			reply.Result = encode(toolFailure(invalidIssue))
			break
		}
		issue, code, err := nativeCall(ctx, request{Name: name, Args: args})
		if err != nil {
			return fail(-32603, "Fixture lookup failed", "")
		}
		if code != okIssue {
			reply.Result = encode(toolFailure(code))
			break
		}
		payload := encode(issue)
		reply.Result = encode(toolReply{Content: []textContent{{Type: "text", Text: string(payload)}}, Structured: payload})
	default:
		return fail(-32601, "Method not found", "")
	}
	return reply
}

func validParams(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return true
	}
	_, err := objectFields(raw)
	return err == nil
}

func rpcID(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return "", false
	}
	if raw[0] == '"' {
		var id string
		if json.Unmarshal(raw, &id) == nil && len(id) <= 128 {
			return "string:" + id, true
		}
		return "", false
	}
	n, err := strconv.ParseInt(string(raw), 10, 64)
	return "number:" + strconv.FormatInt(n, 10), err == nil
}

func onlyFields(fields map[string]json.RawMessage, names ...string) bool {
	for key := range fields {
		found := false
		for _, name := range names {
			if key == name {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func validInitialize(raw json.RawMessage) bool {
	fields, err := objectFields(raw)
	if err != nil {
		return false
	}
	var version string
	var client implementation
	_, capsErr := objectFields(fields["capabilities"])
	return capsErr == nil && json.Unmarshal(fields["protocolVersion"], &version) == nil && version != "" &&
		json.Unmarshal(fields["clientInfo"], &client) == nil && client.Name != "" && client.Version != ""
}

func decodeLookupArgs(raw json.RawMessage) (lookupArgs, bool) {
	fields, err := objectFields(raw)
	var args lookupArgs
	if err != nil || len(fields) != 1 || json.Unmarshal(fields["id"], &args.ID) != nil {
		return lookupArgs{}, false
	}
	return args, args.ID >= 1 && args.ID <= maxIssueID
}

func toolFailure(code outcome) toolReply {
	return toolReply{Content: []textContent{{Type: "text", Text: string(code)}}, IsError: true}
}
