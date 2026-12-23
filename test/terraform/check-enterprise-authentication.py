"""Qualify the four enterprise authentication settings resources through the server's answers.

platform_saml_settings, artifactory_oauth_settings, platform_crowd_settings and
platform_http_sso_settings are each read back by the provider from the same
endpoint it wrote, so an empty plan alone would accept a server that echoed
every write. Each check therefore asks the server's own settings endpoints
what is stored, compares the fields the scenario sets, and requires that no
answer carries the Crowd application password or the OAuth client secret,
which the server keeps sealed and write-only. All four stay disabled: this
proves the settings lifecycle, and each provider's sign-in has its own proof.
Only the isolated runner's loopback application is contacted.

--import-plan reads the JSON of a plan made over freshly imported state. The
Crowd password and the OAuth client secret are never returned by the server,
so an import cannot recover them; the providers keep them from state, and a
plan after an import therefore may differ in exactly those two attributes and
in nothing else.
"""

import json
import os
from pathlib import Path
import re
import sys
from urllib.error import HTTPError
from urllib.parse import urlsplit
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener


SCENARIO = "deploy/artifactweave/terraform/enterprise-authentication"
RESOURCES = [
    "platform_saml_settings.this",
    "artifactory_oauth_settings.this",
    "platform_crowd_settings.this",
    "platform_http_sso_settings.this",
]
# What an import plan may change: the write-only secret of each resource.
IMPORT_SECRETS = {
    "platform_crowd_settings.this": "password",
    "artifactory_oauth_settings.this": "client_secret",
}
SECRET_ENV = ["TF_VAR_crowd_password", "TF_VAR_oauth_client_secret"]
# The values main.tf takes with and without var.update.
SAML_LOGIN = {"created": "https://idp.example.invalid/sso", "updated": "https://idp.example.invalid/sso/v2"}
OAUTH_AUTH = {
    "created": "https://github.example.invalid/login/oauth/authorize",
    "updated": "https://github.example.invalid/login/oauth/authorize/v2",
}
CROWD_INTERVAL = {"created": 0, "updated": 5}
HTTP_SSO_PROFILE = {"created": False, "updated": True}
CROWD_URL = "https://crowd.example.invalid/crowd"


def inventory(root):
    fixture = root / SCENARIO
    declarations = re.findall(r'^resource "([^"]+)" "([^"]+)"', (fixture / "main.tf").read_text(), re.M)
    assert [".".join(d) for d in declarations] == RESOURCES, "the scenario must manage exactly the four settings resources"
    runner = (root / "test/terraform/run.sh").read_text()
    versions = (fixture / "versions.tf").read_text()
    locked = (fixture / ".terraform.lock.hcl").read_text()
    for provider, pin in [("artifactory", "ARTIFACTORY_VERSION"), ("platform", "PLATFORM_VERSION")]:
        block = re.search(provider + r'\s*=\s*\{([^}]+)\}', versions)
        assert block and f'"jfrog/{provider}"' in block.group(1), f"{provider} provider missing"
        version = re.search(r'version\s*=\s*"([0-9.]+)"', block.group(1)).group(1)
        lock = re.search(r'provider "registry.terraform.io/jfrog/' + provider + r'" \{(.*?)\n\}', locked, re.S)
        lock_version = re.search(r'version\s*=\s*"([0-9.]+)"', lock.group(1)) if lock else None
        assert lock_version and lock_version.group(1) == version, f"{provider} provider lock missing or changed"
        release = re.search(r'^' + pin + r'=([0-9.]+)$', runner, re.M)
        assert release and release.group(1) == version, f"{provider} release pin missing from provider mirror"
    makefile = (root / "Makefile").read_text()
    scenarios = re.search(r'^TERRAFORM_SCENARIOS\s*\?=.*?(?=\n\n)', makefile, re.M | re.S)
    assert scenarios and SCENARIO in scenarios.group(), "enterprise authentication omitted from required provider scenarios"
    assert SCENARIO + ") apply_enterprise_authentication ;;" in runner, "enterprise authentication scenario has no native apply steps"
    for mode in ["--inventory", "--check", "--deleted", "--secrets", "--import-plan"]:
        assert 'python3 -I "$here/check-enterprise-authentication.py" ' + mode in runner, \
            "enterprise authentication runner omits its inventory call or a required effect, deletion, secret or import check"
    for address in RESOURCES:
        print(address)


