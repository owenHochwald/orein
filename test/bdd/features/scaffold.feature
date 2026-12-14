Feature: Run Orein offline
  Scenario: Read help without provider credentials
    When I invoke Orein with "help"
    Then the exit code is 0
    And the output contains "Usage: orein"

  Scenario: Reject run without a script
    When I invoke Orein with "run"
    Then the exit code is 2
    And the output contains "unsupported arguments"

  Scenario: A failed check is an observation before the scripted model finishes
    When I run the retry-counter script
    Then the exit code is 3
    And the output contains "first-attempt success counted as a retry"
    And the output contains "The retry counter check failed."

  Scenario: Deny scripted Bash in a trusted fixture without interactive approval
    When I run a fixture Bash proposal without a terminal
    Then the exit code is 1
    And the output contains "action denied"
    And the fixture counter is unchanged

  Scenario: Opting into OpenAI requires a configured parent
    When I select the OpenAI provider with no credential in the parent
    Then the exit code is 1
    And the output contains "OPENAI_API_KEY is required"

  Scenario: Recover a torn journal tail
    When I resume a completed scripted run with a torn journal tail
    Then the exit code is 0
    And the output contains "finished"
    And the output contains "recovered_tail"

  Scenario: Inspect a verified candidate before applying it
    When I verify a fixture candidate
    Then the exit code is 0
    When I inspect the candidate patch
    Then the exit code is 0
    And the output contains "+changed"
    And the fixture counter is unchanged

  Scenario: A fake success claim cannot replace fixture evidence
    When I evaluate the read-only fixture with the false-success control
    Then the exit code is 3
    And the output contains "missing_check"

  Scenario: Both tool surfaces report ambiguity without changing the fixture
    When I compare the tool surfaces on an ambiguous edit
    Then the exit code is 0
    And the output contains "ambiguous_attempts"
    And the output contains "bash-plus-file-tools"

  Scenario: Compaction completes a task that exceeds the full context window
    When I compare context modes on a tiny-window coding task
    Then the exit code is 3
    And the output contains "context_limit"
    And the output contains "oracle_passed"

  Scenario: A journal branch requires an explicit workspace checkpoint
    When I request a journal branch without a checkpoint
    Then the exit code is 2
    And the output contains "explicit checkpoint"
