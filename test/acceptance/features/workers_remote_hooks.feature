@jf @workers @generic_remote
Feature: Workers hooks on remote downloads
  A BEFORE_REMOTE_DOWNLOAD worker runs right before a remote repository
  fetches content from its upstream (#2265). jf worker deploy saves it with
  the manifest's filterCriteria; a cache miss the filter selects runs it
  after the HEAD preflight and before the GET. STOP refuses the read with
  409 and the worker's message, sending no GET and caching nothing;
  PROCEED fetches as before. A read the cache answers runs no worker.

  Background:
    Given the JFrog CLI is available

  Scenario Outline: a BEFORE_REMOTE_DOWNLOAD worker blocks a remote fetch on <backend>
    Given the registry will run with "ARTIFACTWEAVE_LOG_LEVEL" set to "debug"
    And the registry is running on "<backend>"
    And a generic upstream serves "/blocked.tgz" with content "blocked bytes"
    And a generic upstream serves "/allowed.tgz" with content "allowed bytes"
    When I PUT "/artifactory/api/repositories/hooked-remote" as admin with body:
      """
      {"rclass":"remote","packageType":"generic","url":"{upstream}"}
      """
    Then the response status is 200
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "admin-token"
    When I run jf "c add workers --url {platform}/ --access-token {admin-token} --interactive=false"
    Then the command succeeds
    Given an empty directory "guard"
    When I run jf "worker init BEFORE_REMOTE_DOWNLOAD guard --server-id workers" in "guard"
    Then the command succeeds
    Given a file "guard/worker.ts" with content:
      """
      export default async (context: PlatformContext, data: any) => {
        if (data.metadata.repoPath.path === "blocked.tgz") {
          console.info("remote download proof: STOP");
          return { status: "STOP", message: "blocked upstream", headers: {} };
        }
        console.info("remote download proof: PROCEED");
        return { status: "PROCEED", message: "", headers: {} };
      };
      """
    And a file "guard/manifest.json" with content:
      """
      {"name": "guard", "description": "", "secrets": {}, "properties": {}, "sourceCodePath": "./worker.ts",
       "action": "BEFORE_REMOTE_DOWNLOAD", "enabled": true, "debug": true, "projectKey": "", "application": "artifactory",
       "filterCriteria": {"artifactFilterCriteria": {"repoKeys": ["hooked-remote"]}}}
      """
    When I run jf "worker deploy --server-id workers" in "guard"
    Then the command succeeds
    And the server answered 201 to POST "/worker/api/v2/workers" since the last command
    When I run jf "rt direct-download hooked-remote/blocked.tgz out/ --flat --server-id workers" for the blocked remote download
    Then the blocked remote download command fails
    And the server answered 409 to GET "/artifactory/hooked-remote/blocked.tgz" since the last command
    # jf asks for the file's details with a HEAD first, which the remote
    # answers with its own HEAD upstream and no download worker; the GET
    # sends a HEAD preflight, then the worker refuses before any GET.
    And the generic upstream received 2 HEAD requests for "/blocked.tgz"
    And the generic upstream received 0 GET requests for "/blocked.tgz"
    When I run jf "rt direct-download hooked-remote/allowed.tgz out/ --flat --fail-no-op --server-id workers"
    Then the command succeeds
    And the server answered 200 to GET "/artifactory/hooked-remote/allowed.tgz" since the last command
    And the generic upstream received 1 GET requests for "/allowed.tgz"
    When I GET "/artifactory/hooked-remote/allowed.tgz" as admin
    Then the response status is 200
    And the generic upstream received 1 GET requests for "/allowed.tgz"
    When I GET "/artifactory/hooked-remote/blocked.tgz" as admin
    Then the response status is 409
    And the response body contains "blocked upstream"

    Examples:
      | backend  |
      | sqlite   |
      | postgres |
