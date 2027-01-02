@builds
Feature: Build-info
  The Builds API (decision 0014) as the JFrog CLI drives it: an upload that
  records a build, jf rt bp, and jf rt bp --overwrite, which deletes each run
  of the number before publishing it again (research 22 §3.3); jf rt ba,
  which appends a published build to the next; then jf rt bpr, which
  promotes a build, and jf rt bdi, which discards old runs.

  Background:
    Given the registry is running
    And I PUT "/artifactory/api/repositories/generic-local" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """

  Scenario: Publish, read, append, rename and delete over HTTP
    When I PUT "/artifactory/api/build" as admin with body:
      """
      {"name": "team/app", "number": "1", "started": "2026-10-15T09:30:00.000+0000",
       "vcs": [{"revision": "abc"}], "modules": [{"id": "m1", "type": "generic"}]}
      """
    Then the response status is 204
    When I GET "/artifactory/api/build/team%2Fapp/1" as admin
    Then the response status is 200
    And the JSON field "buildInfo.vcs.0.revision" equals "abc"
    When I GET "/artifactory/api/storage/artifactory-build-info/team%252Fapp/1-1792056600000.json" as admin
    Then the response status is 200
    When I POST "/artifactory/api/build/append/team%2Fapp/1" as admin with body:
      """
      [{"id": "m2", "type": "generic"}]
      """
    Then the response status is 204
    When I GET "/artifactory/api/build/team%2Fapp/1" as admin
    Then the JSON field "buildInfo.modules" has 2 entries
    When I POST "/artifactory/api/build/rename/team%2Fapp?to=team%2Fservice" as admin
    Then the response status is 200
    When I GET "/artifactory/api/build" as admin
    Then the JSON field "builds.0.uri" equals "/team/service"
    When I DELETE "/artifactory/api/build/team%2Fservice?deleteAll=1" as admin
    Then the response status is 200
    When I GET "/artifactory/api/build/team%2Fservice" as admin
    Then the response status is 404
    When I GET "/artifactory/api/storage/artifactory-build-info/team%252Fservice" as admin
    Then the response status is 404

  Scenario: A publish whose module lists one artifact twice keeps both copies
    When I PUT "/artifactory/api/build" as admin with body:
      """
      {"name": "dup", "number": "1", "started": "2026-10-15T09:30:00.000+0000",
       "modules": [{"id": "m1", "type": "generic", "artifacts": [
         {"name": "a.bin", "path": "app/a.bin", "sha1": "2aae6c35c94fcfb415dbe95f408b9ce91ee846ed"},
         {"name": "a.bin", "path": "app/a.bin", "sha1": "2aae6c35c94fcfb415dbe95f408b9ce91ee846ed"}]}]}
      """
    Then the response status is 204
    When I GET "/artifactory/api/build/dup/1" as admin
    Then the response status is 200
    And the JSON field "buildInfo.modules.0.artifacts" has 2 entries
    And the JSON field "buildInfo.modules.0.artifacts.0.name" equals "a.bin"
    And the JSON field "buildInfo.modules.0.artifacts.1.name" equals "a.bin"

  @jf
  Scenario: jf rt u with a build, jf rt bp, and jf rt bp --overwrite
    Given the JFrog CLI is available
    And a file "app.bin" with content:
      """
      build artifact
      """
    When I run jf "rt bc accept-app 7"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "rt u {dir}/app.bin generic-local/app/ --flat --build-name=accept-app --build-number=7 --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "rt bp accept-app 7 --detailed-summary --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    # The summary's sha256 is the X-Checksum-Sha256 the publish answered,
    # and that is the SHA-256 of the run's document in artifactory-build-info.
    And I keep the JSON field "sha256" of the output as "published"
    And the server answered 204 to PUT "/artifactory/api/build"
    When I GET "/artifactory/api/search/checksum?sha256={published}" as admin
    Then the response status is 200
    And the response body contains "/artifactory/api/storage/artifactory-build-info/accept-app/7-"
    When I GET "/artifactory/api/build/accept-app/7" as admin
    Then the response status is 200
    And the JSON field "buildInfo.name" equals "accept-app"
    And the JSON field "buildInfo.modules.0.artifacts.0.name" equals "app.bin"
    When I GET "/artifactory/api/builds/buildArtifacts/accept-app/7/artifactory-build-info" as admin
    Then the response status is 200
    And the JSON field "0.repo" equals "generic-local"
    And the JSON field "0.path" equals "app"
    # A second publish of the number is a second run.
    When I run jf "rt u {dir}/app.bin generic-local/app/ --flat --build-name=accept-app --build-number=7 --url {url} --user admin --password {password}"
    And the server answered no request with 500 since the last command
    And I run jf "rt bp accept-app 7 --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/artifactory/api/build/accept-app" as admin
    Then the JSON field "buildsNumbers" has 2 entries
    # --overwrite deletes both runs of 7, then publishes one.
    When I run jf "rt u {dir}/app.bin generic-local/app/ --flat --build-name=accept-app --build-number=7 --url {url} --user admin --password {password}"
    And the server answered no request with 500 since the last command
    And I run jf "rt bp accept-app 7 --overwrite --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the server answered 200 to POST "/artifactory/api/build/delete"
    When I GET "/artifactory/api/build/accept-app" as admin
    Then the JSON field "buildsNumbers" has 1 entries
    And the JSON field "buildsNumbers.0.uri" equals "/7"

  # The CLI escapes properties with url.QueryEscape, so a space travels as
  # "+" and must be stored as a space, as Artifactory's URLDecoder stores it
  # (#260). "{sp}" is a space inside one argument.
  @jf
  Scenario: jf rt u with a build name and a property holding spaces
    Given the JFrog CLI is available
    And a file "spaced.bin" with content:
      """
      spaced build artifact
      """
    When I run jf "rt u {dir}/spaced.bin generic-local/spaced/ --flat --build-name=my{sp}build --build-number=1 --target-props=team=platform{sp}eng --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "rt bp my{sp}build 1 --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/artifactory/api/storage/generic-local/spaced/spaced.bin?properties=team" as admin
    Then the response status is 200
    And the JSON field "properties.team.0" equals "platform eng"
    # --build matches the build.name property on the item, which a "+"
    # would have broken.
    When I run jf "rt s generic-local/spaced/ --build=my{sp}build/1 --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the output contains "generic-local/spaced/spaced.bin"

  # With a pattern, the CLI finds a build's files through AQL on
  # artifact.module.build.name and .number (decision 0012), then keeps those
  # whose build.name and build.number properties match.
  @jf
  Scenario: jf rt s --build and jf rt dl --build find what a build produced
    Given the JFrog CLI is available
    And a file "app.bin" with content:
      """
      build artifact
      """
    And a file "other.bin" with content:
      """
      not in the build
      """
    When I run jf "rt u {dir}/app.bin generic-local/app/ --flat --build-name=search-app --build-number=3 --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "rt u {dir}/other.bin generic-local/app/ --flat --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "rt bp search-app 3 --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "rt s generic-local/ --build=search-app/3 --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the output contains "generic-local/app/app.bin"
    And the output does not contain "other.bin"
    And the server answered 200 to POST "/artifactory/api/search/aql"
    When I run jf "rt dl generic-local/app/ {dir}/out/ --flat --build=search-app/3 --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the files "app.bin" and "out/app.bin" are identical
    And the file "out/other.bin" does not exist

  # jf rt ba reads the appended run's started time and the checksums of its
  # stored build-info document, then records a module of type "build" that
  # names it; jf rt bp publishes that module like any other.
  @jf
  Scenario: jf rt ba appends a published build to the next one
    Given the JFrog CLI is available
    And a file "lib.bin" with content:
      """
      library artifact
      """
    When I run jf "rt u {dir}/lib.bin generic-local/lib/ --flat --build-name=lib --build-number=4 --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "rt bp lib 4 --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "rt ba bundle 1 lib 4 --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "rt bp bundle 1 --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/artifactory/api/build/bundle/1" as admin
    Then the response status is 200
    And the JSON field "buildInfo.modules.0.type" equals "build"
    And the JSON field "buildInfo.modules.0.id" equals "lib/4"

  # jf rt bpr sends the promotion media type and needs 200; jf rt bdi sends
  # count as a string and needs 204 (research 22 §3.1).
  @jf
  Scenario: jf rt bpr promotes a build and jf rt bdi discards its old runs
    Given the JFrog CLI is available
    And I PUT "/artifactory/api/repositories/release-local" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    And I PUT "/artifactory/api/repositories/archive-local" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    And a file "app.bin" with content:
      """
      promoted artifact
      """
    When I run jf "rt u {dir}/app.bin generic-local/app/ --flat --build-name=promo-app --build-number=1 --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "rt bp promo-app 1 --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    # A dry run changes nothing.
    When I run jf "rt bpr promo-app 1 release-local --dry-run --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/artifactory/api/storage/release-local/app/app.bin" as admin
    Then the response status is 404
    When I run jf "rt bpr promo-app 1 release-local --status=released --comment=approved --copy --props=stage=prod --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the server answered 200 to POST "/artifactory/api/build/promote/promo-app/1"
    When I GET "/artifactory/api/storage/release-local/app/app.bin?properties" as admin
    Then the response status is 200
    And the JSON field "properties.stage.0" equals "prod"
    When I GET "/artifactory/api/storage/generic-local/app/app.bin" as admin
    Then the response status is 200
    When I POST "/artifactory/api/search/aql" as admin with body:
      """
      build.promotions.find().include("status","comment","repo")
      """
    Then the response status is 200
    And the response body contains "approved"
    And the response body contains "release-local"
    # A move from the one source repository named.
    When I run jf "rt bpr promo-app 1 archive-local --source-repo=release-local --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/artifactory/api/storage/release-local/app/app.bin" as admin
    Then the response status is 404
    When I GET "/artifactory/api/storage/archive-local/app/app.bin" as admin
    Then the response status is 200
    When I run jf "rt bpr promo-app 9 release-local --url {url} --user admin --password {password}"
    Then the command fails
    And the server answered no request with 500 since the last command
    # Two more runs, then keep only the newest.
    When I run jf "rt u {dir}/app.bin generic-local/app2/ --flat --build-name=promo-app --build-number=2 --url {url} --user admin --password {password}"
    And the server answered no request with 500 since the last command
    And I run jf "rt bp promo-app 2 --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "rt u {dir}/app.bin generic-local/app3/ --flat --build-name=promo-app --build-number=3 --url {url} --user admin --password {password}"
    And the server answered no request with 500 since the last command
    And I run jf "rt bp promo-app 3 --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "rt bdi promo-app --max-builds=1 --exclude-builds=1 --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the server answered 204 to POST "/artifactory/api/build/retention/promo-app"
    When I GET "/artifactory/api/build/promo-app" as admin
    Then the JSON field "buildsNumbers" has 2 entries
    And the JSON field "buildsNumbers.0.uri" equals "/3"
    And the JSON field "buildsNumbers.1.uri" equals "/1"

  Scenario: Retention over HTTP, and a fail-fast promotion that changes nothing
    When I PUT "/artifactory/api/build" as admin with body:
      """
      {"name": "ret-app", "number": "1", "started": "2026-10-15T09:30:00.000+0000",
       "modules": [{"id": "m", "artifacts": [{"name": "gone.bin", "sha1": "0123456789abcdef0123456789abcdef01234567"}]}]}
      """
    Then the response status is 204
    When I POST "/artifactory/api/build/promote/ret-app/1" as admin with body:
      """
      {"status": "released", "targetRepo": "generic-local", "failFast": true}
      """
    Then the response status is 400
    And the JSON field "messages.0.level" equals "ERROR"
    And the JSON field "messages.0.message" equals "Unable to find artifact 'gone.bin' of build 'ret-app' #1"
    When I PUT "/artifactory/api/build" as admin with body:
      """
      {"name": "ret-app", "number": "2", "started": "2026-10-16T09:30:00.000+0000",
       "buildRetention": {"count": 1}}
      """
    Then the response status is 204
    When I GET "/artifactory/api/build/ret-app" as admin
    Then the JSON field "buildsNumbers" has 1 entries
    When I POST "/artifactory/api/build/retention/ret-app?async=false" as admin with body:
      """
      {"count": 0}
      """
    Then the response status is 400

  # Build-info workers (#2262): a BEFORE_BUILD_INFO_SAVE worker refuses what
  # jf rt bp publishes without a CI url, 409 with its message and nothing
  # stored, and accepts it with --build-url; an AFTER_BUILD_INFO_SAVE worker
  # then tags the build's artifact through platformHttp, from the remotePath
  # of the stored run it is given.
  @jf @workers @storage
  Scenario Outline: jf rt bp refused, then accepted, by build-info workers on <backend>
    Given the registry is running on "<backend>"
    And the JFrog CLI is available
    When I PUT "/artifactory/api/repositories/generic-local" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    Then the response status is 200
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key":"needsurl","action":"BEFORE_BUILD_INFO_SAVE","enabled":true,"debug":false,
       "sourceCode":"export default async (context, data) => data.build.url ? { status: 'PROCEED', message: '' } : { status: 'STOP', message: 'build ' + data.build.name + ' needs its CI url' };"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key":"tagbuild","action":"AFTER_BUILD_INFO_SAVE","enabled":true,"debug":false,
       "sourceCode":"export default async (context, data) => { const a = data.build.modules[0].artifacts[0]; await context.clients.platformHttp.put('/artifactory/api/storage/' + a.remotePath + '?properties=worker.build=' + data.build.name + '-' + data.build.number); return { message: 'tagged ' + a.remotePath }; };"}
      """
    Then the response status is 201
    And a file "app.bin" with content:
      """
      published by a gated build
      """
    When I run jf "rt u {dir}/app.bin generic-local/gated/ --flat --build-name=gated-app --build-number=1 --url {url} --user admin --password {password}"
    Then the command succeeds
    When I run jf "rt bp gated-app 1 --url {url} --user admin --password {password}"
    Then the command fails
    And the server answered 409 to PUT "/artifactory/api/build" since the last command
    And the output contains "build gated-app needs its CI url"
    When I GET "/artifactory/api/build/gated-app/1" as admin
    Then the response status is 404
    When I GET "/artifactory/api/storage/artifactory-build-info/gated-app" as admin
    Then the response status is 404
    When I run jf "rt bp gated-app 1 --build-url=https://ci.example/gated/1 --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/artifactory/api/build/gated-app/1" as admin
    Then the response status is 200
    And the JSON field "buildInfo.url" equals "https://ci.example/gated/1"
    And within 30 seconds jf "rt s generic-local/gated/ --props worker.build=gated-app-1 --url {url} --user admin --password {password}" succeeds with output containing "generic-local/gated/app.bin"

    Examples:
      | backend  |
      | sqlite   |
      | postgres |
