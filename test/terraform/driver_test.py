"""Exercise the real shell driver with owned children and loopback spies only."""

from contextlib import contextmanager
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import tempfile
import time
import unittest


ROOT = Path(__file__).resolve().parents[2]
SCENARIO = "deploy/artifactweave/terraform/oidc"
FIXTURE = None
CURL = r'''#!/usr/bin/env python3
import os, pathlib, signal, socket, subprocess, sys, time
from urllib.parse import urlsplit
work = pathlib.Path(os.environ["DRIVER_TEST_ROOT"])
held = None
if os.environ["DRIVER_TEST_BEHAVIOR"] == "draining" and not (work / "listener-closed").exists():
    url = urlsplit(sys.argv[-1])
    held = socket.create_connection((url.hostname, url.port), timeout=2)
    held.sendall(b"GET /held HTTP/1.1\r\nHost: fixture\r\n\r\n")
    deadline = time.monotonic() + 3
    while not (work / "held-request").exists() and time.monotonic() < deadline: time.sleep(.01)
    assert (work / "held-request").exists()
    os.kill(int((work / "child-pid").read_text()), signal.SIGTERM)
    while not (work / "replacement-ready").exists() and time.monotonic() < deadline: time.sleep(.01)
    assert (work / "replacement-ready").exists()
result = subprocess.run([os.environ["DRIVER_TEST_REAL_CURL"], *sys.argv[1:]])
if held: held.close()
sys.exit(result.returncode)
'''
GO = r'''#!/usr/bin/env python3
import os, pathlib, shutil, sys
if sys.argv[1] == "env": print("darwin\narm64")
elif sys.argv[1] == "list": print("github.com/weaveplatform/artifactweave")
elif sys.argv[1] == "build":
    shutil.copyfile(os.environ["DRIVER_TEST_APP"], sys.argv[sys.argv.index("-o") + 1])
    pathlib.Path(sys.argv[sys.argv.index("-o") + 1]).chmod(0o700)
# The schema step's reducer, from this tree or from TERRAFORM_GO_ROOT.
elif sys.argv[1:3] == ["run", "./tools/capabilityinventory"] or (
        sys.argv[1] == "-C" and sys.argv[3:5] == ["run", "./tools/capabilityinventory"]):
    with (pathlib.Path(os.environ["DRIVER_TEST_ROOT"]) / "go.jsonl").open("a") as out:
        out.write(__import__("json").dumps(sys.argv[1:]) + "\n")
else: sys.exit("unexpected go invocation")
'''
TERRAFORM = r'''#!/usr/bin/env python3
import json, os, pathlib, sys
if sys.argv[1] == "version":
    print('{"terraform_version":"1.17.1"}' if "-json" in sys.argv else "Terraform v1.17.1")
else:
    if os.environ["DRIVER_TEST_BEHAVIOR"] == "client-reset" and sys.argv[2] == "apply":
        import socket, struct, time, urllib.request
        from urllib.parse import urlsplit
        url = urlsplit(os.environ["TF_VAR_url"])
        client = socket.create_connection((url.hostname, url.port), timeout=2)
        client.sendall(b"GET /artifactory/api/v1/system/readiness HTTP/1.1\r\nHost: fixture\r\n\r\n")
        response = b""
        while b"ready" not in response:
            piece = client.recv(4096)
            assert piece, "fixture closed before verified response"
            response += piece
        client.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack("ii", 1, 0))
        client.close()
        time.sleep(.2)
        urllib.request.urlopen(os.environ["TF_VAR_url"] + "/artifactory/api/v1/system/readiness", timeout=2).read()
    if os.environ["DRIVER_TEST_BEHAVIOR"] in ("draining-provider", "draining-frontend") and sys.argv[2] == "apply":
        import signal, socket, time, urllib.request
        from urllib.parse import urlsplit
        work = pathlib.Path(os.environ["DRIVER_TEST_ROOT"])
        (work / "provider-active").touch()
        url = urlsplit(os.environ["TF_VAR_url"])
        held = socket.create_connection((url.hostname, url.port), timeout=2)
        held.sendall(b"GET /held HTTP/1.1\r\nHost: fixture\r\n\r\n")
        deadline = time.monotonic() + 3
        while not (work / "held-request").exists() and time.monotonic() < deadline: time.sleep(.01)
        assert (work / "held-request").exists()
        os.kill(int((work / "child-pid").read_text()), signal.SIGTERM)
        while not (work / "replacement-ready").exists() and time.monotonic() < deadline: time.sleep(.01)
        assert (work / "replacement-ready").exists()
        request = urllib.request.Request(os.environ["TF_VAR_url"] + "/provider-fixture", data=b"fixture",
                                         headers={"Authorization": "Bearer owned-provider-fixture-token"})
        try: urllib.request.urlopen(request, timeout=2).read()
        except OSError:
            if os.environ["DRIVER_TEST_BEHAVIOR"] != "draining-frontend": sys.exit(1)
            (work / "front-attempt").touch()
            while not any((work / name).exists() for name in ("front-replacement-bound", "front-bind-refused")) and time.monotonic() < deadline:
                time.sleep(.01)
            assert any((work / name).exists() for name in ("front-replacement-bound", "front-bind-refused"))
            try: urllib.request.urlopen(request, timeout=2).read()
            except OSError:
                (work / "provider-completed").touch()
                sys.exit(1)
        (work / "provider-completed").touch()
    if os.environ.get("DRIVER_TEST_PROBE_CLIENT") and sys.argv[2] in ("apply", "plan", "destroy"):
        import urllib.request
        urllib.request.urlopen(os.environ["TF_VAR_url"] + "/artifactory/api/v1/system/readiness", timeout=2).read()
    # The schema step reads the pinned providers' schema from stdout.
    if sys.argv[2] == "providers": print('{"format_version":"1.0","provider_schemas":{}}')
    with (pathlib.Path(os.environ["DRIVER_TEST_ROOT"]) / "terraform.jsonl").open("a") as out:
        out.write(json.dumps(sys.argv[2:]) + "\n")
'''


