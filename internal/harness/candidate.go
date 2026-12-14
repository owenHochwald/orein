package harness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type Candidate struct {
	Digest string `json:"digest"`
	Patch  []byte `json:"patch"`
}

func (c Candidate) validate() error {
	if len(c.Patch) == 0 || len(c.Patch) > outputLimit || journalDigest(c.Patch) != c.Digest {
		return errors.New("candidate patch digest does not match")
	}
	return nil
}

type CandidateVerification struct {
	Digest string         `json:"digest"`
	Result *CommandResult `json:"result,omitempty"`
	Error  string         `json:"error,omitempty"`
}

type Inspection struct {
	Recovery
	Repository   string                 `json:"repository,omitempty"`
	Check        string                 `json:"check,omitempty"`
	Digest       string                 `json:"digest,omitempty"`
	Verified     bool                   `json:"verified"`
	Verification *CandidateVerification `json:"verification,omitempty"`
}

func InspectJournal(path string) (Inspection, []byte, error) {
	projection, err := inspectJournal(path)
	if err != nil {
		return Inspection{}, nil, err
	}
	state := projection.state
	view := Inspection{Recovery: projection.view, Verification: state.verification}
	if state.session != nil {
		view.Repository = state.session.Repository
		view.Check = state.session.Verification
	}
	var patch []byte
	if state.candidate != nil {
		view.Digest = state.candidate.Digest
		view.Verified = state.end != nil && state.end.ExitCode == 0
		patch = state.candidate.Patch
	}
	return view, patch, nil
}

func inspectJournal(path string) (journalProjection, error) {
	file, err := openLockedJournal(path, os.O_RDONLY)
	if err != nil {
		return journalProjection{}, err
	}
	projection, err := readFileJournal(file)
	if err := errors.Join(err, file.Close()); err != nil {
		return journalProjection{}, err
	}
	if projection.view.RecoveredTail {
		return journalProjection{}, errors.New("journal has a torn tail; run orein resume before inspecting or applying it")
	}
	return projection, nil
}

// CompleteCandidate exports and optionally verifies the final detached
// worktree. The check is the host's existing verification operation.
func CompleteCandidate(ctx context.Context, w *Workspace, check string, timeout time.Duration, originalExit int, journal Journal) (int, error) {
	patch, err := snapshotCandidate(ctx, w)
	if err != nil {
		return 1, err
	}
	if len(patch) == 0 {
		return originalExit, nil
	}
	candidate := Candidate{Digest: journalDigest(patch), Patch: patch}
	if err := appendEvent(journal, Event{Kind: EventCandidate, Candidate: &candidate}); err != nil {
		return 1, err
	}
	if strings.TrimSpace(check) == "" {
		return 2, nil
	}
	return verifyCandidate(ctx, w, check, timeout, candidate, journal)
}

func snapshotCandidate(ctx context.Context, w *Workspace) ([]byte, error) {
	if err := checkCandidateWorkspacePath(w); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	index, err := newCandidateIndex(ctx, w)
	if err != nil {
		return nil, err
	}
	return index.snapshot(ctx, w.dir)
}

func checkCandidateWorkspacePath(w *Workspace) error {
	dir, err := filepath.EvalSymlinks(w.dir)
	if err != nil {
		return err
	}
	if dir != w.dir {
		return errors.New("candidate workspace path was redirected")
	}
	return nil
}

