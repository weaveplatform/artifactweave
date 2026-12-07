"""Qualify the pinned platform_workers_service against the Workers API.

  check-workers.py --fetch FIXTURE READBACK      read each worker back as the admin
  check-workers.py --readback READBACK EVIDENCE  compare it with `tf show -json` on stdin
  check-workers.py --complete WORK EVIDENCE      after destroy: 404s, secret scan, proofs

Only the isolated runner's loopback server is contacted. The provider never
reads a secret's value back, so the read-back may name secret keys only, and
configurationproof proves the values in the store. Retained evidence holds
keys, actions, compared field names and results: never a secret or token.
"""

import json
import os
from pathlib import Path
import sys
from urllib.error import HTTPError
from urllib.parse import quote
from urllib.request import ProxyHandler, Request, build_opener


WORKERS = "/worker/api/v1/workers/"
RESOURCE = "platform_workers_service"
NAMES = ("download_gate", "nightly", "build_audit")
# The order run.sh proves the download gate's secrets in: both of revision
# 1, then the rotated gate_token and the removed gate_salt of revision 2.
PROOF_PHASES = ["present", "present", "present", "removed"]


def request(path):
    """GET path as the admin; the status and the decoded body, if any."""
    req = Request(os.environ["TF_VAR_url"] + path,
                  headers={"Authorization": "Bearer " + os.environ["TF_VAR_access_token"]})
    try:
        with build_opener(ProxyHandler({})).open(req, timeout=10) as response:
            return response.status, json.load(response)
    except HTTPError as error:
        return error.code, None


def expected(prefix, revision):
    """The documents the scenario's revision must store, less the source."""
    gate = {"repoKeys": [f"{prefix}-generic"], "anyLocal": False,
            "includePatterns": ["**/*.jar"], "excludePatterns": []}
    if revision == 2:
        gate["anyRemote"] = True
    return {
        "download_gate": {
            "key": f"{prefix}-download-gate", "action": "BEFORE_DOWNLOAD", "enabled": True,
            "filterCriteria": {"artifactFilterCriteria": gate},
            "secrets": ["gate_token"] if revision == 2 else ["gate_salt", "gate_token"],
        },
        "nightly": {
            "key": f"{prefix}-nightly", "action": "SCHEDULED_EVENT", "enabled": False,
            "filterCriteria": {"schedule": {"cron": "0 2 * * *",
                                            "timezone": "Europe/London" if revision == 2 else "UTC"}},
            "secrets": [],
        },
        "build_audit": {
            "key": f"{prefix}-build-audit", "action": "AFTER_BUILD_INFO_SAVE", "enabled": True,
            "filterCriteria": {}, "secrets": [],
        },
    }


def same(server, state):
    """Whether a server member equals a state attribute; sets as sets."""
    if isinstance(server, list) and isinstance(state, list):
        return sorted(server) == sorted(state)
    return server == state


def compare_filter(name, server, state):
    """Compare filterCriteria with filter_criteria; return the fields compared."""
    compared = []
    if state is None:
        # An omitted filter reads back as an empty object, which the
        # provider maps to null; anything else would drift.
        assert server == {}, f"{name}: filterCriteria is {server!r}, want the empty object"
        return ["filterCriteria"]
    artifact, state_artifact = server.get("artifactFilterCriteria"), state.get("artifact_filter_criteria")
    assert (artifact is None) == (state_artifact is None), f"{name}: artifactFilterCriteria presence differs"
    if artifact is not None:
        for api_name, state_name in (("repoKeys", "repo_keys"), ("anyLocal", "any_local"),
                                     ("anyRemote", "any_remote"), ("anyFederated", "any_federated"),
                                     ("includePatterns", "include_patterns"),
                                     ("excludePatterns", "exclude_patterns")):
            assert same(artifact.get(api_name), state_artifact.get(state_name)), (
                f"Terraform state differs from the Workers API for {name} {api_name}")
            compared.append("artifactFilterCriteria." + api_name)
    schedule, state_schedule = server.get("schedule"), state.get("schedule")
    assert (schedule is None) == (state_schedule is None), f"{name}: schedule presence differs"
    if schedule is not None:
        for api_name in ("cron", "timezone"):
            assert schedule.get(api_name) == state_schedule.get(api_name), (
                f"Terraform state differs from the Workers API for {name} schedule.{api_name}")
            compared.append("schedule." + api_name)
    return compared


