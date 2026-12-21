@idp_fixtures
Feature: Identity-provider fixtures
  P21's sign-in features run against controlled identity providers: models
  of SAML, OIDC, Crowd and a trusted proxy in process, and navikt's
  mock-oauth2-server in a container (revised ruling R1). These are smoke
  checks of the fixtures alone: each fetch trusts only the fixture's own CA.
  The sign-in features prove the server against them.

  Scenario: The SAML fixture serves signed metadata over TLS
    Given a SAML identity provider is running
    Then the SAML identity provider serves signed metadata over TLS

  Scenario: The OIDC fixture and navikt serve discovery over TLS
    Given an OIDC issuer is running
    And navikt's OpenID Provider is running
    Then the OIDC issuer and navikt serve discovery over TLS

  Scenario: The Crowd model authenticates its application
    Given a Crowd model is running for application "artifactweave" with password "app-secret"
    Then the Crowd model answers application "artifactweave" with password "app-secret" with status 200
    And the Crowd model answers application "artifactweave" with password "wrong" with status 401

  Scenario: The trusted proxy sets the remote-user header
    Given a trusted proxy asserts "alice" in header "X-Remote-User" in front of a recording server
    Then a request through the proxy claiming "mallory" in header "X-Remote-User" reaches the server as "alice"