class Requests:
    def __init__(self, path):
        self.path = path

    def read(self):
        return [json.loads(line) for line in self.path.read_text().splitlines()] if self.path.exists() else []

    def __iter__(self): return iter(self.read())
    def __eq__(self, other): return self.read() == other
    def __repr__(self): return repr(self.read())


@contextmanager
def owned_spy(work, port=0, replacement=False):
    record = Path(tempfile.mkdtemp(prefix="spy-", dir=work))
    args = [str(FIXTURE), "spy", str(record), str(work), str(port)]
    if replacement: args.append("front" if replacement == "front" else "replace")
    with (record / "process.log").open("w") as log:
        process = subprocess.Popen(args, stdout=log, stderr=subprocess.STDOUT)
    try:
        if not replacement:
            deadline = time.monotonic() + 3
            while not (record / "ready").exists() and time.monotonic() < deadline:
                assert process.poll() is None, "owned chi spy failed to bind"
                time.sleep(.01)
            port = int((record / "ready").read_text())
        yield port, Requests(record / "requests.jsonl")
    finally:
        if process.poll() is None: process.terminate()
        process.wait(timeout=3)


@contextmanager
def spy(work):
    with owned_spy(work) as value:
        yield value


def alive(pid):
    try:
        os.kill(pid, 0)
        return True
    except ProcessLookupError:
        return False


@contextmanager
def replacement_spy(work, port):
    with owned_spy(work, port, replacement=True) as (_, requests):
        yield requests


class DriverTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        global FIXTURE
        if os.environ.get("DRIVER_TEST_FIXTURE_BIN"):
            FIXTURE = Path(os.environ["DRIVER_TEST_FIXTURE_BIN"])
            assert FIXTURE.is_file(), "prebuilt chi fixture missing"
            return
        cls.fixture_work = tempfile.TemporaryDirectory(prefix="provider-driver-chi-")
        cls.addClassCleanup(cls.fixture_work.cleanup)
        FIXTURE = Path(cls.fixture_work.name) / "server"
        env = dict(os.environ, GOWORK="off")
        result = subprocess.run(["go", "build", "-o", str(FIXTURE), "./test/terraform/testdata/server"],
                                cwd=ROOT, env=env, capture_output=True, text=True, timeout=90)
        if result.returncode:
            raise AssertionError("chi fixture build failed: " + result.stderr)

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="provider-driver-test-")
        self.addCleanup(self.temp.cleanup)
        self.work = Path(self.temp.name)
        self.bin = self.work / "bin"
        self.bin.mkdir()
        for name, source in (("go", GO), ("terraform", TERRAFORM), ("curl", CURL)):
            path = self.bin / name
            path.write_text(source)
            path.chmod(0o700)
        (self.bin / "git").write_text('#!/usr/bin/env python3\nprint("owned-driver-regression")\n')
        (self.bin / "git").chmod(0o700)
        shutil.copyfile(FIXTURE, self.bin / "app")
        (self.bin / "app").chmod(0o700)
        self.retained = self.work / "retained"
        self.retained.mkdir()
        (self.retained / "existing-evidence").write_text("keep")

    def run_driver(self, behavior, port, extra=None, mode="apply"):
        env = dict(os.environ, PATH=str(self.bin) + os.pathsep + os.environ["PATH"],
                   DRIVER_TEST_ROOT=str(self.work), DRIVER_TEST_APP=str(self.bin / "app"),
                   DRIVER_TEST_BEHAVIOR=behavior, TERRAFORM_WORK=str(self.retained),
                   DRIVER_TEST_REAL_CURL=shutil.which("curl"),
                   TERRAFORM_PORT=str(port), TERRAFORM_PROVIDER_MIRROR=str(self.work / "mirror"),
                   GOCOVERDIR=str(self.work / "coverage"), NO_PROXY="", no_proxy="")
        env.pop("TERRAFORM_ACCESS_TOKEN", None)
        if extra:
            env.update(extra)
        result = subprocess.run(["bash", str(ROOT / "test/terraform/run.sh"), mode, SCENARIO],
                                env=env, text=True, capture_output=True, timeout=25)
        self.assertEqual((self.retained / "existing-evidence").read_text(), "keep")
        marker = self.work / "child-pid"
        if marker.exists():
            self.assertFalse(alive(int(marker.read_text())), "owned child was not reaped")
        for marker in self.retained.glob("run.*/forwarder.ready"):
            self.assertFalse(alive(json.loads(marker.read_text())["pid"]), "owned forwarder was not reaped")
        return result

    def assert_no_effects(self, result, requests):
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertFalse(any(r["method"] == "POST" for r in requests), requests)
        calls = [json.loads(line)[0] for line in (self.work / "terraform.jsonl").read_text().splitlines()]
        self.assertFalse(set(calls) & {"apply", "plan", "destroy"}, calls)

    def test_failed_child_does_not_authenticate_to_healthy_listener(self):
        with spy(self.work) as (port, requests):
            self.assert_no_effects(self.run_driver("exit", port), requests)
            self.assertEqual(requests, [])

    def test_draining_child_does_not_authorize_replacement_listener(self):
        with socket.socket() as reservation:
            reservation.bind(("127.0.0.1", 0))
            port = reservation.getsockname()[1]
        with replacement_spy(self.work, port) as requests:
            result = self.run_driver("draining", port)
            self.assertTrue((self.work / "held-request").exists())
            self.assertTrue((self.work / "replacement-ready").exists())
            if os.environ.get("DRIVER_TEST_EVIDENCE"):
                Path(os.environ["DRIVER_TEST_EVIDENCE"]).write_text(json.dumps({
                    "baseline": "8d33fc0bc57cc3f0b1ddb7529f1051c5b65be308",
                    "parent_exit": result.returncode, "requests": list(requests),
                    "held_owned_request": True, "owned_replacement_bound": True,
                    "child_live_when_replacement_received_auth": (self.work / "replacement-auth-while-child-live").exists(),
                }, indent=2) + "\n")
            self.assert_no_effects(result, requests)

    def test_provider_reconnect_does_not_reach_draining_child_replacement(self):
        with socket.socket() as reservation:
            reservation.bind(("127.0.0.1", 0))
            port = reservation.getsockname()[1]
        with replacement_spy(self.work, port) as requests:
            result = self.run_driver("draining-provider", port)
            self.assertTrue((self.work / "held-request").exists())
            self.assertTrue((self.work / "replacement-ready").exists())
            self.assert_no_effects(result, requests)
            self.assertEqual(requests, [])

    def test_connected_socket_requires_child_ownership_evidence(self):
        with socket.socket() as reservation:
            reservation.bind(("127.0.0.1", 0))
            front = reservation.getsockname()[1]
        with spy(self.work) as (foreign, requests):
            result = self.run_driver("foreign-event", front, {"DRIVER_TEST_FOREIGN_PORT": str(foreign)})
            self.assert_no_effects(result, requests)
            self.assertEqual(requests, [])

    def test_failed_forwarder_reserves_frontend_until_provider_finishes(self):
        with socket.socket() as reservation:
            reservation.bind(("127.0.0.1", 0))
            port = reservation.getsockname()[1]
        with replacement_spy(self.work, port) as backend, owned_spy(self.work, port, replacement="front") as (_, frontend):
            result = self.run_driver("draining-frontend", port)
            if os.environ.get("DRIVER_TEST_FRONTEND_EVIDENCE"):
                Path(os.environ["DRIVER_TEST_FRONTEND_EVIDENCE"]).write_text(json.dumps({
                    "baseline": "955b537df5e7bb54f3c119561b77e608260b4307",
                    "parent_exit": result.returncode, "backend_requests": list(backend),
                    "frontend_requests": list(frontend),
                    "frontend_replacement_bound": (self.work / "front-replacement-bound").exists(),
                    "frontend_bind_refused": (self.work / "front-bind-refused").exists(),
                    "attempted_while_provider_active": (self.work / "front-attempt-while-provider-active").exists(),
                    "provider_completed": (self.work / "provider-completed").exists(),
                }, indent=2) + "\n")
            self.assertTrue((self.work / "front-attempt-while-provider-active").exists(), result.stdout + result.stderr)
            self.assertTrue((self.work / "provider-completed").exists())
            self.assertTrue((self.work / "front-bind-refused").exists())
            self.assert_no_effects(result, backend)
            self.assertEqual(frontend, [])
            with socket.socket() as released:
                released.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
                released.bind(("127.0.0.1", port))

    def test_normal_client_reset_closes_only_its_verified_connection(self):
        with socket.socket() as reservation:
            reservation.bind(("127.0.0.1", 0))
            port = reservation.getsockname()[1]
        result = self.run_driver("client-reset", port)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        log = next(self.retained.glob("run.*/forwarder.log")).read_text()
        self.assertIn("fixture transfer failure: ConnectionResetError", log)
        self.assertFalse(list(self.retained.glob("run.*/forwarder.failed")))

    def test_occupied_port_does_not_authenticate_or_stop_occupant(self):
        with spy(self.work) as (port, requests):
            self.assert_no_effects(self.run_driver("occupied", port), requests)
            self.assertEqual(requests, [])

    def test_live_child_without_listener_evidence_fails_closed(self):
        with spy(self.work) as (port, requests):
            (self.retained / "server.log").write_text(json.dumps({
                "msg": "artifactweave listening", "addr": f"127.0.0.1:{port}"}) + "\n")
            self.assert_no_effects(self.run_driver("no-event", port), requests)
            self.assertEqual(requests, [])
            self.assertTrue((self.retained / "server.log").exists())

    def test_listener_event_must_name_a_private_loopback_address(self):
        with spy(self.work) as (port, requests):
            self.assert_no_effects(self.run_driver("wrong-event", port), requests)
            self.assertEqual(requests, [])

    def test_child_exit_during_readiness_fails_before_authentication(self):
        with socket.socket() as reservation:
            reservation.bind(("127.0.0.1", 0))
            port = reservation.getsockname()[1]
        self.assert_no_effects(self.run_driver("exit-on-readiness", port), [])
        self.assertTrue((self.work / "readiness-started").exists())

    def test_owned_listener_readiness_timeout_fails_before_authentication(self):
        with spy(self.work) as (port, _):
            pass  # Release only this test's port before its child binds it.
        result = self.run_driver("timeout", port)
        requests = [json.loads(line) for line in (self.work / "requests.jsonl").read_text().splitlines()]
        self.assert_no_effects(result, requests)

    def test_success_keeps_configuration_private_and_retains_caller_evidence(self):
        with spy(self.work) as (port, _):
            pass
        poison = self.work / "ambient"
        poison.mkdir()
        (poison / "artifactweave.yaml").write_text("unknown: must-not-be-loaded")
        extra = {"ARTIFACTWEAVE_DATABASE_DRIVER": "postgres",
                 "ARTIFACTWEAVE_DATABASE_DSN": "postgres://invalid/never-connect",
                 "ARTIFACTWEAVE_BLOB_BACKEND": "s3", "ARTIFACTWEAVE_BLOB_FS_ROOT": str(poison),
                 "ARTIFACTWEAVE_COLD_BLOB_BACKEND": "fs",
                 "ARTIFACTWEAVE_COLD_BLOB_FS_ROOT": str(poison),
                 "ARTIFACTWEAVE_BOOTSTRAP_DESCRIPTOR": str(poison / "descriptor.yaml"),
                 "ARTIFACTWEAVE_LOG_LEVEL": "error", "ARTIFACTWEAVE_CONFIG": str(poison / "artifactweave.yaml")}
        result = self.run_driver("success", port, extra)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        child_env = json.loads((self.work / "child-env.json").read_text())
        self.assertFalse(any(k.startswith("ARTIFACTWEAVE_") for k in child_env), child_env.keys())
        self.assertEqual(child_env.get("HOME"), os.environ.get("HOME"))
        self.assertEqual(child_env["GOCOVERDIR"], str(self.work / "coverage"))
        cfg = json.loads((self.work / "child-config.json").read_text())
        data = Path(cfg["data_dir"])
        self.assertTrue(data.is_relative_to(self.retained.resolve()))
        self.assertEqual(cfg["database"], {"driver": "sqlite", "dsn": str(data / "artifactweave.db")})
        self.assertEqual(cfg["blob"], {"backend": "fs", "fs": {"root": str(data / "blobs")}})
        self.assertEqual(cfg["cold_blob"], {"backend": ""})
        calls = [json.loads(line)[0] for line in (self.work / "terraform.jsonl").read_text().splitlines()]
        self.assertEqual(calls, ["init", "providers", "init", "validate", "apply", "plan", "destroy"])
        reducer = [json.loads(line) for line in (self.work / "go.jsonl").read_text().splitlines()]
        self.assertEqual(len(reducer), 1, reducer)
        self.assertEqual(reducer[0][:5], ["-C", str(ROOT), "run", "./tools/capabilityinventory", "-root"])
        self.assertEqual(reducer[0][-1], "-check")
        self.assertNotIn("-base", reducer[0])
        self.assertEqual(list(poison.iterdir()), [poison / "artifactweave.yaml"])

    def test_caller_token_and_automatic_workspace_cleanup_are_preserved(self):
        with spy(self.work) as (port, _):
            pass
        result = self.run_driver("success", port,
                                 {"TERRAFORM_ACCESS_TOKEN": "owned-caller-fixture-token", "TERRAFORM_WORK": ""})
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        requests = [json.loads(line) for line in (self.work / "requests.jsonl").read_text().splitlines()]
        self.assertFalse(any(r["method"] == "POST" for r in requests), requests)
        run = Path(next(line.split(": ", 1)[1] for line in result.stdout.splitlines()
                        if line.startswith("Terraform provider workspace: ")))
        self.assertFalse(run.exists(), "successful automatic workspace was retained")

    def test_all_fixture_clients_bypass_an_ambient_proxy(self):
        with spy(self.work) as (port, _):
            pass
        with spy(self.work) as (proxy_port, requests):
            proxy = f"http://127.0.0.1:{proxy_port}"
            result = self.run_driver("success", port,
                                     {"HTTP_PROXY": proxy, "http_proxy": proxy,
                                      "DRIVER_TEST_PROBE_CLIENT": "1"})
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual(requests, [])

    def test_automatic_failure_evidence_is_retained(self):
        with spy(self.work) as (port, requests):
            result = self.run_driver("exit", port, {"TERRAFORM_WORK": ""})
            self.assert_no_effects(result, requests)
        run = Path(next(line.split(": ", 1)[1] for line in result.stdout.splitlines()
                        if line.startswith("Terraform provider workspace: ")))
        self.addCleanup(shutil.rmtree, run)
        self.assertTrue((run / "server.log").exists())
        self.assertIn("retained private failure evidence", result.stderr)

    def test_validate_does_not_start_a_child(self):
        result = self.run_driver("exit", 1, mode="validate")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertFalse((self.work / "child-pid").exists())


