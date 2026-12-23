@crowd @client_images
Feature: Crowd sign-in
  Crowd users sign in with their Crowd password (CRWD-02, #2634). The
  server runs against QUA-01's Crowd model, a protocol model of Crowd's
  REST usermanagement API started in the test process over TLS under its
  own CA, which the server trusts; no Atlassian product is involved (owner
  decision 3). The model names the group crowd-readers, which the local
  group of that name matches exactly.

  Background:
    Given a Crowd model is running for application "artifactweave" with password "app-secret"
    And the Crowd model has user "carol" with password "carol-crowd-password" in group "crowd-readers"
    And the server trusts the Crowd model

  @jf
  Scenario: A Crowd user downloads with the JFrog CLI through a Crowd group
    Given the registry is running
    And the JFrog CLI is available
    And the Crowd fixture repository holds "crowd-libs/hello.txt"
    And Crowd is enabled at the model for application "artifactweave" with password "app-secret"
    When I add the jf server "crowd" with user "carol" and password "carol-crowd-password"
    And I download "crowd-libs/hello.txt" with jf from server "crowd"
    Then the command succeeds
    And the downloaded file "hello.txt" holds "hello from crowd"
    And the server answered no request with 500 since the last command

  @jf
  Scenario: A wrong Crowd password is refused
    Given the registry is running
    And the JFrog CLI is available
    And the Crowd fixture repository holds "crowd-libs/hello.txt"
    And Crowd is enabled at the model for application "artifactweave" with password "app-secret"
    When I add the jf server "crowd" with user "carol" and password "not-carols-password"
    And I download "crowd-libs/hello.txt" with jf from server "crowd"
    Then the command fails
    And the server answered no request with 500 since the last command

  @jf
  Scenario: The administrator token works while Crowd is down
    Given the registry is running
    And the JFrog CLI is available
    And the Crowd fixture repository holds "crowd-libs/hello.txt"
    And Crowd is enabled at the model for application "artifactweave" with password "app-secret"
    And the Crowd model is down
    When I add the jf server "crowd" with user "carol" and password "carol-crowd-password"
    And I download "crowd-libs/hello.txt" with jf from server "crowd"
    Then the command fails
    When I add the jf server "admin" with an administrator access token
    And I download "crowd-libs/hello.txt" with jf from server "admin"
    Then the command succeeds
    And the downloaded file "hello.txt" holds "hello from crowd"
    And the server answered no request with 500 since the last command

  @jf @npm @native_login
  Scenario: A Crowd user approves npm web login with the Crowd password
    Given the registry supports native browser approval
    And the npm client can reach the registry
    And the JFrog CLI is available
    And the Crowd fixture repository holds "crowd-libs/hello.txt"
    And Crowd is enabled at the model for application "artifactweave" with password "app-secret"
    # The first sign-in stores carol in the crowd realm, which the approval
    # page admits (ID-03's eligibility).
    And I add the jf server "crowd" with user "carol" and password "carol-crowd-password"
    And I download "crowd-libs/hello.txt" with jf from server "crowd"
    And the command succeeds
    Then the Crowd user "carol" with password "carol-crowd-password" approves npm web login on the password form
