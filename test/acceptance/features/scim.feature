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

  Scenario: A provisioning token creates, deactivates and deletes a user
    Given the registry is running
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"scope": "system:identities:r,w,d", "expires_in": 3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "scim-token"
    When I POST "/access/api/v1/scim/v2/Users" with the kept token "scim-token" and body:
      """
      {
        "schemas": ["urn:ietf:params:scim:schemas:core:2.0:User"],
        "userName": "Ada",
        "password": "Sent-By-The-IdP-1",
        "emails": [{"value": "ada@example.com", "type": "work", "primary": true}]
      }
      """
    Then the response status is 201
    And the response header "Content-Type" contains "application/scim+json"
    And the JSON field "id" equals "ada"
    And the JSON field "userName" equals "ada"
    And the JSON field "active" equals "true"
    And the JSON field "emails" has 1 entries
    And the JSON field "password" does not exist
    When I GET "/access/api/v2/users/ada" as admin
    Then the response status is 200
    And the JSON field "realm" equals "internal"
    And the JSON field "status" equals "enabled"
    And the JSON field "admin" equals "false"
    And the JSON field "internal_password_disabled" equals "true"
    When I GET "/access/api/v2/users/ada" as "ada" with password "Sent-By-The-IdP-1"
    Then the response status is 401
    When I GET "/access/api/v1/scim/v2/Users?filter=userName%20eq%20%22ADA%22" with the kept token "scim-token"
    Then the response status is 200
    And the JSON field "totalResults" is the number 1
    And the JSON field "Resources" has 1 entries
    When I PATCH "/access/api/v1/scim/v2/Users/ada" with the kept token "scim-token" and body:
      """
      {
        "schemas": ["urn:ietf:params:scim:api:messages:2.0:PatchOp"],
        "Operations": [{"op": "replace", "path": "active", "value": false}]
      }
      """
    Then the response status is 200
    And the JSON field "active" equals "false"
    When I GET "/access/api/v2/users/ada" as admin
    Then the response status is 200
    And the JSON field "status" equals "disabled"
    When I DELETE "/access/api/v1/scim/v2/Users/ada" with the kept token "scim-token"
    Then the response status is 204
    When I GET "/access/api/v1/scim/v2/Users/ada" with the kept token "scim-token"
    Then the response status is 404
    And the response header "Content-Type" contains "application/scim+json"
    And the JSON field "status" equals "404"
    When I GET "/access/api/v2/users/ada" as admin
    Then the response status is 404