class ArchivePolicyEvidenceTest(unittest.TestCase):
    def setUp(self):
        import runpy

        self.checker = runpy.run_path(str(ROOT / "test/terraform/check-archive-policy.py"))
        self.key = "tf-p16-archive-policy"
        self.repo = "tf-p16-archive-maven"
        self.policy = {
            "key": self.key, "description": "Archive older fixture Maven packages",
            "cronExp": "0 0 2 1 1 ? 2099", "durationInMinutes": 17,
            "enabled": True, "skipTrashcan": False,
            "searchCriteria": {
                "packageTypes": ["maven"], "repos": [self.repo],
                "includedPackages": ["org.example:archive-*"],
                "excludedPackages": ["org.example:archive-keep"],
                "includeAllProjects": False, "includedProjects": ["default"],
                "createdBeforeInDays": 37, "includedProperties": {"archive.fixture": ["eligible"]},
            },
        }
        self.values = {
            "key": self.key, "description": self.policy["description"],
            "cron_expression": self.policy["cronExp"], "duration_in_minutes": 17,
            "enabled": True, "skip_trashcan": False,
            "search_criteria": {
                "package_types": ["maven"], "repos": [self.repo],
                "included_packages": ["org.example:archive-*"],
                "excluded_packages": ["org.example:archive-keep"],
                "include_all_projects": False, "included_projects": ["default"],
                "created_before_in_days": 37, "included_properties": {"archive.fixture": ["eligible"]},
            },
        }
        self.state = {"values": {"root_module": {"resources": [
            {"address": self.checker["ADDRESS"], "values": self.values}
        ]}}}

    def readback(self):
        return self.checker["readback"](self.state, self.policy, self.key, self.repo)

    def test_readback_only_retains_expected_policy_fields(self):
        self.state["variables"] = {"access_token": {"value": "private-token"}}
        expected = dict(self.policy)
        self.policy["futureField"] = "private-server-value"
        self.assertEqual(self.readback(), expected)

    def test_agreeing_state_and_api_still_must_match_the_fixture(self):
        self.values["enabled"] = self.policy["enabled"] = False
        with self.assertRaisesRegex(AssertionError, "unexpected value for enabled"):
            self.readback()

    def test_state_drift_and_unexpected_defaults_fail(self):
        self.values["search_criteria"]["created_before_in_days"] = 39
        with self.assertRaisesRegex(AssertionError, "differs.*createdBeforeInDays"):
            self.readback()
        self.values["search_criteria"]["created_before_in_days"] = 37
        self.policy["searchCriteria"]["createdBeforeInMonths"] = 0
        with self.assertRaisesRegex(AssertionError, "omitted.*createdBeforeInMonths"):
            self.readback()

    def test_lifecycle_requires_enablement_reads_and_delete_200_followed_by_404(self):
        path = self.checker["POLICIES"] + self.key
        events = [
            ("POST", path, 201), ("POST", path + "/enablement", 200),
            ("GET", path, 200), ("GET", path, 200), ("GET", path, 200),
            ("DELETE", path, 200), ("GET", path, 404),
        ]

        def lifecycle(rows):
            return self.checker["lifecycle"](
                (json.dumps(dict(msg="request", method=method, path=path, status=status))
                 for method, path, status in rows), self.key
            )

        self.assertEqual(lifecycle(events)["read_after_destroy_status"], 404)
        for index in (1, 2, 5, 6):
            with self.subTest(index=index), self.assertRaises(AssertionError):
                lifecycle(events[:index] + events[index + 1:])
        with self.assertRaisesRegex(AssertionError, "delete HTTP 200"):
            lifecycle(events[:5] + [("DELETE", path, 204), events[-1]])


