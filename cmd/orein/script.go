package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/owenHochwald/orein/internal/harness"
)

const maxScriptBytes = 1 << 20

type script struct {
	Task    string                `json:"task"`
	Check   string                `json:"check"`
	Turns   []harness.Turn        `json:"turns"`
	Results []harness.CheckResult `json:"results"`
}

func runScript(ctx context.Context, path string, stdout, stderr io.Writer) int {
	s, err := readScript(path)
	if err != nil {
		fmt.Fprintln(stderr, "script:", err)
		return 1
	}

	config := harness.Config{Task: s.Task, Check: s.Check, Limits: harness.DefaultLimits()}
	encoder := json.NewEncoder(stdout)
	outcome, err := harness.Run(ctx, config, harness.ScriptedModel(s.Turns), harness.ScriptedRunner(s.Results), func(event harness.Event) error {
		return encoder.Encode(event)
	})
	if err != nil {
		fmt.Fprintln(stderr, err)
		switch {
		case errors.Is(err, context.Canceled):
			return 130
		case errors.Is(err, harness.ErrLimit):
			return 4
		default:
			return 1
		}
	}
	if outcome.LastCheck != nil && outcome.LastCheck.ExitCode != 0 {
		return 3
	}
	return 2
}

func readScript(path string) (script, error) {
	var s script
	file, err := os.Open(path)
	if err != nil {
		return s, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxScriptBytes+1))
	if err != nil {
		return s, err
	}
	if len(data) > maxScriptBytes {
		return s, fmt.Errorf("exceeds %d bytes", maxScriptBytes)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return s, err
	}
	if decoder.Decode(new(json.RawMessage)) != io.EOF {
		return s, errors.New("expected a single JSON object")
	}
	if s.Task == "" || s.Check == "" || len(s.Turns) == 0 {
		return s, errors.New("task, check, and at least one turn are required")
	}
	return s, nil
}
