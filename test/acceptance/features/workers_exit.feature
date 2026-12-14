@workers @storage
Feature: Workers exit criteria
  The P17 exit scenarios (decision 0026, Verification; #2268), each through
  the real REST endpoints of the binary on SQLite and PostgreSQL. The first
  two criteria have their own features: a BEFORE_DOWNLOAD worker's
  DOWNLOAD_STOP refuses jf rt dl with 403 and its message while a file
  outside its filter downloads, and an AFTER_CREATE worker sets a property
  through platformHttp ("a BEFORE_DOWNLOAD worker blocks a download" and
  "an AFTER_CREATE worker sets a property" in workers_hooks.feature).

  A worker costs one helper, never the server. Each limit fails one
  execution with JFrog's error code, answered 400 by execute and recorded
  in the history, and the next execution runs: memory past 64 MiB, an
  allocation inside one native call that the interrupt cannot reach, a
  loop that awaits context.wait until the 20 s execution time, a busy loop
  past 1 s of CPU, an exception, a floating promise and a result over
  100 KiB. The registry's own heap bound is proven in-process by the pool
  (TestUnitPoolServerHeapUnaffected), and that a killed or exited helper
  is replaced by TestUnitPoolKillsAfterBreach and
  TestUnitPoolReplacesExitedHelper; here the server answers its ping
  after every failure.

  axios reaches only an allow-listed host, and never loopback or this
  instance. Ten failures within ten minutes block a worker for 2 s, its
  first back-off: a blocked worker is not run and nothing is recorded,
  while test runs neither count towards the block nor are blocked.
  Concurrent triggers of one worker run one at a time, so none is lost.

  An after-action is a durable work item: a server killed after the
  creating transaction committed and before its AFTER_CREATE worker ran
  runs the worker exactly once after it restarts. The only helper is held
  by a GENERIC_EVENT execution that waits on the outbound server, so the
  kill lands in that window every time.

  Scenario Outline: each sandbox limit fails one execution and the next runs on <backend>
    Given the registry is running on "<backend>" with the workers history
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key": "fine", "action": "GENERIC_EVENT", "enabled": true,
       "sourceCode": "export default async (context, data) => ({ fine: data.n });"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key": "hoarder", "action": "GENERIC_EVENT", "enabled": true,
       "sourceCode": "export default async (context) => { const keep = []; for (let i = 0; i < 80; i++) keep.push(new ArrayBuffer(1 << 20)); for (;;) await context.wait(10); };"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key": "native", "action": "GENERIC_EVENT", "enabled": true,
       "sourceCode": "export default async () => { const keep = []; for (;;) keep.push('x'.repeat(1 << 28)); };"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key": "sleeper", "action": "GENERIC_EVENT", "enabled": true,
       "sourceCode": "export default async (context) => { while (true) { await context.wait(1000); } };"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key": "spinner", "action": "GENERIC_EVENT", "enabled": true,
       "sourceCode": "export default async () => { while (true) {} };"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key": "thrower", "action": "GENERIC_EVENT", "enabled": true,
       "sourceCode": "export default async () => { throw new Error('thrown on purpose'); };"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key": "floater", "action": "GENERIC_EVENT", "enabled": true,
       "sourceCode": "export default async (context) => { context.wait(1000); return 1; };"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key": "talker", "action": "GENERIC_EVENT", "enabled": true,
       "sourceCode": "export default async () => 'x'.repeat(110 * 1024);"}
      """
    Then the response status is 201
    # Memory past the 64 MiB cap.
    When I POST "/worker/api/v1/execute/hoarder" as admin with body:
      """
      {}
      """
    Then the response status is 400
    And the response body contains "WORKER_MEMORY_LIMIT"
    When I GET "/artifactory/api/system/ping" as admin
    Then the response status is 200
    When I POST "/worker/api/v1/execute/fine" as admin with body:
      """
      {"n": 1}
      """
    Then the response status is 200
    And the JSON field "data.fine" equals "1"
    # An allocation inside one native call cannot be interrupted: the
    # helper exits at twice the cap and is replaced. One 256 MiB string
    # costs little CPU, so the CPU limit cannot end it first.
    When I POST "/worker/api/v1/execute/native" as admin with body:
      """
      {}
      """
    Then the response status is 400
    And the response body contains "WORKER_MEMORY_LIMIT"
    When I GET "/artifactory/api/system/ping" as admin
    Then the response status is 200
    When I POST "/worker/api/v1/execute/fine" as admin with body:
      """
      {"n": 2}
      """
    Then the response status is 200
    And the JSON field "data.fine" equals "2"
    # A loop that awaits uses almost no CPU, so the 20 s execution time
    # ends it; 25 s is the bound the ticket states.
    When I POST "/worker/api/v1/execute/sleeper" as admin and it is answered within 25 seconds, with body:
      """
      {}
      """
    Then the response status is 400
    And the response body contains "WORKER_EXECUTION_TIMEOUT"
    When I GET "/artifactory/api/system/ping" as admin
    Then the response status is 200
    When I POST "/worker/api/v1/execute/fine" as admin with body:
      """
      {"n": 3}
      """
    Then the response status is 200
    And the JSON field "data.fine" equals "3"
    # A busy loop spends its 1 s of CPU before the 5 s call time.
    When I POST "/worker/api/v1/execute/spinner" as admin with body:
      """
      {}
      """
    Then the response status is 400
    And the response body contains "WORKER_CPU_LIMIT"
    When I GET "/artifactory/api/system/ping" as admin
    Then the response status is 200
    When I POST "/worker/api/v1/execute/thrower" as admin with body:
      """
      {}
      """
    Then the response status is 400
    And the response body contains "WORKER_SCRIPT_ERROR"
    And the response body contains "thrown on purpose"
    When I POST "/worker/api/v1/execute/floater" as admin with body:
      """
      {}
      """
    Then the response status is 400
    And the response body contains "WORKER_FLOATING_PROMISE"
    When I POST "/worker/api/v1/execute/talker" as admin with body:
      """
      {}
      """
    Then the response status is 400
    And the response body contains "WORKER_PAYLOAD_TOO_LARGE"
    When I GET "/artifactory/api/system/ping" as admin
    Then the response status is 200
    When I POST "/worker/api/v1/execute/fine" as admin with body:
      """
      {"n": 4}
      """
    Then the response status is 200
    And the JSON field "data.fine" equals "4"
    # Each failure is recorded with its own code.
    When I GET "/worker/api/v1/execution_history?workerKey=hoarder" as admin
    Then the response status is 200
    And the JSON field "0.errorCode" equals "WORKER_MEMORY_LIMIT"
    When I GET "/worker/api/v1/execution_history?workerKey=native" as admin
    Then the JSON field "0.errorCode" equals "WORKER_MEMORY_LIMIT"
    When I GET "/worker/api/v1/execution_history?workerKey=sleeper" as admin
    Then the JSON field "0.errorCode" equals "WORKER_EXECUTION_TIMEOUT"
    When I GET "/worker/api/v1/execution_history?workerKey=spinner" as admin
    Then the JSON field "0.errorCode" equals "WORKER_CPU_LIMIT"

    Examples:
      | backend  |
      | sqlite   |
      | postgres |

  Scenario Outline: axios reaches the allow-listed host and nothing else on <backend>
    Given an outbound test server is running
    And the registry will run with "ARTIFACTWEAVE_WORKERS_HTTP_ALLOW_LIST" set to "{outbound}"
    And the registry is running on "<backend>"
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key": "caller", "action": "GENERIC_EVENT", "enabled": true,
       "sourceCode": "export default async (context, data) => { try { const r = await context.clients.axios.get(data.url); return { status: r.status, body: r.data }; } catch (e) { return { refused: String(e && e.message) }; } };"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/execute/caller" as admin with body:
      """
      {"url": "{outbound}/hello"}
      """
    Then the response status is 200
    And the JSON field "data.status" equals "200"
    And the JSON field "data.body.reached" equals "outbound"
    When I POST "/worker/api/v1/execute/caller" as admin with body:
      """
      {"url": "http://example.com/"}
      """
    Then the response status is 200
    And the JSON field "data.refused" equals "host is not allowed"
    When I POST "/worker/api/v1/execute/caller" as admin with body:
      """
      {"url": "http://127.0.0.1:9/"}
      """
    Then the response status is 200
    And the JSON field "data.refused" equals "host is not allowed"
    When I POST "/worker/api/v1/execute/caller" as admin with body:
      """
      {"url": "{platform}/artifactory/api/system/ping"}
      """
    Then the response status is 200
    And the JSON field "data.refused" equals "host is not allowed"

    Examples:
      | backend  |
      | sqlite   |
      | postgres |

  Scenario Outline: ten failures block a worker, and test runs neither count nor are blocked on <backend>
    Given the registry is running on "<backend>" with the workers history
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key": "flaky", "action": "GENERIC_EVENT", "enabled": true,
       "sourceCode": "export default async (context, data) => { if (data.fail) { throw new Error('asked to fail'); } return { ran: true }; };"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/execute/flaky" as admin 9 times, each answered 400, with body:
      """
      {"fail": true}
      """
    # A failing test run is not counted: the tenth execution still runs.
    When I POST "/worker/api/v1/test/flaky" as admin with body:
      """
      {"action": "GENERIC_EVENT", "data": {"fail": true},
       "code": "export default async (context, data) => { if (data.fail) { throw new Error('asked to fail'); } return { ran: true }; };"}
      """
    Then the response status is 200
    And the response body contains "STATUS_FAIL"
    When I POST "/worker/api/v1/execute/flaky" as admin with body:
      """
      {"fail": true}
      """
    Then the response status is 400
    And the response body contains "asked to fail"
    # The tenth failure blocks it: the next trigger is not run.
    When I POST "/worker/api/v1/execute/flaky" as admin with body:
      """
      {"fail": false}
      """
    Then the response status is 400
    And the response body contains "is blocked until"
    When I POST "/worker/api/v1/test/flaky" as admin with body:
      """
      {"action": "GENERIC_EVENT", "data": {"fail": false},
       "code": "export default async (context, data) => { if (data.fail) { throw new Error('asked to fail'); } return { ran: true }; };"}
      """
    Then the response status is 200
    And the response body contains "STATUS_SUCCESS"
    When I GET "/worker/api/v1/execution_history?workerKey=flaky" as admin
    Then the response status is 200
    And the response is a JSON array of 10 entries
    # The first block lasts 2 s; then the worker runs again.
    And within 30 seconds POST "/worker/api/v1/execute/flaky" as admin answers 200 with body:
      """
      {"fail": false}
      """
    And the JSON field "data.ran" equals "true"

    Examples:
      | backend  |
      | sqlite   |
      | postgres |

  # Ten executions sent at once run one at a time: each reads the count,
  # waits, and saves it plus one, so two that overlapped would save the
  # same count and one would be lost.
  Scenario Outline: concurrent triggers of one worker run one at a time on <backend>
    Given the registry is running on "<backend>"
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key": "tally", "action": "GENERIC_EVENT", "enabled": true,
       "sourceCode": "export default async (context) => { const n = Number(context.state.get('n') ?? 0); await context.wait(50); context.state.set('n', n + 1); return { n: n + 1 }; };"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/execute/tally" as admin 10 times at once, each answered 200, with body:
      """
      {}
      """
    And I POST "/worker/api/v1/execute/tally" as admin with body:
      """
      {}
      """
    Then the response status is 200
    And the JSON field "data.n" equals "11"

    Examples:
      | backend  |
      | sqlite   |
      | postgres |

  Scenario Outline: an after-action survives a kill between its commit and its run on <backend>
    Given an outbound test server is running
    And the registry will run with "ARTIFACTWEAVE_WORKERS_HTTP_ALLOW_LIST" set to "{outbound}"
    And the registry will run with "ARTIFACTWEAVE_WORKERS_HOSTS" set to "1"
    And the registry will run with "ARTIFACTWEAVE_WORK_LEASE" set to "4s"
    And the registry is running on "<backend>" with the workers history
    When I PUT "/artifactory/api/repositories/crash-local" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    Then the response status is 200
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key": "holder", "action": "GENERIC_EVENT", "enabled": true,
       "sourceCode": "export default async (context) => { await context.clients.axios.get('{outbound}/hold'); return { held: true }; };"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key": "stamper", "action": "AFTER_CREATE", "enabled": true, "debug": true,
       "filterCriteria": {"artifactFilterCriteria": {"repoKeys": ["crash-local"]}},
       "sourceCode": "export default async (context, data) => { const p = data.metadata.repoPath; await context.clients.platformHttp.put('/artifactory/api/storage/' + p.key + '/' + p.path + '?properties=worker.stamped=true'); if (p.path === 'second.txt') await context.clients.axios.get('{outbound}/hold'); return { message: 'stamped ' + p.id }; };"}
      """
    Then the response status is 201
    # The only helper is busy until the outbound server answers, which it
    # does not before the kill.
    When I POST "/worker/api/v1/execute/holder" as admin in the background with body:
      """
      {}
      """
    Then within 15 seconds the outbound test server has held 1 request
    When I PUT "/artifactory/crash-local/first.txt" as admin with body:
      """
      first
      """
    Then the response status is 201
    And the registry is killed and restarts on the same data
    And within 60 seconds the body of GET "/artifactory/api/storage/crash-local/first.txt?properties" as admin contains "worker.stamped"
    # Hold the second run after its stamp commits so the test can prove
    # the history is still incomplete at that point.
    When I PUT "/artifactory/crash-local/second.txt" as admin with body:
      """
      second
      """
    Then the response status is 201
    And within 60 seconds GET "/artifactory/api/storage/crash-local/second.txt?properties" shows "worker.stamped" and worker "stamper" records two successful executions
    And the response status is 200
    And the response is a JSON array of 2 entries
    And the response body does not contain "STATUS_FAIL"

    Examples:
      | backend  |
      | sqlite   |
      | postgres |
