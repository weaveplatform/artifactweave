@jf @skills
Feature: JFrog CLI Skills against a local repository
  The pinned jf client publishes and installs canonical skill bundles and
  reads the indexed list and search APIs. It signs evidence about each
  bundle it publishes, and without a terminal it installs no bundle whose
  evidence it cannot verify.

  Background:
    Given the registry is running
    And the JFrog CLI is available
    # The scenario's directory, {dir}, exists once a file is written to it.
    And a file "install/.keep" with content:
      """
      present
      """
    When I PUT "/artifactory/api/repositories/skills-local" as admin with body:
      """
      {"rclass":"local","packageType":"skills"}
      """
    Then the response status is 200
    # Evidence commands refuse a server configured with a password, which at
    # publish is only a warning.
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "admin-token"
    When I run jf "c add skills --url {platform}/ --access-token {admin-token} --interactive=false"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    # A failed upload of the public key is only a warning.
    When I run jf "evd generate-key-pair --key-alias package-signer --upload-public-key=true --key-file-path {dir}/keys --key-file-name evidence"
    Then the command succeeds
    When I GET "/artifactory/api/security/keys/trusted" as admin
    Then the response status is 200
    And the JSON field "keys.0.alias" equals "package-signer"

  Scenario: publish, list, search, install and delete a skill
    Given a file "review-skill/SKILL.md" with content:
      """
      ---
      name: review-skill
      version: 1.0.0
      description: Reviews source changes
      ---
      # Review Skill
      """
    # A failed attachment is only a warning.
    When I run jf "agent skills publish review-skill --repo skills-local --server-id skills --skip-scan --signing-key {dir}/keys/evidence.key --key-alias package-signer"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/evidence/api/v1/subject/skills-local/review-skill/1.0.0/review-skill-1.0.0.zip" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    And the JSON field "evidence.0.verified" equals "true"
    And the JSON field "evidence.0.predicate_type" equals "https://jfrog.com/evidence/publish-attestation/v1"
    When I run jf "agent skills list --repo skills-local --server-id skills"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the output contains "review-skill"
    When I run jf "agent skills search review --repo skills-local --server-id skills"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the output contains "review-skill"
    When I run jf "agent skills install review-skill --repo skills-local --version 1.0.0 --path install --server-id skills"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the files "review-skill/SKILL.md" and "install/review-skill/SKILL.md" are identical
    Given a file "review-skill/SKILL.md" with content:
      """
      ---
      name: review-skill
      version: 2.0.0
      description: Reviews changes and test evidence
      ---
      # Review Skill v2
      """
    When I run jf "agent skills publish review-skill --repo skills-local --server-id skills --skip-scan --signing-key {dir}/keys/evidence.key --key-alias package-signer"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/evidence/api/v1/subject/skills-local/review-skill/2.0.0/review-skill-2.0.0.zip" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    And the JSON field "evidence.0.verified" equals "true"
    And the JSON field "evidence.0.predicate_type" equals "https://jfrog.com/evidence/publish-attestation/v1"
    When I run jf "agent skills update review-skill --repo skills-local --path install --server-id skills"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the files "review-skill/SKILL.md" and "install/review-skill/SKILL.md" are identical
    When I run jf "agent skills delete review-skill --repo skills-local --version 1.0.0 --server-id skills"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "agent skills delete review-skill --repo skills-local --version 2.0.0 --server-id skills"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/artifactory/api/skills/skills-local/api/v1/skills/review-skill" as admin
    Then the response status is 404

  Scenario: a skill without evidence is refused
    Given a file "unsigned-skill/SKILL.md" with content:
      """
      ---
      name: unsigned-skill
      version: 1.0.0
      description: Published without a signing key
      ---
      # Unsigned Skill
      """
    When I run jf "agent skills publish unsigned-skill --repo skills-local --server-id skills --skip-scan"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/evidence/api/v1/subject/skills-local/unsigned-skill/1.0.0/unsigned-skill-1.0.0.zip" as admin
    Then the response status is 200
    And the JSON field "evidence" has 0 entries
    When I run jf "agent skills install unsigned-skill --repo skills-local --version 1.0.0 --path install --server-id skills"
    Then the command fails
    And the server answered no request with 500 since the last command
    And the output contains "evidence verification failed for skill 'unsigned-skill': no evidence found for the given subject"
    And the file "install/unsigned-skill" does not exist