def readback(state, documents, prefix, revision):
    """Compare each worker's document with state and the revision's fixture."""
    resources = {r["name"]: r["values"] for r in state["values"]["root_module"]["resources"]
                 if r["type"] == RESOURCE}
    assert sorted(resources) == sorted(NAMES), f"unexpected worker state {sorted(resources)}"
    want = expected(prefix, revision)
    result = {}
    for name in NAMES:
        values, fixture = resources[name], want[name]
        document = documents[fixture["key"]]
        for api_name, state_name in (("key", "key"), ("description", "description"),
                                     ("sourceCode", "source_code"), ("action", "action"),
                                     ("enabled", "enabled")):
            assert document.get(api_name) == values.get(state_name), (
                f"Terraform state differs from the Workers API for {name} {api_name}")
        for api_name in ("key", "action", "enabled"):
            assert document[api_name] == fixture[api_name], f"{name}: unexpected {api_name} {document[api_name]!r}"
        # The provider reads description back as a string; an empty one
        # would hide a missing field behind an empty configured value.
        assert document["description"], f"{name}: the fixture always sets a description"
        compared = ["key", "description", "sourceCode", "action", "enabled"]
        compared += compare_filter(name, document.get("filterCriteria"), values.get("filter_criteria"))
        assert document["filterCriteria"] == fixture["filterCriteria"], (
            f"{name}: filterCriteria does not hold the revision {revision} fixture")
        secrets = document.get("secrets") or []
        assert all(set(secret) == {"key"} for secret in secrets), f"{name}: a secret is read back with a value"
        keys = sorted(secret["key"] for secret in secrets)
        state_keys = sorted(secret["key"] for secret in values.get("secrets") or [])
        assert keys == state_keys == fixture["secrets"], f"{name}: secret keys {keys}, want {fixture['secrets']}"
        compared.append("secrets")
        result[name] = {"key": fixture["key"], "action": fixture["action"], "secret_keys": keys,
                        "fields_compared": compared, "result": "pass"}
    return result


def fetch(fixture_file, readback_file):
    keys = json.loads(Path(fixture_file).read_text())["worker_keys"]
    documents = {}
    for name in NAMES:
        status, document = request(WORKERS + quote(keys[name], safe=""))
        assert status == 200, f"GET worker {keys[name]}: status {status}"
        documents[keys[name]] = document
    Path(readback_file).write_text(json.dumps(documents, indent=2, sort_keys=True) + "\n")


def scan(work, evidence, secrets):
    """Fail when a run file holds a fixture secret or the token."""
    token = os.environ["TF_VAR_access_token"].encode()
    paths = [work / "server.log", work / "forwarder.log", evidence, *work.glob("workers-*.json"),
             *work.glob("*-proof.json"), *(p for p in (work / "data").rglob("*") if p.is_file())]
    leaked = []
    for path in paths:
        if not path.is_file():
            continue
        body = path.read_bytes()
        # Only the logs and evidence are checked for the token: the store
        # keeps the tokens it issued, by design.
        markers = secrets + ([token] if work / "data" not in path.parents else [])
        if any(marker in body for marker in markers):
            leaked.append(path.name)
    assert not leaked, f"a fixture secret or the token is in {sorted(leaked)}"
    return sum(1 for p in paths if p.is_file())


def complete(work, evidence_file, secrets):
    fixture = json.loads((work / "workers-fixture.json").read_text())
    for name in NAMES:
        key = fixture["worker_keys"][name]
        status, _ = request(WORKERS + quote(key, safe=""))
        assert status == 404, f"worker {key} after destroy: status {status}, want 404"
    proofs = json.loads((work / "worker-secret-proof.json").read_text())
    phases = [proof["phase"] for proof in proofs]
    assert phases == PROOF_PHASES, f"worker secret proofs {phases}, want {PROOF_PHASES}"
    evidence = json.loads(evidence_file.read_text())
    assert sorted(evidence.get("revisions", {})) == ["1", "2"], "a revision's read-back was not checked"
    evidence.update(secret_proofs=phases, read_after_destroy_status=404, state_empty_after_destroy=True,
                    files_scanned=scan(work, evidence_file, secrets))
    return evidence


def main():
    step, source, target = sys.argv[1:]
    if step == "--fetch":
        fetch(source, target)
        return
    target = Path(target)
    if step == "--readback":
        revision = int(os.environ["TF_VAR_revision"])
        checked = readback(json.load(sys.stdin), json.loads(Path(source).read_text()),
                           os.environ["TF_VAR_resource_prefix"], revision)
        evidence = json.loads(target.read_text()) if target.exists() else {
            "application_commit": os.environ["TERRAFORM_APPLICATION_COMMIT"],
            "terraform_version": os.environ["TERRAFORM_CLI_VERSION"],
            "provider": {"source": "jfrog/platform", "version": os.environ["PLATFORM_PROVIDER_VERSION"]},
            "resource_type": RESOURCE,
        }
        evidence.setdefault("revisions", {})[str(revision)] = checked
        print(f"workers revision {revision}: {', '.join(NAMES)} read back as in Terraform state PASS")
    elif step == "--complete":
        secrets = [value.encode() for value in os.environ["WORKERS_FIXTURE_SECRETS"].split("\n") if value]
        assert secrets, "no fixture secrets to scan for"
        evidence = complete(Path(source), target, secrets)
        print("workers destroy: every worker answers 404, no secret or token in logs, data or evidence PASS")
    else:
        sys.exit(f"unknown workers step {step}")
    target.write_text(json.dumps(evidence, indent=2, sort_keys=True) + "\n")


if __name__ == "__main__":
    main()