class WorkersEvidenceTest(unittest.TestCase):
    """check-workers.py must refuse a read-back that differs from state or leaks a secret."""

    def setUp(self):
        import runpy

        self.checker = runpy.run_path(str(ROOT / "test/terraform/check-workers.py"))
        source = "export default async () => ({ status: 'DOWNLOAD_PROCEED', message: 'ok' });\n"
        gate = {"repoKeys": ["tfp17-generic"], "anyLocal": False,
                "includePatterns": ["**/*.jar"], "excludePatterns": []}
        self.documents = {
            "tfp17-download-gate": {
                "key": "tfp17-download-gate", "description": "gate", "sourceCode": source,
                "action": "BEFORE_DOWNLOAD", "enabled": True,
                "filterCriteria": {"artifactFilterCriteria": gate},
                "secrets": [{"key": "gate_token"}, {"key": "gate_salt"}],
            },
            "tfp17-nightly": {
                "key": "tfp17-nightly", "description": "nightly", "sourceCode": source,
                "action": "SCHEDULED_EVENT", "enabled": False,
                "filterCriteria": {"schedule": {"cron": "0 2 * * *", "timezone": "UTC"}}, "secrets": [],
            },
            "tfp17-build-audit": {
                "key": "tfp17-build-audit", "description": "audit", "sourceCode": source,
                "action": "AFTER_BUILD_INFO_SAVE", "enabled": True, "filterCriteria": {}, "secrets": [],
            },
        }
        artifact = {"repo_keys": ["tfp17-generic"], "any_local": False, "any_remote": None,
                    "any_federated": None, "include_patterns": ["**/*.jar"], "exclude_patterns": []}
        values = {
            "download_gate": {"filter_criteria": {"artifact_filter_criteria": artifact, "schedule": None},
                              "secrets": [{"key": "gate_salt", "value": "private-salt"},
                                          {"key": "gate_token", "value": "private-token"}]},
            "nightly": {"filter_criteria": {"artifact_filter_criteria": None,
                                            "schedule": {"cron": "0 2 * * *", "timezone": "UTC"}},
                        "secrets": None},
            "build_audit": {"filter_criteria": None, "secrets": None},
        }
        resources = []
        for name, document in zip(values, self.documents.values()):
            values[name].update(key=document["key"], description=document["description"],
                                source_code=document["sourceCode"], action=document["action"],
                                enabled=document["enabled"])
            resources.append({"type": "platform_workers_service", "name": name, "values": values[name]})
        self.state = {"values": {"root_module": {"resources": resources}}}

    def readback(self):
        return self.checker["readback"](self.state, self.documents, "tfp17", 1)

    def test_matching_readback_retains_keys_and_field_names_only(self):
        checked = self.readback()
        self.assertEqual(checked["download_gate"]["secret_keys"], ["gate_salt", "gate_token"])
        self.assertNotIn("private", json.dumps(checked))

    def test_a_secret_read_back_with_a_value_fails(self):
        self.documents["tfp17-download-gate"]["secrets"][0]["value"] = "private-token"
        with self.assertRaisesRegex(AssertionError, "read back with a value"):
            self.readback()

    def test_a_timezone_that_differs_from_state_fails(self):
        self.documents["tfp17-nightly"]["filterCriteria"]["schedule"]["timezone"] = "Europe/London"
        with self.assertRaisesRegex(AssertionError, "differs.*nightly schedule.timezone"):
            self.readback()

    def test_a_missing_any_local_fails(self):
        del self.documents["tfp17-download-gate"]["filterCriteria"]["artifactFilterCriteria"]["anyLocal"]
        with self.assertRaisesRegex(AssertionError, "differs.*download_gate anyLocal"):
            self.readback()

    def test_an_omitted_filter_must_read_back_as_the_empty_object(self):
        self.documents["tfp17-build-audit"]["filterCriteria"] = {"schedule": None}
        with self.assertRaisesRegex(AssertionError, "want the empty object"):
            self.readback()

    def test_agreeing_state_and_api_must_still_hold_the_fixture(self):
        self.documents["tfp17-nightly"]["enabled"] = True
        self.state["values"]["root_module"]["resources"][1]["values"]["enabled"] = True
        with self.assertRaisesRegex(AssertionError, "unexpected enabled"):
            self.readback()

    def test_the_scan_finds_a_secret_in_the_log_and_the_token_in_evidence(self):
        with tempfile.TemporaryDirectory() as directory:
            work = Path(directory)
            (work / "data").mkdir()
            (work / "data" / "artifactweave.db").write_bytes(b"sealed token-in-store")
            evidence = work / "evidence.json"
            evidence.write_text("{}")
            (work / "server.log").write_text("clean\n")
            os.environ["TF_VAR_access_token"] = "token-in-store"
            self.addCleanup(os.environ.pop, "TF_VAR_access_token")
            self.assertEqual(self.checker["scan"](work, evidence, [b"private-salt"]), 3)
            (work / "server.log").write_text("private-salt\n")
            with self.assertRaisesRegex(AssertionError, "server.log"):
                self.checker["scan"](work, evidence, [b"private-salt"])
            (work / "server.log").write_text("clean\n")
            evidence.write_text('{"token": "token-in-store"}')
            with self.assertRaisesRegex(AssertionError, "evidence.json"):
                self.checker["scan"](work, evidence, [b"private-salt"])


