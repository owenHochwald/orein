package harness

import (
	"bytes"
	"errors"
	"strings"
)

type JournalStart struct {
	Task      string   `json:"task"`
	Check     string   `json:"check"`
	ModelID   string   `json:"model_id,omitempty"`
	Limits    Limits   `json:"limits"`
	Fixture   bool     `json:"fixture"`
	Candidate bool     `json:"candidate,omitempty"`
	FileTools bool     `json:"file_tools,omitempty"`
	Lineage   *Lineage `json:"lineage,omitempty"`
	Steering  bool     `json:"steering,omitempty"`
}

type JournalEnd struct {
	ExitCode int `json:"exit_code"`
}

type PendingIntent struct {
	CallID string   `json:"call_id"`
	Tool   ToolName `json:"tool"`
	Action *Action  `json:"action,omitempty"`
}

type Recovery struct {
	Status            string         `json:"status"`
	Events            uint64         `json:"events"`
	Base              string         `json:"base,omitempty"`
	ExitCode          *int           `json:"exit_code,omitempty"`
	Pending           *PendingIntent `json:"pending,omitempty"`
	RecoveredTail     bool           `json:"recovered_tail,omitempty"`
	Lineage           *Lineage       `json:"lineage,omitempty"`
	SteeringDelivered uint64         `json:"steering_delivered,omitempty"`
}

type journalState struct {
	start            *JournalStart
	session          *FixtureSession
	turn             *Turn
	nextCall         int
	ids              map[string]struct{}
	pending          *PendingIntent
	end              *JournalEnd
	stopped          bool
	checkExit        int
	candidate        *Candidate
	verification     *CandidateVerification
	steered          uint64
	awaitingSteering bool
}

// accept validates the trace in the same order the host authorizes effects.
// It is also used on writes so a valid journal is always replayable.
func (s *journalState) accept(e Event) error {
	if s.end != nil || !singleJournalPayload(e) || (s.start == nil && e.Kind != EventStart) {
		return errors.New("unexpected journal event")
	}
	switch e.Kind {
	case EventStart:
		if s.start != nil || e.Start == nil || e.Start.Task == "" || (e.Start.FileTools && !e.Start.Fixture) {
			return errors.New("invalid journal start")
		}
		if (e.Start.Lineage != nil && (!e.Start.Fixture || !e.Start.Lineage.valid())) ||
			(e.Start.ModelID != "" && (e.Start.Lineage != nil || e.Start.Steering)) {
			return errors.New("invalid scripted lineage or steering configuration")
		}
		s.start = e.Start
		s.ids = make(map[string]struct{})
	case EventSession:
		if e.Session == nil || !s.start.Fixture || s.session != nil || s.turn != nil ||
			e.Session.Base == "" || e.Session.Directory == "" || e.Session.Repository == "" ||
			e.Session.Task != s.start.Task || e.Session.Check != s.start.Check ||
			e.Session.ModelID != s.start.ModelID || e.Session.Limits != s.start.Limits || e.Session.FileTools != s.start.FileTools {
			return errors.New("invalid fixture session")
		}
		if s.start.Lineage != nil && s.start.Lineage.Checkpoint != e.Session.Base {
			return errors.New("session base differs from the explicit lineage checkpoint")
		}
		s.session = e.Session
	case EventSteering:
		if e.Steering == nil || !s.start.Steering || !s.steeringBoundary() || s.steered >= maxSteeringMessages ||
			e.Steering.Sequence != s.steered+1 || !e.Steering.valid() {
			return errors.New("steering does not match the next safe boundary")
		}
		s.steered++
		s.awaitingSteering = false
	case EventFinishDeferred:
		if !s.start.Steering || !s.steeringBoundary() || s.awaitingSteering || e.Turn == nil || len(e.Turn.Calls) != 0 {
			return errors.New("invalid deferred finish")
		}
		s.awaitingSteering = true
	case EventTurn:
		if e.Turn == nil || s.stopped || s.awaitingSteering || (s.start.Fixture && s.session == nil) ||
			(s.turn != nil && (len(s.turn.Calls) == 0 || s.nextCall != len(s.turn.Calls))) {
			return errors.New("unexpected model turn")
		}
		if _, err := validateCalls(e.Turn.Calls, s.start.Check, s.start.Fixture, s.start.FileTools, s.ids); err != nil {
			return err
		}
		s.turn, s.nextCall = e.Turn, 0
	case EventIntent:
		if e.Call == nil || s.stopped || s.pending != nil || s.turn == nil || s.nextCall >= len(s.turn.Calls) {
			return errors.New("unexpected tool intent")
		}
		want := s.turn.Calls[s.nextCall]
		if e.Call.ID != want.ID || e.Call.Name != want.Name || !bytes.Equal(e.Call.Args, want.Args) ||
			!s.matchesAction(want, e.Action) {
			return errors.New("intent does not match the ordered call")
		}
		s.pending = &PendingIntent{CallID: want.ID, Tool: want.Name, Action: e.Action}
	case EventResult:
		if e.Result == nil || s.pending == nil || s.candidate != nil || e.Result.CallID != s.pending.CallID || !matchesResult(s.pending.Tool, e.Result) {
			return errors.New("result does not match the pending intent")
		}
		if e.Result.Check != nil {
			s.checkExit = e.Result.Check.ExitCode
		}
		s.stopped = e.Result.Error != ""
		s.pending = nil
		s.nextCall++
	case EventCandidate:
		if e.Candidate == nil || s.session == nil || !s.start.Candidate || s.candidate != nil ||
			s.turn == nil || len(s.turn.Calls) != 0 || e.Candidate.validate() != nil {
			return errors.New("invalid candidate or patch digest")
		}
		s.candidate = e.Candidate
	case EventVerifyIntent:
		if s.candidate == nil || s.pending != nil || s.verification != nil || e.Verification == nil ||
			e.Verification.Digest != s.candidate.Digest || e.Verification.Result != nil || e.Verification.Error != "" ||
			e.Action == nil || e.Action.File != nil || strings.TrimSpace(s.session.Verification) == "" ||
			e.Action.Command != s.session.Verification || e.Action.Directory == "" ||
			e.Action.Directory == s.session.Directory || e.Action.Directory == s.session.Repository {
			return errors.New("invalid candidate verification intent")
		}
		s.pending = &PendingIntent{CallID: "candidate-verification", Tool: ToolCheck, Action: e.Action}
	case EventVerification:
		if s.candidate == nil || s.pending == nil || e.Verification == nil ||
			e.Verification.Digest != s.candidate.Digest || (e.Verification.Result == nil && e.Verification.Error == "") {
			return errors.New("verification does not match the candidate")
		}
		s.verification = e.Verification
		s.pending = nil
	case EventEnd:
		if e.End == nil || s.pending != nil || !s.validExit(e.End.ExitCode) {
			return errors.New("invalid journal end")
		}
		s.end = e.End
	default:
		return errors.New("unknown journal event")
	}
	return nil
}

