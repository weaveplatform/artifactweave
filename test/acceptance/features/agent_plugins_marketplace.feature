@jf @agentplugins_clients
Feature: JFrog CLI installs Agent Plugins through the stored marketplace files
  7.x keeps the marketplace files at the repository root and rebuilds them
  after a publish has answered. The pinned CLI's install without --version
  finds the harness's file with an AQL search and downloads it (VS Code
  reads marketplace.json), so the scenario waits until the storage API
  shows each file, as JFrog CLI's own tests wait for the index, and then
  installs without --version. The plugin is published with signed evidence,
  which the CLI verifies before it installs.

  Scenario: install without --version resolves the version from the stored marketplace files
    Given the registry is running
    And the JFrog CLI is available
    When I PUT "/artifactory/api/repositories/plugins-latest" as admin with body:
      """
      {"rclass":"local","packageType":"agentplugins"}
      """
    Then the response status is 200
    Given a file "home/.keep" with content:
      """
      isolated CLI home
      """
    And the JFrog CLI runs with "HOME" set to "{dir}/home"
    And a file "standard/plugin.json" with content:
      """
      {"$schema":"https://agent-plugins.org/schemas/1.0.0/plugin.schema.json","name":"hello-latest","version":"1.0.0","description":"Latest example"}
      """
    And a file "standard/skills/greet/SKILL.md" with content:
      """
      ---
      name: greet
      description: Greets the user.
      ---
      Say hello.
      """
    # Evidence commands refuse a server configured with a password, which at
    # publish is only a warning.
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "admin-token"
    When I run jf "config add aw --url {platform} --artifactory-url {url} --access-token {admin-token} --interactive=false"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    # A failed upload of the public key is only a warning.
    When I run jf "evd generate-key-pair --key-alias package-signer --upload-public-key=true --key-file-path {dir}/keys --key-file-name evidence"
    Then the command succeeds
    When I GET "/artifactory/api/security/keys/trusted" as admin
    Then the response status is 200
    And the JSON field "keys.0.alias" equals "package-signer"
    When I run jf "agent plugins publish standard --repo plugins-latest --version 1.0.0 --signing-key {dir}/keys/evidence.key --key-alias package-signer"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/evidence/api/v1/subject/plugins-latest/hello-latest/1.0.0/hello-latest-1.0.0.zip" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    And the JSON field "evidence.0.verified" equals "true"
    And the JSON field "evidence.0.predicate_type" equals "https://jfrog.com/evidence/publish-attestation/v1"
    When I GET "/artifactory/api/storage/plugins-latest/cursor-marketplace.json" as admin until the response status is 200
    Then the JSON field "createdBy" equals "_system_"
    When I GET "/artifactory/api/storage/plugins-latest/marketplace.json" as admin until the response status is 200
    Then the JSON field "createdBy" equals "_system_"
    When I run jf "agent plugins install hello-latest --harness vscode --repo plugins-latest"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the file "home/.copilot/installed-plugins/plugins-latest/hello-latest/plugin.json" contains "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json"
    And the file "home/.copilot/installed-plugins/plugins-latest/hello-latest/skills/greet/SKILL.md" exists
    When I run jf "agent plugins install hello-latest --harness cursor --repo plugins-latest"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the file "home/.cursor/plugins/local/hello-latest/plugin.json" contains "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json"
    When I run jf "agent plugins install hello-missing --harness cursor --repo plugins-latest"
    Then the command fails
    And the server answered no request with 500 since the last command
    And the output contains "plugin 'hello-missing' is not listed in cursor-marketplace.json"
