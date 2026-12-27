"""Qualify the pinned SCIM user and group resources through the server's answers.

platform_scim_user and platform_scim_group are each read back by the provider
from the same SCIM route it wrote, so an empty plan alone would accept a server
that echoed every write. Each check therefore reads every resource twice, once
through the SCIM API and once through the Access API, which is where the
identity service keeps what SCIM wrote, and compares the fields the scenario
sets. A user created through SCIM has no internal password, so both users must
report internal_password_disabled at every phase.
Only the isolated runner's loopback application is contacted.
"""

import json
import os
from pathlib import Path
import re
import sys
from urllib.error import HTTPError
from urllib.parse import urlsplit
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener


SCENARIO = "deploy/artifactweave/terraform/scim"
RESOURCES = [
    "platform_scim_user.first",
    "platform_scim_user.second",
    "platform_scim_group.this",
]
# The names and e-mail domain main.tf defaults to, which the run does not override.
FIRST, SECOND, GROUP = "tf-scim-alice", "tf-scim-bob", "tf-scim-developers"
DOMAIN = "example.test"
# The values main.tf takes with and without var.update.
FIRST_EMAIL = {"created": f"{FIRST}@{DOMAIN}", "updated": f"{FIRST}.updated@{DOMAIN}"}
SECOND_ACTIVE = {"created": True, "updated": False}
STATUS = {True: "enabled", False: "disabled"}
MEMBERS = {"created": [FIRST, SECOND], "updated": [FIRST]}
SCIM = "/access/api/v1/scim/v2"
ACCESS = "/access/api/v2"


def inventory(root):
    fixture = root / SCENARIO
    declarations = re.findall(r'^resource "([^"]+)" "([^"]+)"', (fixture / "main.tf").read_text(), re.M)
    assert [".".join(d) for d in declarations] == RESOURCES, "the scenario must manage exactly the two users and the group"
    runner = (root / "test/terraform/run.sh").read_text()
    versions = (fixture / "versions.tf").read_text()
    locked = (fixture / ".terraform.lock.hcl").read_text()
    block = re.search(r'platform\s*=\s*\{([^}]+)\}', versions)
    assert block and '"jfrog/platform"' in block.group(1), "platform provider missing"
    version = re.search(r'version\s*=\s*"([0-9.]+)"', block.group(1)).group(1)
    lock = re.search(r'provider "registry.terraform.io/jfrog/platform" \{(.*?)\n\}', locked, re.S)
    lock_version = re.search(r'version\s*=\s*"([0-9.]+)"', lock.group(1)) if lock else None
    assert lock_version and lock_version.group(1) == version, "platform provider lock missing or changed"
    release = re.search(r'^PLATFORM_VERSION=([0-9.]+)$', runner, re.M)
    assert release and release.group(1) == version, "platform release pin missing from provider mirror"
    makefile = (root / "Makefile").read_text()
    scenarios = re.search(r'^TERRAFORM_SCENARIOS\s*\?=.*?(?=\n\n)', makefile, re.M | re.S)
    assert scenarios and SCENARIO in scenarios.group(), "SCIM omitted from required provider scenarios"
    assert SCENARIO + ") apply_scim ;;" in runner, "SCIM scenario has no native apply steps"
    for mode in ["--inventory", "--check", "--deleted"]:
        assert 'python3 -I "$here/check-scim.py" ' + mode in runner, \
            "SCIM runner omits its inventory call or a required effect or deletion check"
    assert 'tf import -state="$state" platform_scim_group.this' in runner, "SCIM runner omits the group import"
    for address in RESOURCES:
        print(address)


class NoRedirects(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def request(path):
    base = os.environ["TF_VAR_url"]
    parsed = urlsplit(base)
    assert parsed.scheme == "http" and parsed.hostname == "127.0.0.1" and parsed.port, \
        "SCIM proof requires the owned loopback application"
    req = Request(base + path, headers={"Authorization": "Bearer " + os.environ["TF_VAR_access_token"]})
    try:
        with build_opener(ProxyHandler({}), NoRedirects()).open(req, timeout=30) as response:
            return response.status, response.read(1 << 20)
    except HTTPError as error:
        return error.code, error.read(1 << 20)


def get(path):
    status, body = request(path)
    assert status == 200, f"GET {path}: status {status}"
    return json.loads(body)


def scim_user(name):
    return get(f"{SCIM}/Users/{name}")


def access_user(name):
    return get(f"{ACCESS}/users/{name}")


def check_user(name, email, active):
    scim = scim_user(name)
    emails = scim.get("emails")
    assert scim.get("userName") == name and scim.get("id") == name, f"SCIM user {name} read back {scim}"
    assert scim.get("active") is active, f"SCIM user {name} active read back {scim}"
    assert isinstance(emails, list) and len(emails) == 1 and \
        (emails[0].get("value"), emails[0].get("primary")) == (email, True), f"SCIM user {name} emails read back {scim}"
    assert "password" not in scim, f"SCIM user {name} carries a password: {scim}"
    stored = access_user(name)
    assert stored.get("username") == name and stored.get("email") == email and \
        stored.get("status") == STATUS[active], f"Access user {name} read back {stored}"
    # A user created through SCIM has no password (owner decision 40).
    assert stored.get("internal_password_disabled") is True, f"Access user {name} can use an internal password: {stored}"
    print(f"scim: {name} internal_password_disabled=true")


def check_group(members):
    scim = get(f"{SCIM}/Groups/{GROUP}")
    assert scim.get("id") == GROUP and scim.get("displayName") == GROUP, f"SCIM group read back {scim}"
    listed = scim.get("members") or []
    assert sorted(m.get("value") for m in listed) == members and all(m.get("display") == m.get("value") for m in listed), \
        f"SCIM group members read back {scim}"
    stored = get(f"{ACCESS}/groups/{GROUP}")
    assert stored.get("name") == GROUP and sorted(stored.get("members") or []) == members, f"Access group read back {stored}"


def check(phase):
    assert phase in ("created", "updated"), "expected created|updated"
    check_user(FIRST, FIRST_EMAIL[phase], True)
    check_user(SECOND, f"{SECOND}@{DOMAIN}", SECOND_ACTIVE[phase])
    check_group(sorted(MEMBERS[phase]))
    print(f"scim --check {phase}: PASS")


def deleted():
    for path in [
        f"{SCIM}/Users/{FIRST}", f"{ACCESS}/users/{FIRST}",
        f"{SCIM}/Users/{SECOND}", f"{ACCESS}/users/{SECOND}",
        f"{SCIM}/Groups/{GROUP}", f"{ACCESS}/groups/{GROUP}",
    ]:
        status, _ = request(path)
        assert status == 404, f"GET {path} after destroy: status {status}"
    print("scim --deleted: PASS")


if __name__ == "__main__":
    if len(sys.argv) == 3 and sys.argv[1] == "--inventory":
        inventory(Path(sys.argv[2]))
    elif len(sys.argv) == 3 and sys.argv[1] == "--check":
        check(sys.argv[2])
    elif len(sys.argv) == 2 and sys.argv[1] == "--deleted":
        deleted()
    else:
        raise SystemExit("expected --inventory ROOT, --check created|updated or --deleted")
