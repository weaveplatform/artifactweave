"""Qualify the pinned P15 provider resources against the server's trusted key store.

--inventory ROOT   the scenario declares exactly the P15 resources, the Makefile and
                   run.sh run it, and the provider is pinned at 12.11.14
--step STEP        record a step the driver took (P15_LEDGER)
--check            GET /artifactory/api/security/keys/trusted holds each alias with the
                   fingerprint computed from its input and the key text as sent
--deleted          no scenario alias remains
--complete ROOT MIRROR WORK COVERAGE SCENARIO...
                   fail a run of the scenario that skipped a step, then write
                   sanitized evidence beside the coverage
"""

import base64
import hashlib
import json
import os
from pathlib import Path
import re
import sys
from urllib.error import HTTPError
from urllib.request import ProxyHandler, Request, build_opener

SCENARIO = "deploy/artifactweave/terraform/distribution-keys"
RESOURCES = ["artifactory_distribution_public_key"]
# The scenario's two instances: the plain key, and the one whose armour main.tf
# indents with tabs, which the provider strips before sending.
INSTANCES = {"plain": "TF_VAR_public_key", "indented": "TF_VAR_indented_public_key"}
STEPS = ["apply", "plan", "check", "import", "import-plan", "destroy", "deleted"]


def alias(name):
    return os.environ.get("TF_VAR_alias_prefix", "tf-distribution") + "-" + name


def request(path):
    token = os.environ["TF_VAR_access_token"]
    req = Request(os.environ["TF_VAR_url"] + path, headers={"Authorization": "Bearer " + token})
    try:
        with build_opener(ProxyHandler({})).open(req, timeout=15) as response:
            status, payload = response.status, response.read((4 << 20) + 1)
    except HTTPError as error:
        status, payload = error.code, error.read((4 << 20) + 1)
    assert len(payload) <= 4 << 20, "trusted key list exceeded bound"
    assert token.encode() not in payload, "response disclosed caller credential"
    assert status == 200, f"GET {path}: status {status}"
    return json.loads(payload)


def trusted():
    keys = request("/artifactory/api/security/keys/trusted")["keys"]
    assert isinstance(keys, list), "keys is not a list"
    return {row["alias"]: row for row in keys}


def fingerprint(armoured):
    """The v4 fingerprint of an armoured public key's primary key: SHA-1 over
    0x99, the two-byte body length and the public key packet body (RFC 4880
    12.2), computed here so the check does not trust the server's parser."""
    lines = armoured.strip().splitlines()
    assert lines[0] == "-----BEGIN PGP PUBLIC KEY BLOCK-----", "input is not public key armour"
    body = []
    for line in lines[lines.index("") + 1:]:
        if line.startswith("=") or line.startswith("-----END"):
            break
        body.append(line)
    data = base64.b64decode("".join(body))
    tag = data[0]
    assert tag & 0x80, "not an OpenPGP packet"
    if tag & 0x40:  # new format
        assert tag & 0x3F == 6, "first packet is not a public key"
        first = data[1]
        if first < 192:
            length, start = first, 2
        elif first < 224:
            length, start = ((first - 192) << 8) + data[2] + 192, 3
        else:
            assert first == 255, "partial length on a key packet"
            length, start = int.from_bytes(data[2:6], "big"), 6
    else:  # old format
        assert (tag >> 2) & 0x0F == 6, "first packet is not a public key"
        size = [1, 2, 4][tag & 3]
        length, start = int.from_bytes(data[1:1 + size], "big"), 1 + size
    packet = data[start:start + length]
    assert packet[0] == 4, "not a version 4 key"
    return hashlib.sha1(b"\x99" + len(packet).to_bytes(2, "big") + packet).hexdigest()


def record(step):
    with Path(os.environ["P15_LEDGER"]).open("a") as out:
        for resource in RESOURCES:
            out.write(json.dumps({"resource": resource, "step": step}) + "\n")


