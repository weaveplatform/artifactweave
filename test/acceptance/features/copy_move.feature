Feature: Copy, move and archives
  Copy and move between paths and repositories, archives exploded on deploy,
  and entries read from inside a stored archive (research 02), as plain HTTP
  clients and the JFrog CLI drive them (research 09).

  Background:
    Given the registry is running
    And I PUT "/artifactory/api/repositories/src-local" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    And I PUT "/artifactory/api/repositories/dst-local" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """

  Scenario: Copy and move over HTTP, with a dry run
    When I PUT "/artifactory/src-local/d/a.txt" as admin with body:
      """
      alpha
      """
    And I POST "/artifactory/api/copy/src-local/d?to=/dst-local/copied" as admin
    Then the response status is 200
    And the response body contains "1 artifacts and 1 folders were copied"
    When I GET "/artifactory/dst-local/copied/a.txt" as admin
    Then the response body is "alpha"
    When I POST "/artifactory/api/move/src-local/d/a.txt?to=/dst-local/moved/a.txt&dry=1" as admin
    Then the response status is 200
    And the response body contains "Dry run for moving"
    When I GET "/artifactory/src-local/d/a.txt" as admin
    Then the response status is 200
    When I POST "/artifactory/api/move/src-local/d/a.txt?to=/dst-local/moved/a.txt" as admin
    Then the response status is 200
    When I GET "/artifactory/src-local/d/a.txt" as admin
    Then the response status is 404
    When I GET "/artifactory/dst-local/moved/a.txt" as admin
    Then the response body is "alpha"
    # A missing source is a bad request with a report, as JFrog's copy and
    # move pages say (#400).
    When I POST "/artifactory/api/copy/src-local/missing?to=/dst-local/x" as admin
    Then the response status is 400
    And the response header "Content-Type" contains "CopyOrMoveResult"
    And the response body contains "The source src-local:missing does not exist"

  @jf
  Scenario: jf rt cp and jf rt mv, with a dry run
    Given the JFrog CLI is available
    And a file "one.txt" with content:
      """
      one
      """
    When I run jf "rt u {dir}/one.txt src-local/jf/ --flat --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "rt cp src-local/jf/one.txt dst-local/cp/ --flat --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the server answered 200 to POST "/artifactory/api/copy/src-local/jf/one.txt"
    When I GET "/artifactory/dst-local/cp/one.txt" as admin
    Then the response body is "one"
    When I run jf "rt mv src-local/jf/one.txt dst-local/mv/ --flat --dry-run --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the server answered 200 to POST "/artifactory/api/move/src-local/jf/one.txt"
    When I GET "/artifactory/src-local/jf/one.txt" as admin
    Then the response status is 200
    When I run jf "rt mv src-local/jf/one.txt dst-local/mv/ --flat --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/artifactory/src-local/jf/one.txt" as admin
    Then the response status is 404
    When I GET "/artifactory/dst-local/mv/one.txt" as admin
    Then the response body is "one"

  # A target whose patterns reject a file answers 403, as captured on JFrog
  # 7.184.0, so that a script sees the failure; the other files are written.
  @jf
  Scenario: jf rt cp into a path the target rejects reports a failure
    Given the JFrog CLI is available
    When I PUT "/artifactory/api/repositories/picky-local" as admin with body:
      """
      {"rclass": "local", "packageType": "generic", "excludesPattern": "**/*.tmp"}
      """
    Then the response status is 200
    When I PUT "/artifactory/src-local/mix/keep.txt" as admin with body:
      """
      keep
      """
    And I PUT "/artifactory/src-local/mix/drop.tmp" as admin with body:
      """
      drop
      """
    And I run jf "rt cp src-local/mix/drop.tmp picky-local/cp/ --flat --url {url} --user admin --password {password}"
    Then the command fails
    And the server answered no request with 500 since the last command
    And the server answered 403 to POST "/artifactory/api/copy/src-local/mix/drop.tmp" since the last command
    When I run jf "rt cp src-local/mix/keep.txt picky-local/cp/ --flat --url {url} --user admin --password {password}"
    Then the command succeeds
    When I POST "/artifactory/api/copy/src-local/mix?to=/picky-local/mix" as admin
    Then the response status is 403
    And the response header "Content-Type" contains "CopyOrMoveResult"
    And the response body contains "The repository 'picky-local' rejected the resolution of artifact in path 'mix/drop.tmp'"
    When I GET "/artifactory/picky-local/mix/keep.txt" as admin
    Then the response body is "keep"
    When I GET "/artifactory/api/storage/picky-local/mix/drop.tmp" as admin
    Then the response status is 404

  Scenario: An archive deploy answers 201 in plain text and names the folder in Location
    Given a zip file "bundle.zip" holding "inner/readme.txt" with content "packed"
    And the next request has header "X-Explode-Archive" "true"
    When I deploy the file "bundle.zip" to "/artifactory/src-local/plain/bundle.zip" as admin
    Then the response status is 201
    And the response header "Content-Type" contains "text/plain"
    And the response header "Location" contains "/artifactory/src-local/plain"
    And the response body is ""
    When I GET "/artifactory/src-local/plain/inner/readme.txt" as admin
    Then the response body is "packed"

  @jf
  Scenario: jf rt u --explode, and an entry read from a stored archive
    Given the JFrog CLI is available
    And a zip file "bundle.zip" holding "inner/readme.txt" with content "packed"
    When I run jf "rt u {dir}/bundle.zip src-local/ex/ --flat --explode --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/artifactory/src-local/ex/inner/readme.txt" as admin
    Then the response body is "packed"
    When I GET "/artifactory/src-local/ex/bundle.zip" as admin
    Then the response status is 404
    When I run jf "rt u {dir}/bundle.zip src-local/kept/ --flat --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/artifactory/src-local/kept/bundle.zip!/inner/readme.txt" as admin
    Then the response body is "packed"

  # Copy, move and delete workers (#2259): a STOP worker refuses what jf
  # rt cp, jf rt mv and jf rt del ask for, which stays where it was, and an
  # AFTER_COPY worker tags each copy through platformHttp once the copy has
  # committed. The scenario replaces the Background's registry with one on
  # each database, since a worker's definition lives in its SQL tables.
  @jf @workers @storage
  Scenario Outline: jf rt cp, jf rt mv and jf rt del against workers on <backend>
    Given the JFrog CLI is available
    And the registry is running on "<backend>" with the workers history
    When I PUT "/artifactory/api/repositories/hook-src" as admin with body:
      """
      {"rclass":"local","packageType":"generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/hook-dst" as admin with body:
      """
      {"rclass":"local","packageType":"generic"}
      """
    Then the response status is 200
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key":"cpguard","action":"BEFORE_COPY","enabled":true,"debug":false,
       "filterCriteria":{"artifactFilterCriteria":{"repoKeys":["hook-src"]}},
       "sourceCode":"export default async (context, data) => data.metadata.repoPath.path.endsWith('.jar') ? { status: 'STOP', message: 'no jars leave' } : { status: 'PROCEED' };"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key":"mvguard","action":"BEFORE_MOVE","enabled":true,"debug":false,
       "filterCriteria":{"artifactFilterCriteria":{"repoKeys":["hook-src"]}},
       "sourceCode":"export default async (context, data) => data.metadata.repoPath.path.endsWith('.jar') ? { status: 'STOP', message: 'jars stay put' } : { status: 'PROCEED' };"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key":"delguard","action":"BEFORE_DELETE","enabled":true,"debug":false,
       "filterCriteria":{"artifactFilterCriteria":{"repoKeys":["hook-src"]}},
       "sourceCode":"export default async (context, data) => data.metadata.repoPath.path.endsWith('.jar') ? { status: 'BEFORE_DELETE_STOP', message: 'jars are kept' } : { status: 'BEFORE_DELETE_PROCEED' };"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key":"tagcopy","action":"AFTER_COPY","enabled":true,"debug":false,
       "filterCriteria":{"artifactFilterCriteria":{"repoKeys":["hook-src"]}},
       "sourceCode":"export default async (context, data) => { const t = data.targetRepoPath; await context.clients.platformHttp.put('/artifactory/api/storage/' + t.key + '/' + t.path + '?properties=copied.from=' + data.metadata.repoPath.key); return { message: 'tagged ' + t.id }; };"}
      """
    Then the response status is 201
    Given a file "app.jar" with content:
      """
      jar
      """
    And a file "notes.txt" with content:
      """
      notes
      """
    When I run jf "rt u {dir}/app.jar hook-src/rel/ --flat --url {url} --user admin --password {password}"
    Then the command succeeds
    When I run jf "rt u {dir}/notes.txt hook-src/rel/ --flat --url {url} --user admin --password {password}"
    Then the command succeeds
    When I run jf "rt cp hook-src/rel/app.jar hook-dst/cp/ --flat --url {url} --user admin --password {password}"
    Then the server answered no request with 500 since the last command
    When I GET "/artifactory/api/storage/hook-dst/cp/app.jar" as admin
    Then the response status is 404
    When I run jf "rt cp hook-src/rel/notes.txt hook-dst/cp/ --flat --url {url} --user admin --password {password}"
    Then the command succeeds
    When I GET "/artifactory/hook-dst/cp/notes.txt" as admin
    Then the response body is "notes"
    And within 60 seconds jf "rt s hook-dst/cp/ --props=copied.from=hook-src --url {url} --user admin --password {password}" succeeds with output containing "hook-dst/cp/notes.txt"
    When I run jf "rt mv hook-src/rel/app.jar hook-dst/mv/ --flat --url {url} --user admin --password {password}"
    Then the server answered no request with 500 since the last command
    When I GET "/artifactory/api/storage/hook-src/rel/app.jar" as admin
    Then the response status is 200
    When I GET "/artifactory/api/storage/hook-dst/mv/app.jar" as admin
    Then the response status is 404
    When I run jf "rt del hook-src/rel/app.jar --quiet --url {url} --user admin --password {password}"
    Then the server answered 409 to DELETE "/artifactory/hook-src/rel/app.jar" since the last command
    When I GET "/artifactory/api/storage/hook-src/rel/app.jar" as admin
    Then the response status is 200
    When I run jf "rt del hook-src/rel/notes.txt --quiet --url {url} --user admin --password {password}"
    Then the command succeeds
    When I GET "/artifactory/api/storage/hook-src/rel/notes.txt" as admin
    Then the response status is 404

    Examples:
      | backend  |
      | sqlite   |
      | postgres |
