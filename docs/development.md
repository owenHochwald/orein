# Agent-assisted development

1. The owner defines the outcome, hard constraints and an oracle before implementation. Keep the issue small enough to review in one sitting. A Gherkin example specifies behavior; independent Go checks decide whether it works.
2. Give Codex one issue on one branch or worktree. Ask for a baseline reproduction and an implementation PR. Do not grant secrets, production access, or merge authority. Avoid parallel changes to shared runtime contracts.
3. Review the PR against the frozen acceptance criteria. Inspect changes to CI, policy, or the grader separately. A fresh review agent can critique the diff and find missing cases but cannot substitute for protected checks or human approval.
4. Require passing Linux and macOS checks on main once CI is live. On a solo repo, don't enable a required reviewer count that you cannot satisfy; keep the merge human-owned until there is a second maintainer. See the GitHub branch protection documentation.
5. Track minutes to accepted merge, reviewer time, rework, escaped failures and model cost for the first five comparable issues. Write down where agents help and where they create extra work.

First implementation PR: an offline scripted model returning a failed Go check as an observation before finishing. Fix the success/failure boundary before integrating a live provider or widening autonomy.
