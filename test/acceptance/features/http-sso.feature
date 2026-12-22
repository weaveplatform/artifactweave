@httpsso
Feature: HTTP SSO through a trusted reverse proxy
  A reverse proxy that authenticates users names them in REMOTE_USER, and
  the server signs in the user it names only when the request's TCP peer
  is in http_sso.trusted_proxies (HSSO-02, #2635). Here the registry trusts
  127.0.0.2/32 alone, and the proxy dials from 127.0.0.2, so a client
  dialing 127.0.0.1 directly is never trusted. Only Linux routes all of
  127.0.0.0/8 to loopback without setup; elsewhere the proxied scenarios
  are skipped.

  Background:
    Given the registry is running with environment "ARTIFACTWEAVE_HTTP_SSO_TRUSTED_PROXIES=127.0.0.2/32"
    # Written on first, so enabling HTTP SSO keeps the administrator's
    # password, which the steps below sign in with.
    When I PUT "/access/api/v1/config/security/authentication/basic_authentication_enabled" as admin with body:
      """
      {"enabled": true}
      """
    Then the response status is 200
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      localRepositories:
        sso-local:
          type: generic
      security:
        httpSsoSettings:
          httpSsoProxied: true
      """
    Then the response status is 200
    When I PUT "/artifactory/sso-local/hello.txt" as admin with body:
      """
      hello through the proxy
      """
    Then the response status is 201

  Scenario: The JFrog CLI downloads through the trusted proxy as the proxied user
    Given the JFrog CLI is available
    And a trusted proxy dialing from "127.0.0.2" asserts "alice" in front of the registry
    When I run jf "rt dl sso-local/hello.txt {dir}/out/ --flat --url {proxy}/artifactory"
    Then the command succeeds
    And the file "out/hello.txt" contains "hello through the proxy"
    And the access log names "alice" for GET "/artifactory/sso-local/hello.txt"
    When I GET "/access/api/v2/users/alice" as admin
    Then the response status is 200
    And the JSON field "realm" equals "http-sso"

  Scenario: A direct request carrying REMOTE_USER is anonymous
    Given the next request has header "REMOTE_USER" "mallory"
    When I GET "/artifactory/api/repositories"
    Then the response status is 401
    And the access log never names "mallory"
    When I GET "/access/api/v2/users/mallory" as admin
    Then the response status is 404

  Scenario: A proxied header naming the internal administrator is refused
    Given a trusted proxy dialing from "127.0.0.2" asserts "admin" in front of the registry
    When I GET "/artifactory/api/repositories" through the proxy
    Then the response status is 401
    And the access log names "" for GET "/artifactory/api/repositories"