def check():
    stored = trusted()
    for name, variable in INSTANCES.items():
        sent = os.environ[variable].replace("\t", "")
        row = stored.get(alias(name))
        assert row is not None, f"{alias(name)} is not trusted"
        assert row["key"] == sent, f"{alias(name)}: the stored key is not the key the provider sent"
        assert row["fingerprint"] == fingerprint(sent), f"{alias(name)}: fingerprint {row['fingerprint']}"
        assert re.fullmatch(r"[0-9a-f]{32}", row["kid"]), f"{alias(name)}: kid {row['kid']!r}"
        assert row.get("issued_on"), f"{alias(name)}: no issued_on"
        assert row.get("issued_by") == "artifactweave Terraform fixture <terraform-fixture@example.invalid>", \
            f"{alias(name)}: issued_by {row.get('issued_by')!r}"
        assert "valid_until" not in row, f"{alias(name)}: a key that never expires reports valid_until"
    record("check")
    print("artifactory_distribution_public_key: both keys trusted with their fingerprints and exact key text")


def deleted():
    stored = trusted()
    left = [alias(name) for name in INSTANCES if alias(name) in stored]
    assert not left, f"destroy left trusted keys {left}"
    record("deleted")
    print("artifactory_distribution_public_key: destroy left no scenario key")


def inventory(root):
    fixture = root / SCENARIO
    declared = re.findall(r'^resource "([^"]+)"', (fixture / "main.tf").read_text(), re.M)
    assert set(declared) == set(RESOURCES) and len(declared) == len(INSTANCES), \
        f"P15 scenario declares {declared}"
    assert "\t" + SCENARIO in (root / "Makefile").read_text(), "P15 scenario omitted from TERRAFORM_SCENARIOS"
    assert f"{SCENARIO}) apply_distribution_keys ;;" in (root / "test/terraform/run.sh").read_text()
    assert 'version = "12.11.14"' in (fixture / "versions.tf").read_text()
    assert 'version     = "12.11.14"' in (fixture / ".terraform.lock.hcl").read_text()
    print("P15 provider inventory: artifactory_distribution_public_key pinned at 12.11.14")


def complete(root, mirror, work, coverage, scenarios):
    if SCENARIO not in scenarios:
        return
    recorded = {}
    for line in Path(os.environ["P15_LEDGER"]).read_text().splitlines():
        row = json.loads(line)
        recorded.setdefault(row["resource"], []).append(row["step"])
    assert set(recorded) == set(RESOURCES), "P15 ledger names other resources"
    for resource in RESOURCES:
        assert recorded[resource] == STEPS, f"{resource}: incomplete or duplicated qualification steps"
    evidence = {
        "application_commit": os.environ.get("TERRAFORM_APPLICATION_COMMIT", ""),
        "terraform_version": os.environ.get("TERRAFORM_CLI_VERSION", ""),
        "provider_version": "12.11.14",
        "resources": {resource: {"instances": sorted(INSTANCES), "steps": recorded[resource],
                                 "imported_by_alias": ["plain"]} for resource in RESOURCES},
        "provider_zips": {path.name: hashlib.sha256(path.read_bytes()).hexdigest()
                          for path in sorted(mirror.rglob("*artifactory*.zip"))},
        "scenario": {path.name: hashlib.sha256(path.read_bytes()).hexdigest()
                     for path in sorted((root / SCENARIO).iterdir())
                     if path.suffix == ".tf" or path.name == ".terraform.lock.hcl"},
        "inputs": {name: hashlib.sha256((root / name).read_bytes()).hexdigest()
                   for name in ["test/terraform/run.sh", "test/terraform/check-p15.py", "tools/gpgkey/main.go"]},
    }
    serialized = json.dumps(evidence, indent=2, sort_keys=True) + "\n"
    token = os.environ.get("TF_VAR_access_token", "")
    assert not token or token not in serialized, "credential in public provider evidence"
    coverage.mkdir(parents=True, exist_ok=True)
    (coverage / "p15-provider-evidence.json").write_text(serialized)
    print("P15 provider qualification: artifactory_distribution_public_key PASS")


if __name__ == "__main__":
    args = sys.argv[1:]
    if args[:1] == ["--inventory"] and len(args) == 2:
        inventory(Path(args[1]))
    elif args[:1] == ["--step"] and len(args) == 2:
        record(args[1])
    elif args == ["--check"]:
        check()
    elif args == ["--deleted"]:
        deleted()
    elif args[:1] == ["--complete"] and len(args) >= 5:
        complete(*(Path(x) for x in args[1:5]), args[5:])
    else:
        sys.exit("usage: check-p15.py --inventory ROOT | --step STEP | --check | --deleted | "
                 "--complete ROOT MIRROR WORK COVERAGE SCENARIO...")
