package issueexperiment

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"reflect"
	"strconv"
	"time"
)

type transcript struct {
	Tool   json.RawMessage `json:"tool"`
	Call   json.RawMessage `json:"call"`
	Result json.RawMessage `json:"result"`
}

type adapterRun struct {
	observed      observation
	context       transcript
	signal        string
	sentBytes     int
	receivedBytes int
	rpcMessages   int
}

func runNative(ctx context.Context, req request) (adapterRun, error) {
	issue, code, err := nativeCall(ctx, req)
	if err != nil {
		return adapterRun{}, err
	}
	result := adapterRun{observed: observation{outcome: code}, signal: string(code)}
	data := encode(errorBody{Error: code})
	if code == okIssue {
		data = encode(issue)
		result.observed.payload = data
	}
	result.context = transcript{Tool: encode(issueTool()), Call: encode(req), Result: data}
	return result, nil
}

func localChild(ctx context.Context, executable, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir = dir
	cmd.Env = []string{"LANG=C", "LC_ALL=C"}
	cmd.WaitDelay = time.Second
	return cmd
}

type boundedCapture struct {
	buffer    bytes.Buffer
	truncated bool
}

func (b *boundedCapture) Write(data []byte) (int, error) {
	keep := min(len(data), maxFrameBytes-b.buffer.Len())
	b.truncated = b.truncated || keep != len(data)
	_, _ = b.buffer.Write(data[:keep])
	return len(data), nil
}

func runCLI(ctx context.Context, executable, dir string, req request) (adapterRun, error) {
	action := "get"
	if req.Name != getToolName {
		action = "update"
	}
	args := []string{action, strconv.Itoa(req.Args.ID)}
	cmd := localChild(ctx, executable, dir, append([]string{"cli"}, args...)...)
	var stdout, stderr boundedCapture
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if cause := context.Cause(ctx); cause != nil {
		return adapterRun{}, cause
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return adapterRun{}, err
	}
	if stdout.truncated || stderr.truncated {
		return adapterRun{}, errors.New("CLI output exceeded capture limit")
	}
	status := cmd.ProcessState.ExitCode()
	fields, err := objectFields(stdout.buffer.Bytes())
	if err != nil || stderr.buffer.Len() != 0 {
		return adapterRun{}, errors.New("CLI returned invalid JSON or unexpected stderr")
	}
	observed := observation{outcome: okIssue, payload: json.RawMessage(bytes.TrimSpace(stdout.buffer.Bytes()))}
	if status != 0 {
		var code outcome
		if len(fields) != 1 || json.Unmarshal(fields["error"], &code) != nil || status != cliExit(code) || status == 1 {
			return adapterRun{}, errors.New("CLI exit did not match its error payload")
		}
		observed = observation{outcome: code}
	}
	return adapterRun{
		observed: observed, signal: "exit:" + strconv.Itoa(status), receivedBytes: stdout.buffer.Len() + stderr.buffer.Len(),
		context: transcript{
			Tool: json.RawMessage(`{"name":"mock_issue_cli","description":"Run the local mock issue CLI with argv [get, id]."}`),
			Call: encode(args),
			Result: encode(struct {
				ExitCode int    `json:"exit_code"`
				Stdout   string `json:"stdout"`
				Stderr   string `json:"stderr,omitempty"`
			}{status, stdout.buffer.String(), stderr.buffer.String()}),
		},
	}, nil
}

type rpcClient struct {
	input    io.Writer
	output   *bufio.Reader
	sent     int
	received int
	messages int
}

func (c *rpcClient) write(id int, method string, params any) error {
	payload := encode(struct {
		Version string `json:"jsonrpc"`
		ID      int    `json:"id,omitempty"`
		Method  string `json:"method"`
		Params  any    `json:"params,omitempty"`
	}{"2.0", id, method, params})
	n, err := c.input.Write(append(payload, '\n'))
	c.sent += n
	c.messages++
	if err == nil && n != len(payload)+1 {
		err = io.ErrShortWrite
	}
	return err
}

func (c *rpcClient) request(id int, method string, params any) (rpcReply, error) {
	if err := c.write(id, method, params); err != nil {
		return rpcReply{}, err
	}
	line, err := readFrame(c.output)
	if err != nil {
		return rpcReply{}, err
	}
	c.received += len(line) + 1
	c.messages++
	return parseRPCReply(line, id)
}

func parseRPCReply(line []byte, id int) (rpcReply, error) {
	fields, err := objectFields(line)
	var reply rpcReply
	if err != nil || !onlyFields(fields, "jsonrpc", "id", "result", "error") || json.Unmarshal(line, &reply) != nil ||
		reply.Version != "2.0" || string(reply.ID) != strconv.Itoa(id) ||
		((fields["error"] == nil) == (fields["result"] == nil)) ||
		(fields["error"] != nil && reply.Error == nil) {
		return rpcReply{}, errors.New("MCP response did not match the request")
	}
	if raw := fields["error"]; len(raw) != 0 {
		parts, err := objectFields(raw)
		if err != nil || !onlyFields(parts, "code", "message", "data") ||
			len(parts["code"]) == 0 || string(parts["code"]) == "null" || reply.Error.Message == "" || string(parts["data"]) == "null" {
			return rpcReply{}, errors.New("invalid MCP protocol error")
		}
		reply.rawError = raw
	} else if _, err := objectFields(reply.Result); err != nil {
		return rpcReply{}, errors.New("invalid MCP result object")
	}
	return reply, nil
}

