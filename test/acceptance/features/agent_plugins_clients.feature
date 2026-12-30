@jf @agentplugins_clients
Feature: JFrog CLI installs and updates Agent Plugins from a local repository
  The pinned JFrog CLI resolves the repository's marketplace, downloads the
  ZIP and installs Cursor and VS Code plugin bytes in an isolated home
  directory. It signs evidence about each plugin it publishes, and without
  a terminal it installs no plugin whose evidence it cannot verify.

  Background:
    Given the registry is running
    And the JFrog CLI is available
    # The scenario's directory, {dir}, exists once a file is written to it.
    And a file "home/.keep" with content:
      """
      isolated CLI home
      """
    And the JFrog CLI runs with "HOME" set to "{dir}/home"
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

  Scenario: install v1, publish v2 and update Cursor
    When I PUT "/artifactory/api/repositories/plugins-clients" as admin with body:
      """
      {"rclass":"local","packageType":"agentplugins"}
      """
    Then the response status is 200
    Given a file "plugin/.cursor-plugin/plugin.json" with content:
      """
      {"name":"hello-plugin","version":"1.0.0","description":"Cursor example"}
      """
    And a file "plugin/README.md" with content:
      """
      version one
      """
    When I run jf "agent plugins publish plugin --repo plugins-clients --version 1.0.0 --signing-key {dir}/keys/evidence.key --key-alias package-signer"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/evidence/api/v1/subject/plugins-clients/hello-plugin/1.0.0/hello-plugin-1.0.0.zip" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    And the JSON field "evidence.0.verified" equals "true"
    And the JSON field "evidence.0.predicate_type" equals "https://jfrog.com/evidence/publish-attestation/v1"
    When I run jf "agent plugins install hello-plugin --harness cursor --repo plugins-clients --version 1.0.0"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "agent plugins list --harness cursor --format json"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the output contains "hello-plugin"
    And the output contains "1.0.0"
    When I run jf "rt dl plugins-clients/hello-plugin/1.0.0/hello-plugin-1.0.0.zip downloaded-v1/ --flat"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "rt dl plugins-clients/hello-plugin/1.0.0/hello-plugin-1.0.0.zip downloaded-v1-again/ --flat"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the files "downloaded-v1/hello-plugin-1.0.0.zip" and "downloaded-v1-again/hello-plugin-1.0.0.zip" are identical
    Given a file "plugin/.cursor-plugin/plugin.json" with content:
      """
      {"name":"hello-plugin","version":"2.0.0","description":"Cursor example"}
      """
    And a file "plugin/README.md" with content:
      """
      version two
      """
    When I run jf "agent plugins publish plugin --repo plugins-clients --version 2.0.0 --signing-key {dir}/keys/evidence.key --key-alias package-signer"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/evidence/api/v1/subject/plugins-clients/hello-plugin/2.0.0/hello-plugin-2.0.0.zip" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    And the JSON field "evidence.0.verified" equals "true"
    And the JSON field "evidence.0.predicate_type" equals "https://jfrog.com/evidence/publish-attestation/v1"
    When I run jf "agent plugins update --slug hello-plugin --harness cursor --repo plugins-clients"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "agent plugins list --harness cursor --format json"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the output contains "2.0.0"
    When I GET "/artifactory/plugins-clients/cursor-marketplace.json" as admin
    Then the response status is 200
    And the JSON field "plugins.0.version" equals "2.0.0"

  Scenario: Claude marketplace and ZIP enforce credentials and token expiry
    When I PUT "/artifactory/api/repositories/plugins-claude" as admin with body:
      """
      {"rclass":"local","packageType":"agentplugins"}
      """
    Then the response status is 200
    Given a file "claude/.claude-plugin/plugin.json" with content:
      """
      {"name":"hello-claude","version":"1.0.0","description":"Claude example"}
      """
    When I run jf "agent plugins publish claude --repo plugins-claude --version 1.0.0 --signing-key {dir}/keys/evidence.key --key-alias package-signer"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/evidence/api/v1/subject/plugins-claude/hello-claude/1.0.0/hello-claude-1.0.0.zip" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    And the JSON field "evidence.0.verified" equals "true"
    And the JSON field "evidence.0.predicate_type" equals "https://jfrog.com/evidence/publish-attestation/v1"
    When I GET "/artifactory/plugins-claude/claude-marketplace.json" as admin
    Then the response status is 200
    And the JSON field "plugins.0.source.source" equals "url"
    When I GET "/artifactory/plugins-claude/hello-claude/1.0.0/hello-claude-1.0.0.zip" as admin
    Then the response status is 200
    When I PUT "/artifactory/api/security/users/plugin-denied" as admin with body:
      """
      {"name":"plugin-denied","email":"denied@example.invalid","password":"Denied-pass-123"}
      """
    Then the response status is 201
    When I PATCH "/access/api/v2/groups/readers/members" as admin with JSON:
      """
      {"remove":["plugin-denied"]}
      """
    When I GET "/artifactory/plugins-claude/claude-marketplace.json" as "plugin-denied" with password "Denied-pass-123"
    Then the response status is 403
    When I GET "/artifactory/plugins-claude/hello-claude/1.0.0/hello-claude-1.0.0.zip" as "plugin-denied" with password "Denied-pass-123"
    Then the response status is 403
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":2}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "plugin-token"
    When I GET "/artifactory/plugins-claude/claude-marketplace.json" with the kept token "plugin-token"
    Then the response status is 200
    Given the access token kept as "plugin-token" has expired
    When I GET "/artifactory/plugins-claude/claude-marketplace.json" with the kept token "plugin-token"
    Then the response status is 401
    When I GET "/artifactory/plugins-claude/hello-claude/1.0.0/hello-claude-1.0.0.zip" with the kept token "plugin-token"
    Then the response status is 401

  Scenario: path identity remains authoritative when an uploaded archive disagrees
    When I PUT "/artifactory/api/repositories/plugins-mismatch" as admin with body:
      """
      {"rclass":"local","packageType":"agentplugins"}
      """
    Then the response status is 200
    Given a file "mismatch/.cursor-plugin/plugin.json" with content:
      """
      {"name":"manifest-lie","version":"99.0.0","description":"Path wins"}
      """
    And a zip file "mismatch.zip" of the files under "mismatch"
    When I deploy the file "mismatch.zip" to "/artifactory/plugins-mismatch/hello-plugin/1.0.0/hello-plugin-1.0.0.zip" as admin
    Then the response status is 201
    When I GET "/artifactory/plugins-mismatch/cursor-marketplace.json" as admin
    Then the response status is 200
    And the JSON field "plugins.0.name" equals "hello-plugin"
    And the JSON field "plugins.0.version" equals "1.0.0"
    Given a file "predicate.json" with content:
      """
      {"approved": true}
      """
    When I run jf "evd create --predicate {dir}/predicate.json --predicate-type https://example.test/approval/v1 --subject-repo-path plugins-mismatch/hello-plugin/1.0.0/hello-plugin-1.0.0.zip --key {dir}/keys/evidence.key --key-alias package-signer"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/evidence/api/v1/subject/plugins-mismatch/hello-plugin/1.0.0/hello-plugin-1.0.0.zip" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    And the JSON field "evidence.0.verified" equals "true"
    And the JSON field "evidence.0.predicate_type" equals "https://example.test/approval/v1"
    When I run jf "agent plugins install hello-plugin --harness cursor --repo plugins-mismatch --version 1.0.0"
    Then the command succeeds
    And the server answered no request with 500 since the last command

  Scenario: publish an Agent Plugins Standard plugin and install it for VS Code and Cursor
    Self-managed 7.173.8 indexes a root plugin.json of the Agent Plugins
    Standard 1.0.0 into vscode-marketplace.json, cursor-marketplace.json and
    marketplace.json, and the pinned CLI installs it for VS Code and Cursor.
    The installs pass --version, which agent_plugins_marketplace.feature
    leaves out. VS Code cannot run headless, and neither it nor Cursor
    reads a ZIP source from an HTTP marketplace, so the scenario checks what
    VS Code reads instead: the root plugin.json, with its agent-plugins.org
    $schema, in the folder it discovers plugins from.
    When I PUT "/artifactory/api/repositories/plugins-standard" as admin with body:
      """
      {"rclass":"local","packageType":"agentplugins"}
      """
    Then the response status is 200
    Given a file "standard/plugin.json" with content:
      """
      {"$schema":"https://agent-plugins.org/schemas/1.0.0/plugin.schema.json","name":"hello-standard","version":"1.0.0","description":"Standard example"}
      """
    And a file "standard/skills/greet/SKILL.md" with content:
      """
      ---
      name: greet
      description: Greets the user.
      ---
      Say hello.
      """
    When I run jf "agent plugins publish standard --repo plugins-standard --version 1.0.0 --signing-key {dir}/keys/evidence.key --key-alias package-signer"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/evidence/api/v1/subject/plugins-standard/hello-standard/1.0.0/hello-standard-1.0.0.zip" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    And the JSON field "evidence.0.verified" equals "true"
    And the JSON field "evidence.0.predicate_type" equals "https://jfrog.com/evidence/publish-attestation/v1"
    When I GET "/artifactory/api/agentplugins/plugins-standard/vscode-marketplace.json" as admin
    Then the response status is 200
    And the JSON field "plugins.0.name" equals "hello-standard"
    And the JSON field "plugins.0.version" equals "1.0.0"
    And the JSON field "plugins.0.description" equals "Standard example"
    And the JSON field "plugins.0.source.source" equals "zip"
    And the JSON field "plugins.0.source.url" equals "hello-standard/1.0.0/hello-standard-1.0.0.zip"
    When I GET "/artifactory/plugins-standard/cursor-marketplace.json" as admin
    Then the response status is 200
    And the JSON field "plugins.0.name" equals "hello-standard"
    And the JSON field "plugins.0.source.source" equals "zip"
    When I GET "/artifactory/plugins-standard/claude-marketplace.json" as admin
    Then the response status is 200
    And the response body does not contain "hello-standard"
    When I GET "/artifactory/api/storage/plugins-standard/hello-standard/1.0.0/hello-standard-1.0.0.zip?properties=agentplugins.type" as admin
    Then the response status is 200
    And the response body contains "generic"
    And the response body contains "vscode"
    And the response body contains "cursor"
    When I run jf "agent plugins install hello-standard --harness vscode --repo plugins-standard --version 1.0.0"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the file "home/.copilot/installed-plugins/plugins-standard/hello-standard/plugin.json" contains "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json"
    And the file "home/.copilot/installed-plugins/plugins-standard/hello-standard/skills/greet/SKILL.md" exists
    When I run jf "agent plugins install hello-standard --harness cursor --repo plugins-standard --version 1.0.0"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the file "home/.cursor/plugins/local/hello-standard/plugin.json" contains "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json"

  Scenario: a plugin without evidence is refused
    When I PUT "/artifactory/api/repositories/plugins-unsigned" as admin with body:
      """
      {"rclass":"local","packageType":"agentplugins"}
      """
    Then the response status is 200
    Given a file "unsigned/.cursor-plugin/plugin.json" with content:
      """
      {"name":"unsigned-plugin","version":"1.0.0","description":"Published without a signing key"}
      """
    When I run jf "agent plugins publish unsigned --repo plugins-unsigned --version 1.0.0"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/evidence/api/v1/subject/plugins-unsigned/unsigned-plugin/1.0.0/unsigned-plugin-1.0.0.zip" as admin
    Then the response status is 200
    And the JSON field "evidence" has 0 entries
    When I run jf "agent plugins install unsigned-plugin --harness cursor --repo plugins-unsigned --version 1.0.0"
    Then the command fails
    And the server answered no request with 500 since the last command
    And the output contains "evidence verification failed for plugin 'unsigned-plugin': no evidence found for the given subject"
    And the file "home/.cursor/plugins/local/unsigned-plugin" does not exist
