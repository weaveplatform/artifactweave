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

  Scenario: A provisioning token creates a group and sets its members
    Given the registry is running
    When I POST "/access/api/v2/users" as admin with body:
      """
      {"username": "grace", "email": "grace@example.com", "password": "Grace-first-pass-1"}
      """
    Then the response status is 201
    When I POST "/access/api/v2/users" as admin with body:
      """
      {"username": "linus", "email": "linus@example.com", "password": "Linus-first-pass-1"}
      """
    Then the response status is 201
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"scope": "system:identities:r,w,d", "expires_in": 3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "scim-token"
    When I POST "/access/api/v1/scim/v2/Groups" with the kept token "scim-token" and body:
      """
      {
        "schemas": ["urn:ietf:params:scim:schemas:core:2.0:Group"],
        "displayName": "platform-team",
        "members": [{"value": "grace", "display": "grace"}]
      }
      """
    Then the response status is 201
    And the response header "Content-Type" contains "application/scim+json"
    And the JSON field "id" equals "platform-team"
    And the JSON field "displayName" equals "platform-team"
    And the JSON field "members" has 1 entries
    When I GET "/access/api/v2/groups/platform-team" as admin
    Then the response status is 200
    And the JSON field "realm" equals "internal"
    And the JSON field "admin_privileges" equals "false"
    And the JSON field "auto_join" equals "false"
    And the JSON field "members" has 1 entries
    When I PATCH "/access/api/v1/scim/v2/Groups/platform-team" with the kept token "scim-token" and body:
      """
      {
        "schemas": ["urn:ietf:params:scim:api:messages:2.0:PatchOp"],
        "Operations": [{"op": "add", "path": "members", "value": [{"value": "linus"}]}]
      }
      """
    Then the response status is 204
    When I GET "/access/api/v1/scim/v2/Groups/platform-team" with the kept token "scim-token"
    Then the response status is 200
    And the JSON field "members" has 2 entries
    When I PUT "/access/api/v1/scim/v2/Groups/platform-team" with the kept token "scim-token" and body:
      """
      {
        "schemas": ["urn:ietf:params:scim:schemas:core:2.0:Group"],
        "displayName": "platform-team",
        "members": [{"value": "linus"}]
      }
      """
    Then the response status is 200
    And the JSON field "members" has 1 entries
    And the response body contains "linus"
    And the response body does not contain "grace"
    When I GET "/access/api/v2/users/grace" as admin
    Then the response status is 200
    And the response body does not contain "platform-team"
    When I GET "/access/api/v2/users/linus" as admin
    Then the response status is 200
    And the response body contains "platform-team"
    When I PUT "/access/api/v1/scim/v2/Groups/platform-team" with the kept token "scim-token" and body:
      """
      {"displayName": "platform-team", "members": [{"value": "nobody-here"}]}
      """
    Then the response status is 400
    And the JSON field "scimType" equals "invalidValue"
    When I DELETE "/access/api/v1/scim/v2/Groups/platform-team" with the kept token "scim-token"
    Then the response status is 204
    When I GET "/access/api/v1/scim/v2/Groups/platform-team" with the kept token "scim-token"
    Then the response status is 404
    And the response header "Content-Type" contains "application/scim+json"
    When I GET "/access/api/v2/groups/platform-team" as admin
    Then the response status is 404

  # The next three scenarios replay what Okta and Microsoft document, sent by a
  # scripted provisioning client (accesstest.NewOktaSCIM and NewEntraSCIM). The
  # client is a scripted replay: no Okta or Microsoft Entra ID service is
  # involved, and the server runs with its default configuration, native login
  # off, so no browser surface is served. Okta documents no user delete, so the
  # deletion is replayed by Entra's.
  Scenario: The scripted Okta sequence provisions a user and a group
    Given the registry is running
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"scope": "system:identities:r,w,d", "expires_in": 3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "scim-token"
    When the scripted Okta client sends the user step "lookup" with the kept token "scim-token" and variables:
      | user | scimq-okta-ada |
    Then the response status is 200
    And the JSON field "totalResults" is the number 0
    When the scripted Okta client sends the user step "create" with the kept token "scim-token" and variables:
      | user  | scimq-okta-ada                 |
      | email | scimq-okta-ada@scimq.example |
    Then the response status is 201
    And the response header "Content-Type" contains "application/scim+json"
    And the JSON field "id" equals "scimq-okta-ada"
    And the JSON field "password" does not exist
    When the scripted Okta client sends the user step "read" with the kept token "scim-token" and variables:
      | user | scimq-okta-ada |
    Then the response status is 200
    And the JSON field "active" equals "true"
    When the scripted Okta client sends the group step "lookup" with the kept token "scim-token" and variables:
      | group | scimq-okta-team |
    Then the response status is 200
    And the JSON field "totalResults" is the number 0
    When the scripted Okta client sends the group step "create" with the kept token "scim-token" and variables:
      | group | scimq-okta-team |
    Then the response status is 201
    And the JSON field "id" equals "scimq-okta-team"
    When the scripted Okta client sends the group step "add-member" with the kept token "scim-token" and variables:
      | group  | scimq-okta-team |
      | member | scimq-okta-ada  |
    Then the response status is 204
    When I GET "/access/api/v2/users/scimq-okta-ada" as admin
    Then the response status is 200
    And the JSON field "realm" equals "internal"
    And the JSON field "status" equals "enabled"
    And the JSON field "internal_password_disabled" equals "true"
    And the response body contains "scimq-okta-team"
    When I GET "/access/api/v2/groups/scimq-okta-team" as admin
    Then the response status is 200
    And the JSON field "members" has 1 entries
    And the response body contains "scimq-okta-ada"
    And the JSON field "admin_privileges" equals "false"
    And the server answered no request with 500 since the last command

  Scenario: The scripted Okta sequence deactivates a user
    Given the registry is running
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"scope": "system:identities:r,w,d", "expires_in": 3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "scim-token"
    When the scripted Okta client sends the user step "create" with the kept token "scim-token" and variables:
      | user  | scimq-okta-grace                 |
      | email | scimq-okta-grace@scimq.example |
    Then the response status is 201
    When the scripted Okta client sends the user step "deactivate" with the kept token "scim-token" and variables:
      | user | scimq-okta-grace |
    Then the response status is 200
    And the JSON field "active" equals "false"
    When I GET "/access/api/v2/users/scimq-okta-grace" as admin
    Then the response status is 200
    And the JSON field "status" equals "disabled"
    When the scripted Okta client sends the user step "lookup" with the kept token "scim-token" and variables:
      | user | scimq-okta-grace |
    Then the response status is 200
    And the JSON field "totalResults" is the number 1
    And the JSON field "Resources.0.active" equals "false"
    When the scripted Okta client sends the user step "reactivate" with the kept token "scim-token" and variables:
      | user | scimq-okta-grace |
    Then the response status is 200
    And the JSON field "active" equals "true"
    When I GET "/access/api/v2/users/scimq-okta-grace" as admin
    Then the response status is 200
    And the JSON field "status" equals "enabled"
    And the server answered no request with 500 since the last command

  Scenario: The scripted Entra sequence deletes a user
    Given the registry is running
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"scope": "system:identities:r,w,d", "expires_in": 3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "scim-token"
    When the scripted Entra client sends the user step "create" with the kept token "scim-token" and variables:
      | user  | scimq-entra-linus                 |
      | email | scimq-entra-linus@scimq.example |
    Then the response status is 201
    When the scripted Entra client sends the user step "delete" with the kept token "scim-token" and variables:
      | user | scimq-entra-linus |
    Then the response status is 204
    When the scripted Entra client sends the user step "read" with the kept token "scim-token" and variables:
      | user | scimq-entra-linus |
    Then the response status is 404
    And the response header "Content-Type" contains "application/scim+json"
    When the scripted Entra client sends the user step "lookup" with the kept token "scim-token" and variables:
      | user | scimq-entra-linus |
    Then the response status is 200
    And the JSON field "totalResults" is the number 0
    When I GET "/access/api/v2/users/scimq-entra-linus" as admin
    Then the response status is 404
    And the server answered no request with 500 since the last command