func runMCP(ctx context.Context, executable, dir string, req request) (_ adapterRun, err error) {
	cmd := localChild(ctx, executable, dir, "mcp")
	var stderr boundedCapture
	cmd.Stderr = &stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		return adapterRun{}, err
	}
	defer input.Close()
	output, err := cmd.StdoutPipe()
	if err != nil {
		return adapterRun{}, err
	}
	defer output.Close()
	if err := cmd.Start(); err != nil {
		return adapterRun{}, err
	}
	defer func() {
		if err != nil {
			_ = cmd.Process.Kill()
		}
		err = errors.Join(err, cmd.Wait(), context.Cause(ctx))
		if stderr.buffer.Len() != 0 || stderr.truncated {
			err = errors.Join(err, errors.New("MCP server wrote an unexpected diagnostic"))
		}
	}()
	client := rpcClient{input: input, output: bufio.NewReaderSize(output, maxFrameBytes+1)}
	initialized, err := client.request(1, "initialize", struct {
		ProtocolVersion string         `json:"protocolVersion"`
		Capabilities    map[string]any `json:"capabilities"`
		ClientInfo      implementation `json:"clientInfo"`
	}{protocolVersion, map[string]any{}, implementation{Name: "orein-issue-comparison", Version: "1"}})
	if err != nil {
		return adapterRun{}, err
	}
	var negotiated initReply
	if initialized.Error != nil || json.Unmarshal(initialized.Result, &negotiated) != nil ||
		negotiated.ProtocolVersion != protocolVersion || negotiated.Capabilities["tools"] == nil ||
		negotiated.ServerInfo.Name == "" || negotiated.ServerInfo.Version == "" {
		return adapterRun{}, errors.New("MCP protocol or capability negotiation failed")
	}
	return finishMCP(&client, input, req)
}

func finishMCP(client *rpcClient, input io.Closer, req request) (adapterRun, error) {
	if err := client.write(0, "notifications/initialized", nil); err != nil {
		return adapterRun{}, err
	}
	reply, err := client.request(2, "tools/list", nil)
	if err != nil {
		return adapterRun{}, err
	}
	var list toolList
	if reply.Error != nil || json.Unmarshal(reply.Result, &list) != nil || !reflect.DeepEqual(list.Tools, []toolDescription{issueTool()}) {
		return adapterRun{}, errors.New("MCP advertised an unexpected tool surface")
	}
	reply, err = client.request(3, "tools/call", req)
	if err != nil {
		return adapterRun{}, err
	}
	result, err := mcpObservation(reply)
	if err != nil {
		return adapterRun{}, err
	}
	result.context.Tool = encode(list.Tools[0])
	result.context.Call = encode(req)
	if err := input.Close(); err != nil {
		return adapterRun{}, err
	}
	if _, err := readFrame(client.output); err != io.EOF {
		return adapterRun{}, errors.New("MCP server emitted extra or incomplete output after the call")
	}
	result.sentBytes, result.receivedBytes, result.rpcMessages = client.sent, client.received, client.messages
	return result, nil
}

func mcpObservation(reply rpcReply) (adapterRun, error) {
	if reply.Error != nil {
		if reply.Error.Code == -32602 && reply.Error.Data == deniedIssue && reply.Error.Message == unknownToolMessage {
			return adapterRun{
				observed: observation{outcome: deniedIssue}, signal: "rpc:-32602",
				context: transcript{Result: reply.rawError},
			}, nil
		}
		return adapterRun{}, fmt.Errorf("unexpected MCP protocol error %d", reply.Error.Code)
	}
	fields, err := objectFields(reply.Result)
	var content []json.RawMessage
	if err != nil || !onlyFields(fields, "content", "structuredContent", "isError") ||
		json.Unmarshal(fields["content"], &content) != nil || len(content) != 1 {
		return adapterRun{}, errors.New("invalid MCP tool result")
	}
	block, err := objectFields(content[0])
	var text textContent
	if err != nil || !onlyFields(block, "type", "text") || json.Unmarshal(content[0], &text) != nil || text.Type != "text" {
		return adapterRun{}, errors.New("invalid MCP text result")
	}
	isError := string(fields["isError"])
	structured := fields["structuredContent"]
	result := adapterRun{context: transcript{Result: reply.Result}, signal: "tool:ok"}
	if isError == "true" {
		code := outcome(text.Text)
		if len(structured) != 0 || (code != missingIssue && code != invalidIssue) {
			return adapterRun{}, errors.New("invalid MCP tool failure")
		}
		result.observed.outcome = code
		result.signal = "tool:error"
		return result, nil
	}
	if isError != "" && isError != "false" {
		return adapterRun{}, errors.New("invalid MCP result error flag")
	}
	if len(structured) == 0 || text.Text != string(structured) {
		return adapterRun{}, errors.New("MCP text and structured payload differed")
	}
	result.observed = observation{outcome: okIssue, payload: structured}
	return result, nil
}
