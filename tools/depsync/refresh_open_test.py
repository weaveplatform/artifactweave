import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import refresh_open


class MergeObjectTests(unittest.TestCase):
    def test_generated_conflict_preserves_both_branches_authored_inputs(self):
        self.merge_fixture(authored_conflict=False)

    def test_authored_dockerfile_conflict_is_never_resolved_wholesale(self):
        self.merge_fixture(authored_conflict=True)

    def merge_fixture(self, *, authored_conflict):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            def git(*args):
                return subprocess.check_output(["git", "-c", "core.hooksPath=/dev/null", *args], cwd=root)
            git("init", "-q")
            git("config", "user.name", "regression")
            git("config", "user.email", "regression@example.invalid")
            git("config", "commit.gpgsign", "false")
            lock = root / "docs/client-recipes/evidence-lock.json"
            lock.parent.mkdir(parents=True)
            lock.write_text('{"original": "hash"}\n')
            docker = root / "test/acceptance/clients/example.Dockerfile"
            docker.parent.mkdir(parents=True)
            docker.write_text("FROM old\n")
            git("add", "."); git("commit", "-qm", "base")
            ancestor = git("rev-parse", "HEAD").decode().strip()
            lock.write_text('{"main": "hash"}\n')
            (root / "main-input").write_text("main dependency\n")
            if authored_conflict:
                docker.write_text("FROM main\n")
            git("add", "."); git("commit", "-qm", "main")
            base = git("rev-parse", "HEAD").decode().strip()
            git("checkout", "-q", "--detach", ancestor)
            lock.write_text('{"pr": "hash"}\n')
            (root / "pr-input").write_text("PR dependency\n")
            if authored_conflict:
                docker.write_text("FROM pr\n")
            git("add", "."); git("commit", "-qm", "dependency")
            head = git("rev-parse", "HEAD").decode().strip()
            catalog = {"documents": {}, "recipes": {}}
            with patch.object(refresh_open, "ROOT", root), patch.object(refresh_open, "git", side_effect=git):
                if authored_conflict:
                    with self.assertRaisesRegex(refresh_open.AuthoredConflict, "example.Dockerfile"):
                        refresh_open.merged_tree(head, base, catalog)
                else:
                    tree = refresh_open.merged_tree(head, base, catalog)
                    self.assertEqual(b"main dependency\n", git("show", tree + ":main-input"))
                    self.assertEqual(b"PR dependency\n", git("show", tree + ":pr-input"))
                    self.assertEqual({"main": "hash"}, json.loads(git("show", tree + ":docs/client-recipes/evidence-lock.json")))
                    self.assertEqual(head, git("rev-parse", "HEAD").decode().strip())
                    self.assertEqual(b"", git("status", "--porcelain"))


