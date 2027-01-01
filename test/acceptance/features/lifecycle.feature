Feature: Release Lifecycle Management
  A client creates release bundle v2 versions, promotes them through stages
  and distributes them through the Lifecycle API under /lifecycle. Every
  operation of the 7.x contract is specified. One that is not built yet
  answers 501 in the error envelope the API uses, so that a client reports
  it as absent and not as broken, and a path the API does not have answers
  as 7.x does, in plain text.

  Background:
    Given the registry is running

  Scenario: A specified operation answers 501 and an unknown path answers 404
    When I GET "/lifecycle/api/v2/release_bundle/received" as admin
    Then the response status is 501
    And the JSON field "errors.0.status" equals "501"
    And the JSON field "errors.0.message" equals "not implemented by artifactweave yet"
    When I GET "/lifecycle/api/v2/nothing" as admin
    Then the response status is 404
    And the response header "Content-Type" contains "text/plain"
    And the response body is "404 page not found"