class P12LedgerTest(unittest.TestCase):
    """check-p12.py must fail a run that skipped a resource, a step or leaked a secret."""

    SCENARIO = "deploy/artifactweave/terraform/reverse-proxy"
    STEPS = ["apply-1", "plan-1", "verify-1", "apply-2", "plan-2", "verify-2", "destroy", "deleted"]

    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="p12-ledger-test-")
        self.addCleanup(temp.cleanup)
        self.work = Path(temp.name)
        for name in ("data", "mirror", "cover"):
            (self.work / name).mkdir()
        (self.work / "data" / "artifactweave.db").write_bytes(b"sealed")
        (self.work / "server.log").write_text("{}\n")
        self.env = dict(os.environ, P12_LEDGER=str(self.work / "ledger.jsonl"),
                        TERRAFORM_APPLICATION_COMMIT="owned-driver-regression", TERRAFORM_CLI_VERSION="1.17.1")

    def checker(self, *args, root=ROOT):
        return subprocess.run(["python3", "-I", str(ROOT / "test/terraform/check-p12.py"), *args],
                              env=self.env, text=True, capture_output=True, timeout=30, cwd=root)

    def complete(self):
        return self.checker("--complete", str(ROOT), str(self.work / "mirror"), str(self.work),
                            str(self.work / "cover"), "deploy/artifactweave/terraform/oidc", self.SCENARIO)

    def record(self, steps):
        for step in steps:
            self.assertEqual(self.checker("--step", self.SCENARIO, step).returncode, 0)

    def test_every_step_writes_sanitized_provenance(self):
        self.record(self.STEPS)
        result = self.complete()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        evidence = json.loads((self.work / "cover" / "p12-provider-evidence.json").read_text())
        self.assertEqual(evidence["resources"], {"platform_reverse_proxy": self.STEPS})
        self.assertEqual(sorted(evidence["scenarios"][self.SCENARIO]),
                         [".terraform.lock.hcl", "main.tf", "outputs.tf", "variables.tf", "versions.tf"])

    def test_a_missing_step_fails_the_run(self):
        self.record([step for step in self.STEPS if step != "plan-2"])
        result = self.complete()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("platform_reverse_proxy plan-2", result.stderr)
        self.assertFalse((self.work / "cover" / "p12-provider-evidence.json").exists())

    def test_a_plaintext_fixture_secret_fails_the_run(self):
        self.record(self.STEPS)
        (self.work / "data" / "artifactweave.db-wal").write_bytes(b"\x00ldap-manager-private-fixture-1\x00")
        result = self.complete()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("artifactweave.db-wal", result.stderr)
        self.assertFalse((self.work / "cover" / "p12-provider-evidence.json").exists())

    def test_a_scenario_without_a_resource_fails_the_inventory(self):
        root = self.work / "root"
        for path in ["Makefile", "test/terraform/run.sh", "deploy/artifactweave/terraform/configuration",
                     "deploy/artifactweave/terraform/reverse-proxy", "deploy/artifactweave/terraform/ldap-groups"]:
            source, target = ROOT / path, root / path
            target.parent.mkdir(parents=True, exist_ok=True)
            (shutil.copytree if source.is_dir() else shutil.copyfile)(source, target)
        self.assertEqual(self.checker("--inventory", str(root)).returncode, 0)
        main = root / "deploy/artifactweave/terraform/configuration/main.tf"
        main.write_text(main.read_text().replace('resource "artifactory_repository_layout"', 'resource "artifactory_dropped"'))
        result = self.checker("--inventory", str(root))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("artifactory_repository_layout", result.stderr)


class FederatedLifecycleTest(unittest.TestCase):
    def shell(self, script):
        result = subprocess.run(["/bin/bash", "-euc", 'source "$1/test/terraform/federated-driver.sh"\n' + script,
                                 "federated-lifecycle", str(ROOT)], text=True, capture_output=True, timeout=10)
        return result

    def test_no_peer_or_not_yet_started_forwarder_is_safe_on_bash_three(self):
        result = self.shell('require_federated_servers; peer_servers=("$$"); require_federated_servers')
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_dead_peer_or_quarantined_forwarder_fails_closed(self):
        result = self.shell('peer_servers=("2147483647"); require_federated_servers')
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("fixture child exited", result.stderr)
        with tempfile.TemporaryDirectory() as directory:
            Path(directory, "forwarder.failed").touch()
            result = self.shell('peer_servers=("$$"); peer_dirs=("' + directory + '"); require_federated_servers')
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("frontend quarantined", result.stderr)

    def test_peer_exit_and_coverage_collection_failures_are_retained(self):
        # The child has completed before cleanup; a missing kill target must not
        # erase Wait's original failure. Collection is attempted even on failure.
        for status, merge in ((7, 0), (0, 9), (0, 0)):
            with self.subTest(child=status, collection=merge):
                result = self.shell(f"""
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/peer" "$work/cover"
: > "$work/peer/server.log"
(exit {status}) &
peer_servers=("$!")
peer_dirs=("$work/peer")
peer_coverage=("$work/cover")
go() {{ echo collection-attempted; return {merge}; }}
sleep .05
federated_cleanup
""")
                self.assertEqual(result.returncode == 0, status == 0 and merge == 0, result.stderr)
                self.assertIn("collection-attempted", result.stdout)


