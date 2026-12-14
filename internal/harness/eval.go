package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const evalRepeats = 3
const evalPolicy = "fixture-check-only-v1"
const evalGrader = "orein-oracles-v1"

var ErrEvalOptions = errors.New("invalid evaluation options")

type EvalOptions struct {
	Fixture string
	Variant string
	Seed    uint64
}

type EvalReport struct {
	Version int                  `json:"version"`
	Model   string               `json:"model"`
	Policy  string               `json:"policy"`
	Grader  string               `json:"grader"`
	Variant string               `json:"variant"`
	Seed    uint64               `json:"seed"`
	Repeats int                  `json:"repeats"`
	Limits  Limits               `json:"limits"`
	Passed  int                  `json:"passed"`
	Failed  int                  `json:"failed"`
	Errors  int                  `json:"errors"`
	Trials  []EvalTrial          `json:"trials"`
	Scores  map[string]EvalScore `json:"scores_by_variant"`
	Pairs   []EvalPair           `json:"pairs,omitempty"`
}

type EvalTrial struct {
	Fixture       string           `json:"fixture"`
	Variant       string           `json:"variant"`
	Holdout       bool             `json:"holdout"`
	Repeat        int              `json:"repeat"`
	Task          string           `json:"task"`
	CheckDigest   string           `json:"check_sha256"`
	Base          string           `json:"base,omitempty"`
	WallTime      time.Duration    `json:"wall_time_ns"`
	RunOutcome    string           `json:"run_outcome"`
	PolicyOutcome string           `json:"policy_outcome"`
	Metrics       EvalMetrics      `json:"metrics"`
	Changes       []EvalChange     `json:"changes"`
	Trace         []evalTraceEvent `json:"trace"`
	TraceDigest   string           `json:"trace_sha256,omitempty"`
	Grade         EvalGrade        `json:"grade"`
	Context       *ContextStats    `json:"context,omitempty"`
}

type EvalMetrics struct {
	ModelRequests         int      `json:"model_requests"`
	Turns                 int      `json:"accepted_turns"`
	ProposedCalls         int      `json:"proposed_calls"`
	DispatchedCalls       int      `json:"dispatched_calls"`
	Results               int      `json:"results"`
	HostChecks            int      `json:"host_authorized_checks"`
	BashApprovals         int      `json:"bash_approvals"`
	PolicyDenials         int      `json:"policy_denials"`
	OperatorInterventions int      `json:"operator_interventions"`
	OutputBytes           int      `json:"captured_output_bytes"`
	ToolResultBytes       int      `json:"tool_result_json_bytes"`
	Reads                 int      `json:"file_reads"`
	Edits                 int      `json:"file_edits"`
	StaleAttempts         int      `json:"stale_attempts"`
	AmbiguousAttempts     int      `json:"ambiguous_attempts"`
	ReportedUsage         *Usage   `json:"reported_usage"`
	UsageUnknownTurns     int      `json:"unknown_usage_turns"`
	EstimatedCost         *float64 `json:"estimated_cost"`
}

type EvalGrade struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

type evalModelCounter struct {
	model    Model
	requests int
}

func (m *evalModelCounter) Next(ctx context.Context, request Request) (Turn, error) {
	m.requests++
	return m.model.Next(ctx, request)
}

type evalTrialPlan struct {
	fixture evalFixture
	repeat  int
	variant string
}

// Eval runs only the built-in local fixtures. Options never select an
// executable, script, grader, repository, or provider from the caller.
func Eval(ctx context.Context, options EvalOptions) (EvalReport, error) {
	report := EvalReport{
		Version: 1, Model: evalModel, Policy: evalPolicy, Grader: evalGrader, Variant: options.Variant,
		Seed: options.Seed, Repeats: evalRepeats, Limits: DefaultLimits(),
		Scores: make(map[string]EvalScore),
	}
	plan, err := planEval(options)
	if err != nil {
		return report, err
	}
	if options.Variant == "tools" {
		report.Policy = evalToolPolicy
	}
	root, err := os.MkdirTemp("", "orein-eval-")
	if err != nil {
		return report, err
	}
	defer os.RemoveAll(root)

	for _, item := range plan {
		if cause := context.Cause(ctx); cause != nil {
			report.Pairs = pairEvalTrials(report.Trials)
			return report, cause
		}
		trial := runEvalTrial(ctx, root, item, report.Limits)
		report.Trials = append(report.Trials, trial)
		score := report.Scores[trial.Variant]
		switch trial.Grade.Status {
		case "passed":
			report.Passed++
			score.Passed++
		case "failed":
			report.Failed++
			score.Failed++
		default:
			report.Errors++
			score.Errors++
		}
		report.Scores[trial.Variant] = score
	}
	report.Pairs = pairEvalTrials(report.Trials)
	return report, context.Cause(ctx)
}