func verifyCandidate(ctx context.Context, source *Workspace, check string, timeout time.Duration, candidate Candidate, journal Journal) (code int, err error) {
	setup, cancel := context.WithTimeout(ctx, gitTimeout)
	fresh, err := openCandidateVerification(setup, source)
	cancel()
	if err != nil {
		return 1, err
	}
	defer func() { err = errors.Join(err, fresh.Close()) }()
	if err := prepareCandidateCheck(ctx, fresh, candidate); err != nil {
		return 1, err
	}
	before, err := captureVerificationSnapshot(ctx, fresh)
	if err != nil {
		return 1, err
	}
	if err := context.Cause(ctx); err != nil {
		return 1, err
	}
	action := Action{Command: check, Directory: fresh.dir}
	intent := Event{Kind: EventVerifyIntent, Action: &action, Verification: &CandidateVerification{Digest: candidate.Digest}}
	if err := appendEvent(journal, intent); err != nil {
		return 1, err
	}
	result, checkErr := runCheck(ctx, timeout, func(ctx context.Context, _ CheckArgs) (CheckResult, error) {
		return fresh.bash(ctx, action)
	}, CheckArgs{})
	verification := CandidateVerification{Digest: candidate.Digest}
	if checkErr == nil {
		verification.Result = &result
		var after verificationSnapshot
		after, checkErr = captureVerificationSnapshot(ctx, fresh)
		if checkErr == nil && before != after {
			checkErr = errors.New("verification workspace does not match the candidate digest: files or Git state changed")
		}
	}
	if checkErr != nil {
		verification.Error = checkErr.Error()
	}
	if err := appendEvent(journal, Event{Kind: EventVerification, Verification: &verification}); err != nil {
		return 1, err
	}
	if checkErr != nil {
		return 1, checkErr
	}
	if cause := context.Cause(ctx); cause != nil {
		return 1, cause
	}
	if result.ExitCode != 0 {
		return 3, nil
	}
	return 0, nil
}

func prepareCandidateCheck(ctx context.Context, fresh *Workspace, candidate Candidate) error {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	index, err := newCandidateIndex(ctx, fresh)
	if err != nil {
		return err
	}
	path, err := index.validatePatch(ctx, candidate)
	if err != nil {
		return err
	}
	if err := index.apply(ctx, fresh.dir, path, true); err != nil {
		return err
	}
	if err := index.apply(ctx, fresh.dir, path, false); err != nil {
		return err
	}
	return matchCandidateSnapshot(ctx, fresh, candidate)
}

func matchCandidateSnapshot(ctx context.Context, w *Workspace, candidate Candidate) error {
	patch, err := snapshotCandidate(ctx, w)
	if err != nil {
		return err
	}
	if !bytes.Equal(patch, candidate.Patch) {
		return errors.New("verification workspace does not match the candidate digest")
	}
	return nil
}

func ApplyCandidate(ctx context.Context, journalPath, repository, approvedDigest string) (err error) {
	projection, err := inspectJournal(journalPath)
	if err != nil {
		return err
	}
	state := projection.state
	if state.candidate == nil {
		return errors.New("journal has no candidate")
	}
	if approvedDigest == "" || approvedDigest != state.candidate.Digest {
		return fmt.Errorf("%w: approve the exact candidate digest from inspect", ErrDenied)
	}
	if state.end == nil || state.end.ExitCode != 0 {
		return errors.New("candidate has no completed successful verification")
	}
	w, err := newWorkspace(repository)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(w.root)) }()
	if w.repo != state.session.Repository {
		return fmt.Errorf("%w: destination differs from the recorded checkout", ErrDenied)
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	if err := requireCandidateBase(ctx, w, state.session.Base); err != nil {
		return err
	}
	lock, err := os.Open(w.gitDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return errors.New("another Orein apply holds this checkout")
		}
		return err
	}
	index, err := newCandidateIndex(ctx, w)
	if err != nil {
		return err
	}
	path, err := index.validatePatch(ctx, *state.candidate)
	if err != nil {
		return err
	}
	if err := index.apply(ctx, w.repo, path, true); err != nil {
		return err
	}
	if err := requireCandidateBase(ctx, w, state.session.Base); err != nil {
		return err
	}
	return index.apply(ctx, w.repo, path, false)
}

func requireCandidateBase(ctx context.Context, w *Workspace, base string) error {
	if err := w.inspectCheckout(ctx); err != nil {
		return err
	}
	if w.base != base {
		return errors.New("stale base: destination HEAD differs from the recorded base")
	}
	return nil
}