class P13LedgerTest(unittest.TestCase):
    def setUp(self):
        import importlib.util
        from unittest.mock import patch
        spec = importlib.util.spec_from_file_location("p13", ROOT / "test/terraform/check-p13.py")
        self.p13 = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(self.p13)
        temp = tempfile.TemporaryDirectory(prefix="provider-p13-test-")
        self.addCleanup(temp.cleanup)
        self.work = Path(temp.name)
        self.entries = [{"url": f"http://127.0.0.1:{18081 + n}", "token": f"private-member-token-{n}"} for n in range(3)]
        (self.work / "members.json").write_text(json.dumps(self.entries))
        (self.work / "server.log").write_text("")
        env = dict(P13_MEMBERS_FILE=str(self.work / "members.json"), P13_LEDGER=str(self.work / "ledger.jsonl"),
                   P13_UNPAIRED_RESULT=str(self.work / "unpaired.json"), P13_SERVER_LOG=str(self.work / "server.log"),
                   TERRAFORM_APPLICATION_COMMIT="owned-driver-regression", TERRAFORM_CLI_VERSION="1.17.1")
        context = patch.dict(os.environ, env)
        context.start()
        self.addCleanup(context.stop)
        (self.work / "unpaired.json").write_text(json.dumps({"plan": "accepted", "apply_status": 400,
                                                            "state_written": False, "config_sync_called": False}))
        (self.work / "mirror").mkdir()

    def complete(self, steps=None):
        for step in self.p13.STEPS if steps is None else steps:
            self.p13.record(step)
        self.p13.complete(ROOT, self.work / "mirror", self.work, self.work / "cover", [self.p13.SCENARIO])

    def test_every_resource_requires_all_steps_and_writes_sanitized_evidence(self):
        self.complete()
        serialized = (self.work / "cover/p13-provider-evidence.json").read_text()
        evidence = json.loads(serialized)
        self.assertEqual(len(evidence["resources"]), 36)
        self.assertEqual(len(evidence["exclusions"]), 2)
        self.assertEqual(evidence["successful_config_sync_calls"], 72)
        for resource in evidence["resources"].values():
            self.assertEqual(resource, {"steps": self.p13.STEPS, "member_readbacks": 3, "config_sync_statuses": [200, 200]})
        for entry in self.entries:
            self.assertNotIn(entry["token"], serialized)
        self.assertEqual(set(evidence["scenario"]), {"main.tf", "variables.tf", "outputs.tf", "versions.tf", ".terraform.lock.hcl"})

    def test_missing_or_duplicate_steps_cannot_write_success(self):
        for steps in ([x for x in self.p13.STEPS if x != "read-2"], self.p13.STEPS + ["destroy"]):
            with self.subTest(steps=steps):
                (self.work / "ledger.jsonl").unlink(missing_ok=True)
                with self.assertRaisesRegex(AssertionError, "incomplete or duplicated"):
                    self.complete(steps)
                self.assertFalse((self.work / "cover/p13-provider-evidence.json").exists())

    def test_member_credential_in_peer_log_prevents_public_evidence(self):
        peer = self.work / "federation-peer-1"
        peer.mkdir()
        (peer / "server.log").write_text(self.entries[1]["token"])
        with self.assertRaisesRegex(AssertionError, "member credential"):
            self.complete()
        self.assertFalse((self.work / "cover/p13-provider-evidence.json").exists())

    def test_provider_config_sync_warning_or_skipped_call_fails(self):
        self.assertEqual(self.p13.key("releasebundles"), "fed-release-bundles-v2")
        rows = [{"method": "POST", "path": "/artifactory/api/federation/configSync/" + self.p13.key(name), "status": 200}
                for name in self.p13.NAMES]
        def write():
            (self.work / "server.log").write_text("".join(json.dumps(row) + "\n" for row in rows))
        write()
        self.p13.sync_calls(1)
        rows[-1]["status"] = 500
        write()
        with self.assertRaisesRegex(AssertionError, "successful provider calls"):
            self.p13.sync_calls(1)
        rows.pop()
        write()
        with self.assertRaisesRegex(AssertionError, "successful provider calls"):
            self.p13.sync_calls(1)

    def test_federated_inventory_requires_every_pinned_resource(self):
        self.p13.inventory(ROOT)
        root = self.work / "root"
        target = root / self.p13.SCENARIO
        shutil.copytree(ROOT / self.p13.SCENARIO, target)
        (root / "test/terraform").mkdir(parents=True)
        shutil.copyfile(ROOT / "Makefile", root / "Makefile")
        shutil.copyfile(ROOT / "test/terraform/run.sh", root / "test/terraform/run.sh")
        main = target / "main.tf"
        main.write_text(main.read_text().replace('resource "artifactory_federated_alpine_repository"', 'resource "artifactory_dropped"'))
        with self.assertRaises(AssertionError):
            self.p13.inventory(root)


P15_KEY = """-----BEGIN PGP PUBLIC KEY BLOCK-----

xjMEaVc1pRYJKwYBBAHaRw8BAQdA0vLnq5ULTUUsYMi3rvRDfLmwf7quDLzadsxI
laDgI63NIWZpeHR1cmUgPGZpeHR1cmVAZXhhbXBsZS5pbnZhbGlkPsK9BBMWCABv
BYJpVzWlAgsHCRCv9SpoFWEO+zUUAAAAAAAcABBzYWx0QG5vdGF0aW9ucy5vcGVu
cGdwanMub3JnlgsKen9Ls2SONukjlxYg0wIVCAIWAAIZAQKbAwIeARYhBJcjbQz8
S3qKHQpEra/1KmgVYQ77AADRvQD/UxF3y6tK4LHsoI96B87kfeiG9oGV+18Xfoh2
dK3Hi8YA/1RaJqUZPjo3x9lV2guJVIW0NA5YVjA8iuevX7A7ZmMPzjgEaVc1pRIK
KwYBBAGXVQEFAQEHQGp9IZW35MNgRWQF5HJZjmud2xVH5iLoQLWOEgV62NtZAwEK
CcKuBBgWCABgBYJpVzWlCRCv9SpoFWEO+zUUAAAAAAAcABBzYWx0QG5vdGF0aW9u
cy5vcGVucGdwanMub3JnB+8LI5NKbeodkKS2hQ7tqwKbDBYhBJcjbQz8S3qKHQpE
ra/1KmgVYQ77AABQiQEAsRPy1yGZ01sYdc8vWal7efr9MRKDqBSWfbQ+BBQ4PQEB
AMrdiLUReHaSqs1/gAR5npungvplEf5S6lPxdJg+i8IJ
=4/Ea
-----END PGP PUBLIC KEY BLOCK-----"""
# Its v4 fingerprint, as go-crypto computes it.
P15_FINGERPRINT = "97236d0cfc4b7a8a1d0a44adaff52a6815610efb"


