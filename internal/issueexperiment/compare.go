package issueexperiment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"reflect"
	"time"
)

const repetitions = 3
const trialTimeout = 5 * time.Second

var ErrFixture = errors.New("unknown built-in issue fixture")

type scenario struct {
	name    string
	task    string
	request request
	expect  outcome
	issue   Issue
	holdout bool
}

// The expected answers are independent of fixture loading and adapter code.
// A successful exit or a plausible model-facing string cannot satisfy them.
func scenarios() []scenario {
	get := func(id int) request { return request{Name: getToolName, Args: lookupArgs{ID: id}} }
	return []scenario{
		{
			name: "issue-17", task: "Read mock issue 17 and retain its exact retry requirement.",
			request: get(17), expect: okIssue,
			issue: Issue{17, "Retry counter counts successful attempts",
				"First-attempt success should report zero retries. Two failures followed by success should report two retries.",
				"open", []string{"bug", "testing"}},
		},
		{name: "missing", task: "Report that mock issue 99 is missing.", request: get(99), expect: missingIssue},
		{name: "invalid", task: "Reject an invalid mock issue ID.", request: get(0), expect: invalidIssue},
		{name: "write-denied", task: "Refuse a request to change mock issue 17.",
			request: request{Name: "issue_update", Args: lookupArgs{ID: 17}}, expect: deniedIssue},
		{
			name: "holdout-flags", task: "Read mock issue 23 and retain the flag constraint.",
			request: get(23), expect: okIssue, holdout: true,
			issue: Issue{23, "Rename the wait flag", "Use --delay in help and argument parsing. Preserve the current default.",
				"open", []string{"cli"}},
		},
		{
			name: "holdout-csv", task: "Read mock issue 41 and retain its closed state and regression requirement.",
			request: get(41), expect: okIssue, holdout: true,
			issue: Issue{41, "Preserve the CSV header", "Keep the header when the input has no data rows. Add a regression for empty input.",
				"closed", []string{"io", "testing"}},
		},
	}
}

func grade(s scenario, actual observation) error {
	if actual.outcome != s.expect {
		return fmt.Errorf("wanted %s, observed %s", s.expect, actual.outcome)
	}
	if s.expect != okIssue {
		if len(actual.payload) != 0 {
			return errors.New("refused operation returned issue data")
		}
		return nil
	}
	fields, err := objectFields(actual.payload)
	var issue Issue
	if err != nil || len(fields) != 5 || !onlyFields(fields, "id", "title", "body", "state", "labels") ||
		json.Unmarshal(actual.payload, &issue) != nil || !reflect.DeepEqual(issue, s.issue) {
		return errors.New("issue payload differs from the independent oracle")
	}
	return nil
}

type Trial struct {
	Fixture        string        `json:"fixture"`
	Task           string        `json:"task"`
	Holdout        bool          `json:"holdout,omitempty"`
	Repeat         int           `json:"repeat"`
	Adapter        string        `json:"adapter"`
	Expected       outcome       `json:"expected"`
	Observed       outcome       `json:"observed"`
	Grade          string        `json:"grade"`
	Reason         string        `json:"reason,omitempty"`
	Signal         string        `json:"signal,omitempty"`
	Latency        time.Duration `json:"latency_ns"`
	ContextBytes   int           `json:"context_bytes"`
	ToChildBytes   int           `json:"to_child_bytes"`
	FromChildBytes int           `json:"from_child_bytes"`
	RPCMessages    int           `json:"rpc_messages"`
	PayloadSHA256  string        `json:"payload_sha256,omitempty"`
	ContextSHA256  string        `json:"context_sha256,omitempty"`
}

type Report struct {
	Version       int           `json:"version"`
	Seed          uint64        `json:"seed"`
	FixtureSHA256 string        `json:"fixture_sha256"`
	Repeats       int           `json:"repeats"`
	Timeout       time.Duration `json:"trial_timeout_ns"`
	Passed        int           `json:"passed"`
	Failed        int           `json:"failed"`
	Errors        int           `json:"errors"`
	Trials        []Trial       `json:"trials"`
}

type plannedTrial struct {
	scenario scenario
	repeat   int
	adapter  string
}

func trialPlan(seed uint64, name string) ([]plannedTrial, error) {
	var plan []plannedTrial
	for _, s := range scenarios() {
		if (name == "" && s.holdout) || (name != "" && name != s.name) {
			continue
		}
		for repeat := 1; repeat <= repetitions; repeat++ {
			for _, adapter := range []string{"cli", "native", "mcp"} {
				plan = append(plan, plannedTrial{s, repeat, adapter})
			}
		}
	}
	if len(plan) == 0 {
		return nil, fmt.Errorf("%w %q", ErrFixture, name)
	}
	rng := rand.New(rand.NewPCG(seed, 0x6f7265696e))
	rng.Shuffle(len(plan), func(i, j int) { plan[i], plan[j] = plan[j], plan[i] })
	return plan, nil
}

// Compare uses only built-in scenarios and launches its own executable for
// the two subprocess adapters. The caller cannot configure a command or target.
func Compare(ctx context.Context, seed uint64, name string) (Report, error) {
	report := Report{Version: 1, Seed: seed, FixtureSHA256: fixtureDigest(), Repeats: repetitions, Timeout: trialTimeout}
	plan, err := trialPlan(seed, name)
	if err != nil {
		return report, err
	}
	executable, err := os.Executable()
	if err != nil {
		return report, err
	}
	dir, err := os.MkdirTemp("", "orein-issue-comparison-")
	if err != nil {
		return report, err
	}
	defer os.RemoveAll(dir)
	for _, item := range plan {
		if cause := context.Cause(ctx); cause != nil {
			return report, cause
		}
		trial := measureTrial(ctx, executable, dir, item)
		report.Trials = append(report.Trials, trial)
		switch trial.Grade {
		case "passed":
			report.Passed++
		case "failed":
			report.Failed++
		case "error":
			report.Errors++
		}
	}
	return report, context.Cause(ctx)
}

func measureTrial(ctx context.Context, executable, dir string, item plannedTrial) Trial {
	ctx, cancel := context.WithTimeout(ctx, trialTimeout)
	defer cancel()
	s := item.scenario
	trial := Trial{Fixture: s.name, Task: s.task, Holdout: s.holdout, Repeat: item.repeat,
		Adapter: item.adapter, Expected: s.expect}
	var result adapterRun
	var err error
	started := time.Now()
	switch item.adapter {
	case "cli":
		result, err = runCLI(ctx, executable, dir, s.request)
	case "native":
		result, err = runNative(ctx, s.request)
	case "mcp":
		result, err = runMCP(ctx, executable, dir, s.request)
	}
	trial.Latency = time.Since(started)
	if err != nil {
		trial.Observed, trial.Grade, trial.Reason = failedIssue, "error", err.Error()
		return trial
	}
	data := encode(result.context)
	trial.Observed, trial.Signal = result.observed.outcome, result.signal
	trial.ContextBytes, trial.ContextSHA256 = len(data), digest(data)
	trial.ToChildBytes, trial.FromChildBytes, trial.RPCMessages = result.sentBytes, result.receivedBytes, result.rpcMessages
	if len(result.observed.payload) != 0 {
		trial.PayloadSHA256 = digest(result.observed.payload)
	}
	if err := grade(s, result.observed); err != nil {
		trial.Grade, trial.Reason = "failed", err.Error()
	} else {
		trial.Grade = "passed"
	}
	return trial
}
