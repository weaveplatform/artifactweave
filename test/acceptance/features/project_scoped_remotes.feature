@projects @project_scoped_remotes @client_images
Feature: Project-scoped remote repositories read a repository another project shares
  Project alpha shares a repository with project beta in a proxied mode, and
  beta's project-scoped remote repository reads it through this server,
  in process, as its caller (#487, owner decisions 1 to 12). The remote has
  no URL or credentials of its own, the native clients see only the
  remote's own URLs, and an unshare refuses even what the remote has
  cached. JFrog publishes the fields and the two discovery routes; the
  runtime edges no source settles are artifactweave's answers [I].

  @jf
  Scenario Outline: discovery, a warm-cache revocation and a virtual over a project-scoped generic remote on <db>
    Given the registry is running on "<db>"
    And the JFrog CLI is available
    When I POST "/access/api/v1/projects" as admin with body:
      """
      {"project_key":"alpha","display_name":"Alpha"}
      """
    Then the response status is 201
    When I POST "/access/api/v1/projects" as admin with body:
      """
      {"project_key":"beta","display_name":"Beta"}
      """
    Then the response status is 201
    When I PUT "/artifactory/api/repositories/alpha-generic" as admin with body:
      """
      {"rclass":"local","packageType":"generic","projectKey":"alpha"}
      """
    Then the response status is 200
    When I PUT "/artifactory/alpha-generic/tools/tool.txt" as admin with body:
      """
      shared tool
      """
    Then the response status is 201
    When I PUT "/access/api/v1/projects/_/share/repositories/alpha-generic/beta?mode=READ_ONLY_PROXIED" as admin
    Then the response status is 204
    When I GET "/artifactory/api/admin/projects/beta/connectableRepos?targetPackageType=generic" as admin
    Then the response status is 200
    And the JSON field "repos.0.repoKey" equals "alpha-generic"
    When I PUT "/artifactory/api/repositories/beta-generic" as admin with body:
      """
      {"rclass":"remote","packageType":"generic","projectKey":"beta","projectScopedReadUpstream":true,"upstreamRepoKey":"alpha-generic"}
      """
    Then the response status is 200
    When I GET "/artifactory/api/repositories/beta-generic" as admin
    Then the response status is 200
    And the JSON field "url" equals ""
    And the JSON field "upstreamProjectKey" equals "alpha"
    And the JSON field "upstreamRepoKey" equals "alpha-generic"
    When I GET "/artifactory/api/admin/repositories/alpha-generic/projectScopedConsumers" as admin
    Then the response status is 200
    And the JSON field "consumers.0.repoKey" equals "beta-generic"
    And the JSON field "consumers.0.projectName" equals "Beta"
    When I PUT "/artifactory/api/repositories/beta-virtual" as admin with body:
      """
      {"rclass":"virtual","packageType":"generic","projectKey":"beta","repositories":["beta-generic"]}
      """
    Then the response status is 200
    When I run curl "-fsS -u admin:{password} {url}/beta-virtual/tools/tool.txt"
    Then the command succeeds
    And the output contains "shared tool"
    When I run jf "rt dl beta-generic/tools/tool.txt {dir}/downloaded/ --flat --url {url} --user admin --password {password}"
    Then the command succeeds
    And the file "downloaded/tool.txt" contains "shared tool"
    # A read-only share serves only what the shared repository holds.
    When I GET "/artifactory/beta-generic/tools/absent.txt" as admin
    Then the response status is 404
    # Unshared, the remote refuses even what it has cached.
    When I DELETE "/access/api/v1/projects/_/share/repositories/alpha-generic/beta" as admin
    Then the response status is 204
    When I GET "/artifactory/beta-generic/tools/tool.txt" as admin
    Then the response status is 403
    When I GET "/artifactory/beta-virtual/tools/tool.txt" as admin
    Then the response status is not 200

    Examples:
      | db       |
      | sqlite   |
      | postgres |

  @npm
  Scenario Outline: <npm> installs a package another project shares through a project-scoped npm remote
    Given the registry is running
    And the <npm> client can reach the registry
    When I POST "/access/api/v1/projects" as admin with body:
      """
      {"project_key":"alpha","display_name":"Alpha"}
      """
    Then the response status is 201
    When I POST "/access/api/v1/projects" as admin with body:
      """
      {"project_key":"beta","display_name":"Beta"}
      """
    Then the response status is 201
    When I PUT "/artifactory/api/repositories/alpha-npm" as admin with body:
      """
      {"rclass":"local","packageType":"npm","projectKey":"alpha"}
      """
    Then the response status is 200
    Given an npm package "acme-shared" at "1.0.0" with its tarball at "/artifactory/api/npm/alpha-npm/acme-shared/-/acme-shared-1.0.0.tgz", under "npm"
    When I deploy the file "npm/acme-shared-1.0.0.tgz" to "/artifactory/alpha-npm/acme-shared/-/acme-shared-1.0.0.tgz" as admin
    Then the response status is 201
    When I PUT "/access/api/v1/projects/_/share/repositories/alpha-npm/beta?mode=READ_ONLY_PROXIED" as admin
    Then the response status is 204
    When I PUT "/artifactory/api/repositories/beta-npm" as admin with body:
      """
      {"rclass":"remote","packageType":"npm","projectKey":"beta","projectScopedReadUpstream":true,"upstreamRepoKey":"alpha-npm"}
      """
    Then the response status is 200
    Given a file ".npmrc" with expanded content:
      """
      registry={url}/api/npm/beta-npm/
      //{host}/artifactory/api/npm/beta-npm/:_auth={basicauth}
      """
    And a file "package.json" with content:
      """
      {"name":"shared-consumer","version":"1.0.0","dependencies":{"acme-shared":"1.0.0"}}
      """
    When I run npm "install --ignore-scripts --cache .npm-cold"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the file "node_modules/acme-shared/package.json" contains "1.0.0"
    And the lockfile pins "acme-shared" to the tarball at "/artifactory/api/npm/beta-npm/acme-shared/-/acme-shared-1.0.0.tgz"
    When I DELETE "/access/api/v1/projects/_/share/repositories/alpha-npm/beta" as admin
    Then the response status is 204
    When I run npm "ci --ignore-scripts --cache .npm-after-unshare"
    Then the command fails

    Examples:
      | npm    |
      | npm    |
      | npm 12 |

  @maven
  Scenario Outline: <maven> builds against artifacts another project shares through a project-scoped Maven remote
    Given the registry is running
    And the <maven> client can reach the registry
    When I POST "/access/api/v1/projects" as admin with body:
      """
      {"project_key":"alpha","display_name":"Alpha"}
      """
    Then the response status is 201
    When I POST "/access/api/v1/projects" as admin with body:
      """
      {"project_key":"beta","display_name":"Beta"}
      """
    Then the response status is 201
    When I PUT "/artifactory/api/repositories/alpha-maven" as admin with body:
      """
      {"rclass":"local","packageType":"maven","projectKey":"alpha"}
      """
    Then the response status is 200
    Given the Maven project "lib" in "lib"
    And the Maven project "snap" in "snap"
    And the Maven project "app" in "app"
    And a file "settings.xml" with expanded content:
      """
      <settings>
        <servers>
          <server>
            <id>aw</id>
            <username>admin</username>
            <password>{password}</password>
          </server>
        </servers>
      </settings>
      """
    When I run mvn "-f lib/pom.xml -s settings.xml -Dmaven.repo.local={m2} package deploy:deploy -DaltDeploymentRepository=aw::{url}/alpha-maven"
    Then the command succeeds
    When I run mvn "-f snap/pom.xml -s settings.xml -Dmaven.repo.local={m2} package deploy:deploy -DaltDeploymentRepository=aw::{url}/alpha-maven"
    Then the command succeeds
    When I PUT "/access/api/v1/projects/_/share/repositories/alpha-maven/beta?mode=READ_WRITE_PROXIED" as admin
    Then the response status is 204
    When I PUT "/artifactory/api/repositories/beta-maven" as admin with body:
      """
      {"rclass":"remote","packageType":"maven","projectKey":"beta","projectScopedReadUpstream":true,"upstreamRepoKey":"alpha-maven"}
      """
    Then the response status is 200
    When I run mvn "-f app/pom.xml -s settings.xml -C -Dmaven.repo.local=/work/fresh -Dmaven.repo.local.tail={m2} -Daw.url={url}/beta-maven package"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the file "fresh/org/acme/smoke/lib/1.0.0/lib-1.0.0.jar" exists

    Examples:
      | maven     |
      | Maven     |
      | Maven 3.9 |