class RecipeConflictTests(unittest.TestCase):
    path = "docs/client-recipes/src/npm.json"
    catalog = {"documents": {}, "recipes": {"npm": "generated client"}}

    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.git("init", "-q")
        self.git("config", "user.name", "regression")
        self.git("config", "user.email", "regression@example.invalid")
        self.git("config", "commit.gpgsign", "false")
        self.git("config", "core.filemode", "false")
        self.recipe = self.root / self.path
        self.recipe.parent.mkdir(parents=True)
        self.enterContext(patch.object(refresh_open, "ROOT", self.root))
        self.enterContext(patch.object(refresh_open, "git", side_effect=self.git))

    def git(self, *args):
        return subprocess.check_output(["git", "-c", "core.hooksPath=/dev/null", *args], cwd=self.root)

    def commit(self, message, client, *, auth="Use the native login.", executable=False):
        self.recipe.write_text(json.dumps({"schema": 1, "type": "npm", "client": client,
                                          "version_sources": ["bundled", "held"], "auth": auth}, indent=2) + "\n")
        self.git("add", ".")
        if executable:
            self.git("update-index", "--chmod=+x", self.path)
        self.git("commit", "-qm", message)
        return self.git("rev-parse", "HEAD").decode().strip()

    def branches(self, *, incoming_auth="Use the native login.", current_auth="Use the native login.",
                 executable=False):
        ancestor = self.commit("common ancestor", "old bundled and held")
        (self.root / "bundled").write_text("new bundled pin")
        current = self.commit("main", "new bundled", auth=current_auth, executable=executable)
        self.git("checkout", "-q", "--detach", ancestor)
        (self.root / "held").write_text("new held pin")
        incoming = self.commit("dependency", "new held", auth=incoming_auth)
        return incoming, current

    def test_label_only_conflict_seeds_valid_recipe_and_keeps_both_inputs(self):
        head, base = self.branches()
        tree = refresh_open.merged_tree(head, base, self.catalog)
        self.assertEqual(self.git("show", base + ":" + self.path), self.git("show", tree + ":" + self.path))
        self.assertEqual(b"new bundled pin", self.git("show", tree + ":bundled"))
        self.assertEqual(b"new held pin", self.git("show", tree + ":held"))
        self.assertEqual(head, self.git("rev-parse", "HEAD").decode().strip())
        self.assertEqual(b"", self.git("status", "--porcelain"))

    def test_one_sided_authored_changes_in_a_conflicted_recipe_require_review(self):
        head, base = self.branches(current_auth="New instructions on main.")
        with self.assertRaisesRegex(refresh_open.AuthoredConflict, "authored recipe changes.*npm.json"):
            refresh_open.merged_tree(head, base, self.catalog)

    def test_overlapping_authored_changes_require_review(self):
        head, base = self.branches(current_auth="New instructions on main.",
                                   incoming_auth="Different instructions on the PR.")
        with self.assertRaisesRegex(refresh_open.AuthoredConflict, "authored recipe changes.*npm.json"):
            refresh_open.merged_tree(head, base, self.catalog)

    def test_uncataloged_json_conflict_requires_review(self):
        head, base = self.branches()
        with self.assertRaisesRegex(refresh_open.AuthoredConflict, "authored conflicts.*npm.json"):
            refresh_open.merged_tree(head, base, {"documents": {}, "recipes": {}})

    def test_changed_file_mode_requires_review(self):
        head, base = self.branches(executable=True)
        with self.assertRaisesRegex(refresh_open.AuthoredConflict, "regular non-executable file"):
            refresh_open.merged_tree(head, base, self.catalog)

    def test_ambiguous_merge_base_requires_review(self):
        head, base = self.branches()
        def git(*args):
            if args == ("merge-base", "--all", head, base):
                return b"ancestor-one\nancestor-two\n"
            return self.git(*args)
        with patch.object(refresh_open, "git", side_effect=git):
            with self.assertRaisesRegex(refresh_open.AuthoredConflict, "single common ancestor"):
                refresh_open.merged_tree(head, base, self.catalog)

    def test_invalid_or_ambiguous_recipe_data_requires_review(self):
        old = b'{"client":"old","schema":1,"auth":{"note":"use login"}}'
        current = old.replace(b'"old"', b'"main"')
        for incoming, message in (
            (b'{"client":"pr",}', "recipe conflict requires review"),
            (b'["client","pr"]', "expected a JSON object"),
            (b'{"schema":1,"auth":{"note":"use login"}}', "string client label"),
            (old.replace(b'"old"', b'1'), "string client label"),
            (old.replace(b'"old"', b'"pr","client":"second"'), "duplicate object member"),
            (old.replace(b'"note":"use login"', b'"note":"use login","note":"another"'), "duplicate object member"),
            (old.replace(b'"old"', b'"\xff"'), "recipe conflict requires review"),
            (current.replace(b'"main"', b'"pr"').replace(b'"schema":1', b'"schema":true'), "authored recipe changes"),
            (current.replace(b'"main"', b'"pr"').replace(b'"schema":1', b'"schema":1.0'), "expected an integer"),
            (current.replace(b'"main"', b'"pr"').replace(b'"schema":1', b'"schema":NaN'), "expected an integer"),
            (current, "independent client label changes"),
        ):
            with self.subTest(incoming=incoming):
                with patch.object(refresh_open, "recipe_blob", side_effect=[old, incoming, current]):
                    with self.assertRaisesRegex(refresh_open.AuthoredConflict, message):
                        refresh_open.recipe_seed(self.path, "head", "base", "ancestor")


class PublishGuardTests(unittest.TestCase):
    def test_moved_pr_or_main_never_commits_or_pushes(self):
        head, base = "a" * 40, "b" * 40
        pull = {"number": 1, "state": "open", "user": {"login": "dependabot[bot]"},
                "base": {"ref": "main"}, "head": {"sha": head, "ref": "dependabot/actions/update",
                "repo": {"full_name": "org/repo"}}}
        for moved_pr in [True, False]:
            current_pull = dict(pull, state="closed") if moved_pr else pull
            def api(endpoint, **kwargs):
                return [[{"filename": "go.mod", "status": "modified"}]] if endpoint.endswith("/files") else current_pull
            def git(*args):
                if args[0] == "fetch": return b""
                if args == ("rev-parse", "FETCH_HEAD"): return head.encode()
                if args[0] == "merge-base": return ("c" * 40).encode()
                self.fail("unexpected git publication: " + str(args))
            with patch.object(refresh_open, "api", side_effect=api), patch.object(refresh_open, "git", side_effect=git), \
                    patch.object(refresh_open, "merged_tree", return_value="tree"), \
                    patch.object(refresh_open, "render", return_value={}), \
                    patch.object(refresh_open, "replace_blobs", return_value="tree"), \
                    patch.object(refresh_open, "check_workflow_blobs"), \
                    patch.object(refresh_open, "current", return_value=False), \
                    patch.object(refresh_open.subprocess, "check_output") as publish:
                refresh_open.refresh_one("org/repo", "main", base, pull, "/trusted/renderer")
                publish.assert_not_called()

    def test_workflow_permission_boundary_allows_existing_blobs_only(self):
        for merged_blob in [b"head-blob", b"base-blob", b"combined-blob"]:
            def git(*args):
                if args[0] == "diff-tree": return b".github/workflows/quality-gate.yml\0"
                return {"head": b"head-blob", "base": b"base-blob", "tree": merged_blob}[args[1]]
            with patch.object(refresh_open, "git", side_effect=git):
                if merged_blob == b"combined-blob":
                    with self.assertRaisesRegex(refresh_open.AuthoredConflict, "Workflows write"):
                        refresh_open.check_workflow_blobs("tree", "head", "base")
                else:
                    refresh_open.check_workflow_blobs("tree", "head", "base")


if __name__ == "__main__":
    unittest.main()
