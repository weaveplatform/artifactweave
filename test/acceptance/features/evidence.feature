Feature: Evidence service version and configuration
  A client reads the Evidence version and configuration before it uploads
  evidence. The version is the Evidence version of the 7.x contract, which
  jf compares with the least version a feature needs. The nine documented
  operations are specified and answer 501 until each is served.

  Background:
    Given the registry is running

  Scenario: The version needs no credentials
    When I GET "/evidence/api/v1/system/version"
    Then the response status is 200
    And the response header "Content-Type" contains "text/plain"
    And the response body is "7.1791.0"

  Scenario: The configuration needs credentials at both spellings
    When I GET "/evidence/api/v1/config/"
    Then the response status is 401
    And the JSON field "errors.0.message" is not empty
    And the JSON field "errors.0.status" does not exist
    When I GET "/evidence/api/v1/config/" as admin
    Then the response status is 200
    And the JSON field "evidence_file_size_limit_mb" is the number 16
    And the JSON field "external_evidence_collection_supported" equals "false"
    And the JSON field "is_saas" equals "false"
    When I GET "/evidence/api/v1/config" as admin
    Then the response status is 200
    And the JSON field "evidence_file_size_limit_mb" is the number 16

  Scenario: A documented operation is not served yet and an unknown path does not exist
    When I GET "/evidence/api/v1/subject/libs-local/a/b.txt" as admin
    Then the response status is 501
    And the JSON field "errors.0.message" is not empty
    And the JSON field "errors.0.status" does not exist
    When I GET "/evidence/api/v1/nothing" as admin
    Then the response status is 404
    And the JSON field "errors.0.status" does not exist