class P15LedgerTest(unittest.TestCase):
    def setUp(self):
        import http.server
        import importlib.util
        import threading
        from unittest.mock import patch
        spec = importlib.util.spec_from_file_location("p15", ROOT / "test/terraform/check-p15.py")
        self.p15 = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(self.p15)
        temp = tempfile.TemporaryDirectory(prefix="provider-p15-test-")
        self.addCleanup(temp.cleanup)
        self.work = Path(temp.name)
        (self.work / "mirror").mkdir()
        self.keys = []
        test = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                assert self.path == "/artifactory/api/security/keys/trusted"
                assert self.headers["Authorization"] == "Bearer private-p15-token"
                body = json.dumps({"keys": test.keys}).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *args):
                pass

        server = http.server.HTTPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        env = dict(P15_LEDGER=str(self.work / "ledger.jsonl"), TF_VAR_access_token="private-p15-token",
                   TF_VAR_url=f"http://127.0.0.1:{server.server_port}", TF_VAR_alias_prefix="tf-distribution",
                   TF_VAR_public_key=P15_KEY, TF_VAR_indented_public_key=P15_KEY,
                   TERRAFORM_APPLICATION_COMMIT="owned-driver-regression", TERRAFORM_CLI_VERSION="1.17.1")
        context = patch.dict(os.environ, env)
        context.start()
        self.addCleanup(context.stop)

    def stored(self, **change):
        rows = []
        for name in ("plain", "indented"):
            row = {"kid": "0123456789abcdef0123456789abcdef", "alias": "tf-distribution-" + name, "key": P15_KEY,
                   "fingerprint": P15_FINGERPRINT, "issued_on": "2026-01-01T00:00:00Z",
                   "issued_by": "artifactweave Terraform fixture <terraform-fixture@example.invalid>"}
            row.update(change)
            rows.append(row)
        return rows

    def test_fingerprint_is_computed_from_the_input(self):
        self.assertEqual(self.p15.fingerprint(P15_KEY), P15_FINGERPRINT)

    def test_check_compares_every_key_with_its_input(self):
        self.keys = self.stored()
        self.p15.check()
        for change, message in [({"key": P15_KEY + "\n"}, "not the key"),
                                ({"fingerprint": "00" * 20}, "fingerprint"),
                                ({"valid_until": "2027-01-01T00:00:00Z"}, "valid_until"),
                                ({"kid": "7"}, "kid")]:
            with self.subTest(change=change):
                self.keys = self.stored(**change)
                with self.assertRaisesRegex(AssertionError, message):
                    self.p15.check()
        self.keys = self.stored()[:1]
        with self.assertRaisesRegex(AssertionError, "not trusted"):
            self.p15.check()

    def test_deleted_refuses_a_remaining_alias(self):
        self.keys = self.stored()[1:]
        with self.assertRaisesRegex(AssertionError, "destroy left"):
            self.p15.deleted()
        self.keys = [{"alias": "someone-else"}]
        self.p15.deleted()

    def test_every_step_is_required_and_evidence_is_sanitized(self):
        for steps in ([x for x in self.p15.STEPS if x != "import-plan"], self.p15.STEPS + ["destroy"]):
            with self.subTest(steps=steps):
                (self.work / "ledger.jsonl").unlink(missing_ok=True)
                for step in steps:
                    self.p15.record(step)
                with self.assertRaisesRegex(AssertionError, "incomplete or duplicated"):
                    self.p15.complete(ROOT, self.work / "mirror", self.work, self.work / "cover", [self.p15.SCENARIO])
                self.assertFalse((self.work / "cover/p15-provider-evidence.json").exists())
        (self.work / "ledger.jsonl").unlink()
        for step in self.p15.STEPS:
            self.p15.record(step)
        self.p15.complete(ROOT, self.work / "mirror", self.work, self.work / "cover", [self.p15.SCENARIO])
        serialized = (self.work / "cover/p15-provider-evidence.json").read_text()
        self.assertNotIn("private-p15-token", serialized)
        evidence = json.loads(serialized)
        self.assertEqual(evidence["resources"]["artifactory_distribution_public_key"]["steps"], self.p15.STEPS)
        self.assertEqual(set(evidence["scenario"]), {"main.tf", "variables.tf", "outputs.tf", "versions.tf", ".terraform.lock.hcl"})

    def test_a_run_without_the_scenario_writes_nothing(self):
        self.p15.complete(ROOT, self.work / "mirror", self.work, self.work / "cover", ["deploy/artifactweave/terraform/oidc"])
        self.assertFalse((self.work / "cover").exists())

    def test_inventory_requires_the_pinned_resource(self):
        self.p15.inventory(ROOT)
        root = self.work / "root"
        target = root / self.p15.SCENARIO
        shutil.copytree(ROOT / self.p15.SCENARIO, target)
        (root / "test/terraform").mkdir(parents=True)
        shutil.copyfile(ROOT / "Makefile", root / "Makefile")
        shutil.copyfile(ROOT / "test/terraform/run.sh", root / "test/terraform/run.sh")
        self.p15.inventory(root)
        main = target / "main.tf"
        original = main.read_text()
        main.write_text(original.replace('resource "artifactory_distribution_public_key" "indented"', 'resource "artifactory_dropped" "indented"'))
        with self.assertRaises(AssertionError):
            self.p15.inventory(root)
        main.write_text(original)
        run = root / "test/terraform/run.sh"
        run.write_text(run.read_text().replace("apply_distribution_keys ;;", "true ;;"))
        with self.assertRaises(AssertionError):
            self.p15.inventory(root)


if __name__ == "__main__":
    unittest.main()
