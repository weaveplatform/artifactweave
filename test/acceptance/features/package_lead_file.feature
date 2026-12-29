Feature: The lead file of a package version
  jf evd create --package-name asks which file stands for a package version
  and attaches the evidence to that file. A package that cannot be found and
  one the caller may not read answer alike.

  Background:
    Given the registry is running
    And I PUT "/artifactory/api/repositories/lead-local" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    And I PUT "/artifactory/lead-local/app/1.0/app.bin" as admin with body:
      """
      content
      """

  Scenario: A package version answers its file
    When I POST "/artifactory/api/packagesSearch/leadFile" as admin with body:
      """
      {"package_type": "GENERIC", "package_repo_name": "lead-local", "package_name": "app", "package_version": "1.0"}
      """
    Then the response status is 200
    And the response header "Content-Type" contains "text/plain"
    And the response body is "lead-local:app/1.0/app.bin"

  Scenario: A version that does not exist, a type without lead files and a caller without credentials
    When I POST "/artifactory/api/packagesSearch/leadFile" as admin with body:
      """
      {"package_type": "GENERIC", "package_repo_name": "lead-local", "package_name": "app", "package_version": "2.0"}
      """
    Then the response status is 404
    And the JSON field "errors.0.message" equals "Not Found"
    When I POST "/artifactory/api/packagesSearch/leadFile" as admin with body:
      """
      {"package_type": "VCS", "package_repo_name": "lead-local", "package_name": "app", "package_version": "1.0"}
      """
    Then the response status is 501
    And the JSON field "errors.0.message" equals "Not Implemented"
    When I POST "/artifactory/api/packagesSearch/leadFile" with body:
      """
      {"package_type": "GENERIC", "package_repo_name": "lead-local", "package_name": "app", "package_version": "1.0"}
      """
    Then the response status is 401