class NoRedirects(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def request(path):
    base = os.environ["TF_VAR_url"]
    parsed = urlsplit(base)
    assert parsed.scheme == "http" and parsed.hostname == "127.0.0.1" and parsed.port, \
        "enterprise authentication proof requires the owned loopback application"
    req = Request(base + path, headers={"Authorization": "Bearer " + os.environ["TF_VAR_access_token"]})
    try:
        with build_opener(ProxyHandler({}), NoRedirects()).open(req, timeout=30) as response:
            return response.status, response.read(1 << 20)
    except HTTPError as error:
        return error.code, error.read(1 << 20)


def secrets():
    values = [os.environ.get(name, "") for name in SECRET_ENV]
    assert all(values), "the Crowd password and OAuth client secret must be exported"
    return values


def get(path):
    """The JSON a settings endpoint answers with, which must hold no secret."""
    status, body = request(path)
    assert status == 200, f"GET {path}: status {status}"
    for secret in secrets():
        assert secret.encode() not in body, f"GET {path} returned a write-only secret"
    return json.loads(body)


def check(phase):
    assert phase in ("created", "updated"), "expected created|updated"
    saml = get("/access/api/v1/saml/Default")
    expected = {
        "enable_integration": False, "login_url": SAML_LOGIN[phase],
        "certificate": os.environ["TF_VAR_saml_certificate"],
        "service_provider_name": "https://artifactweave.example.invalid/saml/sp",
    }
    assert {k: saml.get(k) for k in expected} == expected, f"SAML Default read back {saml}"
    oauth = get("/artifactory/api/oauth")
    providers = oauth.get("providers")
    assert oauth.get("enabled") is False and isinstance(providers, list) and len(providers) == 1, f"OAuth read back {oauth}"
    provider = providers[0]
    assert (provider.get("name"), provider.get("providerType"), provider.get("authUrl")) == \
        ("tf-github", "github", OAUTH_AUTH[phase]), f"OAuth provider read back {provider}"
    crowd = get("/access/api/v1/crowd")
    expected = {
        "enable_integration": False, "server_url": CROWD_URL, "application_name": "tf-crowd",
        "session_validation_interval": CROWD_INTERVAL[phase],
    }
    assert {k: crowd.get(k) for k in expected} == expected, f"Crowd read back {crowd}"
    http_sso = get("/access/api/v1/httpsso")
    expected = {
        "http_sso_proxied": False, "remote_user_request_variable": "REMOTE_USER",
        "allow_user_to_access_profile": HTTP_SSO_PROFILE[phase],
    }
    assert {k: http_sso.get(k) for k in expected} == expected, f"HTTP SSO read back {http_sso}"
    print(f"enterprise-authentication --check {phase}: PASS")


def deleted():
    # SAML's Delete removes the setting.
    status, _ = request("/access/api/v1/saml/Default")
    assert status == 404, f"SAML Default after destroy: status {status}"
    # OAuth's Delete patches the integration off with no provider.
    oauth = get("/artifactory/api/oauth")
    assert oauth.get("enabled") is False and oauth.get("providers") == [], f"OAuth after destroy: {oauth}"
    # Crowd's and HTTP SSO's Deletes send nothing and warn, so both keep the
    # values of the second apply.
    crowd = get("/access/api/v1/crowd")
    assert (crowd.get("server_url"), crowd.get("session_validation_interval")) == (CROWD_URL, CROWD_INTERVAL["updated"]), \
        f"Crowd after destroy: {crowd}"
    http_sso = get("/access/api/v1/httpsso")
    assert (http_sso.get("remote_user_request_variable"), http_sso.get("allow_user_to_access_profile")) == \
        ("REMOTE_USER", HTTP_SSO_PROFILE["updated"]), f"HTTP SSO after destroy: {http_sso}"
    print("enterprise-authentication --deleted: PASS")


def scan_secrets(paths):
    values = [s.encode() for s in secrets()]
    scanned = 0
    for path in paths:
        root = Path(path)
        assert root.exists(), f"{root} does not exist"
        files = [f for f in sorted(root.rglob("*")) if f.is_file()] if root.is_dir() else [root]
        for f in files:
            data = f.read_bytes()
            scanned += 1
            for secret in values:
                assert secret not in data, f"a write-only secret is in {f}"
    assert scanned, "no file was scanned"
    print(f"enterprise-authentication --secrets: PASS ({scanned} files)")


def differing(before, after, path=()):
    """The paths at which two JSON values differ."""
    if isinstance(before, dict) and isinstance(after, dict):
        found = []
        for key in sorted(set(before) | set(after)):
            found += differing(before.get(key), after.get(key), path + (key,))
        return found
    if isinstance(before, list) and isinstance(after, list) and len(before) == len(after):
        found = []
        for i, (b, a) in enumerate(zip(before, after)):
            found += differing(b, a, path + (i,))
        return found
    return [] if before == after else [path]


def unknown(marks, path=()):
    """The paths a plan's after_unknown marks as unknown (true)."""
    if marks is True:
        return [path]
    if isinstance(marks, dict):
        return [p for k, v in sorted(marks.items()) for p in unknown(v, path + (k,))]
    if isinstance(marks, list):
        return [p for i, v in enumerate(marks) for p in unknown(v, path + (i,))]
    return []


def import_plan(plan_file):
    plan = json.loads(Path(plan_file).read_text())
    changed = []
    for change in plan.get("resource_changes", []):
        actions = change["change"]["actions"]
        if actions in (["no-op"], ["read"]):
            continue
        address = change["address"]
        assert actions == ["update"] and address in IMPORT_SECRETS, \
            f"the import plan changes {address} ({'/'.join(actions)}), which only a secret may differ"
        before, after = change["change"]["before"], change["change"]["after"]
        paths = differing(before, after)
        # after_unknown marks the attributes the plan cannot know yet.
        paths += unknown(change["change"].get("after_unknown"))
        for path in paths:
            assert path and path[-1] == IMPORT_SECRETS[address], \
                f"the import plan changes {address} at {'.'.join(map(str, path))}, which is not its write-only secret"
        changed.append(address)
    print(f"enterprise-authentication --import-plan: PASS ({len(changed)} resources differ only in a write-only secret)")


if __name__ == "__main__":
    if len(sys.argv) == 3 and sys.argv[1] == "--inventory":
        inventory(Path(sys.argv[2]))
    elif len(sys.argv) == 3 and sys.argv[1] == "--check":
        check(sys.argv[2])
    elif len(sys.argv) == 2 and sys.argv[1] == "--deleted":
        deleted()
    elif len(sys.argv) >= 3 and sys.argv[1] == "--secrets":
        scan_secrets(sys.argv[2:])
    elif len(sys.argv) == 3 and sys.argv[1] == "--import-plan":
        import_plan(sys.argv[2])
    else:
        raise SystemExit("expected --inventory ROOT, --check created|updated, --deleted, --secrets PATH... or --import-plan FILE")