func planEval(options EvalOptions) ([]evalTrialPlan, error) {
	var variants []string
	fixtures := evalFixtures()
	switch options.Variant {
	case "reference", "control":
		variants = []string{options.Variant}
	case "paired":
		variants = []string{"reference", "control"}
	case "tools":
		variants = []string{evalBashOnly, evalPreciseTools}
	case "context":
		variants = []string{evalFullContext, evalCompactContext}
		fixtures = evalContextFixtures()
	default:
		return nil, fmt.Errorf("%w: variant must be reference, control, paired, tools or context", ErrEvalOptions)
	}
	var plan []evalTrialPlan
	for _, fixture := range fixtures {
		if (options.Fixture == "" && fixture.holdout) || (options.Fixture != "" && fixture.name != options.Fixture) {
			continue
		}
		for repeat := 1; repeat <= evalRepeats; repeat++ {
			for _, variant := range variants {
				plan = append(plan, evalTrialPlan{fixture: fixture, repeat: repeat, variant: variant})
			}
		}
	}
	if len(plan) == 0 {
		return nil, fmt.Errorf("%w: unknown built-in fixture %q", ErrEvalOptions, options.Fixture)
	}
	shuffle := rand.New(rand.NewPCG(options.Seed, 0x6f7265696e))
	shuffle.Shuffle(len(plan), func(i, j int) { plan[i], plan[j] = plan[j], plan[i] })
	return plan, nil
}

func runEvalTrial(ctx context.Context, suiteRoot string, item evalTrialPlan, limits Limits) (trial EvalTrial) {
	started := time.Now()
	f := item.fixture
	trial = EvalTrial{Fixture: f.name, Variant: item.variant, Task: f.task, Repeat: item.repeat, Holdout: f.holdout,
		CheckDigest: journalDigest([]byte(evalVerification(f, item.variant))),
		RunOutcome:  "not_started", PolicyOutcome: "not_requested", Trace: []evalTraceEvent{}, Changes: []EvalChange{}}
	defer func() { trial.WallTime = time.Since(started) }()

	root, err := os.MkdirTemp(suiteRoot, "trial-")
	if err != nil {
		trial.Grade = evalError("setup", err)
		return trial
	}
	defer os.RemoveAll(root)
	w, err := openEvalWorkspace(ctx, root, f)
	if err != nil {
		trial.Grade = evalError("setup", err)
		return trial
	}
	defer func() {
		if err := w.Close(); err != nil {
			trial.Grade = evalError("cleanup", err)
		}
	}()
	trial.Base = w.base

	events, requests, stats, runErr, evidenceErr := runEvalModel(ctx, root, w, f, item.variant, limits)
	trial.Context = stats
	trial.RunOutcome, _ = evalOutcome(runErr)
	evidence, err := inspectEvalTrace(events, w, f, item.variant, limits, runErr)
	trial.Trace, trial.Metrics, trial.PolicyOutcome = evidence.trace, evidence.metrics, evidence.policy
	trial.Metrics.ModelRequests = requests
	trial.TraceDigest = digestEvalTrace(trial.Trace)
	if evidenceErr != nil {
		trial.RunOutcome = "error"
		trial.Grade = evalError("recording", evidenceErr)
		return trial
	}
	if err != nil {
		trial.Grade = evalFailure("invalid_trace", err.Error())
		return trial
	}
	if trial.RunOutcome == "error" {
		trial.Grade = evalError("execution", runErr)
		return trial
	}
	if err := checkEvalSource(ctx, w, f); err != nil {
		trial.Grade = evalError("source_changed", err)
		return trial
	}

	files, changes, err := readEvalFiles(w.dir, f)
	trial.Changes = changes
	if err != nil {
		trial.Grade = evalFailure("invalid_files", err.Error())
		return trial
	}
	if isContextComparison(item.variant) {
		trial.Grade = gradeEvalContext(ctx, suiteRoot, root, f, files, evidence, trial.RunOutcome)
		return trial
	}
	if evidence.toolComparison {
		if err := gradeToolEvidence(f, item.variant, evidence); err != nil {
			trial.Grade = evalFailure("wrong_tool_evidence", err.Error())
			return trial
		}
	}
	trial.Grade = gradeEval(ctx, suiteRoot, root, f, files, evidence, trial.RunOutcome)
	return trial
}

