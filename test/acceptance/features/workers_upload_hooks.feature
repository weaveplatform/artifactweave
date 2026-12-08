@jf @workers @storage
Feature: Workers hooks on uploads
  A BEFORE_UPLOAD worker decides whether an upload goes ahead, and where
  it is stored (#2258). jf worker deploy saves it with the manifest's
  filterCriteria; an upload its filter selects runs it before any content
  is streamed. UPLOAD_STOP refuses the upload with 403 and the worker's
  message, which jf rt u reports as a failed upload, and stores nothing;
  a modifiedRepoPath stores the file at the path the worker names instead
  of the one requested.

  Background:
    Given the JFrog CLI is available

  Scenario Outline: a BEFORE_UPLOAD worker refuses and moves uploads on <backend>
    Given the registry is running on "<backend>" with the workers history
    When I PUT "/artifactory/api/repositories/upload-hooked" as admin with body:
      """
      {"rclass":"local","packageType":"generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/upload-moved" as admin with body:
      """
      {"rclass":"local","packageType":"generic"}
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
    Given an empty directory "upguard"
    When I run jf "worker init BEFORE_UPLOAD upguard --server-id workers" in "upguard"
    Then the command succeeds
    Given a file "upguard/worker.ts" with content:
      """
      export default async (context: PlatformContext, data: BeforeUploadRequest) => {
        const p = data.metadata.repoPath.path;
        if (p.endsWith(".secret")) {
          return { status: "UPLOAD_STOP", message: "secrets never land" };
        }
        if (p.endsWith(".move")) {
          return { status: "UPLOAD_PROCEED", message: "", modifiedRepoPath: { key: "upload-moved", path: "moved/" + p, id: "" } };
        }
        return { status: "UPLOAD_PROCEED", message: "" };
      };
      """
    And a file "upguard/manifest.json" with content:
      """
      {"name": "upguard", "description": "", "secrets": {}, "properties": {}, "sourceCodePath": "./worker.ts",
       "action": "BEFORE_UPLOAD", "enabled": true, "debug": false, "projectKey": "", "application": "artifactory",
       "filterCriteria": {"artifactFilterCriteria": {"repoKeys": ["upload-hooked"]}}}
      """
    When I run jf "worker deploy --server-id workers" in "upguard"
    Then the command succeeds
    And the server answered 201 to POST "/worker/api/v2/workers" since the last command
    Given a file "a.secret" with content:
      """
      classified
      """
    And a file "b.move" with content:
      """
      relocated
      """
    And a file "c.txt" with content:
      """
      public
      """
    When I run jf "rt u {dir}/a.secret upload-hooked/ --flat --server-id workers"
    Then the command fails
    And the server answered 403 to PUT "/artifactory/upload-hooked/a.secret" since the last command
    When I GET "/artifactory/api/storage/upload-hooked/a.secret" as admin
    Then the response status is 404
    When I run jf "rt u {dir}/b.move upload-hooked/ --flat --server-id workers"
    Then the command succeeds
    When I GET "/artifactory/api/storage/upload-hooked/b.move" as admin
    Then the response status is 404
    When I GET "/artifactory/upload-moved/moved/b.move" as admin
    Then the response status is 200
    And the response body contains "relocated"
    When I run jf "rt u {dir}/c.txt upload-hooked/ --flat --server-id workers"
    Then the command succeeds
    When I GET "/artifactory/upload-hooked/c.txt" as admin
    Then the response status is 200
    When I PUT "/artifactory/upload-hooked/d.secret" as admin with body:
      """
      direct
      """
    Then the response status is 403
    And the response body contains "secrets never land"

    Examples:
      | backend  |
      | sqlite   |
      | postgres |
