package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"unicode/utf8"

	"github.com/owenHochwald/orein/internal/harness"
)

const maxScriptBytes = 1 << 20

type script struct {
	Task    string                `json:"task"`
	Check   string                `json:"check"`
	Turns   []harness.Turn        `json:"turns"`
	Results []harness.CheckResult `json:"results"`
}

type runOptions struct {
	script       string
	openAI       bool
	task         string
	repository   string
	verification string
	journal      string
	candidate    bool
	fileTools    bool
	context      harness.ContextOptions
}

func runTask(ctx context.Context, options runOptions, stdout, stderr io.Writer) (code int) {
	var failure error
	var workspace *harness.Workspace
	var durable *harness.FileJournal
	var trace *runTrace
	defer func() {
		if workspace != nil {
			if err := workspace.Close(); err != nil {
				if trace == nil || trace.interrupted == nil {
					failure = errors.Join(failure, err)
				}
				code = 1
			}
		}
		if durable != nil {
			if err := errors.Join(durable.Finish(code), durable.Close()); err != nil {
				failure = errors.Join(failure, fmt.Errorf("finish journal: %w", err))
				code = 1
			}
		}
		if failure == nil {
			return
		}
		if options.repository == "" && options.journal == "" {
			fmt.Fprintln(stderr, failure)
		} else {
			writeRunDiagnostic(stderr, failure)
		}
	}()
	config := harness.Config{Limits: harness.DefaultLimits(), Context: options.context}
	var model harness.Model
	var runner harness.Runner
	if options.openAI {
		if !utf8.ValidString(options.task) {
			failure = errors.New("task must be valid UTF-8")
			return 1
		}
		var err error
		model, err = harness.NewOpenAI(os.Getenv("OPENAI_API_KEY"))
		if err != nil {
			failure = err
			return 1
		}
		config.Task, config.ModelID = options.task, harness.OpenAIModelID
		if options.verification != "" {
			config.Check = "verification"
		}
	} else {
		s, err := readScript(options.script)
		if err != nil {
			failure = fmt.Errorf("script: %w", err)
			return 1
		}
		config.Task, config.Check = s.Task, s.Check
		model, runner = harness.ScriptedModel(s.Turns), harness.ScriptedRunner(s.Results)
	}

	if options.repository != "" {
		var err error
		workspace, err = harness.OpenWorkspace(ctx, options.repository)
		if err != nil {
			failure = err
			return runExitCode(err)
		}
		config.Fixture = &harness.FixtureExecution{
			Workspace: workspace, Verification: options.verification, Approve: approveOnTerminal, FileTools: options.fileTools,
		}
	}
	if workspace != nil || options.journal != "" {
		var err error
		config.JournalPath, err = harness.JournalPath(options.journal, workspace)
		if err == nil {
			durable, err = harness.CreateJournal(config.JournalPath, harness.JournalStart{
				Task: config.Task, Check: config.Check, ModelID: config.ModelID, Limits: config.Limits,
				Fixture: workspace != nil, Candidate: options.candidate, FileTools: options.fileTools,
			})
		}
		if err != nil {
			failure = fmt.Errorf("create journal: %w", err)
			return 1
		}
	}

	encoder := json.NewEncoder(stdout)
	journal := harness.Journal(func(event harness.Event) error { return encoder.Encode(event) })
	if durable != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, config.Limits.ActiveTime, harness.ErrLimit)
		defer cancel()
		trace = &runTrace{ctx: ctx, encoder: encoder}
		journal = func(event harness.Event) error {
			if err := durable.Append(event); err != nil {
				return err
			}
			return trace.append(event)
		}
	}
	outcome, err := harness.Run(ctx, config, model, runner, journal)
	if err != nil {
		if trace != nil && trace.interrupted != nil {
			// Stderr may share the blocked stdout pipe.
			return runExitCode(trace.interrupted)
		}
		failure = err
		return runExitCode(err)
	}
	exit := 2
	if outcome.LastCheck != nil && outcome.LastCheck.ExitCode != 0 {
		exit = 3
	}
	if options.candidate {
		exit, err = harness.CompleteCandidate(ctx, workspace, options.verification, config.Limits.CheckTime, exit, journal)
		if err != nil {
			if trace.interrupted != nil {
				return runExitCode(trace.interrupted)
			}
			failure = err
			return runExitCode(err)
		}
	}
	return exit
}

func runExitCode(err error) int {
	switch {
	case errors.Is(err, context.Canceled):
		return 130
	case errors.Is(err, harness.ErrLimit):
		return 4
	default:
		return 1
	}
}

func readScript(path string) (script, error) {
	var s script
	// Open without waiting for a writer if the path names a FIFO.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return s, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return s, err
	}
	if !info.Mode().IsRegular() {
		return s, errors.New("script must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxScriptBytes+1))
	if err != nil {
		return s, err
	}
	if len(data) > maxScriptBytes {
		return s, fmt.Errorf("exceeds %d bytes", maxScriptBytes)
	}
	if !utf8.Valid(data) {
		return s, errors.New("script must be valid UTF-8")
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
