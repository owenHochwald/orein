package harness

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

var ErrDenied = errors.New("action denied")

type Action struct {
	Command   string      `json:"command,omitempty"`
	Directory string      `json:"directory"`
	File      *FileAction `json:"file,omitempty"`
}

// Approver is supplied by the host. A nil approver denies model Bash.
type Approver func(context.Context, Action) error

type FixtureExecution struct {
	Workspace    *Workspace
	Verification string
	Approve      Approver
	FileTools    bool
}

type FixtureSession struct {
	Repository   string `json:"repository"`
	Base         string `json:"base"`
	Directory    string `json:"directory"`
	Task         string `json:"task"`
	Check        string `json:"check"`
	ModelID      string `json:"model_id,omitempty"`
	Verification string `json:"verification,omitempty"`
	Limits       Limits `json:"limits"`
	Journal      string `json:"journal,omitempty"`
	FileTools    bool   `json:"file_tools,omitempty"`
}

func (f FixtureExecution) session(config Config) (FixtureSession, error) {
	if f.Workspace == nil || f.Workspace.base == "" {
		return FixtureSession{}, fmt.Errorf("%w: no prepared fixture worktree", ErrDenied)
	}
	if !utf8.ValidString(f.Verification) || strings.ContainsRune(f.Verification, 0) {
		return FixtureSession{}, fmt.Errorf("%w: host verification must be UTF-8 text without NUL", ErrDenied)
	}
	return FixtureSession{
		Repository: f.Workspace.repo, Base: f.Workspace.base, Directory: f.Workspace.dir,
		Task: config.Task, Check: config.Check, ModelID: config.ModelID, Verification: f.Verification, Limits: config.Limits,
		Journal: config.JournalPath, FileTools: f.FileTools,
	}, nil
}

func (f FixtureExecution) authorizeFile(ctx context.Context, a FileAction) (Action, error) {
	if !f.FileTools || !validFilePath(a.Path) {
		return Action{}, fmt.Errorf("%w: rooted file tools require an opted-in fixture and a rooted path", ErrDenied)
	}
	return Action{Directory: f.Workspace.dir, File: &a}, context.Cause(ctx)
}

func (f FixtureExecution) authorize(ctx context.Context, tool ToolName, command string) (Action, error) {
	action := Action{Directory: f.Workspace.dir}
	switch tool {
	case ToolCheck:
		if strings.TrimSpace(f.Verification) == "" {
			return Action{}, fmt.Errorf("%w: no host verification command", ErrDenied)
		}
		action.Command = f.Verification
	case ToolBash:
		action.Command = command
		if f.Approve == nil {
			return Action{}, fmt.Errorf("%w: Bash requires interactive approval", ErrDenied)
		}
		if err := f.Approve(ctx, action); err != nil {
			if cause := context.Cause(ctx); cause != nil {
				return Action{}, cause
			}
			return Action{}, fmt.Errorf("%w: %v", ErrDenied, err)
		}
	default:
		return Action{}, fmt.Errorf("%w: unsupported tool", ErrDenied)
	}
	return action, context.Cause(ctx)
}
