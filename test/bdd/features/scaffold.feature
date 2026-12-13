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
