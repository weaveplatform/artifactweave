@webhooks
Feature: Webhook delivery
  Subscriptions made through /event/api/v1/subscriptions deliver each event
  they select to a chi receiver (decision 0011, OBS-04 #1769). A predefined
  handler POSTs the documented payload, whose shape every scenario checks
  against the payload fixtures, with X-JFrog-Event-Auth carrying the
  secret, or with use_secret_for_signing the hex HMAC-SHA256 of the body.
  A custom handler renders its own URL, method, headers and payload. A 5xx
  is retried after webhooks.retry_wait with the same document; a 4xx and a
  redirect are final, and a redirect is never followed (DV-219). Failed
  handlings are kept for GET /event/api/v1/troubleshooting while
  webhooks.troubleshooting_enabled is on, and POST
  /event/api/v1/subscriptions/test sends one sample event once.

  The receiver listens on loopback, which the registry reaches only with
  webhooks.allow_private_targets set.

  Background:
    Given a webhook receiver is running
    And the registry will run with "ARTIFACTWEAVE_WEBHOOKS_ALLOW_PRIVATE_TARGETS" set to "true"
    And the registry will run with "ARTIFACTWEAVE_WEBHOOKS_RETRY_WAIT" set to "1s"
    And the registry will run with "ARTIFACTWEAVE_WEBHOOKS_TROUBLESHOOTING_ENABLED" set to "true"
    And the registry is running
    When I PUT "/artifactory/api/repositories/wh-local" as admin with body:
      """
      {"rclass":"local","packageType":"generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/wh-release" as admin with body:
      """
      {"rclass":"local","packageType":"generic"}
      """
    Then the response status is 200

  Scenario: Deploy, property, move and delete events arrive signed, unsigned and without a secret
    When I POST "/event/api/v1/subscriptions" as admin with body:
      """
      {"key":"art","enabled":true,
       "event_filter":{"domain":"artifact","event_types":["deployed","moved","deleted"],"criteria":{"repoKeys":["wh-local","wh-release"]}},
       "handlers":[{"handler_type":"webhook","url":"{receiver}/art","secret":"signing-secret","use_secret_for_signing":true}]}
      """
    Then the response status is 201
    When I POST "/event/api/v1/subscriptions" as admin with body:
      """
      {"key":"prop","enabled":true,
       "event_filter":{"domain":"artifact_property","event_types":["added"],"criteria":{"repoKeys":["wh-local"]}},
       "handlers":[{"handler_type":"webhook","url":"{receiver}/prop","secret":"plain-secret","use_secret_for_signing":false}]}
      """
    Then the response status is 201
    When I POST "/event/api/v1/subscriptions" as admin with body:
      """
      {"key":"open","enabled":true,
       "event_filter":{"domain":"artifact","event_types":["deployed"],"criteria":{"anyLocal":true}},
       "handlers":[{"handler_type":"webhook","url":"{receiver}/open"}]}
      """
    Then the response status is 201
    When I PUT "/artifactory/wh-local/org/a.txt" as admin with body:
      """
      hello
      """
    Then the response status is 201
    When I PUT "/artifactory/api/storage/wh-local/org/a.txt?properties=qa=passed" as admin
    Then the response status is 204
    When I POST "/artifactory/api/move/wh-local/org/a.txt?to=/wh-release/org/a.txt" as admin
    Then the response status is 200
    When I DELETE "/artifactory/wh-release/org/a.txt" as admin
    Then the response status is 204
    Then within 30 seconds the webhook receiver has 3 requests on "/art"
    When I read webhook request 1 on "/art"
    Then the webhook request is an "artifact" "deployed" event of the documented shape
    And the webhook request was sent with method "POST"
    And the webhook request is signed with the secret "signing-secret"
    And the JSON field "subscription_key" equals "art"
    And the JSON field "data.repo_key" equals "wh-local"
    And the JSON field "data.path" equals "org/a.txt"
    And the JSON field "userContext.id" equals "admin"
    When I read webhook request 2 on "/art"
    Then the webhook request is an "artifact" "moved" event of the documented shape
    And the webhook request is signed with the secret "signing-secret"
    And the JSON field "data.source_repo_path" equals "wh-local"
    And the JSON field "data.target_repo_path" equals "wh-release"
    When I read webhook request 3 on "/art"
    Then the webhook request is an "artifact" "deleted" event of the documented shape
    And the webhook request is signed with the secret "signing-secret"
    And the JSON field "data.repo_key" equals "wh-release"
    Then within 30 seconds the webhook receiver has 1 request on "/prop"
    When I read webhook request 1 on "/prop"
    Then the webhook request is an "artifact_property" "added" event of the documented shape
    And the webhook request carries the secret "plain-secret" unsigned
    And the JSON field "data.property_key" equals "qa"
    And the JSON field "data.property_values.0" equals "passed"
    Then within 30 seconds the webhook receiver has 1 request on "/open"
    When I read webhook request 1 on "/open"
    Then the webhook request is an "artifact" "deployed" event of the documented shape
    And the webhook request has no "X-JFrog-Event-Auth" header
    And after 2 seconds the webhook receiver still has 3 requests on "/art"

  Scenario: A custom handler renders its URL, method, headers and a YAML payload
    When I POST "/event/api/v1/subscriptions" as admin with body:
      """
      {"key":"custom","enabled":true,
       "event_filter":{"domain":"artifact","event_types":["deployed"],"criteria":{"repoKeys":["wh-local"]}},
       "handlers":[{"handler_type":"custom-webhook","url":"{receiver}/custom/{{.data.repo_key}}","method":"PUT",
         "payload":"{{ yaml .data }}",
         "secrets":[{"name":"token","value":"custom-token"}],
         "http_headers":[{"name":"Authorization","value":"Bearer {{.secrets.token}}"}]}]}
      """
    Then the response status is 201
    When I PUT "/artifactory/wh-local/org/b.txt" as admin with body:
      """
      hello
      """
    Then the response status is 201
    Then within 30 seconds the webhook receiver has 1 request on "/custom/wh-local"
    When I read webhook request 1 on "/custom/wh-local"
    Then the webhook request was sent with method "PUT"
    And the webhook request has header "Authorization" set to "Bearer custom-token"
    And the webhook request body contains "repo_key: wh-local"
    And the webhook request body contains "path: org/b.txt"
    And the webhook request has no "X-JFrog-Event-Auth" header

  Scenario: A 500 is retried after the retry wait with the same document, and is not kept once delivered
    Given the webhook receiver answers 500 to the first 1 request on "/flaky"
    When I POST "/event/api/v1/subscriptions" as admin with body:
      """
      {"key":"flaky","enabled":true,
       "event_filter":{"domain":"artifact","event_types":["deployed"],"criteria":{"repoKeys":["wh-local"]}},
       "handlers":[{"handler_type":"webhook","url":"{receiver}/flaky"}]}
      """
    Then the response status is 201
    When I PUT "/artifactory/wh-local/org/c.txt" as admin with body:
      """
      hello
      """
    Then the response status is 201
    Then within 30 seconds the webhook receiver has 2 requests on "/flaky"
    And webhook requests 1 and 2 on "/flaky" have the same body
    When I read webhook request 2 on "/flaky"
    Then the webhook request is an "artifact" "deployed" event of the documented shape
    And after 3 seconds the webhook receiver still has 2 requests on "/flaky"
    And subscription "flaky" has no troubleshooting record

  Scenario: A redirect is not followed and a 404 is not retried, and both are kept for troubleshooting
    Given the webhook receiver answers 302 on "/moved"
    And the webhook receiver answers 404 on "/dead"
    When I POST "/event/api/v1/subscriptions" as admin with body:
      """
      {"key":"moved","enabled":true,
       "event_filter":{"domain":"artifact","event_types":["deployed"],"criteria":{"repoKeys":["wh-local"]}},
       "handlers":[{"handler_type":"webhook","url":"{receiver}/moved"}]}
      """
    Then the response status is 201
    When I POST "/event/api/v1/subscriptions" as admin with body:
      """
      {"key":"dead","enabled":true,
       "event_filter":{"domain":"artifact","event_types":["deployed"],"criteria":{"repoKeys":["wh-local"]}},
       "handlers":[{"handler_type":"webhook","url":"{receiver}/dead"}]}
      """
    Then the response status is 201
    When I POST "/event/api/v1/subscriptions" as admin with body:
      """
      {"key":"fine","enabled":true,
       "event_filter":{"domain":"artifact","event_types":["deployed"],"criteria":{"repoKeys":["wh-local"]}},
       "handlers":[{"handler_type":"webhook","url":"{receiver}/fine"}]}
      """
    Then the response status is 201
    When I PUT "/artifactory/wh-local/org/d.txt" as admin with body:
      """
      hello
      """
    Then the response status is 201
    Then within 30 seconds the webhook receiver has 1 request on "/moved"
    And within 30 seconds the webhook receiver has 1 request on "/dead"
    And within 30 seconds the webhook receiver has 1 request on "/fine"
    And after 3 seconds the webhook receiver still has 1 request on "/moved"
    And the webhook receiver has 0 requests on "/followed"
    And the webhook receiver has 1 request on "/dead"
    And within 10 seconds subscription "moved" has 1 troubleshooting record with status 302
    And within 10 seconds subscription "dead" has 1 troubleshooting record with status 404
    And subscription "fine" has no troubleshooting record
    When I GET "/event/api/v1/troubleshooting?start=0&count=10" as admin
    Then the response status is 200
    And the response body contains "subscription_key"
    When I GET "/event/api/v1/troubleshooting?count=10" as admin
    Then the response status is 400
    When I DELETE "/event/api/v1/subscriptions/dead" as admin
    Then the response status is 204
    And subscription "dead" has no troubleshooting record

  Scenario: The test endpoint sends one sample event once, without retry or record
    Given the webhook receiver answers 404 on "/refused"
    When I POST "/event/api/v1/subscriptions/test" as admin with body:
      """
      {"key":"probe","enabled":true,
       "event_filter":{"domain":"artifact","event_types":["deployed"],"criteria":{}},
       "handlers":[{"handler_type":"webhook","url":"{receiver}/probe","secret":"probe-secret","use_secret_for_signing":true}]}
      """
    Then the response status is 200
    And within 10 seconds the webhook receiver has 1 request on "/probe"
    When I read webhook request 1 on "/probe"
    Then the webhook request was sent with method "POST"
    And the webhook request is signed with the secret "probe-secret"
    And the JSON field "domain" equals "artifact"
    And the JSON field "event_type" equals "deployed"
    When I POST "/event/api/v1/subscriptions/test" as admin with body:
      """
      {"key":"probe","enabled":true,
       "event_filter":{"domain":"artifact","event_types":["deployed"],"criteria":{}},
       "handlers":[{"handler_type":"webhook","url":"{receiver}/refused"}]}
      """
    Then the response status is 400
    And the response body contains "answered 404"
    And after 3 seconds the webhook receiver still has 1 request on "/refused"
    And subscription "probe" has no troubleshooting record

  # The two domains of release bundles v2 (PRO-04, #2848).
  Scenario: Creating a release bundle version delivers its start and its completion
    When I POST "/event/api/v1/subscriptions" as admin with body:
      """
      {"key":"rbv2","enabled":true,
       "event_filter":{"domain":"release_bundle_v2",
         "event_types":["release_bundle_v2_started","release_bundle_v2_completed","release_bundle_v2_failed"],
         "criteria":{"anyReleaseBundle":false,"selectedReleaseBundles":{"release-bundles-v2":["wh-app"]}}},
       "handlers":[{"handler_type":"webhook","url":"{receiver}/rbv2","secret":"bundle-secret","use_secret_for_signing":true}]}
      """
    Then the response status is 201
    When I PUT "/artifactory/wh-local/app/a.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    When I POST "/lifecycle/api/v2/release_bundle?async=false" as admin with body:
      """
      {"release_bundle_name": "wh-other", "release_bundle_version": "1.0.0", "source_type": "artifacts",
       "source": {"artifacts": [{"path": "wh-local/app/a.txt"}]}}
      """
    Then the response status is 201
    When I POST "/lifecycle/api/v2/release_bundle?async=false" as admin with body:
      """
      {"release_bundle_name": "wh-app", "release_bundle_version": "1.0.0", "source_type": "artifacts",
       "source": {"artifacts": [{"path": "wh-local/app/a.txt"}]}}
      """
    Then the response status is 201
    Then within 30 seconds the webhook receiver has 2 requests on "/rbv2"
    When I read webhook request 1 on "/rbv2"
    Then the webhook request is an "release_bundle_v2" "release_bundle_v2_started" event of the documented shape
    And the webhook request is signed with the secret "bundle-secret"
    And the JSON field "data.repository_key" equals "release-bundles-v2"
    And the JSON field "data.release_bundle_name" equals "wh-app"
    And the JSON field "data.release_bundle_version" equals "1.0.0"
    When I read webhook request 2 on "/rbv2"
    Then the webhook request is an "release_bundle_v2" "release_bundle_v2_completed" event of the documented shape
    And the JSON field "data.release_bundle_name" equals "wh-app"
    And after 2 seconds the webhook receiver still has 2 requests on "/rbv2"

  Scenario: Promoting a release bundle version delivers the promotion to its stage's subscription
    When I PUT "/artifactory/api/repositories/wh-dev" as admin with body:
      """
      {"rclass":"local","packageType":"generic","environments":["DEV"]}
      """
    Then the response status is 200
    When I POST "/event/api/v1/subscriptions" as admin with body:
      """
      {"key":"to-dev","enabled":true,
       "event_filter":{"domain":"release_bundle_v2_promotion",
         "event_types":["release_bundle_v2_promotion_started","release_bundle_v2_promotion_completed","release_bundle_v2_promotion_failed"],
         "criteria":{"selectedEnvironments":["DEV"]}},
       "handlers":[{"handler_type":"webhook","url":"{receiver}/to-dev"}]}
      """
    Then the response status is 201
    When I POST "/event/api/v1/subscriptions" as admin with body:
      """
      {"key":"to-prod","enabled":true,
       "event_filter":{"domain":"release_bundle_v2_promotion",
         "event_types":["release_bundle_v2_promotion_started","release_bundle_v2_promotion_completed","release_bundle_v2_promotion_failed"],
         "criteria":{"selectedEnvironments":["PROD"]}},
       "handlers":[{"handler_type":"webhook","url":"{receiver}/to-prod"}]}
      """
    Then the response status is 201
    When I PUT "/artifactory/wh-local/app/b.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    When I POST "/lifecycle/api/v2/release_bundle?async=false" as admin with body:
      """
      {"release_bundle_name": "wh-promoted", "release_bundle_version": "1.0.0", "source_type": "artifacts",
       "source": {"artifacts": [{"path": "wh-local/app/b.txt"}]}}
      """
    Then the response status is 201
    When I POST "/lifecycle/api/v2/promotion/records/wh-promoted/1.0.0?async=false" as admin with body:
      """
      {"stage": "DEV", "included_repository_keys": ["wh-dev"]}
      """
    Then the response status is 201
    Then within 30 seconds the webhook receiver has 2 requests on "/to-dev"
    When I read webhook request 1 on "/to-dev"
    Then the webhook request is an "release_bundle_v2_promotion" "release_bundle_v2_promotion_started" event of the documented shape
    And the JSON field "data.release_bundle_name" equals "wh-promoted"
    And the JSON field "data.environment" equals "DEV"
    When I read webhook request 2 on "/to-dev"
    Then the webhook request is an "release_bundle_v2_promotion" "release_bundle_v2_promotion_completed" event of the documented shape
    And the JSON field "data.repository_key" equals "release-bundles-v2"
    And after 2 seconds the webhook receiver still has 0 requests on "/to-prod"
