@native_login @mfa @client_images
Feature: Multi-factor authentication for password sign-ins
  With mfa.enabled on, an internal user enrols a TOTP authenticator at /ui/mfa,
  approves npm and Terraform logins with a code after the password, and can no
  longer use the password on the API, while access tokens keep working.

  @npm
  Scenario: npm approval needs the enrolled user's code
    Given the registry supports native browser approval with MFA
    And the npm client can reach the registry
    When native-user enrols in MFA
    And npm completes browser approval with an MFA code and uses its stored credential
    Then the native approval token preserves permissions and is revocable

  @terraform
  Scenario: Terraform approval needs the enrolled user's code
    Given the registry supports native browser approval with MFA
    And the npm client can reach the registry
    And terraform is available
    When native-user enrols in MFA
    And Terraform completes browser approval with an MFA code and initializes a protected backend
    Then the native approval token preserves permissions and is revocable

  Scenario: The password is refused on the API while an access token works
    Given the registry supports native browser approval with MFA
    When native-user enrols in MFA
    Then Basic with native-user's password is refused for MFA
    And an access token for native-user still reads its repository

  Scenario: A code is accepted once
    Given the registry supports native browser approval with MFA
    When native-user enrols in MFA
    Then one code approves one login and is refused for a second

  Scenario: An administrator resets an enrolment
    Given the registry supports native browser approval with MFA
    When native-user enrols in MFA
    And an administrator resets native-user's MFA
    Then native-user's mfaStatus is "ENROLL"
    And native-user is sent to enrol at the next approval
