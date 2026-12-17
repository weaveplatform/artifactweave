@restore @storage
Feature: Restore a filesystem recovery point into a fresh registry

  Scenario Outline: A stopped instance restores into a fresh instance
    Given the drill registry is running on "<backend>"
    And I record the recovery inputs
    When I PUT "/artifactory/api/repositories/drill-local" as admin with body:
      """
      {"rclass":"local","packageType":"generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/drill-local/docs/a.bin" as admin with body:
      """
      known recovery bytes
      """
    Then the response status is 201
    When I GET "/artifactory/api/system/service_id" as admin
    Then the response status is 200
    And I keep the response body as "service"
    When I GET "/artifactory/api/retention/namespace" as admin
    Then the response status is 200
    And I keep the response body as "namespace"
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"refreshable":true,"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "live"
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"refreshable":true,"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "revoked"
    And I keep the JSON field "token_id" of the response as "revoke-id"
    When I DELETE "/access/api/v1/tokens/{revoke-id}" as admin
    Then the response status is 200
    Given the generic upstream requires the user "fixture" with password "{remote-password}"
    And a generic upstream serves "/cold.bin" with content "upstream recovery bytes"
    When I PUT "/artifactory/api/repositories/drill-remote" as admin with body:
      """
      {"rclass":"remote","packageType":"generic","url":"{upstream}","username":"fixture","password":"{remote-password}"}
      """
    Then the response status is 200
    And the generic upstream received 0 GET requests for "/cold.bin"
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key":"drill-secret","action":"GENERIC_EVENT","enabled":true,"secrets":[{"key":"token","value":"{worker-secret}"}],
       "sourceCode":"export default async (context, data) => ({ matches: context.secrets.get(\"token\") === data.expected });"}
      """
    Then the response status is 201
    When I PUT "/artifactory/api/repositories/drill-tf" as admin with body:
      """
      {"rclass":"local","packageType":"terraformbackend"}
      """
    Then the response status is 200
    When I POST "/artifactory/api/terraform/remote/v2/organizations/drill-tf/workspaces" as admin with body:
      """
      {"data":{"type":"workspaces","attributes":{"name":"app","terraform-version":"1.2.9"}}}
      """
    Then the response status is 201
    When I POST "/artifactory/api/terraform/remote/v2/workspaces/drill-tf__app/actions/lock" as admin
    Then the response status is 200
    When I POST "/artifactory/api/terraform/remote/v2/workspaces/drill-tf__app/state-versions" as admin with body:
      """
      {"data":{"type":"state-versions","attributes":{"serial":1,"md5":"ac99888cabac83a0f0623dfd585661d6","state":"eyJ2ZXJzaW9uIjo0LCJzZXJpYWwiOjEsImxpbmVhZ2UiOiJhY2NlcHRhbmNlIiwib3V0cHV0cyI6e30sInJlc291cmNlcyI6W119"}}}
      """
    Then the response status is 201
    And I keep the JSON field "id" of the response as "state-version"
    When I POST "/artifactory/api/terraform/remote/v2/workspaces/drill-tf__app/actions/unlock" as admin
    Then the response status is 200
    When I PUT "/artifactory/drill-local/archive/c.bin" as admin with body:
      """
      cold recovery bytes
      """
    Then the response status is 201
    When I POST "/artifactory/api/retention/archive/policies/drill-policy" as admin with body:
      """
      {"key":"drill-policy","enabled":true,"skipTrashcan":true,"cronExp":"0 0 0 1 1 ? 2099",
       "aqlQuery":"items.find({\"repo\":\"drill-local\",\"path\":\"archive\",\"name\":\"c.bin\"})"}
      """
    Then the response status is 201
    When I POST "/artifactory/api/retention/archive/policies/drill-policy/trigger" as admin
    Then the response status is 202
    And the archive operation completes for one file
    When I GET "/artifactory/drill-local/archive/c.bin" as admin
    Then the response status is 404
    When the registry stops
    And I back up the database
    And I back up the blob stores
    And the original registry starts again
    And the registry stops
    And the original instance is destroyed
    And a fresh registry starts from the backup

    # criterion 1
    When I GET "/artifactory/drill-local/docs/a.bin" as admin
    Then the response status is 200
    And the response body is "known recovery bytes"
    And the response header "X-Checksum-Sha256" equals the SHA-256 of the downloaded bytes

    # criterion 2
    When I GET "/artifactory/api/storage/drill-local/docs/a.bin" with the kept token "live"
    Then the response status is 200
    When I GET "/artifactory/api/storage/drill-local/docs/a.bin" with the kept token "revoked"
    Then the response status is 401

    # criterion 3
    When I GET "/artifactory/drill-remote/cold.bin" as admin
    Then the response status is 200
    And the response body is "upstream recovery bytes"
    And the generic upstream received the user "fixture" with password "{remote-password}" for "/cold.bin"

    # criterion 4
    When I POST "/worker/api/v1/execute/drill-secret" as admin with body:
      """
      {"expected":"{worker-secret}"}
      """
    Then the response status is 200
    And the JSON field "data.matches" is true

    # criterion 5
    When I GET "/artifactory/api/terraform/remote/v2/state-versions/{state-version}/download" as admin
    Then the response status is 200
    And the JSON field "serial" is the number 1
    And the JSON field "lineage" equals "acceptance"

    # criterion 6
    When I POST "/artifactory/api/retention/restore" as admin with body:
      """
      {"restoreType":"ARTIFACT_RESTORE","restoreToOriginal":true,"itemsToRestore":["drill-local/archive/c.bin"]}
      """
    Then the response status is 202
    And I keep the JSON field "restore_operation_id" of the response as "restore-id"
    And the restore operation completes for one file
    When I GET "/artifactory/drill-local/archive/c.bin" as admin
    Then the response status is 200
    And the response body is "cold recovery bytes"
    And the response header "X-Checksum-Sha256" equals the SHA-256 of the downloaded bytes

    # criterion 7
    When I GET "/artifactory/api/system/service_id" as admin
    Then the response status is 200
    And the response body equals the kept "service"
    When I GET "/artifactory/api/retention/namespace" as admin
    Then the response status is 200
    And the response body equals the kept "namespace"

    # criterion 8
    Then the server answered no request with 500 after the restore

    Examples:
      | backend  |
      | sqlite   |
      | postgres |

  Scenario: A stopped instance's backup restores as an independent clone
    Given the drill registry is running on "sqlite"
    And I record the recovery inputs
    When I PUT "/artifactory/api/repositories/drill-local" as admin with body:
      """
      {"rclass":"local","packageType":"generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/drill-local/docs/a.bin" as admin with body:
      """
      known clone bytes
      """
    Then the response status is 201
    When I GET "/artifactory/api/system/service_id" as admin
    Then the response status is 200
    And I keep the response body as "service"
    When I GET "/artifactory/api/retention/namespace" as admin
    Then the response status is 200
    And I keep the response body as "namespace"
    When the registry stops
    And I back up the database
    And I back up the blob stores
    And a fresh registry starts from the backup as a clone of the kept "service"
    When I GET "/artifactory/api/system/service_id" as admin
    Then the response status is 200
    And the response body differs from the kept "service"
    When I GET "/artifactory/api/retention/namespace" as admin
    Then the response status is 200
    And the response body differs from the kept "namespace"
    When I GET "/artifactory/drill-local/docs/a.bin" as admin
    Then the response status is 200
    And the response body is "known clone bytes"
    And the response header "X-Checksum-Sha256" equals the SHA-256 of the downloaded bytes
    Then the server answered no request with 500 after the restore

  Scenario: A fresh instance with another master key does not serve
    Given the drill registry is running on "sqlite"
    And I record the recovery inputs
    When I PUT "/artifactory/api/repositories/drill-local" as admin with body:
      """
      {"rclass":"local","packageType":"generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/drill-local/docs/a.bin" as admin with body:
      """
      wrong key control
      """
    Then the response status is 201
    When the registry stops
    And I back up the database
    And I back up the blob stores
    And the original registry starts again
    And the registry stops
    And the original instance is destroyed
    Then a fresh registry started from the backup with another master key exits without serving

  Scenario: An unreferenced young hot blob survives manual collection
    Given the registry will run with "ARTIFACTWEAVE_GC_GRACE_PERIOD" set to "1h"
    And the drill registry is running on "postgres"
    And I record the recovery inputs
    When I PUT "/artifactory/api/repositories/drill-local" as admin with body:
      """
      {"rclass":"local","packageType":"generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/drill-local/docs/a.bin" as admin with body:
      """
      original control bytes
      """
    Then the response status is 201
    When the registry stops
    And I back up the database
    And the original registry starts again
    Then the original hot blob has 1 reference and is younger than "1h"
    When I PUT "/artifactory/drill-local/docs/a.bin" as admin with body:
      """
      replacement control bytes
      """
    Then the response status is 201
    Then the original hot blob has 0 references and is younger than "1h"
    When I PUT "/artifactory/drill-local/later.bin" as admin with body:
      """
      only in the later state
      """
    Then the response status is 201
    When I POST "/artifactory/api/system/storage/gc" as admin with body:
      """
      {}
      """
    Then the response status is 200
    And the original hot blob has 0 references and is younger than "1h"
    And the original hot bytes are present
    When the registry stops
    And I back up the blob stores
    And the original instance is destroyed
    And a fresh registry starts from the backup
    When I GET "/artifactory/drill-local/docs/a.bin" as admin
    Then the response status is 200
    And the response body is "original control bytes"
    When I GET "/artifactory/drill-local/later.bin" as admin
    Then the response status is 404
    When I POST "/artifactory/api/system/storage/gc" as admin with body:
      """
      {}
      """
    Then the response status is 200

  Scenario: An old hot blob can be collected immediately after overwrite
    Given the drill registry is running on "postgres"
    And I record the recovery inputs
    When I PUT "/artifactory/api/repositories/drill-local" as admin with body:
      """
      {"rclass":"local","packageType":"generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/drill-local/docs/a.bin" as admin with body:
      """
      original control bytes
      """
    Then the response status is 201
    When the registry stops
    And I back up the database
    And the original registry starts again
    Then the original hot blob has 1 reference and is older than "1ms"
    When I PUT "/artifactory/drill-local/docs/a.bin" as admin with body:
      """
      replacement control bytes
      """
    Then the response status is 201
    Then the original hot blob has 0 references and is older than "1ms"
    When I POST "/artifactory/api/system/storage/gc" as admin with body:
      """
      {}
      """
    Then the response status is 200
    And the original hot bytes are absent
    When the registry stops
    And I back up the blob stores
    And the original instance is destroyed
    And a fresh registry starts from the backup
    When I GET "/artifactory/api/storage/drill-local/docs/a.bin" as admin
    Then the response status is 200
    When I GET "/artifactory/drill-local/docs/a.bin" as admin
    Then the response status is 500
