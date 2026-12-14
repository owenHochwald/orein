Feature: Compare local mock issue interfaces
  Scenario: Each adapter enforces the same read-only policy
    When I compare mock issue write denials
    Then the exit code is 0
    And the output contains "write-denied"
    And the output contains "exit:4"
    And the output contains "rpc:-32602"