func (s *journalState) steeringBoundary() bool {
	return (!s.start.Fixture || s.session != nil) && s.pending == nil && !s.stopped && s.candidate == nil &&
		(s.turn == nil || (len(s.turn.Calls) > 0 && s.nextCall == len(s.turn.Calls)))
}

func singleJournalPayload(e Event) bool {
	count := 0
	for _, exists := range []bool{e.Start != nil, e.Session != nil, e.Turn != nil, e.Call != nil, e.Result != nil, e.Candidate != nil, e.Verification != nil, e.End != nil, e.Steering != nil} {
		if exists {
			count++
		}
	}
	return count == 1 && (e.Action == nil || e.Kind == EventIntent || e.Kind == EventVerifyIntent)
}

func (s *journalState) matchesAction(call Call, action *Action) bool {
	if !s.start.Fixture {
		return action == nil
	}
	if action == nil || s.session == nil || action.Directory != s.session.Directory {
		return false
	}
	if isFileTool(call.Name) {
		file, valid := parseFileAction(call.Name, call.Args)
		return s.session.FileTools && valid && action.Command == "" && action.File != nil && *action.File == file
	}
	if action.File != nil || strings.TrimSpace(action.Command) == "" || strings.ContainsRune(action.Command, 0) {
		return false
	}
	if call.Name == ToolCheck {
		return action.Command == s.session.Verification
	}
	command, _ := parseStringArg(call.Args, "command")
	return action.Command == command
}

func matchesResult(tool ToolName, result *Result) bool {
	if result.Error != "" {
		return result.Check == nil && result.Bash == nil && result.File == nil
	}
	if isFileTool(tool) {
		return result.Check == nil && result.Bash == nil && result.File != nil && validFileResult(tool, *result.File)
	}
	if result.File != nil {
		return false
	}
	if tool == ToolCheck {
		return result.Check != nil && result.Bash == nil
	}
	return result.Bash != nil && result.Check == nil
}

func (s *journalState) validExit(code int) bool {
	if s.candidate != nil {
		switch code {
		case 0, 3:
			v := s.verification
			return v != nil && v.Error == "" && v.Result != nil && (code == 0) == (v.Result.ExitCode == 0)
		case 2:
			return s.verification == nil
		}
	}
	switch code {
	case 1, 4, 130:
		return true
	case 2, 3:
		return s.turn != nil && len(s.turn.Calls) == 0 && (code == 3) == (s.checkExit != 0)
	default:
		return false
	}
}

func (s *journalState) recovery() Recovery {
	view := Recovery{Status: "paused", Pending: s.pending, Lineage: s.start.Lineage, SteeringDelivered: s.steered}
	if s.session != nil {
		view.Base = s.session.Base
	}
	if s.pending != nil {
		view.Status = "uncertain"
	} else if s.end != nil {
		view.ExitCode = &s.end.ExitCode
		switch s.end.ExitCode {
		case 0, 2, 3:
			view.Status = "finished"
		case 130:
			view.Status = "interrupted"
		default:
			view.Status = "stopped"
		}
	}
	return view
}
