// Command mutation verifies deliberately changed domain behavior against unit tests.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func test(name, overlay, pkg string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	args := []string{"test", "-count=1", "-json", "-timeout=30s", "-run", "^" + name + "$"}
	if overlay != "" {
		args = append(args, "-overlay="+overlay)
	}
	out, err := exec.CommandContext(ctx, "go", append(args, pkg)...).CombinedOutput()
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	return out, err
}

func run() error {
	dir, err := os.MkdirTemp("", "orein-mutants-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	passed := make(map[string]bool)
	for _, mutant := range []struct{ name, file, test, before, after string }{
		{"reject_last_turn", "budget.go", "TestBudgetBoundaries", "b.remaining == 0", "b.remaining <= 1"},
		{"never_spend_turn", "budget.go", "TestBudgetBoundaries", "b.remaining--", "b.remaining += 0"},
		{"never_spend_calls", "run.go", "TestRunBudgets", "calls -= uint(len(turn.Calls))", "calls -= 0"},
		{"allow_duplicate_id", "run.go", "TestRunRejectsInvalidTurnBeforeDispatch", "ids[call.ID]; seen", "ids[call.ID]; seen && false"},
		{"allow_invalid_utf8_args", "run.go", "TestRunCheckArgumentEncoding", "!utf8.Valid(raw) ||", "(!utf8.Valid(raw) && false) ||"},
		{"dispatch_after_intent_error", "run.go", "TestRunJournalFailureStopsEffects", "appendEvent(journal, intent); err != nil", "appendEvent(journal, intent); err != nil && false"},
		{"ignore_declined_bash", "policy.go", "TestFixturePolicyBeforeEffect", "f.Approve(ctx, action); err != nil", "f.Approve(ctx, action); err != nil && false"},
		{"allow_dirty_fixture", "workspace.go", "TestWorkspaceRefusesDirtyCheckout", "if status != \"\"", "if status != \"\" && false"},
		{"unbounded_process_capture", "process.go", "TestProcessBoundsBothStreams", "min(len(p), outputLimit-len(c.data))", "len(p)"},
		{"honor_git_replacement_refs", "process.go", "TestWorkspaceUsesLiteralHEAD", "\"GIT_NO_REPLACE_OBJECTS=1\",", ""},
		{"allow_hidden_index_changes", "workspace.go", "TestWorkspaceRejectsFlagsThatHideChanges", "if tag == \"S\" || tag != strings.ToUpper(tag)", "if (tag == \"S\" || tag != strings.ToUpper(tag)) && false"},
		{"allow_unrecordable_verification", "policy.go", "TestFixtureRefusesUnrecordableVerification", "!utf8.ValidString(f.Verification) ||", "(!utf8.ValidString(f.Verification) && false) ||"},
		{"ignore_provider_retry_limit", "openai_http.go", "TestOpenAIBoundsTransientRetries", "attempt >= openAIMaxAttempts", "attempt > openAIMaxAttempts"},
		{"allow_duplicate_provider_call", "openai.go", "TestOpenAIRejectsInvalidTurns", "if seen[call.ID]", "if seen[call.ID] && false"},
		{"pair_provider_result_with_response_id", "openai.go", "TestOpenAIOrderedContinuation", "CallID: result.CallID, Output:", "CallID: previous.id, Output:"},
		{"enable_verbose_header_transport", "openai.go", "TestOpenAIProductionTransportUsesHTTP1", "protocols.SetHTTP1(true)", "protocols.SetHTTP1(true)\n\t\tprotocols.SetHTTP2(true)"},
		{"skip_journal_sync", "journal.go", "TestJournalSyncBeforeDispatchAndStopOnFailure", "return out.Sync()", "return nil"},
		{"allow_multiple_journal_writers", "journal.go", "TestJournalRefusesDuplicateWriter", "syscall.LOCK_EX|syscall.LOCK_NB", "syscall.LOCK_SH|syscall.LOCK_NB"},
		{"ignore_journal_checksum", "journal.go", "TestJournalRejectsInteriorCorruption", "journalDigest(record.Event) != record.SHA256", "(journalDigest(record.Event) != record.SHA256 && false)"},
		{"accept_mismatched_journal_result", "journal_replay.go", "TestJournalRejectsInteriorCorruption", "e.Result.CallID != s.pending.CallID", "(e.Result.CallID != s.pending.CallID && false)"},
		{"ignore_candidate_approval_digest", "candidate.go", "TestCandidateApplyRequiresReviewedDigestAndVerification", "approvedDigest != state.candidate.Digest", "(approvedDigest != state.candidate.Digest && false)"},
		{"apply_unverified_candidate", "candidate.go", "TestCandidateApplyRequiresReviewedDigestAndVerification", "state.end == nil || state.end.ExitCode != 0", "(state.end == nil || state.end.ExitCode != 0) && false"},
		{"allow_candidate_symlink_mode", "candidate_git.go", "TestCandidatePathValidation", "mode == \"100755\"", "mode == \"100755\" || mode == \"120000\""},
		{"accept_verification_for_other_patch", "journal_replay.go", "TestCandidateJournalBindsPatchAndVerification", "e.Verification.Digest != s.candidate.Digest || (e.Verification.Result", "(e.Verification.Digest != s.candidate.Digest && false) || (e.Verification.Result"},
		{"allow_verification_to_change_checkout", "candidate.go", "TestCandidateVerificationRejectsChangedFileMode", "checkErr == nil && before != after", "checkErr == nil && before != after && false"},
		{"allow_unpermitted_eval_change", "eval_grade.go", "TestEvalRejectsUnpermittedFiles", "fixture.edits[path]; !editable", "fixture.edits[path]; !editable && false"},
		{"trust_eval_exit_instead_of_observation", "eval_grade.go", "TestEvalRequiresCorrectObservation", "!matchesEvalCheck(check, 0, f.base[\"workers.txt\"], \"\")", "!matchesEvalCheck(check, 0, f.base[\"workers.txt\"], \"\") && false"},
		{"allow_eval_without_oracle", "eval_grade.go", "TestEvalRequiresKnownGrader", "return evalError(\"grader_config\", fmt.Errorf(\"unknown fixture grader %q\", f.grade))", "return EvalGrade{Status: \"passed\"}"},
		{"allow_overlapping_exact_edit", "file_tools.go", "TestExactEditRefusesStaleAndOverlappingPreimages", "bytes.Contains(data[i+1:], old)", "bytes.Contains(data[i+1:], old) && false"},
		{"follow_rooted_file_parent_symlink", "file_tools.go", "TestRootedFileToolsRefuseRedirectedPaths", "if !checkFileAncestors(root, name)", "if !checkFileAncestors(root, name) && false"},
		{"edit_without_durable_intent", "run.go", "TestFileEditRequiresDurableIntentAndOptIn", "appendEvent(journal, Event{Kind: EventIntent, Call: &call, Action: &action}); err != nil", "appendEvent(journal, Event{Kind: EventIntent, Call: &call, Action: &action}); err != nil && false"},
		{"normalize_malformed_edit_preimage", "file_tools.go", "TestExactEditDoesNotNormalizeMalformedUnicode", "!validFileUnicodeEscapes(raw)", "(!validFileUnicodeEscapes(raw) && false)"},
		{"discard_active_context_exchange", "context.go", "TestContextRejectsOversizePinnedOrActive", "len(request.History) <= 1", "len(request.History) == 0"},
		{"project_incomplete_context_exchange", "context.go", "TestContextRejectsIncompleteOrMisorderedExchange", "if !completeContextExchange(exchange)", "if !completeContextExchange(exchange) && false"},
		{"unpin_context_limits", "run.go", "TestContextCompactionPreservesRawJournal", "ContextPins{Limits: limits,", "ContextPins{Limits: Limits{},"},
		{"allow_unselected_branch_checkpoint", "workspace.go", "TestBranchHistoryUsesExplicitWorkspaceCheckpoint", "checkpoint != \"\" && w.base != checkpoint", "checkpoint != \"\" && w.base != checkpoint && false"},
		{"branch_from_uncertain_journal", "lineage.go", "TestBranchRejectsUncertainOrUncheckpointedParent", "if projection.view.RecoveredTail || s.pending != nil || s.end == nil || projection.view.Status != \"finished\"", "if (projection.view.RecoveredTail || s.pending != nil || s.end == nil || projection.view.Status != \"finished\") && false"},
		{"allow_steering_between_tool_calls", "journal_replay.go", "TestSteeringJournalRejectsAnIncompleteTurnOrSkippedSequence", "len(s.turn.Calls) > 0 && s.nextCall == len(s.turn.Calls)", "len(s.turn.Calls) > 0"},
		{"ignore_late_follow_up", "run.go", "TestFollowUpDefersFinishWithoutRefundingBudget", "if len(pending) != 0", "if len(pending) != 0 && false"},
		{"allow_non_read_issue_tool", "issueexperiment/issue.go", "TestNativeLookupEnforcesReadOnly", "req.Name != getToolName", "req.Name != getToolName && false"},
		{"accept_wrong_mock_issue_payload", "issueexperiment/compare.go", "TestIndependentIssueGradeRejectsWrongEvidence", "!reflect.DeepEqual(issue, s.issue)", "(!reflect.DeepEqual(issue, s.issue) && false)"},
		{"allow_issue_rpc_before_initialization", "issueexperiment/mcp.go", "TestMCPRequiresCompletedInitialization", "case !s.ready:", "case !s.ready && false:"},
		{"drop_ungraded_mcp_tool_fields", "issueexperiment/adapters.go", "TestMCPRefusesFailureEvidenceCarryingIssueData", "!onlyFields(fields, \"content\", \"structuredContent\", \"isError\")", "(!onlyFields(fields, \"content\", \"structuredContent\", \"isError\") && false)"},
		{"ignore_mcp_denial_message", "issueexperiment/adapters.go", "TestMCPRefusesFailureEvidenceCarryingIssueData", "&& reply.Error.Message == unknownToolMessage", ""},
	} {
		folder, file := filepath.Split(mutant.file)
		if folder == "" {
			folder = "harness"
		}
		pkgDir := filepath.Join("internal", folder)
		pkg := "./" + filepath.ToSlash(pkgDir)
		baseline := pkg + ":" + mutant.test
		if !passed[baseline] {
			out, err := test(mutant.test, "", pkg)
			if err != nil || !hasEvent(out, "pass", mutant.test) {
				return fmt.Errorf("baseline failed or %s did not run: %v\n%s", mutant.test, err, out)
			}
			passed[baseline] = true
		}
		src, err := filepath.Abs(filepath.Join(pkgDir, file))
		if err != nil {
			return err
		}
		original, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if strings.Count(string(original), mutant.before) != 1 {
			return fmt.Errorf("%s: stale mutation anchor", mutant.name)
		}
		target := filepath.Join(dir, mutant.name+".go")
		patched := strings.Replace(string(original), mutant.before, mutant.after, 1)
		if err := os.WriteFile(target, []byte(patched), 0o600); err != nil {
			return err
		}
		mapping, err := json.Marshal(map[string]any{"Replace": map[string]string{src: target}})
		if err != nil {
			return err
		}
		overlay := filepath.Join(dir, mutant.name+".json")
		if err := os.WriteFile(overlay, mapping, 0o600); err != nil {
			return err
		}
		out, err := test(mutant.test, overlay, pkg)
		if err == nil {
			return fmt.Errorf("mutant survived: %s", mutant.name)
		}
		if _, ok := err.(*exec.ExitError); !ok || hasEvent(out, "build-fail", "") ||
			strings.Contains(string(out), "panic:") || !hasEvent(out, "fail", mutant.test) {
			return fmt.Errorf("invalid mutation result for %s: %w\n%s", mutant.name, err, out)
		}
		fmt.Println("killed:", mutant.name)
	}
	return nil
}

func hasEvent(out []byte, action, test string) bool {
	for _, line := range strings.Split(string(out), "\n") {
		var e struct{ Action, Test string }
		if json.Unmarshal([]byte(line), &e) == nil && e.Action == action && e.Test == test {
			return true
		}
	}
	return false
}
