"""Check the pinned archive provider's state and retain allowlisted evidence."""

import json
import os
from pathlib import Path
import sys


ADDRESS = "artifactory_archive_policy.packages"
POLICIES = "/artifactory/api/archive/v2/packages/policies/"


def compare(policy, state, fields):
    evidence = {}
    for api_name, state_name, expected in fields:
        server_value = policy[api_name]
        assert json.dumps(server_value, sort_keys=True) == json.dumps(expected, sort_keys=True), (
            f"archive API returned an unexpected value for {api_name}"
        )
        assert json.dumps(state[state_name], sort_keys=True) == json.dumps(server_value, sort_keys=True), (
            f"Terraform state differs from the archive API for {api_name}"
        )
        evidence[api_name] = server_value
    return evidence


def readback(state, policy, key, repository):
    resources = state["values"]["root_module"]["resources"]
    assert [resource["address"] for resource in resources] == [ADDRESS], "unexpected archive fixture state"
    values = resources[0]["values"]
    document = compare(policy, values, (
        ("key", "key", key),
        ("description", "description", "Archive older fixture Maven packages"),
        ("cronExp", "cron_expression", "0 0 2 1 1 ? 2099"),
        ("durationInMinutes", "duration_in_minutes", 17),
        ("enabled", "enabled", True),
        ("skipTrashcan", "skip_trashcan", False),
    ))
    assert policy.get("projectKey") in (None, "") and values.get("project_key") is None, (
        "expected a global archive policy"
    )
    criteria = policy["searchCriteria"]
    state_criteria = values["search_criteria"]
    document["searchCriteria"] = compare(criteria, state_criteria, (
        ("packageTypes", "package_types", ["maven"]),
        ("repos", "repos", [repository]),
        ("includedPackages", "included_packages", ["org.example:archive-*"]),
        ("excludedPackages", "excluded_packages", ["org.example:archive-keep"]),
        ("includeAllProjects", "include_all_projects", False),
        ("includedProjects", "included_projects", ["default"]),
        ("createdBeforeInDays", "created_before_in_days", 37),
        ("includedProperties", "included_properties", {"archive.fixture": ["eligible"]}),
    ))
    for api_name, state_name in (
        ("createdBeforeInMonths", "created_before_in_months"),
        ("lastDownloadedBeforeInDays", "last_downloaded_before_in_days"),
        ("lastDownloadedBeforeInMonths", "last_downloaded_before_in_months"),
        ("keepLastNVersions", "keep_last_n_versions"),
        ("excludedRepos", "excluded_repos"),
        ("excludedProperties", "excluded_properties"),
    ):
        assert criteria.get(api_name) is None and state_criteria.get(state_name) is None, (
            f"omitted archive criterion {api_name} acquired a value"
        )
    return document


def lifecycle(log, key):
    path = POLICIES + key
    requests = []
    for line in log:
        try:
            row = json.loads(line)
        except ValueError:
            continue
        if isinstance(row, dict) and row.get("msg") == "request" and row.get("path") in (path, path + "/enablement"):
            requests.append((row["method"], row["path"], row["status"]))

    assert requests[:2] == [("POST", path, 201), ("POST", path + "/enablement", 200)], (
        "expected the provider to create and separately enable the smart policy"
    )
    # The provider's create readback, the independent API read and the
    # refreshed plan each read the same policy before it is deleted.
    reads = requests[2:-2]
    assert len(reads) >= 3 and all(event == ("GET", path, 200) for event in reads), (
        "expected successful reads after enablement and before deletion"
    )
    assert requests[-2:] == [("DELETE", path, 200), ("GET", path, 404)], (
        "expected provider delete HTTP 200 and post-destroy read HTTP 404"
    )
    return {"create_status": 201, "enablement_status": 200, "delete_status": 200, "read_after_destroy_status": 404}


def main():
    step, source, target = sys.argv[1:]
    source, target = Path(source), Path(target)
    key = os.environ["TF_VAR_policy_key"]
    if step == "--readback":
        document = readback(json.load(sys.stdin), json.loads(source.read_text()), key, os.environ["TF_VAR_repository_key"])
        evidence = {
            "application_commit": os.environ["TERRAFORM_APPLICATION_COMMIT"],
            "terraform_version": os.environ["TERRAFORM_CLI_VERSION"],
            "provider": {"source": "jfrog/artifactory", "version": os.environ["ARTIFACTORY_PROVIDER_VERSION"]},
            "resource_address": ADDRESS,
            "policy_readback": document,
            "readback_matches_state": True,
        }
    elif step == "--complete":
        evidence = json.loads(target.read_text())
        with source.open() as log:
            evidence.update(lifecycle(log, key))
        evidence.update(refreshed_plan_exit_code=0, state_empty_after_destroy=True)
    else:
        sys.exit(f"unknown archive evidence step {step}")
    target.write_text(json.dumps(evidence, indent=2, sort_keys=True) + "\n")


if __name__ == "__main__":
    main()
