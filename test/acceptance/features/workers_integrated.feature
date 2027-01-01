@jf @workers @replication @storage
Feature: Every produced worker action in one integrated session
  The two combined exit criteria of the HOOK epic (#2243, QUA-04 #2326):
  each hook ticket proves its own actions, and these sessions prove them
  together on one instance.

  In the first session one instance carries an enabled worker for each of
  the 44 actions QUA-02's matrix (internal/workers/action_producers.json)
  gives a producer, and a decoy of each one a repository filter selects,
  bound to a repository the session never touches. Each worker posts its
  payload to a recorder through axios. A jf session (upload, download,
  copy, move, properties, delete, a repository's create, update and
  delete, a build publish, a token create, a remote download) and the few
  operations jf has no command for (a token revocation, a push replication
  run to a second instance, the hourly token expiry sweep) fire each
  worker exactly once with the members of its action's catalogue sample.
  Include patterns keep each worker on the one item its operation is
  about, since several operations touch more than one: a move deletes its
  source, a copy creates its target, a remote download fills the cache and
  a build publish writes its document. The decoys run zero times.

  In the second session a STOP worker sits on each before-action that
  decides, and on each ALT_* action, which can refuse too. Each operation
  is refused with 409 and the worker's message (a token action with 403),
  or, where decision 0026 says a refusal has another form (a copy's or
  move's report, a push replication's skipped item), in that form. Nothing is written, the event
  stream does not move, no after-action is queued, and a sentinel worker on
  each after-action runs only for the item created after them all.

  Background:
    Given the JFrog CLI is available
    # On a CI runner jf also sets vcs.provider, vcs.org and vcs.branch on
    # what it uploads, each an AFTER_PROPERTY_CREATE the session did not ask
    # for; on a developer's host it sets none, so both runs disable it.
    And the JFrog CLI runs with "JFROG_CLI_CI_VCS_PROPS_DISABLED" set to "true"

  Scenario Outline: one jf session fires every produced action's worker once on <backend>
    Given a worker recorder is running
    And the registry will run with "ARTIFACTWEAVE_WORKERS_HTTP_ALLOW_LIST" set to "{recorder}"
    And the registry will run with "ARTIFACTWEAVE_WORKERS_HISTORY_ENABLED" set to "true"
    And a generic upstream serves "/remote.bin" with content "remote bytes"
    And two fixture-owned replication instances are running on "<backend>"
    And ordinary push replication to the replication peer is configured
    When I PUT "/artifactory/api/repositories/qua-local" as admin with body:
      """
      {"rclass":"local","packageType":"generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/qua-decoy" as admin with body:
      """
      {"rclass":"local","packageType":"generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/qua-remote" as admin with body:
      """
      {"rclass":"remote","packageType":"generic","url":"{upstream}"}
      """
    Then the response status is 200
    When I PUT "/artifactory/qua-local/del/gone.txt" as admin with body:
      """
      to be deleted
      """
    Then the response status is 201
    When I PUT "/artifactory/p11-generic-owner/selected/files/f.txt" as admin with body:
      """
      replicated
      """
    Then the response status is 201
    When I PUT "/artifactory/api/storage/p11-generic-owner/selected/files/f.txt?properties=quality=verified" as admin
    Then the response status is 204
    And the replication peer's "p11-generic-peer" holds "selected/stale.txt" with content "stale"
    # Revocable, so stored: the expiry sweep announces it.
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":43200}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "admin-token"
    When I run jf "c add workers --url {platform}/ --access-token {admin-token} --interactive=false"
    Then the command succeeds
    And the workers after-action consumer has caught up
    # One worker per produced action. BEFORE_TOKEN_EXPIRY is saved last,
    # when the sweep falls due; SCHEDULED_EVENT gets a daily cron for the
    # coming minute.
    When a recording worker is saved for each of these actions:
      | action                       | repository        | include                | check                                                 |
      | BEFORE_UPLOAD                | qua-local         | up/**                  | metadata.repoPath.id=qua-local:up/a.txt               |
      | BEFORE_UPLOAD_REQUEST        | qua-local         | up/**                  | metadata.repoPath.id=qua-local:up/a.txt               |
      | BEFORE_CREATE                | qua-local         | up/**                  | metadata.repoPath.id=qua-local:up/a.txt               |
      | AFTER_CREATE                 | qua-local         | up/**                  | metadata.repoPath.id=qua-local:up/a.txt               |
      | AFTER_SAVE                   | qua-local         | up/**                  | metadata.repoPath.id=qua-local:up/a.txt               |
      | BEFORE_DOWNLOAD_REQUEST      | qua-local         | up/**                  | repoPath.id=qua-local:up/a.txt                        |
      | BEFORE_DOWNLOAD              | qua-local         | up/**                  | metadata.repoPath.id=qua-local:up/a.txt               |
      | AFTER_DOWNLOAD               | qua-local         | up/**                  | metadata.repoPath.id=qua-local:up/a.txt               |
      | AFTER_DOWNLOAD_ERROR         | qua-local         | missing/**             | metadata.repoPath.id=qua-local:missing/none.txt       |
      | BEFORE_COPY                  | qua-local         | up/**                  | targetRepoPath.id=qua-local:copied/a.txt              |
      | AFTER_COPY                   | qua-local         | up/**                  | targetRepoPath.id=qua-local:copied/a.txt              |
      | BEFORE_MOVE                  | qua-local         | copied/**              | targetRepoPath.id=qua-local:moved/a.txt               |
      | AFTER_MOVE                   | qua-local         | copied/**              | targetRepoPath.id=qua-local:moved/a.txt               |
      | BEFORE_PROPERTY_CREATE       | qua-local         | up/**                  | name=qa                                               |
      | AFTER_PROPERTY_CREATE        | qua-local         | up/**                  | name=qa                                               |
      | BEFORE_PROPERTY_DELETE       | qua-local         | up/**                  | name=qa                                               |
      | AFTER_PROPERTY_DELETE        | qua-local         | up/**                  | name=qa                                               |
      | BEFORE_DELETE                | qua-local         | del/**                 | metadata.repoPath.id=qua-local:del/gone.txt           |
      | AFTER_DELETE                 | qua-local         | del/**                 | metadata.repoPath.id=qua-local:del/gone.txt           |
      | BEFORE_REPO_CREATE           | qua-repo          |                        | metadata.repositoryKey=qua-repo                       |
      | AFTER_REPO_CREATE            | qua-repo          |                        | metadata.repositoryKey=qua-repo                       |
      | BEFORE_REPO_UPDATE           | qua-repo          |                        | metadata.repositoryKey=qua-repo                       |
      | AFTER_REPO_UPDATE            | qua-repo          |                        | metadata.repositoryKey=qua-repo                       |
      | BEFORE_REPO_DELETE           | qua-repo          |                        | metadata.repositoryKey=qua-repo                       |
      | AFTER_REPO_DELETE            | qua-repo          |                        | metadata.repositoryKey=qua-repo                       |
      | BEFORE_BUILD_INFO_SAVE       |                   |                        | build.name=qua-build                                  |
      | AFTER_BUILD_INFO_SAVE        |                   |                        | build.name=qua-build                                  |
      | BEFORE_CREATE_TOKEN          |                   |                        | tokenSpec.description=qua-session                     |
      | BEFORE_REVOKE_TOKEN          |                   |                        | token.description=qua-session                         |
      | BEFORE_TOKEN_EXPIRY          |                   |                        | tokens                                                |
      | ALT_REMOTE_PATH              | qua-remote        |                        | repoPath.id=qua-remote:remote.bin                     |
      | BEFORE_REMOTE_INFO           | qua-remote        |                        | metadata.repoPath.id=qua-remote:remote.bin            |
      | BEFORE_REMOTE_INFO_REQUEST   | qua-remote        |                        | metadata.repoPath.id=qua-remote:remote.bin            |
      | BEFORE_REMOTE_DOWNLOAD       | qua-remote        |                        | metadata.repoPath.id=qua-remote:remote.bin            |
      | ALT_ALL_RESPONSES            | qua-remote        |                        | metadata.repoPath.id=qua-remote:remote.bin            |
      | ALT_RESPONSE                 | qua-remote        |                        | metadata.repoPath.id=qua-remote:remote.bin            |
      | ALT_REMOTE_CONTENT           | qua-remote        |                        | repoPath.id=qua-remote:remote.bin                     |
      | AFTER_REMOTE_DOWNLOAD        | qua-remote        |                        | metadata.repoPath.id=qua-remote:remote.bin            |
      | BEFORE_DIRECTORY_REPLICATION | p11-generic-owner | selected/files         | metadata.repoPath.id=p11-generic-owner:selected/files |
      | BEFORE_FILE_REPLICATION      | p11-generic-owner | selected/files/f.txt   | targetInfo.repoKey=p11-generic-peer                   |
      | BEFORE_PROPERTY_REPLICATION  | p11-generic-owner | selected/files/f.txt   | metadata.repoPath.id=p11-generic-owner:selected/files/f.txt |
      | BEFORE_DELETE_REPLICATION    | p11-generic-owner | selected/stale.txt     | metadata.repoPath.id=p11-generic-owner:selected/stale.txt   |
      | GENERIC_EVENT                |                   |                        | release=qua-1                                         |
      | SCHEDULED_EVENT              |                   |                        | triggerID                                             |
    And a decoy worker bound to "qua-decoy" is saved for each of them that a repository selects
    Then the recording workers cover every action the matrix gives a producer
    Given a file "a.txt" with content:
      """
      uploaded
      """
    And a file "repo.json" with content:
      """
      {"key": "qua-repo", "rclass": "local", "packageType": "generic"}
      """
    And a file "repo-update.json" with content:
      """
      {"key": "qua-repo", "rclass": "local", "packageType": "generic", "description": "updated by jf"}
      """
    And a file "release.json" with content:
      """
      {"release": "qua-1"}
      """
    When I run jf "rt u {dir}/a.txt qua-local/up/ --flat --server-id workers"
    Then the command succeeds
    When I run jf "rt dl qua-local/up/a.txt {dir}/out/ --flat --fail-no-op --server-id workers"
    Then the command succeeds
    When I run jf "rt curl -XGET /qua-local/missing/none.txt --server-id workers"
    Then the server answered 404 to GET "/artifactory/qua-local/missing/none.txt" since the last command
    When I run jf "rt cp qua-local/up/a.txt qua-local/copied/ --flat --server-id workers"
    Then the command succeeds
    # AFTER_COPY reads the copy's properties when it runs.
    And within 60 seconds the recording worker of "AFTER_COPY" has run
    When I run jf "rt mv qua-local/copied/a.txt qua-local/moved/ --flat --server-id workers"
    Then the command succeeds
    When I run jf "rt sp qua-local/up/a.txt qa=passed --server-id workers"
    Then the command succeeds
    When I run jf "rt delp qua-local/up/a.txt qa --server-id workers"
    Then the command succeeds
    When I run jf "rt del qua-local/del/gone.txt --quiet --server-id workers"
    Then the command succeeds
    When I run jf "rt repo-create {dir}/repo.json --server-id workers"
    Then the command succeeds
    # AFTER_REPO_CREATE reads the configuration when it runs.
    And within 60 seconds the recording worker of "AFTER_REPO_CREATE" has run
    When I run jf "rt repo-update {dir}/repo-update.json --server-id workers"
    Then the command succeeds
    When I run jf "rt repo-delete qua-repo --quiet --server-id workers"
    Then the command succeeds
    When I run jf "rt bce qua-build 1"
    Then the command succeeds
    When I run jf "rt bp qua-build 1 --server-id workers"
    Then the command succeeds
    When I run jf "access-token-create --description qua-session --expiry 43200 --server-id workers"
    Then the command succeeds
    And I keep the JSON field "token_id" of the output as "session-token-id"
    # jf has no command that revokes a token.
    When I DELETE "/access/api/v1/tokens/{session-token-id}" with the kept token "admin-token"
    Then the response status is 200
    When I run jf "rt curl -XGET /qua-remote/remote.bin --server-id workers"
    Then the server answered 200 to GET "/artifactory/qua-remote/remote.bin" since the last command
    And the output contains "remote bytes"
    Then push replication of "p11-generic-owner" settles with status "ok"
    And the replication peer's "p11-generic-peer" lacks "selected/stale.txt"
    When I run jf "worker execute qua-generic-event @{dir}/release.json --server-id workers"
    Then the command succeeds
    When the recording BEFORE_TOKEN_EXPIRY worker is saved and the token expiry sweep falls due
    Then within 180 seconds every recording worker has run once with its action's documented payload
    And no decoy worker has run

    Examples:
      | backend  |
      | sqlite   |
      | postgres |

  Scenario Outline: a STOP worker on every before-action refuses its operation, which writes and emits nothing, on <backend>
    Given a worker recorder is running
    And the registry will run with "ARTIFACTWEAVE_WORKERS_HTTP_ALLOW_LIST" set to "{recorder}"
    And a generic upstream serves "/stop/info/x.bin" with content "remote bytes"
    And a generic upstream serves "/stop/info-request/x.bin" with content "remote bytes"
    And a generic upstream serves "/stop/download/x.bin" with content "remote bytes"
    And a generic upstream serves "/stop/alt-path/x.bin" with content "remote bytes"
    And a generic upstream serves "/stop/all-responses/x.bin" with content "remote bytes"
    And a generic upstream serves "/stop/response/x.bin" with content "remote bytes"
    And a generic upstream serves "/stop/content/x.bin" with content "remote bytes"
    And two fixture-owned replication instances are running on "<backend>"
    And ordinary push replication to the replication peer is configured
    When I PUT "/artifactory/api/repositories/qua-local" as admin with body:
      """
      {"rclass":"local","packageType":"generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/qua-remote" as admin with body:
      """
      {"rclass":"remote","packageType":"generic","url":"{upstream}"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/stop-updated" as admin with body:
      """
      {"rclass":"local","packageType":"generic","description":"as it was"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/stop-deleted" as admin with body:
      """
      {"rclass":"local","packageType":"generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/qua-local/stop/download-request/x.txt" as admin with body:
      """
      kept
      """
    Then the response status is 201
    When I PUT "/artifactory/qua-local/stop/download/x.txt" as admin with body:
      """
      kept
      """
    Then the response status is 201
    When I PUT "/artifactory/qua-local/stop/copy/x.txt" as admin with body:
      """
      kept
      """
    Then the response status is 201
    When I PUT "/artifactory/qua-local/stop/move/x.txt" as admin with body:
      """
      kept
      """
    Then the response status is 201
    When I PUT "/artifactory/qua-local/stop/delete/x.txt" as admin with body:
      """
      kept
      """
    Then the response status is 201
    When I PUT "/artifactory/qua-local/stop/property-create/x.txt" as admin with body:
      """
      kept
      """
    Then the response status is 201
    When I PUT "/artifactory/qua-local/stop/property-delete/x.txt" as admin with body:
      """
      kept
      """
    Then the response status is 201
    When I PUT "/artifactory/api/storage/qua-local/stop/property-delete/x.txt?properties=qa=kept" as admin
    Then the response status is 204
    When I PUT "/artifactory/p11-generic-owner/selected/emptydir/" as admin
    Then the response status is 201
    When I PUT "/artifactory/p11-generic-owner/selected/new.txt" as admin with body:
      """
      new
      """
    Then the response status is 201
    When I PUT "/artifactory/p11-generic-owner/selected/props.txt" as admin with body:
      """
      same
      """
    Then the response status is 201
    When I PUT "/artifactory/api/storage/p11-generic-owner/selected/props.txt?properties=quality=verified" as admin
    Then the response status is 204
    And the replication peer's "p11-generic-peer" holds "selected/props.txt" with content "same"
    And the replication peer's "p11-generic-peer" holds "selected/stale.txt" with content "stale"
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":43200,"description":"kept"}
      """
    Then the response status is 200
    And I keep the JSON field "token_id" of the response as "kept-token-id"
    And I keep the JSON field "access_token" of the response as "admin-token"
    When I run jf "c add workers --url {platform}/ --access-token {admin-token} --interactive=false"
    Then the command succeeds
    And the workers after-action consumer has caught up
    When a stopping worker is saved for each of these actions:
      | action                       | repository        | include                    |
      | BEFORE_UPLOAD                | qua-local         | stop/upload/**             |
      | BEFORE_UPLOAD_REQUEST        | qua-local         | stop/upload-request/**     |
      | BEFORE_CREATE                | qua-local         | stop/create/**             |
      | BEFORE_DOWNLOAD_REQUEST      | qua-local         | stop/download-request/**   |
      | BEFORE_DOWNLOAD              | qua-local         | stop/download/**           |
      | BEFORE_COPY                  | qua-local         | stop/copy/**               |
      | BEFORE_MOVE                  | qua-local         | stop/move/**               |
      | BEFORE_DELETE                | qua-local         | stop/delete/**             |
      | BEFORE_PROPERTY_CREATE       | qua-local         | stop/property-create/**    |
      | BEFORE_PROPERTY_DELETE       | qua-local         | stop/property-delete/**    |
      | BEFORE_REPO_CREATE           | stop-created      |                            |
      | BEFORE_REPO_UPDATE           | stop-updated      |                            |
      | BEFORE_REPO_DELETE           | stop-deleted      |                            |
      | BEFORE_BUILD_INFO_SAVE       |                   |                            |
      | BEFORE_CREATE_TOKEN          |                   |                            |
      | BEFORE_REVOKE_TOKEN          |                   |                            |
      | BEFORE_REMOTE_INFO           | qua-remote        | stop/info/**               |
      | BEFORE_REMOTE_INFO_REQUEST   | qua-remote        | stop/info-request/**       |
      | BEFORE_REMOTE_DOWNLOAD       | qua-remote        | stop/download/**           |
      | ALT_REMOTE_PATH              | qua-remote        | stop/alt-path/**           |
      | ALT_ALL_RESPONSES            | qua-remote        | stop/all-responses/**      |
      | ALT_RESPONSE                 | qua-remote        | stop/response/**           |
      | ALT_REMOTE_CONTENT           | qua-remote        | stop/content/**            |
      | BEFORE_DIRECTORY_REPLICATION | p11-generic-owner | selected/emptydir          |
      | BEFORE_FILE_REPLICATION      | p11-generic-owner | selected/new.txt           |
      | BEFORE_PROPERTY_REPLICATION  | p11-generic-owner | selected/props.txt         |
      | BEFORE_DELETE_REPLICATION    | p11-generic-owner | selected/stale.txt         |
    And a sentinel worker is saved for each of these actions:
      | action                | repository            |
      | AFTER_CREATE          | qua-local, qua-remote |
      | AFTER_SAVE            | qua-local, qua-remote |
      | AFTER_COPY            | qua-local             |
      | AFTER_MOVE            | qua-local             |
      | AFTER_DELETE          | qua-local             |
      | AFTER_PROPERTY_CREATE | qua-local             |
      | AFTER_PROPERTY_DELETE | qua-local             |
      | AFTER_DOWNLOAD        | qua-local, qua-remote |
      | AFTER_DOWNLOAD_ERROR  | qua-local, qua-remote |
      | AFTER_REMOTE_DOWNLOAD | qua-remote            |
      | AFTER_REPO_CREATE     | stop-created          |
      | AFTER_REPO_UPDATE     | stop-updated          |
      | AFTER_REPO_DELETE     | stop-deleted          |
      | AFTER_BUILD_INFO_SAVE |                       |
    And I note the position of the event stream
    Given a file "x.txt" with content:
      """
      refused
      """
    And a file "created.json" with content:
      """
      {"key": "stop-created", "rclass": "local", "packageType": "generic"}
      """
    And a file "updated.json" with content:
      """
      {"key": "stop-updated", "rclass": "local", "packageType": "generic", "description": "changed"}
      """
    # jf rt u retries a refused upload three times by default; without
    # retries each stopping worker is asked once.
    When I run jf "rt u {dir}/x.txt qua-local/stop/upload/ --flat --retries=0 --server-id workers"
    Then the command fails
    And the server answered 409 to PUT "/artifactory/qua-local/stop/upload/x.txt" since the last command
    And the output contains "BEFORE_UPLOAD refused by the integrated session"
    When I run jf "rt u {dir}/x.txt qua-local/stop/upload-request/ --flat --retries=0 --server-id workers"
    Then the command fails
    And the server answered 409 to PUT "/artifactory/qua-local/stop/upload-request/x.txt" since the last command
    And the output contains "BEFORE_UPLOAD_REQUEST refused by the integrated session"
    When I run jf "rt u {dir}/x.txt qua-local/stop/create/ --flat --retries=0 --server-id workers"
    Then the command fails
    And the server answered 409 to PUT "/artifactory/qua-local/stop/create/x.txt" since the last command
    And the output contains "BEFORE_CREATE refused by the integrated session"
    When I run jf "rt curl -XGET /qua-local/stop/download-request/x.txt --server-id workers"
    Then the server answered 409 to GET "/artifactory/qua-local/stop/download-request/x.txt" since the last command
    And the output contains "BEFORE_DOWNLOAD_REQUEST refused by the integrated session"
    When I run jf "rt curl -XGET /qua-local/stop/download/x.txt --server-id workers"
    Then the server answered 409 to GET "/artifactory/qua-local/stop/download/x.txt" since the last command
    And the output contains "BEFORE_DOWNLOAD refused by the integrated session"
    # A refused copy or move is its item's error in the transfer's 200
    # report (decision 0026, Copy, move and delete gates), which jf rt cp
    # and jf rt mv count as a success without printing it, so the report is
    # read from the API.
    When I POST "/artifactory/api/copy/qua-local/stop/copy/x.txt?to=/qua-local/copied/x.txt" as admin
    Then the response status is 200
    And the response body contains "BEFORE_COPY refused by the integrated session"
    When I POST "/artifactory/api/move/qua-local/stop/move/x.txt?to=/qua-local/moved/x.txt" as admin
    Then the response status is 200
    And the response body contains "BEFORE_MOVE refused by the integrated session"
    When I run jf "rt del qua-local/stop/delete/x.txt --quiet --server-id workers"
    Then the command fails
    And the server answered 409 to DELETE "/artifactory/qua-local/stop/delete/x.txt" since the last command
    And the output contains "BEFORE_DELETE refused by the integrated session"
    When I run jf "rt sp qua-local/stop/property-create/x.txt qa=set --server-id workers"
    Then the command fails
    And the output contains "BEFORE_PROPERTY_CREATE refused by the integrated session"
    When I run jf "rt delp qua-local/stop/property-delete/x.txt qa --server-id workers"
    Then the command fails
    And the output contains "BEFORE_PROPERTY_DELETE refused by the integrated session"
    When I run jf "rt repo-create {dir}/created.json --server-id workers"
    Then the command fails
    And the server answered 409 to PUT "/artifactory/api/repositories/stop-created" since the last command
    And the output contains "BEFORE_REPO_CREATE refused by the integrated session"
    When I run jf "rt repo-update {dir}/updated.json --server-id workers"
    Then the command fails
    And the server answered 409 to POST "/artifactory/api/repositories/stop-updated" since the last command
    And the output contains "BEFORE_REPO_UPDATE refused by the integrated session"
    When I run jf "rt repo-delete stop-deleted --quiet --server-id workers"
    Then the command fails
    And the server answered 409 to DELETE "/artifactory/api/repositories/stop-deleted" since the last command
    And the output contains "BEFORE_REPO_DELETE refused by the integrated session"
    When I run jf "rt bce stop-build 1"
    Then the command succeeds
    When I run jf "rt bp stop-build 1 --server-id workers"
    Then the command fails
    And the server answered 409 to PUT "/artifactory/api/build" since the last command
    And the output contains "BEFORE_BUILD_INFO_SAVE refused by the integrated session"
    When I run jf "access-token-create --description refused --expiry 43200 --server-id workers"
    Then the command fails
    And the server answered 403 to POST "/access/api/v1/tokens" since the last command
    And the output contains "BEFORE_CREATE_TOKEN refused by the integrated session"
    # jf has no command that revokes a token.
    When I DELETE "/access/api/v1/tokens/{kept-token-id}" with the kept token "admin-token"
    Then the response status is 403
    And the response body contains "BEFORE_REVOKE_TOKEN refused by the integrated session"
    When I run jf "rt curl -XGET /qua-remote/stop/info/x.bin --server-id workers"
    Then the server answered 409 to GET "/artifactory/qua-remote/stop/info/x.bin" since the last command
    And the output contains "BEFORE_REMOTE_INFO refused by the integrated session"
    When I run jf "rt curl -XGET /qua-remote/stop/info-request/x.bin --server-id workers"
    Then the server answered 409 to GET "/artifactory/qua-remote/stop/info-request/x.bin" since the last command
    And the output contains "BEFORE_REMOTE_INFO_REQUEST refused by the integrated session"
    When I run jf "rt curl -XGET /qua-remote/stop/download/x.bin --server-id workers" for the integrated remote download refusal
    Then the server answered 409 to GET "/artifactory/qua-remote/stop/download/x.bin" since the last command
    And the output contains "BEFORE_REMOTE_DOWNLOAD refused by the integrated session"
    When I run jf "rt curl -XGET /qua-remote/stop/alt-path/x.bin --server-id workers"
    Then the server answered 409 to GET "/artifactory/qua-remote/stop/alt-path/x.bin" since the last command
    And the output contains "ALT_REMOTE_PATH refused by the integrated session"
    When I run jf "rt curl -XGET /qua-remote/stop/all-responses/x.bin --server-id workers"
    Then the server answered 409 to GET "/artifactory/qua-remote/stop/all-responses/x.bin" since the last command
    And the output contains "ALT_ALL_RESPONSES refused by the integrated session"
    When I run jf "rt curl -XGET /qua-remote/stop/response/x.bin --server-id workers"
    Then the server answered 409 to GET "/artifactory/qua-remote/stop/response/x.bin" since the last command
    And the output contains "ALT_RESPONSE refused by the integrated session"
    When I run jf "rt curl -XGET /qua-remote/stop/content/x.bin --server-id workers"
    Then the server answered 409 to GET "/artifactory/qua-remote/stop/content/x.bin" since the last command
    And the output contains "ALT_REMOTE_CONTENT refused by the integrated session"
    # A push skips a refused item and settles with warn (decision 0026,
    # Replication gates): nothing it was refused reaches the peer.
    Then push replication of "p11-generic-owner" settles with status "warn"
    And the replication peer's "p11-generic-peer" lacks "selected/emptydir"
    And the replication peer's "p11-generic-peer" lacks "selected/new.txt"
    And the replication peer's "p11-generic-peer" has no property "quality" on "selected/props.txt"
    And the replication peer's "p11-generic-peer" holds "selected/stale.txt"
    And each stopping worker has run, and refused, once
    And the event stream has not moved and no after-action is queued
    # Nothing the refused operations asked for was written.
    When I GET "/artifactory/api/storage/qua-local/stop/upload/x.txt" as admin
    Then the response status is 404
    When I GET "/artifactory/api/storage/qua-local/stop/upload-request/x.txt" as admin
    Then the response status is 404
    When I GET "/artifactory/api/storage/qua-local/stop/create/x.txt" as admin
    Then the response status is 404
    When I GET "/artifactory/api/storage/qua-local/copied/x.txt" as admin
    Then the response status is 404
    When I GET "/artifactory/api/storage/qua-local/moved/x.txt" as admin
    Then the response status is 404
    When I GET "/artifactory/api/storage/qua-local/stop/move/x.txt" as admin
    Then the response status is 200
    When I GET "/artifactory/api/storage/qua-local/stop/delete/x.txt" as admin
    Then the response status is 200
    When I GET "/artifactory/api/storage/qua-local/stop/property-create/x.txt?properties" as admin
    Then the response status is 404
    When I GET "/artifactory/api/storage/qua-local/stop/property-delete/x.txt?properties" as admin
    Then the response status is 200
    And the response body contains "kept"
    When I GET "/artifactory/api/repositories/stop-created" as admin
    Then the response status is 404
    When I GET "/artifactory/api/repositories/stop-updated" as admin
    Then the JSON field "description" equals "as it was"
    When I GET "/artifactory/api/repositories/stop-deleted" as admin
    Then the response status is 200
    When I GET "/artifactory/api/build/stop-build/1" as admin
    Then the response status is 404
    When I GET "/artifactory/api/storage/qua-remote-cache/stop" as admin
    Then the response status is 404
    # The token whose revocation was refused still authenticates.
    When I GET "/artifactory/api/system/ping" with the kept token "admin-token"
    Then the response status is 200
    # The item created after them all reaches the sentinels, and nothing
    # else did.
    When I run jf "rt u {dir}/x.txt qua-local/barrier/ --flat --server-id workers"
    Then the command succeeds
    And within 60 seconds the sentinel workers have run only for "qua-local:barrier/x.txt"

    Examples:
      | backend  |
      | sqlite   |
      | postgres |
