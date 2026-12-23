@scim
Feature: SCIM 2.0 provisioning
  An identity provider provisions users and groups through SCIM 2.0 under
  /access/api/v1/scim/v2 (research 45). It authenticates with an access
  token an administrator creates for it, scoped to the identities system
  area: system:identities:r reads, :w creates and changes, :d deletes.

  Scenario: A provisioning token reads the SCIM discovery documents
    Given the registry is running
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"scope": "system:identities:r", "expires_in": 3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "scim-token"
    Given the next request has header "Authorization" "Bearer {scim-token}"
    When I GET "/access/api/v1/scim/v2/ServiceProviderConfig"
    Then the response status is 200
    And the response header "Content-Type" contains "application/scim+json"
    And the JSON field "patch.supported" equals "true"
    And the JSON field "filter.maxResults" is the number 1000
    And the JSON field "bulk.supported" equals "false"
    Given the next request has header "Authorization" "Bearer {scim-token}"
    When I GET "/access/api/v1/scim/v2/ResourceTypes"
    Then the response status is 200
    And the response header "Content-Type" contains "application/scim+json"
    And the JSON field "totalResults" is the number 2
    And the JSON field "Resources" has 2 entries
    Given the next request has header "Authorization" "Bearer {scim-token}"
    When I GET "/access/api/v1/scim/v2/Schemas"
    Then the response status is 200
    And the response header "Content-Type" contains "application/json"
    And the JSON field "Resources" has 2 entries
    Given the next request has header "Authorization" "Bearer {scim-token}"
    When I GET "/access/api/v1/scim/v2/Schemas/urn:ietf:params:scim:schemas:core:2.0:User"
    Then the response status is 200
    And the JSON field "name" equals "User"
    When I GET "/access/api/v1/scim/v2/ServiceProviderConfig"
    Then the response status is 401
    And the response header "Content-Type" contains "application/scim+json"
    And the JSON field "status" equals "401"
