Feature: Discover the Orein scaffold
  Scenario: Read help without provider credentials
    When I invoke Orein with "help"
    Then the exit code is 0
    And the output contains "Usage: orein"

  Scenario: Fail visibly on an unimplemented runtime command
    When I invoke Orein with "run"
    Then the exit code is 2
    And the output contains "unsupported arguments"
