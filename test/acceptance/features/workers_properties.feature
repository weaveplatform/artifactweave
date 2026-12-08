@jf @workers @storage
Feature: Workers hooks on properties
  BEFORE_PROPERTY_CREATE and BEFORE_PROPERTY_DELETE workers decide whether
  a property edit goes ahead (#2260). They run once per item and key,
  before the edit's transaction: one STOP refuses the request with 403
  and the worker's message, and the request changes nothing. jf rt sp and
  jf rt delp send one request per file they find, so a refused file keeps
  its properties while the files the worker allows change; a recursive
  edit of a folder through the storage API is one request, refused as a
  whole. An AFTER_PROPERTY_CREATE worker runs once the change has
  committed, with the key's values as they are when it runs, and here
  marks the item through platformHttp.

  Background:
    Given the JFrog CLI is available

  Scenario Outline: jf rt sp and jf rt delp against property workers on <backend>
    Given the registry is running on "<backend>" with the workers history
    When I PUT "/artifactory/api/repositories/prop-libs" as admin with body:
      """
      {"rclass":"local","packageType":"generic"}
      """
    Then the response status is 200
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key":"pcguard","action":"BEFORE_PROPERTY_CREATE","enabled":true,"debug":false,
       "filterCriteria":{"artifactFilterCriteria":{"repoKeys":["prop-libs"]}},
       "sourceCode":"export default async (context, data) => data.name === 'release' && data.metadata.repoPath.path.endsWith('.jar') ? { status: 'BEFORE_PROPERTY_CREATE_STOP', message: 'jars are not released here' } : { status: 'BEFORE_PROPERTY_CREATE_PROCEED' };"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key":"pdguard","action":"BEFORE_PROPERTY_DELETE","enabled":true,"debug":false,
       "filterCriteria":{"artifactFilterCriteria":{"repoKeys":["prop-libs"]}},
       "sourceCode":"export default async (context, data) => data.name === 'keep' ? { status: 'BEFORE_PROPERTY_DELETE_STOP', message: 'keep is kept' } : { status: 'BEFORE_PROPERTY_DELETE_PROCEED' };"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key":"marker","action":"AFTER_PROPERTY_CREATE","enabled":true,"debug":false,
       "filterCriteria":{"artifactFilterCriteria":{"repoKeys":["prop-libs"]}},
       "sourceCode":"export default async (context, data) => { const r = data.metadata.repoPath; if (data.name === 'release' && data.values.length > 0) { await context.clients.platformHttp.put('/artifactory/api/storage/' + r.key + '/' + r.path + '?recursive=0&properties=marked=' + data.values.join(',')); } return { message: data.name + ' on ' + r.id }; };"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key":"nofilter","action":"AFTER_PROPERTY_CREATE","enabled":true,
       "sourceCode":"export default async () => ({ message: 'never saved' });"}
      """
    Then the response status is 400
    Given a file "app.jar" with content:
      """
      jar
      """
    And a file "notes.txt" with content:
      """
      notes
      """
    When I run jf "rt u {dir}/app.jar prop-libs/a/ --flat --url {url} --user admin --password {password}"
    Then the command succeeds
    When I run jf "rt u {dir}/notes.txt prop-libs/a/ --flat --url {url} --user admin --password {password}"
    Then the command succeeds
    When I run jf "rt sp prop-libs/a/ keep=1 --url {url} --user admin --password {password}"
    Then the command succeeds
    When I PUT "/artifactory/api/storage/prop-libs/a?properties=release=yes" as admin
    Then the response status is 403
    And the response body contains "jars are not released here"
    When I GET "/artifactory/api/storage/prop-libs/a/notes.txt?properties=release" as admin
    Then the response status is 404
    When I run jf "rt sp prop-libs/a/ release=yes --url {url} --user admin --password {password}"
    Then the command fails
    And the server answered 403 to PUT "/artifactory/api/storage/prop-libs/a/app.jar" since the last command
    And the server answered no request with 500 since the last command
    When I GET "/artifactory/api/storage/prop-libs/a/app.jar?properties=release" as admin
    Then the response status is 404
    When I GET "/artifactory/api/storage/prop-libs/a/notes.txt?properties=release" as admin
    Then the response status is 200
    And within 60 seconds jf "rt s prop-libs/a/ --props=marked=yes --url {url} --user admin --password {password}" succeeds with output containing "prop-libs/a/notes.txt"
    When I run jf "rt delp prop-libs/a/ keep --url {url} --user admin --password {password}"
    Then the command fails
    And the server answered 403 to DELETE "/artifactory/api/storage/prop-libs/a/app.jar" since the last command
    When I GET "/artifactory/api/storage/prop-libs/a/app.jar?properties=keep" as admin
    Then the response status is 200
    When I GET "/artifactory/api/storage/prop-libs/a/notes.txt?properties=keep" as admin
    Then the response status is 200
    When I run jf "rt delp prop-libs/a/ absent --url {url} --user admin --password {password}"
    Then the command succeeds

    Examples:
      | backend  |
      | sqlite   |
      | postgres |