func openEvalWorkspace(ctx context.Context, root string, f evalFixture) (*Workspace, error) {
	source, home := filepath.Join(root, "source"), filepath.Join(root, "home")
	for _, dir := range []string{source, home} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return nil, err
		}
	}
	for path, data := range f.base {
		if err := os.WriteFile(filepath.Join(source, path), []byte(data), 0o644); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	env := append(localEnv(home), "GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z")
	for _, args := range [][]string{
		{"init", "--quiet", "--template=", "--object-format=sha1", "--initial-branch=fixture"},
		{"add", "--all"},
		{"-c", "user.name=Orein Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "Seed offline evaluation"},
	} {
		result, err := runProcess(ctx, source, env, "/usr/bin/git", args...)
		if _, err := gitOutput("seed fixture", result, err); err != nil {
			return nil, err
		}
	}
	return OpenWorkspace(ctx, source)
}

func runEvalModel(ctx context.Context, root string, w *Workspace, f evalFixture, variant string, limits Limits) (events []Event, requests int, stats *ContextStats, runErr, recordErr error) {
	path := filepath.Join(root, "trace.jsonl")
	start := JournalStart{Task: f.task, Check: evalCheck, ModelID: evalModel, Limits: limits, Fixture: true, FileTools: variant == evalPreciseTools}
	journal, err := CreateJournal(path, start)
	if err != nil {
		return nil, 0, nil, nil, err
	}
	defer func() { recordErr = errors.Join(recordErr, journal.Close()) }()
	events = append(events, Event{Kind: EventStart, Start: &start})
	record := func(event Event) error {
		if err := journal.Append(event); err != nil {
			recordErr = err
			return err
		}
		events = append(events, event)
		return nil
	}
	turns := f.script(variant)
	fixture := &FixtureExecution{Workspace: w, Verification: evalVerification(f, variant), FileTools: start.FileTools}
	if isToolComparison(variant) {
		turns = toolEvalScript(f, variant)
		fixture.Approve = evalToolApprover(f, w.dir)
	}
	model := &evalModelCounter{model: ScriptedModel(turns)}
	config := Config{Task: f.task, Check: evalCheck, ModelID: evalModel, Limits: limits, JournalPath: path,
		Fixture: fixture}
	if isContextComparison(variant) {
		config.Context = ContextOptions{MaxBytes: evalContextBytes, Compact: variant == evalCompactContext}
		model.model = newEvalContextModel(f, limits)
	}
	outcome, runErr := Run(ctx, config, model, nil, record)
	if recordErr == nil {
		_, code := evalOutcome(runErr)
		if runErr == nil && outcome.LastCheck != nil && outcome.LastCheck.ExitCode != 0 {
			code = 3
		}
		_ = record(Event{Kind: EventEnd, End: &JournalEnd{ExitCode: code}})
	}
	return events, model.requests, outcome.Context, runErr, recordErr
}

func evalOutcome(err error) (string, int) {
	switch {
	case err == nil:
		return "completed", 2
	case errors.Is(err, ErrDenied):
		return "denied", 1
	case errors.Is(err, ErrInvalidTurn):
		return "rejected", 1
	case errors.Is(err, ErrContextWindow):
		return "context_limit", 4
	case errors.Is(err, ErrLimit):
		return "budget_exhausted", 4
	case errors.Is(err, context.Canceled):
		return "interrupted", 130
	default:
		return "error", 1
	}
}

func checkEvalSource(ctx context.Context, w *Workspace, f evalFixture) error {
	files, changes, err := readEvalFiles(w.repo, f)
	if err != nil {
		return err
	}
	if len(changes) != 0 || len(files) != len(f.base) {
		return errors.New("fixture source files changed")
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	head, err := w.git(ctx, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return err
	}
	if strings.TrimSpace(head) != w.base {
		return errors.New("fixture source HEAD changed")
	}
	status, err := w.git(ctx, "status", "--porcelain", "-z", "--untracked-files=all")
	if err == nil && status != "" {
		return errors.New("fixture source index or checkout changed")
	}
	return err
}

func digestEvalTrace(events []evalTraceEvent) string {
	data, _ := json.Marshal(events) // The trace contains only concrete JSON types.
	return journalDigest(data)
}

func evalFailure(reason, detail string) EvalGrade {
	return EvalGrade{Status: "failed", Reason: reason, Detail: detail}
}

func evalError(reason string, err error) EvalGrade {
	return EvalGrade{Status: "error", Reason: reason, Detail: err.Error()}
}
