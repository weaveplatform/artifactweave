@descriptor
Feature: Configuration descriptor
  Artifactory's YAML descriptor applied as a patch (decision 0009), as
  configuration-as-code pipelines and the artifactory_* configuration
  resources send it.

  Background:
    Given the registry is running

  Scenario: An admin creates, reapplies and deletes repositories through the descriptor
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      localRepositories:
        desc-local:
          type: generic
          description: from the descriptor
      virtualRepositories:
        desc-virtual:
          type: generic
          repositories:
            - desc-local
      """
    Then the response status is 200
    And the response body is "4 changes to config merged successfully"
    When I GET "/artifactory/api/repositories/desc-local" as admin
    Then the response status is 200
    And the JSON field "description" equals "from the descriptor"
    When I GET "/artifactory/api/repositories/desc-virtual" as admin
    Then the response status is 200
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      localRepositories:
        desc-local:
          type: generic
          description: from the descriptor
      """
    Then the response status is 200
    And the response body is "2 changes to config merged successfully"
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      localRepositories:
        desc-local: null
      """
    Then the response status is 200
    And the response body is "1 changes to config merged successfully"
    When I GET "/artifactory/api/repositories/desc-local" as admin
    Then the response status is 404

  Scenario: Repository entries take the spellings of JFrog's YAML samples
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      localRepositories:
        spelt-local:
          type: generic
          description: spelt
          downloadRedirect:
            enabled: true
      remoteRepositories:
        spelt-remote:
          type: generic
          url: https://example.test/generic
          remoteRepoLayout: simple-default
      """
    Then the response status is 200
    And the response body is "6 changes to config merged successfully"
    When I GET "/artifactory/api/repositories/spelt-local" as admin
    Then the JSON field "downloadRedirect" equals "true"
    When I GET "/artifactory/api/repositories/spelt-remote" as admin
    Then the JSON field "remoteRepoLayoutRef" equals "simple-default"
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      localRepositories:
        spelt-local:
          description: null
      """
    Then the response status is 200
    When I GET "/artifactory/api/repositories/spelt-local" as admin
    Then the JSON field "description" equals ""
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      localRepositories:
        spelt-local:
          blackedOut: null
      """
    Then the response status is 400
    And the JSON field "errors.0.message" exists

  Scenario: A section that is not applied is refused and changes nothing
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      localRepositories:
        refused-local:
          type: generic
      sumoLogicConfig:
        enabled: true
      """
    Then the response status is 400
    And the response body contains "sections not supported: sumoLogicConfig"
    When I GET "/artifactory/api/repositories/refused-local" as admin
    Then the response status is 404

  # Enabling HTTP SSO needs http_sso.trusted_proxies, which this registry
  # has none of; http-sso.feature enables it with one.
  Scenario: HTTP SSO settings from the descriptor read back through Access
    When I GET "/access/api/v1/httpsso" as admin
    Then the response status is 200
    And the JSON field "remote_user_request_variable" equals "REMOTE_USER"
    And the JSON field "auto_create_user" equals "true"
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      security:
        httpSsoSettings:
          httpSsoProxied: true
      """
    Then the response status is 400
    And the response body contains "httpSsoProxied: HTTP SSO needs http_sso.trusted_proxies"
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      security:
        httpSsoSettings:
          remoteUserRequestVariable: X-Remote-User
          noAutoUserCreation: true
      """
    Then the response status is 200
    And the response body is "2 changes to config merged successfully"
    When I GET "/access/api/v1/httpsso" as admin
    Then the response status is 200
    And the JSON field "http_sso_proxied" equals "false"
    And the JSON field "remote_user_request_variable" equals "X-Remote-User"
    And the JSON field "auto_create_user" equals "false"
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      localRepositories:
        sso-refused-local:
          type: generic
      security:
        httpSsoSettings:
          remoteUserRequestVariable: Authorization
      """
    Then the response status is 400
    And the response body contains "remoteUserRequestVariable"
    When I GET "/artifactory/api/repositories/sso-refused-local" as admin
    Then the response status is 404
    When I GET "/access/api/v1/httpsso" as admin
    Then the JSON field "remote_user_request_variable" equals "X-Remote-User"

  Scenario: An admin configures and clears mail credentials through the descriptor
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      mailServer:
        enabled: false
        host: smtp.invalid
        port: 2525
        password: mail-private-fixture
      """
    Then the response status is 200
    And the response body is "4 changes to config merged successfully"
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      mailServer:
        enabled: false
        host: smtp.invalid
        port: 2525
        password: mail-private-fixture
      """
    Then the response status is 200
    And the response body is "4 changes to config merged successfully"
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      mailServer:
        password: null
      """
    Then the response status is 200
    And the response body is "1 changes to config merged successfully"
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      mailServer:
        port: "2525"
      """
    Then the response status is 400
    And the response body contains "mailServer.port"

  Scenario Outline: A malformed <kind> boolean refuses the whole mixed descriptor
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      localRepositories:
        typed-kept: {type: generic, description: before}
      """
    Then the response status is 200
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      localRepositories:
        typed-kept: {description: after}
        typed-created: {type: generic}
      <section>:
        broken: <entry>
      """
    Then the response status is 400
    And the response body contains "<field> must be a boolean"
    When I GET "/artifactory/api/repositories/typed-kept" as admin
    Then the response status is 200
    And the JSON field "description" equals "before"
    When I GET "/artifactory/api/repositories/typed-created" as admin
    Then the response status is 404

    Examples:
      | kind             | section      | entry                                                                                   | field           |
      | proxy            | proxies      | {host: proxy.invalid, port: 3128, platformDefault: {unexpected: true}}                  | platformDefault |
      | predefined value | propertySets | {properties: {release: {predefinedValues: {ready: {defaultValue: {unexpected: true}}}}}} | defaultValue    |
      | multiple choice  | propertySets | {properties: {release: {multipleChoice: {unexpected: true}}}}                           | multipleChoice  |

  Scenario: An empty descriptor is refused rather than deleting every repository
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      # nothing
      """
    Then the response status is 400
    And the JSON field "errors.0.message" exists

  # The bodies are what the artifactory_repository_layout resource (provider
  # 12.11.14) marshals with yaml.v3 on create and update, and its delete body
  # verbatim. The resource's read and its delete's lookup go through the XML
  # descriptor GET.
  Scenario: The Terraform repository layout resource creates, updates and deletes a layout
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      repoLayouts:
          tf-layout:
              name: tf-layout
              artifactPathPattern: '[orgPath]/[module]/[baseRev](-[folderItegRev])/[module]-[baseRev](-[fileItegRev])(-[classifier]).[ext]'
              descriptorPathPattern: ""
              distinctiveDescriptorPathPattern: false
              fileIntegrationRevisionRegExp: SNAPSHOT|(?:(?:[0-9]{8}.[0-9]{6})-(?:[0-9]+))
              folderIntegrationRevisionRegExp: SNAPSHOT
      """
    Then the response status is 200
    And the response body contains "changes to config merged successfully"
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      repoLayouts:
          tf-layout:
              name: tf-layout
              artifactPathPattern: '[orgPath]/[module]/[baseRev](-[folderItegRev])/[module]-[baseRev](-[fileItegRev])(-[classifier]).[ext]'
              descriptorPathPattern: '[orgPath]/[module]/[baseRev](-[folderItegRev])/[module]-[baseRev](-[fileItegRev])(-[classifier]).pom'
              distinctiveDescriptorPathPattern: true
              fileIntegrationRevisionRegExp: Foo|(?:(?:[0-9]{8}.[0-9]{6})-(?:[0-9]+))
              folderIntegrationRevisionRegExp: Foo
      """
    Then the response status is 200
    And the response body contains "changes to config merged successfully"
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """

      repoLayouts:
        tf-layout: ~
      """
    Then the response status is 200
    And the response body contains "changes to config merged successfully"

  Scenario: A layout entry naming another layout is refused
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      repoLayouts:
        tf-layout:
          name: other-layout
          artifactPathPattern: "[org]/[module]/[baseRev]/[module]-[baseRev].[ext]"
      """
    Then the response status is 400
    And the response body contains "repoLayouts.tf-layout: name other-layout does not match the entry key"

  Scenario: A key reused across xs:ID sections is refused and writes nothing
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      proxies:
        id-shared:
          host: proxy.example.invalid
          port: 8080
      """
    Then the response status is 200
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      localRepositories:
        id-new-local: {type: generic}
      backups:
        id-shared:
          cronExp: "0 0 2 ? * MON-FRI"
      """
    Then the response status is 400
    And the response body contains "backups.id-shared: the ID 'id-shared' is already used by proxies.id-shared"
    When I GET "/artifactory/api/repositories/id-new-local" as admin
    Then the response status is 404
    When I PUT "/artifactory/api/repositories/id-rest-local" as admin with body:
      """
      {"rclass":"local","packageType":"generic"}
      """
    Then the response status is 200
    # 7.161.26 keeps repositories and LDAP connections outside its descriptor,
    # so a repository and a descriptor section may share a key, in either order.
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      repoLayouts:
        id-rest-local:
          artifactPathPattern: "[org]/[module]/[baseRev]/[module]-[baseRev].[ext]"
      localRepositories:
        id-shared: {type: generic}
      """
    Then the response status is 200
    When I GET "/artifactory/api/repositories/id-shared" as admin
    Then the response status is 200
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      proxies:
        id-shared: null
      backups:
        id-shared:
          cronExp: "0 0 2 ? * MON-FRI"
      """
    Then the response status is 200
    When I GET "/artifactory/api/system/configuration" as admin
    Then the XML field "backups/backup[key=id-shared]/cronExp" equals "0 0 2 ? * MON-FRI"
    And the XML field "repoLayouts/repoLayout[name=id-rest-local]/name" equals "id-rest-local"
    And the response body does not contain "<key>id-shared</key><host>"
    And the response body contains "<localRepositories></localRepositories>"

  Scenario: SAML settings applied through the descriptor read back through Access
    Given a file "saml-descriptor.yaml" with content:
      """
      security:
        samlSettings:
          loginUrl: https://idp.example/sso
          logoutUrl: https://idp.example/slo
          serviceProviderName: https://sp.example/entity
          nameIdAttribute: uid
          certificate: |
            -----BEGIN CERTIFICATE-----
            MIIBGjCBwaADAgECAgEBMAoGCCqGSM49BAMCMBYxFDASBgNVBAMTC2lkcC5leGFt
            cGxlMCAXDTI2MDEwMTAwMDAwMFoYDzIxMjYwMTAxMDAwMDAwWjAWMRQwEgYDVQQD
            EwtpZHAuZXhhbXBsZTBZMBMGByqGSM49AgEGCCqGSM49AwEHA0IABFz8+wbCMKgZ
            GGEz/AOulXQKQANZQnzbWxpJ2d1dzbINpiZe9F8Mtu00atRNPcnobjsT50cmAWhK
            TLqUkoLm19IwCgYIKoZIzj0EAwIDSAAwRQIhAKvtuib0Ph99ryzx2cnzqvwmSbwD
            J0TXOPhiZ/XLR2MfAiA2/CnWt5bKHxX0TOnLR3JlpOkswoGcpL5lY1wo5bQW3g==
            -----END CERTIFICATE-----
      """
    When I PATCH descriptor file "saml-descriptor.yaml" as admin
    Then the response status is 200
    When I GET "/access/api/v1/saml/Default" as admin
    Then the response status is 200
    And the JSON field "name" equals "Default"
    And the JSON field "login_url" equals "https://idp.example/sso"
    And the JSON field "name_id_attribute" equals "uid"
    And the JSON field "verify_audience_restriction" equals "true"
    When I GET "/artifactory/api/system/configuration" as admin
    Then the response status is 200
    And the response body does not contain "samlSettings"

  Scenario: Mixed PATCH and config apply share one protected XML read model
    Given a file "mixed-descriptor.yaml" with content:
      """
      localRepositories:
        xml-local:
          type: generic
          description: 'data <>&'
      remoteRepositories:
        xml-remote:
          type: generic
          url: https://upstream.invalid/repository
          password: remote-private-fixture
      virtualRepositories:
        xml-virtual:
          type: generic
          repositories: [xml-local, xml-remote]
      proxies:
        xml-proxy:
          host: proxy.invalid
          port: 3128
          password: proxy-private-fixture
      propertySets:
        xml-set:
          visible: false
          properties:
            release:
              multipleChoice: false
              closedPredefinedValues: true
              predefinedValues:
                - value: 'value <>&'
                  defaultValue: true
      repoLayouts:
        xml-layout:
          name: xml-layout
          artifactPathPattern: '[module]/[baseRev]/[module]-[baseRev].[ext]'
          descriptorPathPattern: ''
          distinctiveDescriptorPathPattern: false
      mailServer:
        enabled: false
        host: smtp.invalid
        password: mail-private-fixture
      security:
        anonAccessEnabled: true
      downloadRedirectConfig:
        fileMinimumSize: 0
      gcConfig:
        cronExp: '0 0 /6 * * ?'
      trashcanConfig:
        enabled: true
        retentionPeriodDays: 7
      """
    When I PATCH descriptor file "mixed-descriptor.yaml" as admin
    Then the response status is 200
    When I GET "/artifactory/api/system/configuration" as admin
    Then the response status is 200
    And the response header "Content-Type" contains "application/xml"
    And the response body contains "<localRepositories></localRepositories><remoteRepositories></remoteRepositories><virtualRepositories></virtualRepositories><federatedRepositories></federatedRepositories><releaseBundlesRepositories></releaseBundlesRepositories>"
    And the XML field "proxies/proxy[key=xml-proxy]/key" equals "xml-proxy"
    And the XML field "propertySets/propertySet[name=xml-set]/properties/property/predefinedValues/predefinedValue/value" equals "value <>&"
    And the XML field "repoLayouts/repoLayout[name=xml-layout]/name" equals "xml-layout"
    And the XML field "mailServer/port" equals "25"
    And the response body does not contain "private-fixture"
    And the response body does not contain "<password>"
    When I apply descriptor file "mixed-descriptor.yaml" to the server store
    Then the output contains "Unchanged:"
    And the output does not contain "Created:"
    And the output does not contain "Updated:"
    When I GET "/artifactory/api/system/configuration" as admin
    Then the response status is 200
    And the response body does not contain "xml-local"
    And the XML field "proxies/proxy[key=xml-proxy]/host" equals "proxy.invalid"
    And the XML field "propertySets/propertySet[name=xml-set]/name" equals "xml-set"
    And the XML field "repoLayouts/repoLayout[name=xml-layout]/name" equals "xml-layout"
    And the XML field "security/hideUnauthorizedResources" equals "false"
    And the response body does not contain "anonAccessEnabled"
    And the XML field "downloadRedirectConfig/fileMinimumSize" equals "0"
    And the XML field "gcConfig/cronExp" equals "0 0 /6 * * ?"
    And the XML field "trashcanConfig/enabled" equals "true"
    And the XML field "trashcanConfig/retentionPeriodDays" equals "7"
    And the response body does not contain "private-fixture"
    When I GET "/artifactory/api/securityconfig" as admin
    Then the response status is 200
    And the JSON field "anonAccessEnabled" equals "true"
    When I GET "/artifactory/api/repositories/xml-local" as admin
    Then the response status is 200
    And the JSON field "description" equals "data <>&"
    When I GET "/artifactory/api/system/configuration"
    Then the response status is 401

  Scenario: Backup definitions apply, reapply, update and delete with matching XML and CLI summaries
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      localRepositories:
        backup-skip-a: {type: generic}
        backup-skip-b: {type: generic}
      backups:
        nightly:
          key: nightly
          cronExp: "0 0 2 ? * MON-FRI"
          enabled: true
          retentionPeriodHours: 336
          excludedRepositories: [backup-skip-a, backup-skip-b]
          createArchive: false
          excludeNewRepositories: true
          sendMailOnError: false
          precalculate: true
          exportMissionControl: false
      """
    Then the response status is 200
    And the response body is "13 changes to config merged successfully"
    When I GET "/artifactory/api/system/configuration" as admin
    Then the XML field "backups/backup[key=nightly]/cronExp" equals "0 0 2 ? * MON-FRI"
    And the XML field "backups/backup[key=nightly]/retentionPeriodHours" equals "336"
    And the XML field "backups/backup[key=nightly]/sendMailOnError" equals "false"
    And the XML field "backups/backup[key=nightly]/precalculate" equals "true"
    And the response body contains "<repositoryRef>backup-skip-b</repositoryRef>"
    And the response body does not contain "excludeBuilds"
    Given a file "backup.yaml" with content:
      """
      backups:
        nightly:
          cronExp: "0 0 2 ? * MON-FRI"
          retentionPeriodHours: 336
      """
    When I apply descriptor file "backup.yaml" to the server store
    Then the output contains "Unchanged: backups.nightly"
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      backups:
        nightly:
          enabled: false
          excludedRepositories: [backup-skip-a]
      """
    Then the response status is 200
    When the registry restarts on the same data
    And I GET "/artifactory/api/system/configuration" as admin
    Then the XML field "backups/backup[key=nightly]/enabled" equals "false"
    And the XML field "backups/backup[key=nightly]/excludedRepositories/repositoryRef" equals "backup-skip-a"
    And the XML field "backups/backup[key=nightly]/retentionPeriodHours" equals "336"
    When I DELETE "/artifactory/api/repositories/backup-skip-a" as admin
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/backup-skip-a" as admin with body:
      """
      {"rclass":"local","packageType":"generic"}
      """
    Then the response status is 200
    When I GET "/artifactory/api/system/configuration" as admin
    Then the response body does not contain "<repositoryRef>backup-skip-a</repositoryRef>"
    And the XML field "backups/backup[key=nightly]/retentionPeriodHours" equals "336"
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      localRepositories:
        backup-skip-c: {type: generic}
      backups:
        nightly:
          cronExp: "not a schedule"
      """
    Then the response status is 400
    And the response body contains "backups.nightly: "
    When I GET "/artifactory/api/repositories/backup-skip-c" as admin
    Then the response status is 404
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      backups:
        nightly:
          excludedRepositories: [missing-repository]
      """
    Then the response status is 400
    And the response body contains "repository missing-repository does not exist"
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      backups:
        nightly: ~
      """
    Then the response status is 200
    And the response body is "1 changes to config merged successfully"
    When I GET "/artifactory/api/system/configuration" as admin
    Then the response body does not contain "nightly"

  Scenario: The system message applies and reapplies through PATCH and config apply without an XML element
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      systemMessageConfig:
        enabled: true
        message: "Maintenance tonight [https://status.invalid, status]"
        title: Notice
        titleColor: 99c27c
      """
    Then the response status is 200
    And the response body is "4 changes to config merged successfully"
    When the registry restarts on the same data
    Given a file "message.yaml" with content:
      """
      systemMessageConfig:
        enabled: true
        title: Notice
      """
    When I apply descriptor file "message.yaml" to the server store
    Then the output contains "Unchanged: systemMessageConfig"
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      systemMessageConfig: ~
      """
    Then the response status is 400
    When I GET "/artifactory/api/system/configuration" as admin
    Then the response status is 200
    And the response body does not contain "systemMessage"
    And the response body does not contain "Maintenance tonight"

  Scenario: Mail settings deliver a test mail and a quota warning, and fail truthfully when disabled, wrong or deleted
    Given an SMTP server receives mail
    When I PATCH the SMTP server's mail settings as admin with password "fixture"
    Then the response status is 200
    When I send a test mail to "operator@example.invalid" from the server store
    Then the SMTP server receives a message to "operator@example.invalid" with subject "[CFG-07] Test" containing "Your Artifactory base URL is: https://registry.invalid/artifactory/"
    When I PUT "/artifactory/api/security/users/mail-quota-owner" as admin with body:
      """
      {"email":"quota-owner@example.invalid","password":"quota-owner-password","admin":false}
      """
    Then the response status is 201
    When I POST "/access/api/v1/projects" as admin with body:
      """
      {"project_key":"mailq","display_name":"Mail quota","storage_quota_bytes":100,"storage_quota_email_notification":true}
      """
    Then the response status is 201
    When I PUT "/access/api/v1/projects/mailq/users/mail-quota-owner" as admin with body:
      """
      {"roles":["Project Admin"]}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/mailq-generic" as admin with body:
      """
      {"rclass":"local","packageType":"generic","projectKey":"mailq"}
      """
    Then the response status is 200
    When the registry restarts on the same data
    And I upload 75 quota bytes to "/artifactory/mailq-generic/item.bin"
    Then the SMTP server receives a message to "quota-owner@example.invalid" with subject "[CFG-07] Project storage quota warning: mailq" containing "Artifactory: https://registry.invalid/artifactory/"
    When I PATCH the SMTP server's mail settings as admin with password "wrong-mail-password"
    Then the response status is 200
    And sending a test mail to "operator@example.invalid" from the server store fails with "mail authentication: mail delivery failed"
    And the output does not contain "wrong-mail-password"
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      mailServer:
        enabled: false
      """
    Then the response status is 200
    And sending a test mail to "operator@example.invalid" from the server store fails with "Mail server configuration must be enabled with a defined host and port."
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      mailServer: ~
      """
    Then the response status is 200
    And the response body is "1 changes to config merged successfully"
    When I GET "/artifactory/api/system/configuration" as admin
    Then the response body does not contain "mailServer"
    And sending a test mail to "operator@example.invalid" from the server store fails with "Mail server configuration must be enabled with a defined host and port."
    And the SMTP server has received 2 messages

  Scenario: Crowd settings from the descriptor read back through Access
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      security:
        crowdSettings:
          enableIntegration: false
          serverUrl: https://crowd.example.com/crowd
          applicationName: artifactweave
          password: crowd-feature-private-fixture
          sessionValidationInterval: 5
          noAutoUserCreation: true
      """
    Then the response status is 200
    When I GET "/access/api/v1/crowd" as admin
    Then the response status is 200
    And the JSON field "server_url" equals "https://crowd.example.com/crowd"
    And the JSON field "application_name" equals "artifactweave"
    And the JSON field "session_validation_interval" equals "5"
    And the JSON field "auto_user_creation" equals "false"
    And the JSON field "enable_integration" equals "false"
    And the response body does not contain "crowd-feature-private-fixture"
    # The XML export carries no crowdSettings: read them through Access.
    When I GET "/artifactory/api/system/configuration" as admin
    Then the response body does not contain "crowdSettings"

  Scenario: OAuth providers applied through the descriptor read back through /api/oauth
    Given a file "oauth-descriptor.yaml" with content:
      """
      security:
        oauthSettings:
          enableIntegration: true
          persistUsers: true
          allowUserToAccessProfile: false
          oauthProvidersSettings:
            corp:
              name: corp
              enabled: true
              providerType: openId
              id: corp-client
              secret: oauth-private-fixture
              apiUrl: https://idp.example.com/api
              authUrl: https://idp.example.com/auth
              tokenUrl: https://idp.example.com/token
            workspace:
              providerType: google
              id: workspace-client
              secret: oauth-private-fixture
              apiUrl: https://idp.example.com/api
              authUrl: https://idp.example.com/auth
              tokenUrl: https://idp.example.com/token
              domain: example.com
          availabletypes: []
          providers: []
      """
    When I PATCH descriptor file "oauth-descriptor.yaml" as admin
    Then the response status is 200
    When I GET "/artifactory/api/oauth" as admin
    Then the response status is 200
    And the JSON field "enabled" equals "true"
    And the JSON field "providers" has 2 entries
    And the JSON field "providers.0.name" equals "corp"
    And the JSON field "providers.0.providerType" equals "openId"
    And the JSON field "providers.1.domain" equals "example.com"
    And the response body does not contain "oauth-private-fixture"
    And the response body does not contain "secret"
    When I GET "/artifactory/api/system/configuration" as admin
    Then the response status is 200
    And the response body does not contain "oauth"
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      security:
        oauthSettings:
          enableIntegration: false
          persistUsers: false
          allowUserToAccessProfile: false
          oauthProvidersSettings: {}
      """
    Then the response status is 200
    When I GET "/artifactory/api/oauth" as admin
    Then the JSON field "enabled" equals "false"
    And the JSON field "providers" has 0 entries
