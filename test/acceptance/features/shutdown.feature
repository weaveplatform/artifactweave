@api_reliability
Feature: Graceful shutdown
  Scenario: A stop signal withdraws readiness before the listener closes
    Given the registry is running with environment "ARTIFACTWEAVE_SERVER_SHUTDOWN_DELAY=15s"
    When I signal the registry to stop
    And I GET "/router/api/v1/system/readiness" as admin until the response status is 500
    Then the response status is 500
    And the JSON field "errors.0.message" equals "The server is shutting down"
    When I GET "/router/api/v1/system/liveness"
    Then the response status is 200
    And the registry exits cleanly
