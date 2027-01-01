Feature: Evidence
  A client reads the Evidence version and configuration before it uploads
  evidence. The version is the Evidence version of the 7.x contract, which
  jf compares with the least version a feature needs. Signed evidence is
  attached to a file and read back by the file's path, by a search of its
  repository and by its id, for as long as the file holds the content the
  evidence is about. Revoked evidence is kept and leaves the reads that do
  not ask for it. A client that does not build the statement itself asks
  for the one to sign, about a file, a package version, a build, a release
  bundle version or an entity, and for where to post it. An entity that is no file, such as an
  SBOM, is named by a type and an id of the client's own. Evidence follows its file through a copy, a deletion
  and a restore, and is accepted on a file a remote repository has cached.
  A client reads the same evidence with GraphQL queries.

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
    And the JSON field "external_evidence_collection_supported" equals "true"
    And the JSON field "is_saas" equals "false"
    When I GET "/evidence/api/v1/config" as admin
    Then the response status is 200
    And the JSON field "evidence_file_size_limit_mb" is the number 16

  Scenario: An unknown path does not exist
    When I GET "/evidence/api/v1/nothing" as admin
    Then the response status is 404
    And the JSON field "errors.0.status" does not exist

  Scenario: Evidence about other content, a missing file or an unknown repository is refused
    When I PUT "/artifactory/api/repositories/evd-rest" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/evd-rest/app/app.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    When I GET "/evidence/api/v1/subject/evd-rest/app/app.txt" as admin
    Then the response status is 200
    And the JSON field "evidence" has 0 entries
    # The statement's subject digest is that of other content.
    When I POST "/evidence/api/v1/subject/evd-rest/app/app.txt" as admin with body:
      """
      {"payload":"eyJfdHlwZSI6Imh0dHBzOi8vaW4tdG90by5pby9TdGF0ZW1lbnQvdjEiLCJzdWJqZWN0IjpbeyJkaWdlc3QiOnsic2hhMjU2IjoiOTIzYjgwNTcxMTA0MWUyM2E5OWYwN2UxNDY1OTFjNTAwMjYxZDFjMjg5ZjYyYTlkMzlmODU4MWNlYjhhMTBjYSJ9fV0sInByZWRpY2F0ZVR5cGUiOiJodHRwczovL2V4YW1wbGUudGVzdC9hcHByb3ZhbC92MSIsInByZWRpY2F0ZSI6eyJhcHByb3ZlZCI6dHJ1ZX19","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"nobody","sig":"c2ln"}]}
      """
    Then the response status is 400
    And the JSON field "errors.0.message" equals "the statement's subject sha256 digest is not the file's sha256"
    And the JSON field "errors.0.status" does not exist
    When I POST "/evidence/api/v1/subject/evd-rest/app/none.txt" as admin with body:
      """
      {"payload":"eyJfdHlwZSI6Imh0dHBzOi8vaW4tdG90by5pby9TdGF0ZW1lbnQvdjEiLCJzdWJqZWN0IjpbeyJkaWdlc3QiOnsic2hhMjU2IjoiOTIzYjgwNTcxMTA0MWUyM2E5OWYwN2UxNDY1OTFjNTAwMjYxZDFjMjg5ZjYyYTlkMzlmODU4MWNlYjhhMTBjYSJ9fV0sInByZWRpY2F0ZVR5cGUiOiJodHRwczovL2V4YW1wbGUudGVzdC9hcHByb3ZhbC92MSIsInByZWRpY2F0ZSI6eyJhcHByb3ZlZCI6dHJ1ZX19","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"nobody","sig":"c2ln"}]}
      """
    Then the response status is 404
    And the JSON field "errors.0.message" equals "File not found: evd-rest/app/none.txt"
    When I GET "/evidence/api/v1/subject/no-such-repository/app/app.txt" as admin
    Then the response status is 404
    And the JSON field "errors.0.message" equals "Repository no-such-repository not found"
    When I GET "/evidence/api/v1/subject/evd-rest/app/app.txt" as admin
    Then the response status is 200
    And the JSON field "evidence" has 0 entries
    When I GET "/evidence/api/v1/subject/evd-rest/app/app.txt"
    Then the response status is 401

  Scenario: A search needs a repository and finds nothing in one that does not exist
    When I GET "/evidence/api/v1/evidence-search" as admin
    Then the response status is 400
    And the JSON field "errors.0.message" equals "repoKey is empty"
    And the JSON field "errors.0.status" does not exist
    When I GET "/evidence/api/v1/evidence-search?repository_key=no-such-repository" as admin
    Then the response status is 200
    And the JSON field "evidence" has 0 entries
    When I GET "/evidence/api/v1/evidence-search?repository_key=no-such-repository&include=attachments" as admin
    Then the response status is 400
    And the JSON field "errors.0.message" equals "include takes predicates and signatures"
    When I GET "/evidence/api/v1/evidence-by-id/0123abcd" as admin
    Then the response status is 404
    And the JSON field "errors.0.message" equals "evidence not found: 0123abcd"
    And the JSON field "errors.0.status" does not exist

  Scenario: The evidence queries are served over GraphQL
    When I POST "/onemodel/api/v1/graphql" as admin with body:
      """
      {"query":"{ evidence { searchEvidence(where: { hasSubjectWith: { repositoryKey: \"no-such-repository\" } }) { totalCount edges { cursor } } } }"}
      """
    Then the response status is 200
    And the JSON field "data.evidence.searchEvidence.totalCount" equals "0"
    And the JSON field "data.evidence.searchEvidence.edges" has 0 entries
    And the JSON field "errors" does not exist
    # A refused query is a 200 that says why.
    When I POST "/onemodel/api/v1/graphql" as admin with body:
      """
      {"query":"{ evidence { searchEvidence(where: { hasSubjectWith: { path: \"app\" } }) { totalCount } } }"}
      """
    Then the response status is 200
    And the JSON field "errors.0.message" equals "repositoryKey must be provided for an artifact subject"
    When I POST "/onemodel/api/v1/graphql" as admin with body:
      """
      {"query":"{ evidence { getEvidenceById(id: \"0123abcd\") { nosuch } } }"}
      """
    Then the response status is 200
    And the JSON field "errors.0.message" is not empty
    And the JSON field "errors.0.locations.0.line" equals "1"
    And the JSON field "data" does not exist
    When I POST "/onemodel/api/v1/graphql" as admin with body:
      """
      []
      """
    Then the response status is 400
    And the JSON field "code" equals "Bad Request"
    When I POST "/onemodel/api/v1/graphql" with body:
      """
      {"query":"{ evidence { __typename } }"}
      """
    Then the response status is 401
    And the JSON field "code" equals "Unauthorized"

  Scenario: Revoked evidence leaves every default read and comes back when it is posted again
    When I PUT "/artifactory/api/repositories/evd-revoke" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/evd-revoke/app/app.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    And the JSON field "checksums.sha256" equals "59b33147eed775afbd220ad5c1d10dfd17c401cb664c3c05a2e877c208d45bfb"
    # No trusted key signed it: it is stored, and not verified.
    When I POST "/evidence/api/v1/subject/evd-revoke/app/app.txt" as admin with body:
      """
      {"payload":"eyJfdHlwZSI6Imh0dHBzOi8vaW4tdG90by5pby9TdGF0ZW1lbnQvdjEiLCJzdWJqZWN0IjpbeyJkaWdlc3QiOnsic2hhMjU2IjoiNTliMzMxNDdlZWQ3NzVhZmJkMjIwYWQ1YzFkMTBkZmQxN2M0MDFjYjY2NGMzYzA1YTJlODc3YzIwOGQ0NWJmYiJ9fV0sInByZWRpY2F0ZVR5cGUiOiJodHRwczovL2V4YW1wbGUudGVzdC9hcHByb3ZhbC92MSIsInByZWRpY2F0ZSI6eyJhcHByb3ZlZCI6dHJ1ZX19","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"nobody","sig":"c2ln"}]}
      """
    Then the response status is 201
    And the JSON field "verified" equals "false"
    And I keep the JSON field "id" of the response as "revoke-id"
    And I keep the JSON field "name" of the response as "revoke-name"
    When I DELETE "/evidence/api/v1/evidence/evd-revoke/app/app.txt/{revoke-name}" as admin
    Then the response status is 204
    When I GET "/evidence/api/v1/subject/evd-revoke/app/app.txt" as admin
    Then the response status is 200
    And the JSON field "evidence" has 0 entries
    When I GET "/evidence/api/v1/evidence-search?repository_key=evd-revoke" as admin
    Then the response status is 200
    And the JSON field "evidence" has 0 entries
    When I GET "/evidence/api/v1/evidence-by-id/{revoke-id}" as admin
    Then the response status is 404
    When I GET "/evidence/api/v1/evidence-by-id/{revoke-id}?include_revoked=true" as admin
    Then the response status is 200
    And the JSON field "revoked" equals "true"
    And the JSON field "revoked_by" equals "admin"
    And the JSON field "revoked_at" is not empty
    When I GET "/evidence/api/v1/subject/evd-revoke/app/app.txt?include_revoked=true" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    # Again, and for a name that names nothing: the same answer.
    When I DELETE "/evidence/api/v1/evidence/evd-revoke/app/app.txt/{revoke-name}" as admin
    Then the response status is 204
    When I DELETE "/evidence/api/v1/evidence/evd-revoke/app/app.txt/none.json" as admin
    Then the response status is 204
    When I DELETE "/evidence/api/v1/evidence/evd-revoke/none.json" as admin
    Then the response status is 400
    And the JSON field "errors.0.message" equals "the selector is not a repository key, a subject path and an evidence file name"
    And the JSON field "errors.0.status" does not exist
    When I DELETE "/evidence/api/v1/evidence/no-such-repository/app/app.txt/none.json" as admin
    Then the response status is 404
    And the JSON field "errors.0.message" equals "Repository no-such-repository not found"
    # The same bytes again: the same record, active.
    When I POST "/evidence/api/v1/subject/evd-revoke/app/app.txt" as admin with body:
      """
      {"payload":"eyJfdHlwZSI6Imh0dHBzOi8vaW4tdG90by5pby9TdGF0ZW1lbnQvdjEiLCJzdWJqZWN0IjpbeyJkaWdlc3QiOnsic2hhMjU2IjoiNTliMzMxNDdlZWQ3NzVhZmJkMjIwYWQ1YzFkMTBkZmQxN2M0MDFjYjY2NGMzYzA1YTJlODc3YzIwOGQ0NWJmYiJ9fV0sInByZWRpY2F0ZVR5cGUiOiJodHRwczovL2V4YW1wbGUudGVzdC9hcHByb3ZhbC92MSIsInByZWRpY2F0ZSI6eyJhcHByb3ZlZCI6dHJ1ZX19","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"nobody","sig":"c2ln"}]}
      """
    Then the response status is 201
    And the JSON field "revoked" does not exist
    When I GET "/evidence/api/v1/evidence-by-id/{revoke-id}" as admin
    Then the response status is 200
    And the JSON field "revoked" does not exist
    When I GET "/evidence/api/v1/subject/evd-revoke/app/app.txt" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    When I POST "/evidence/api/v1/subject/evd-revoke/app/app.txt" as admin with body:
      """
      {"payload":"eyJfdHlwZSI6Imh0dHBzOi8vaW4tdG90by5pby9TdGF0ZW1lbnQvdjEiLCJzdWJqZWN0IjpbeyJkaWdlc3QiOnsic2hhMjU2IjoiNTliMzMxNDdlZWQ3NzVhZmJkMjIwYWQ1YzFkMTBkZmQxN2M0MDFjYjY2NGMzYzA1YTJlODc3YzIwOGQ0NWJmYiJ9fV0sInByZWRpY2F0ZVR5cGUiOiJodHRwczovL2V4YW1wbGUudGVzdC9hcHByb3ZhbC92MSIsInByZWRpY2F0ZSI6eyJhcHByb3ZlZCI6dHJ1ZX19","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"nobody","sig":"c2ln"}]}
      """
    Then the response status is 409

  Scenario: A statement is prepared for a file and for a package version, and refused for what is not there
    When I PUT "/artifactory/api/repositories/evd-prepare" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/evd-prepare/app/1.0/app.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    And the JSON field "checksums.sha256" equals "59b33147eed775afbd220ad5c1d10dfd17c401cb664c3c05a2e877c208d45bfb"
    When I POST "/evidence/api/v1/evidence/prepare?include_pae=true" as admin with body:
      """
      {"predicate":{"approved":true},"predicate_type":"https://example.test/approval/v1","provider_id":"ci","subject":{"subject_type":"artifact","repo_path":"evd-prepare/app/1.0/app.txt","subject_sha256":"59b33147eed775afbd220ad5c1d10dfd17c401cb664c3c05a2e877c208d45bfb"}}
      """
    Then the response status is 200
    And the JSON field "post_url" equals "/evidence/api/v1/subject/evd-prepare/app/1.0/app.txt?providerId=ci"
    And the JSON field "dsse_payload_type" equals "application/vnd.in-toto+json"
    And the JSON field "dsse_payload" is not empty
    And the JSON field "pre_authentication_encoding" is not empty
    # The version folder's one file is the package's lead file.
    When I POST "/evidence/api/v1/evidence/prepare" as admin with body:
      """
      {"predicate":{"approved":true},"predicate_type":"https://example.test/approval/v1","subject":{"subject_type":"package","package_repo":"evd-prepare","package_name":"app","package_version":"1.0"}}
      """
    Then the response status is 200
    And the JSON field "post_url" equals "/evidence/api/v1/subject/evd-prepare/app/1.0/app.txt"
    And the JSON field "pre_authentication_encoding" does not exist
    When I POST "/evidence/api/v1/evidence/prepare" as admin with body:
      """
      {"predicate":{"approved":true},"predicate_type":"https://example.test/approval/v1","subject":{"subject_type":"artifact","repo_path":"evd-prepare/app/1.0/none.txt"}}
      """
    Then the response status is 404
    And the JSON field "errors.0.message" equals "File not found: evd-prepare/app/1.0/none.txt"
    When I POST "/evidence/api/v1/evidence/prepare" as admin with body:
      """
      {"predicate":{"approved":true},"predicate_type":"https://example.test/approval/v1","subject":{"subject_type":"build","build_name":"evd-no-such-build","build_number":"1"}}
      """
    Then the response status is 404
    And the JSON field "errors.0.message" equals "subject not found"
    # 7.x answers this one 500 (DV-224).
    When I POST "/evidence/api/v1/evidence/prepare" as admin with body:
      """
      {"predicate":{"approved":true},"predicate_type":"https://example.test/approval/v1","subject":{"subject_type":"artifact","repo_path":"evd-prepare/app/1.0/app.txt","subject_sha256":"00"}}
      """
    Then the response status is 400
    And the JSON field "errors.0.message" equals "provided subject_sha256 does not match the file's sha256"
    When I POST "/evidence/api/v1/evidence/prepare" as admin with body:
      """
      {"predicate":{"approved":true},"predicate_type":"https://example.test/approval/v1","subject":{"subject_type":"nothing"}}
      """
    Then the response status is 400
    And the JSON field "errors.0.message" equals "Key: 'IntotoStatementGenerateRequest.Subject.SubjectType' Error:Field validation for 'SubjectType' failed on the 'oneof' tag"
    When I POST "/evidence/api/v1/evidence/prepare" as admin with body:
      """
      {"predicate":{"approved":true},"predicate_type":"https://example.test/approval/v1","subject":{"subject_type":"release_bundle","release_bundle_name":"rb","release_bundle_version":"1"}}
      """
    Then the response status is 404
    And the JSON field "errors.0.message" equals "File not found: release-bundles-v2/rb/1/release-bundle.json.evd"
    When I POST "/evidence/api/v1/evidence/prepare" with body:
      """
      {"predicate":{"approved":true},"predicate_type":"https://example.test/approval/v1","subject":{"subject_type":"artifact","repo_path":"evd-prepare/app/1.0/app.txt"}}
      """
    Then the response status is 401

  Scenario: Evidence is attached to an entity that is no file, and to a file by its entity type
    # The repository is not created for the entity.
    When I POST "/evidence/api/v1/entity/evdsbom/app-1" as admin with body:
      """
      {"payload":"eyJfdHlwZSI6Imh0dHBzOi8vaW4tdG90by5pby9TdGF0ZW1lbnQvdjEiLCJzdWJqZWN0IjpbeyJkaWdlc3QiOnsiZXZkc2JvbSI6ImFwcC0xIn19XSwicHJlZGljYXRlVHlwZSI6Imh0dHBzOi8vZXhhbXBsZS50ZXN0L2FwcHJvdmFsL3YxIiwicHJlZGljYXRlIjp7ImFwcHJvdmVkIjp0cnVlfX0=","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"nobody","sig":"c2ln"}]}
      """
    Then the response status is 404
    And the JSON field "errors.0.message" equals "Repository evdsbom-entity not found"
    When I PUT "/artifactory/api/repositories/evdsbom-entity" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    Then the response status is 200
    When I POST "/evidence/api/v1/evidence/prepare" as admin with body:
      """
      {"predicate":{"approved":true},"predicate_type":"https://example.test/approval/v1","subject":{"subject_type":"entity","entity_type":"evdsbom","entity_id":"app-1"}}
      """
    Then the response status is 200
    And the JSON field "post_url" equals "/evidence/api/v1/entity/evdsbom/app-1"
    # The statement names another entity: nothing is stored, the entity's file
    # included.
    When I POST "/evidence/api/v1/entity/evdsbom/app-1" as admin with body:
      """
      {"payload":"eyJfdHlwZSI6Imh0dHBzOi8vaW4tdG90by5pby9TdGF0ZW1lbnQvdjEiLCJzdWJqZWN0IjpbeyJkaWdlc3QiOnsiZXZkc2JvbSI6ImFwcC0yIn19XSwicHJlZGljYXRlVHlwZSI6Imh0dHBzOi8vZXhhbXBsZS50ZXN0L2FwcHJvdmFsL3YxIiwicHJlZGljYXRlIjp7ImFwcHJvdmVkIjp0cnVlfX0=","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"nobody","sig":"c2ln"}]}
      """
    Then the response status is 400
    And the JSON field "errors.0.message" is not empty
    When I GET "/artifactory/evdsbom-entity/.entities/evdsbom/5e/app-1" as admin
    Then the response status is 404
    When I POST "/evidence/api/v1/entity/evdsbom/app-1" as admin with body:
      """
      {"payload":"eyJfdHlwZSI6Imh0dHBzOi8vaW4tdG90by5pby9TdGF0ZW1lbnQvdjEiLCJzdWJqZWN0IjpbeyJkaWdlc3QiOnsiZXZkc2JvbSI6ImFwcC0xIn19XSwicHJlZGljYXRlVHlwZSI6Imh0dHBzOi8vZXhhbXBsZS50ZXN0L2FwcHJvdmFsL3YxIiwicHJlZGljYXRlIjp7ImFwcHJvdmVkIjp0cnVlfX0=","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"nobody","sig":"c2ln"}]}
      """
    Then the response status is 201
    And the JSON field "repository" equals "evdsbom-entity"
    And the JSON field "verified" equals "false"
    And I keep the JSON field "name" of the response as "entity-name"
    When I GET "/artifactory/evdsbom-entity/.entities/evdsbom/5e/app-1" as admin
    Then the response status is 200
    And the response body is "app-1"
    When I GET "/evidence/api/v1/entity/evdsbom/app-1" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    When I GET "/evidence/api/v1/subject/evdsbom-entity/.entities/evdsbom/5e/app-1" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    # An artifact is named by its path, and is the file at it.
    When I GET "/evidence/api/v1/entity/artifact/.entities/evdsbom/5e/app-1?repo=evdsbom-entity" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    When I DELETE "/evidence/api/v1/entity/evdsbom/app-1/{entity-name}" as admin
    Then the response status is 204
    When I GET "/evidence/api/v1/entity/evdsbom/app-1" as admin
    Then the response status is 200
    And the JSON field "evidence" has 0 entries
    When I GET "/evidence/api/v1/entity/evdsbom/app-1?repo=evdsbom-entity&project=p1" as admin
    Then the response status is 400
    And the JSON field "errors.0.message" equals "an entity takes only one scope: a repository, a project or an application"
    When I GET "/evidence/api/v1/entity/application-version/shop/1.0" as admin
    Then the response status is 400
    And the JSON field "errors.0.message" equals "Application version subjects are not supported yet (planned for P25)"
    And the JSON field "errors.0.status" does not exist
    When I GET "/evidence/api/v1/entity/evdsbom/app-1"
    Then the response status is 401

  Scenario: Evidence follows its file through a copy, a deletion and a restore
    When I PUT "/artifactory/api/repositories/evd-life" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/evd-life/app/app.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    When I POST "/evidence/api/v1/subject/evd-life/app/app.txt" as admin with body:
      """
      {"payload":"eyJfdHlwZSI6Imh0dHBzOi8vaW4tdG90by5pby9TdGF0ZW1lbnQvdjEiLCJzdWJqZWN0IjpbeyJkaWdlc3QiOnsic2hhMjU2IjoiNTliMzMxNDdlZWQ3NzVhZmJkMjIwYWQ1YzFkMTBkZmQxN2M0MDFjYjY2NGMzYzA1YTJlODc3YzIwOGQ0NWJmYiJ9fV0sInByZWRpY2F0ZVR5cGUiOiJodHRwczovL2V4YW1wbGUudGVzdC9hcHByb3ZhbC92MSIsInByZWRpY2F0ZSI6eyJhcHByb3ZlZCI6dHJ1ZX19","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"nobody","sig":"c2ln"}]}
      """
    Then the response status is 201
    And I keep the JSON field "id" of the response as "life-id"
    # The copy has the evidence of the content copied; its record follows
    # the file, so the read is asked until it is there.
    When I POST "/artifactory/api/copy/evd-life/app/app.txt?to=/evd-life/copy/app.txt" as admin
    Then the response status is 200
    When I GET "/evidence/api/v1/subject/evd-life/copy/app.txt" as admin until the response body contains "created_by"
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    # The evidence goes to the trash can with the file and comes back with it.
    When I DELETE "/artifactory/evd-life/app/app.txt" as admin
    Then the response status is 204
    When I GET "/evidence/api/v1/evidence-by-id/{life-id}" as admin until the response status is 404
    Then the response status is 404
    When I GET "/evidence/api/v1/subject/evd-life/copy/app.txt" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    When I POST "/artifactory/api/trash/restore/evd-life/app/app.txt?to=evd-life" as admin with body:
      """
      {}
      """
    Then the response status is 202
    When I GET "/evidence/api/v1/evidence-by-id/{life-id}" as admin until the response status is 200
    Then the response status is 200
    When I GET "/evidence/api/v1/subject/evd-life/app/app.txt" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries

  Scenario: Evidence is attached to a file a remote repository has cached, and deleted with it
    Given a generic upstream serves "/app/app.bin" with content "the cached application"
    When I PUT "/artifactory/api/repositories/evd-up" as admin with body:
      """
      {"rclass": "remote", "packageType": "generic", "url": "{upstream}"}
      """
    Then the response status is 200
    # Not cached yet: evidence fetches nothing.
    When I POST "/evidence/api/v1/subject/evd-up/app/app.bin" as admin with body:
      """
      {"payload":"eyJfdHlwZSI6Imh0dHBzOi8vaW4tdG90by5pby9TdGF0ZW1lbnQvdjEiLCJzdWJqZWN0IjpbeyJkaWdlc3QiOnsic2hhMjU2IjoiMmNkNjIyZWIzZWY3YjlkYWE5NDZjNTA0Y2UxM2JkMGQ2NzAyYmEwYWU0MzAyMjI3ZDMwOWY4MDI0MWFmNGYwMyJ9fV0sInByZWRpY2F0ZVR5cGUiOiJodHRwczovL2V4YW1wbGUudGVzdC9hcHByb3ZhbC92MSIsInByZWRpY2F0ZSI6eyJhcHByb3ZlZCI6dHJ1ZX19","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"nobody","sig":"c2ln"}]}
      """
    Then the response status is 404
    And the JSON field "errors.0.message" equals "File not found: evd-up/app/app.bin"
    And the generic upstream received 0 GET requests for "/app/app.bin"
    When I GET "/artifactory/evd-up/app/app.bin" as admin
    Then the response status is 200
    And the response body is "the cached application"
    When I POST "/evidence/api/v1/subject/evd-up-cache/app/app.bin" as admin with body:
      """
      {"payload":"eyJfdHlwZSI6Imh0dHBzOi8vaW4tdG90by5pby9TdGF0ZW1lbnQvdjEiLCJzdWJqZWN0IjpbeyJkaWdlc3QiOnsic2hhMjU2IjoiMmNkNjIyZWIzZWY3YjlkYWE5NDZjNTA0Y2UxM2JkMGQ2NzAyYmEwYWU0MzAyMjI3ZDMwOWY4MDI0MWFmNGYwMyJ9fV0sInByZWRpY2F0ZVR5cGUiOiJodHRwczovL2V4YW1wbGUudGVzdC9hcHByb3ZhbC92MSIsInByZWRpY2F0ZSI6eyJhcHByb3ZlZCI6dHJ1ZX19","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"nobody","sig":"c2ln"}]}
      """
    Then the response status is 201
    And the JSON field "verified" equals "false"
    And I keep the JSON field "id" of the response as "cached-id"
    When I GET "/evidence/api/v1/subject/evd-up/app/app.bin" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    When I GET "/evidence/api/v1/evidence-search?repository_key=evd-up" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    # The cache's evidence folder is the server's: a path below it is never
    # asked of the upstream.
    When I GET "/artifactory/evd-up/.evidence/none.json" as admin
    Then the response status is 404
    And the generic upstream received 0 GET requests for "/.evidence/none.json"
    # A client's deletion of the cached file removes its evidence.
    When I DELETE "/artifactory/evd-up-cache/app/app.bin" as admin
    Then the response status is 204
    When I GET "/evidence/api/v1/evidence-by-id/{cached-id}" as admin until the response status is 404
    Then the response status is 404
    When I GET "/evidence/api/v1/evidence-search?repository_key=evd-up" as admin
    Then the response status is 200
    And the JSON field "evidence" has 0 entries

  @jf
  Scenario: jf evd create attaches evidence signed with an uploaded key
    The CLI reads the file's SHA-256 from the storage API, signs a statement
    about it with the private half of the pair it generated, and posts the
    envelope under the alias of the public half it uploaded.
    Given the JFrog CLI is available
    And a file "predicate.json" with content:
      """
      {"approved": true}
      """
    When I PUT "/artifactory/api/repositories/evd-jf" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/evd-jf/app/app.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    # Every evd command refuses a server configured with a password before it
    # sends a request.
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "evd-token"
    When I run jf "config add evd --url {platform} --artifactory-url {url} --access-token {evd-token} --interactive=false"
    Then the command succeeds
    When I run jf "evd generate-key-pair --key-alias evidence-signer --upload-public-key=true --key-file-path {dir}/keys --key-file-name evidence"
    Then the command succeeds
    And the server answered 201 to POST "/artifactory/api/security/keys/trusted"
    When I run jf "evd create --predicate {dir}/predicate.json --predicate-type https://example.test/approval/v1 --subject-repo-path evd-jf/app/app.txt --key {dir}/keys/evidence.key --key-alias evidence-signer"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the server answered 201 to POST "/evidence/api/v1/subject/evd-jf/app/app.txt"
    When I GET "/evidence/api/v1/subject/evd-jf/app/app.txt" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    And the JSON field "evidence.0.verified" equals "true"
    And the JSON field "evidence.0.signing_key.alias" equals "evidence-signer"
    And the JSON field "evidence.0.predicate_type" equals "https://example.test/approval/v1"
    And the JSON field "evidence.0.predicate_slug" equals "approval"
    And the JSON field "evidence.0.repository" equals "evd-jf"
    And the JSON field "evidence.0.path" equals "app/app.txt"
    And the JSON field "evidence.0.created_by" equals "admin"
    # The search and the read by id find the record the CLI created.
    When I GET "/evidence/api/v1/evidence-search?repository_key=evd-jf&path=app&name=app.txt" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    And the JSON field "evidence.0.verified" equals "true"
    And the JSON field "evidence.0.predicate" does not exist
    # The first object that has an id is the record.
    And I keep the JSON field "id" of the response as "evd-id"
    When I GET "/evidence/api/v1/evidence-search?repository_key=evd-jf&path=other" as admin
    Then the response status is 200
    And the JSON field "evidence" has 0 entries
    When I GET "/evidence/api/v1/evidence-by-id/{evd-id}?include=predicates,signatures" as admin
    Then the response status is 200
    And the JSON field "predicate_slug" equals "approval"
    And the JSON field "predicate.approved" equals "true"
    And the JSON field "signatures" has 1 entries
    # The evidence is about the content it was signed for: other content at
    # the path hides it from every read.
    When I PUT "/artifactory/evd-jf/app/app.txt" as admin with body:
      """
      another application
      """
    Then the response status is 201
    When I GET "/evidence/api/v1/evidence-search?repository_key=evd-jf" as admin
    Then the response status is 200
    And the JSON field "evidence" has 0 entries
    When I GET "/evidence/api/v1/evidence-by-id/{evd-id}" as admin
    Then the response status is 404

  @jf
  Scenario: Evidence is attached to a release bundle, read and revoked
    The statement of a version differs in every run, so the CLI signs the
    evidence about it. The promotion's own evidence is the server's.
    Given the JFrog CLI is available
    And a file "approval.json" with content:
      """
      {"approved": true}
      """
    When I PUT "/artifactory/api/repositories/evd-rb" as admin with body:
      """
      {"rclass": "local", "packageType": "generic", "environments": ["DEV"]}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/evd-rb-source" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/evd-rb-source/app/app.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    When I POST "/lifecycle/api/v2/release_bundle?async=false" as admin with body:
      """
      {"release_bundle_name": "evd-app", "release_bundle_version": "1.0.0", "source_type": "artifacts",
       "source": {"artifacts": [{"path": "evd-rb-source/app/app.txt"}]}}
      """
    Then the response status is 201
    When I GET "/evidence/api/v1/entity/release-bundle-version/evd-app/1.0.0" as admin
    Then the response status is 200
    And the JSON field "evidence" has 0 entries
    When I POST "/evidence/api/v1/evidence/prepare" as admin with body:
      """
      {"predicate":{"approved":true},"predicate_type":"https://example.test/approval/v1","subject":{"subject_type":"release_bundle","release_bundle_name":"evd-app","release_bundle_version":"1.0.0"}}
      """
    Then the response status is 200
    And the JSON field "post_url" equals "/evidence/api/v1/subject/release-bundles-v2/evd-app/1.0.0/release-bundle.json.evd"
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "evd-rb-token"
    When I run jf "config add evd-rb --url {platform} --artifactory-url {url} --access-token {evd-rb-token} --interactive=false"
    Then the command succeeds
    When I run jf "evd generate-key-pair --key-alias evidence-rb-signer --upload-public-key=true --key-file-path {dir}/rb-keys --key-file-name evidence"
    Then the command succeeds
    When I run jf "evd create --predicate {dir}/approval.json --predicate-type https://example.test/approval/v1 --subject-repo-path release-bundles-v2/evd-app/1.0.0/release-bundle.json.evd --key {dir}/rb-keys/evidence.key --key-alias evidence-rb-signer"
    Then the command succeeds
    And the server answered 201 to POST "/evidence/api/v1/subject/release-bundles-v2/evd-app/1.0.0/release-bundle.json.evd"
    When I GET "/evidence/api/v1/entity/release-bundle-version/evd-app/1.0.0" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    And the JSON field "evidence.0.verified" equals "true"
    And the JSON field "evidence.0.signing_key.alias" equals "evidence-rb-signer"
    And I keep the JSON field "name" of the response as "evd-rb-name"
    When I DELETE "/evidence/api/v1/entity/release-bundle-version/evd-app/1.0.0/{evd-rb-name}" as admin
    Then the response status is 204
    When I GET "/evidence/api/v1/entity/release-bundle-version/evd-app/1.0.0" as admin
    Then the response status is 200
    And the JSON field "evidence" has 0 entries
    When I POST "/lifecycle/api/v2/promotion/records/evd-app/1.0.0?async=false" as admin with body:
      """
      {"stage": "DEV", "included_repository_keys": ["evd-rb"]}
      """
    Then the response status is 201
    When I GET "/evidence/api/v1/subject/release-bundles-v2/evd-app/1.0.0/release-bundle.json.evd" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    And the JSON field "evidence.0.provider_id" equals "jfrog"
    And the JSON field "evidence.0.stage" equals "DEV"
    And the JSON field "evidence.0.predicate_type" equals "https://jfrog.com/evidence/promotion/v1"
    And the JSON field "evidence.0.verified" equals "false"
