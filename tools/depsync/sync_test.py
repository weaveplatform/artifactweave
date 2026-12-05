import json
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import unittest

import sync

# A download URL as the Dockerfiles and actions write it, up to the space,
# quote or backslash that ends it.
URL = re.compile(r"https?://[^\s\"'\\]+")

CLIENTS = "test/acceptance/clients/"

# Every pip install of a Python client (#1439, #1455): a loop over PyPI and then
# TUNA's mirror, each pass installing a whole hashed file. It builds no sdist, or
# builds one only from hashed build requirements: a build constraint, or, with
# --no-build-isolation, the ones an earlier hashed install put in the same venv.
INDEXES = "https://pypi.org/simple https://pypi.tuna.tsinghua.edu.cn/simple"
LOCKED_INSTALL = re.compile(
    r"for index in " + re.escape(INDEXES) + r"; do[\s\\]*"
    r"\S*pip\"? install --no-cache-dir (?:--root-user-action=ignore )?--require-hashes[\s\\]*"
    r"(?:--only-binary=:all:|--build-constraint \S+|--no-build-isolation)[\s\\]*"
    r"--index-url \"\$index\" -r (\S+) && break")
# A pip install that takes the build requirements of the venv it installs into,
# and the hashed file it installs.
NO_ISOLATION = re.compile(r"(\S*pip)\"? install [^\n]*--no-build-isolation[\s\\]*--index-url \S+ -r (\S+)")
PIP = re.compile(r"\bpip\"? (?:install|download)\b")
# One entry of a uv-written requirements file: the pin, then its hashes and
# the comments naming what needs it.
ENTRY = re.compile(r"([A-Za-z0-9][A-Za-z0-9._-]*)==(\S+) \\\n")
HASH = re.compile(r"--hash=sha256:[0-9a-f]{64}")


def normalize(name):
    return re.sub(r"[-_.]+", "-", name).lower()


def lock_problems(root):
    """Names each .txt file under the client images that lags its .in file
    or holds an entry without a SHA-256."""
    problems = []
    for source in sorted((root / CLIENTS).rglob("*requirements.in")):
        lock = source.with_suffix(".txt")
        label = str(lock.relative_to(root))
        if not lock.exists():
            problems.append(label + ": missing; run pip-lock.sh")
            continue
        locked = {}
        for entry in re.split(r"\n(?=[^\s#])", lock.read_text()):
            if entry.startswith("#") or not entry.strip():
                continue
            match = ENTRY.match(entry)
            if not match:
                problems.append(label + ": cannot read the entry " + entry.splitlines()[0])
                continue
            locked[normalize(match[1])] = match[2]
            if not HASH.search(entry):
                problems.append(label + ": " + match[1] + " has no SHA-256")
        for name, version in re.findall(r"^([A-Za-z0-9][A-Za-z0-9._-]*)==(\S+)$", source.read_text(), re.MULTILINE):
            if locked.get(normalize(name)) != version:
                problems.append(label + ": " + source.name + " pins " + name + "==" + version + " but the file has "
                                + str(locked.get(normalize(name))) + "; run pip-lock.sh")
    return problems


class ReferenceTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.catalog = json.loads(sync.CATALOG.read_text())
        paths = {pin["path"] for pin in self.catalog["pins"].values()}
        paths |= set(self.catalog["documents"]) | set(self.catalog["images"])
        paths |= {rule["path"] for rule in self.catalog["references"]}
        paths |= {"docs/client-recipes/src/" + name + ".json" for name in self.catalog["recipes"]}
        for name in paths:
            path = self.root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(sync.ROOT / name, path)
        sync.sync(self.root)
        self.values = sync.pins(self.root, self.catalog)

    def set_pin(self, name, value):
        source = self.catalog["pins"][name]
        path = self.root / source["path"]
        content = path.read_text()
        match = re.search(source["pattern"], content, re.MULTILINE)
        self.assertIsNotNone(match)
        path.write_text(content[:match.start(1)] + value + content[match.end(1):])

    def read(self, path):
        return (self.root / path).read_text()

    def test_r_tag_updates_assertion_inventory_and_recipe(self):
        self.set_pin("r.version", "99.7.0")
        with self.assertRaisesRegex(ValueError, "stale dependency references"):
            sync.sync(self.root, check=True)
        sync.sync(self.root)
        self.assertIn('getRversion()) == "99.7.0"', self.read("test/acceptance/clients/r.Dockerfile"))
        self.assertIn('"client": "R 99.7.0"', self.read("docs/client-recipes/src/cran.json"))
        self.assertIn("r-base:99.7.0@", self.read("docs/testing/ci-client-images.md"))
        self.assertEqual([], sync.sync(self.root))
        self.assertEqual([], sync.sync(self.root, check=True))

    def test_node_lanes_are_independent_and_digest_only_updates_render(self):
        legacy = self.read("test/acceptance/clients/node-npm12/Dockerfile")
        self.set_pin("node.version", "99.14.0")
        self.set_pin("node.image", self.values["node.image"].split("@sha256:")[0].replace(self.values["node.version"], "99.14.0") + "@sha256:" + "a" * 64)
        sync.sync(self.root)
        self.assertEqual(legacy, self.read("test/acceptance/clients/node-npm12/Dockerfile"))
        self.assertIn("Node 99.14.0; npm " + self.values["npm12"] + " on Node " + self.values["node-npm12.version"], self.read("docs/client-recipes/src/npm.json"))
        self.assertIn("@sha256:" + "a" * 64, self.read("docs/testing/ci-client-images.md"))
        versions = self.read("test/clienttest/npm.go")
        self.assertRegex(versions, r'npmNodeVersion\s*= "99\.14\.0"')
        self.assertRegex(versions, r'npm12NodeVersion\s*= "' + re.escape(self.values["node-npm12.version"]) + '"')
        self.assertRegex(versions, r'npm12Version\s*= "' + re.escape(self.values["npm12"]) + '"')

    def test_npm12_node_and_explicit_npm_pin_follow_their_own_dockerfile(self):
        primary = self.read("test/acceptance/clients/node.Dockerfile")
        self.set_pin("node-npm12.version", "24.99.0")
        sync.sync(self.root)
        versions = self.read("test/clienttest/npm.go")
        self.assertRegex(versions, r'npm12NodeVersion\s*= "24\.99\.0"')
        self.assertRegex(versions, r'npm12Version\s*= "' + re.escape(self.values["npm12"]) + '"')
        self.set_pin("npm12", "12.99.0")
        sync.sync(self.root)
        versions = self.read("test/clienttest/npm.go")
        self.assertRegex(versions, r'npm12Version\s*= "12\.99\.0"')
        self.assertRegex(versions, r'npmNodeVersion\s*= "' + re.escape(self.values["node.version"]) + '"')
        self.assertEqual(primary, self.read("test/acceptance/clients/node.Dockerfile"))
        self.assertEqual([], sync.sync(self.root, check=True))

    def test_independent_node_updates_merge_in_the_go_expectations(self):
        path = "test/clienttest/npm.go"
        self.root.joinpath("base.go").write_text(self.read(path))
        self.set_pin("node.version", "26.99.1")
        sync.sync(self.root)
        self.root.joinpath("bundled.go").write_text(self.read(path))
        self.set_pin("node.version", self.values["node.version"])
        self.set_pin("node-npm12.version", "24.99.1")
        sync.sync(self.root)
        self.root.joinpath("held.go").write_text(self.read(path))
        result = subprocess.run(["git", "merge-file", "--stdout", "bundled.go", "base.go", "held.go"],
                                cwd=self.root, capture_output=True, text=True, timeout=10)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.set_pin("node.version", "26.99.1")
        sync.sync(self.root)
        self.assertEqual(result.stdout, self.read(path))

    def test_tool_action_and_go_pins_update_all_consumers(self):
        self.set_pin("go", "1.99")
        self.set_pin("jfrog", "99.129.0")
        sync.sync(self.root)
        self.assertIn("Go 1.99 (module toolchain); JFrog CLI 99.129.0", self.read("docs/client-recipes/src/go.json"))
        for name in ["generic", "skills", "helmoci", "terraform", "agentplugins"]:
            self.assertIn("JFrog CLI 99.129.0", self.read("docs/client-recipes/src/" + name + ".json"))
        self.assertIn("releases/tag/v99.129.0", self.read("docs/testing/ci-native-client-inventory.md"))

    def test_tool_download_references_follow_the_canonical_url(self):
        self.set_pin("gradle", "99.9.0")
        sync.sync(self.root)
        content = self.read("test/acceptance/clients/maven.Dockerfile")
        self.assertNotIn(self.values["gradle"], content)
        self.assertIn("/opt/gradle/gradle-99.9.0/bin/gradle", content)
        self.assertIn("grep -F 'Gradle 99.9.0'", content)

    # The second sources of #1321 and #1322. A pin names only the first URL,
    # so a reference rule moves the second. A rule that wrote a fixed version
    # would pass --check and leave the second URL on the old release, whose
    # bytes the pinned digest then refuses: that shows only on the day the
    # first source is down.
    def assert_downloads_follow(self, path, pins, urls):
        old = [self.values[name] for name in pins]
        for name, value in pins.items():
            self.set_pin(name, value)
        sync.sync(self.root)
        found = URL.findall(self.read(path))
        for url in urls:
            self.assertIn(url, found)
        for version in old:
            self.assertEqual([], [url for url in found if version in url], "a URL kept " + version)
        self.assertEqual([], sync.sync(self.root, check=True))

    def test_composer_second_sources_follow_both_pins(self):
        self.assert_downloads_follow("test/acceptance/clients/composer.Dockerfile",
                                     {"composer2": "2.99.1", "composer1": "1.99.2"}, [
            "https://getcomposer.org/download/2.99.1/composer.phar",
            "https://github.com/composer/composer/releases/download/2.99.1/composer.phar",
            "https://getcomposer.org/download/1.99.2/composer.phar",
            "https://github.com/composer/composer/releases/download/1.99.2/composer.phar",
        ])

    def test_ivy_second_source_follows_the_pin(self):
        self.assert_downloads_follow("test/acceptance/clients/maven.Dockerfile", {"ivy": "2.99.0"}, [
            "https://repo.maven.apache.org/maven2/org/apache/ivy/ivy/2.99.0/ivy-2.99.0.jar",
            "https://maven-central.storage-download.googleapis.com/maven2/org/apache/ivy/ivy/2.99.0/ivy-2.99.0.jar",
        ])

    def test_hex_editor_second_source_follows_the_pin(self):
        action = ".github/actions/ai-editor-assets/action.yml"
        base = re.search(r"hexeditor/[0-9.]+/([0-9]+)", self.read(action))[1]
        self.assert_downloads_follow(action, {"hexeditor": "1.99.0"}, [
            "https://ms-vscode.gallerycdn.vsassets.io/extensions/ms-vscode/hexeditor/1.99.0/" + base,
            "https://ms-vscode.gallery.vsassets.io/_apis/public/gallery/publisher/ms-vscode/extension/hexeditor/1.99.0/assetbyname",
        ])

    def test_eclipse_second_source_follows_the_pin(self):
        # Both URLs are built from $drop and $archive, so those carry the
        # version for both sources.
        old = self.values["p2"]
        self.set_pin("p2", "4.99")
        sync.sync(self.root)
        image = self.read("test/acceptance/clients/p2.Dockerfile")
        self.assertIn('"https://archive.eclipse.org/$drop/$archive"', image)
        self.assertIn('"https://ftp2.osuosl.org/pub/eclipse/$drop/$archive"', image)
        parts = re.findall(r"(?:drop|archive)=(\S+?);? ", image)
        self.assertEqual(3, len(parts), parts)
        for part in parts:
            self.assertIn("-4.99-", part)
            self.assertNotIn(old, part)
        self.assertEqual([], sync.sync(self.root, check=True))

    def test_opkg_second_source_follows_the_pin(self):
        self.assert_downloads_follow("test/acceptance/clients/opkg.Dockerfile", {"opkg": "0.99.0"}, [
            "https://downloads.yoctoproject.org/releases/opkg/opkg-0.99.0.tar.gz",
            "https://mirrors.kernel.org/yocto/opkg/opkg-0.99.0.tar.gz",
        ])

    def test_vagrant_second_source_follows_the_pin(self):
        self.assert_downloads_follow("test/acceptance/clients/vagrant.Dockerfile", {"vagrant": "2.99.0"}, [
            "https://releases.hashicorp.com/vagrant/2.99.0/vagrant_2.99.0-1_amd64.deb",
            "https://apt.releases.hashicorp.com/pool/amd64/main/vagrant_2.99.0-1_amd64.deb",
        ])

    def test_lua_second_source_follows_the_pin(self):
        self.assert_downloads_follow("test/acceptance/clients/luarocks.Dockerfile", {"lua": "5.99.0"}, [
            "https://www.lua.org/ftp/lua-5.99.0.tar.gz",
            "https://www.tecgraf.puc-rio.br/lua/ftp/lua-5.99.0.tar.gz",
        ])

    def test_luarocks_second_source_follows_the_pin(self):
        self.assert_downloads_follow("test/acceptance/clients/luarocks.Dockerfile", {"luarocks": "3.99.0"}, [
            "https://luarocks.org/releases/luarocks-3.99.0.tar.gz",
            "https://luarocks.github.io/luarocks/releases/luarocks-3.99.0.tar.gz",
        ])

    def test_workflow_versions_update_current_inventory_but_not_history(self):
        self.set_pin("hf-hub", "99.4.0")
        sync.sync(self.root)
        self.assertIn("huggingface_hub 99.4.0", self.read("docs/client-recipes/src/huggingfaceml.json"))
        content = self.read("docs/testing/ci-native-client-inventory.md")
        self.assertIn("huggingface-hub/99.4.0/#files", content)
        self.assertIn("Hub 2.3 then passed", content)

    def test_hugging_face_lock_input_follows_the_workflow_pins(self):
        # The workflow's version variables stay the canonical pins (#1439);
        # pip-lock.sh resolves the hashed file from the .in file they write.
        self.set_pin("hf-hub", "99.4.0")
        self.set_pin("hf-xet", "99.5.0")
        sync.sync(self.root)
        self.assertEqual(["huggingface-hub==99.4.0", "hf-xet==99.5.0"],
                         re.findall(r"^[a-z].*$", self.read(CLIENTS + "huggingface.requirements.in"), re.MULTILINE))
        self.assertEqual([], sync.sync(self.root, check=True))

    def test_conan_lock_inputs_follow_the_workflow_pins(self):
        # As the Hugging Face pins do (#1455).
        self.set_pin("conan2", "99.6.0")
        self.set_pin("conan1", "99.7.0")
        sync.sync(self.root)
        self.assertEqual(["conan==99.6.0"],
                         re.findall(r"^[a-z].*$", self.read(CLIENTS + "conan2.requirements.in"), re.MULTILINE))
        self.assertEqual(["conan==99.7.0"],
                         re.findall(r"^[a-z].*$", self.read(CLIENTS + "conan1.requirements.in"), re.MULTILINE))
        self.assertEqual([], sync.sync(self.root, check=True))

    def test_python_client_pins_come_from_the_lock_inputs(self):
        # #1439 moved these pins from the pip command lines to the .in files
        # pip-lock.sh reads; the image headers and inventories follow them.
        for name, value in {"pip": "99.1", "twine": "99.2.0", "uv": "99.3.0", "poetry": "99.4.0",
                            "ansible": "99.5.0", "frogml": "99.6.0"}.items():
            self.set_pin(name, value)
        sync.sync(self.root)
        self.assertTrue(self.read(CLIENTS + "python.Dockerfile").startswith(
            "# Client pins: Python " + self.values["python.version"] + "; pip 99.1; Twine 99.2.0; uv 99.3.0; Poetry 99.4.0.\n"))
        ansible = self.read(CLIENTS + "ansible.Dockerfile")
        self.assertTrue(ansible.startswith("# Client pins: ansible-core 99.5.0 on Python "))
        self.assertIn("grep -F '99.5.0'", ansible)
        self.assertTrue(self.read(CLIENTS + "frogml/Dockerfile").startswith("# Client pins: FrogML 99.6.0; Python "))
        images = self.read("docs/testing/ci-client-images.md")
        self.assertIn("pip 99.1, Twine 99.2.0, uv 99.3.0, Poetry 99.4.0 and their dependencies", images)
        self.assertIn("ansible-core 99.5.0 and its dependencies", images)
        self.assertIn("FrogML 99.6.0 and its dependencies", images)
        self.assertEqual([], sync.sync(self.root, check=True))

    def test_ruby_client_pins_update_downloads_installation_and_recipe_independently(self):
        self.set_pin("rubygems", "99.1.0")
        self.set_pin("bundler", "99.2.0")
        sync.sync(self.root)
        image = self.read("test/acceptance/clients/ruby.Dockerfile")
        self.assertEqual(3, image.count("rubygems-update-99.1.0.gem"))
        self.assertEqual(3, image.count("bundler-99.2.0.gem"))
        self.assertIn("gem fetch rubygems-update -v 99.1.0", image)
        self.assertIn("gem fetch bundler -v 99.2.0", image)
        self.assertIn("RubyGems 99.1.0 and Bundler 99.2.0", self.read("docs/client-recipes/src/gems.json"))
        self.assertIn("RubyGems 99.1.0 and Bundler 99.2.0", self.read("docs/testing/ci-client-images.md"))
        self.assertEqual([], sync.sync(self.root, check=True))

    def test_terraform_consumers_follow_the_canonical_version_and_platform_checksum(self):
        self.set_pin("terraform", "99.7.0")
        self.set_pin("terraform-linux-amd64-sha256", "e" * 64)
        sync.sync(self.root)
        for path in [".github/workflows/quality-gate.yml", ".github/workflows/platform-scenarios.yml"]:
            workflow = self.read(path)
            self.assertIn("TF_VERSION: '99.7.0'", workflow)
            self.assertIn("TF_SHA256: '" + "e" * 64 + "'", workflow)
        self.assertEqual([], sync.sync(self.root, check=True))

    def test_model_install_instructions_follow_the_client_pin(self):
        self.set_pin("frogml", "99.3.0")
        sync.sync(self.root)
        self.assertIn("python -m pip install frogml==99.3.0", self.read("docs/operations/machinelearning.md"))
        self.assertEqual([], sync.sync(self.root, check=True))

    def test_cross_architecture_and_abi_references_follow_pins(self):
        self.set_pin("idea", "2099.1")
        self.set_pin("p2", "99.42")
        self.set_pin("lua", "5.99.0")
        sync.sync(self.root)
        idea = self.read("test/acceptance/clients/jetbrains.Dockerfile")
        self.assertIn("archive=idea-2099.1.tar.gz", idea)
        self.assertIn("archive=idea-2099.1-aarch64.tar.gz", idea)
        eclipse = self.read("test/acceptance/clients/p2.Dockerfile")
        self.assertIn("eclipse-platform-99.42-linux-gtk-x86_64.tar.gz", eclipse)
        self.assertIn("eclipse-platform-99.42-linux-gtk-aarch64.tar.gz", eclipse)
        self.assertIn("drops4/R-99.42-", eclipse)
        self.assertIn("--lua-version=5.99 ", self.read("test/acceptance/clients/luarocks.Dockerfile"))
        self.assertEqual([], sync.sync(self.root, check=True))

    def test_recipe_prerequisites_follow_client_pins(self):
        self.set_pin("sbt", "99.1.0")
        self.set_pin("gradle", "99.2.0")
        self.set_pin("idea", "2099.2")
        sync.sync(self.root)
        sbt = json.loads(self.read("docs/client-recipes/src/sbt.json"))
        self.assertIn("sbt.version=99.1.0", " ".join(sbt["prerequisites"]))
        for name, key in [("gradle", "gradle"), ("jetbrainsplugins", "idea")]:
            recipe = json.loads(self.read("docs/client-recipes/src/" + name + ".json"))
            self.assertNotIn(self.values[key], " ".join(recipe["prerequisites"]))
        self.assertEqual([], sync.sync(self.root, check=True))

    def test_native_fixture_launchers_and_version_assertions_follow_pins(self):
        self.set_pin("sbt", "99.1.0")
        self.set_pin("hf-hub", "99.2.0")
        self.set_pin("hf-xet", "99.3.0")
        sync.sync(self.root)
        self.assertIn("sbt.version=99.1.0", self.read("test/acceptance/sbt_steps_test.go"))
        native = self.read("test/server/artifacts/huggingface/huggingface_xet_native_test.go")
        self.assertIn('assert version("huggingface_hub") == "99.2.0"', native)
        self.assertIn('assert version("hf_xet") == "99.3.0"', native)
        self.assertIn("native Hub 99.2.0 / hf_xet 99.3.0", native)
        self.assertEqual([], sync.sync(self.root, check=True))

    def test_missing_and_duplicate_canonical_pins_fail_closed(self):
        path = self.root / "go.mod"
        original = path.read_text()
        for value in [re.sub(self.catalog["pins"]["go"]["pattern"], "// absent directive", original, flags=re.MULTILINE), original + "\ngo 1.28\n"]:
            path.write_text(value)
            with self.assertRaisesRegex(ValueError, "exactly one canonical pin"):
                sync.sync(self.root)

    def test_canonical_pin_errors_name_the_file_the_pattern_and_the_match_count(self):
        def failure(name):
            with self.assertRaises(ValueError) as caught:
                sync.pins(self.root, self.catalog)
            message = str(caught.exception)
            source = self.catalog["pins"][name]
            self.assertTrue(message.startswith(name + ": expected exactly one canonical pin"), message)
            self.assertIn(source["path"], message)
            self.assertIn(source["pattern"], message)
            return message

        ansible = self.root / self.catalog["pins"]["ansible.version"]["path"]
        original = ansible.read_text()
        # The drift in #1223: Dependabot moved the base to a Python alpha,
        # which the release-number pattern cannot read.
        self.set_pin("ansible.version", "3.16.0a1")
        self.assertIn("found 0", failure("ansible.version"))
        ansible.write_text(original)
        go = self.root / "go.mod"
        go.write_text(go.read_text() + "\ngo 1.28\n")
        self.assertIn("found 2", failure("go"))

    def test_a_dart_beta_base_is_refused_before_any_reference_moves(self):
        # #1301: Dependabot moved the Dart client to this beta, and the
        # version pattern read it as the release 3.15.0.
        outputs = ["docs/client-recipes/src/pub.json", "docs/testing/ci-client-images.md"]
        before = {path: self.read(path) for path in outputs}
        self.set_pin("dart.image", "dart:3.15.0-118.1.beta@sha256:"
                     "47460f87d4c1a8424dec7a7a0d8fef5312412fc05560349d7058eb4e42b995c0")
        for check in [True, False]:
            with self.assertRaises(ValueError) as caught:
                sync.sync(self.root, check=check)
            self.assertEqual("test/acceptance/clients/dart.Dockerfile: dart:3.15.0-118.1.beta is a prerelease, "
                             "marked beta after its version 3.15.0; pin the newest stable release",
                             str(caught.exception))
        self.assertEqual(before, {path: self.read(path) for path in outputs})

    def test_a_python_alpha_base_is_refused_by_marker_in_every_file(self):
        # #1217 moved both Python clients to this alpha. Each file is named,
        # and the marker is reported rather than the version pattern's miss.
        alpha = "python:3.16.0a1-slim@sha256:df293ba3b89f458e1aad6051b62ff1c4fad7b3b52b8147ae9cc4b667f9cf2741"
        self.set_pin("ansible.image", alpha)
        self.set_pin("python.image", alpha)
        with self.assertRaises(ValueError) as caught:
            sync.sync(self.root, check=True)
        self.assertEqual([
            "test/acceptance/clients/ansible.Dockerfile: python:3.16.0a1-slim is a prerelease, "
            "marked a1 after its version 3.16.0; pin the newest stable release",
            "test/acceptance/clients/python.Dockerfile: python:3.16.0a1-slim is a prerelease, "
            "marked a1 after its version 3.16.0; pin the newest stable release",
        ], str(caught.exception).splitlines())

    def test_prerelease_markers_are_refused_and_variant_suffixes_pass(self):
        for tag, marker in [
            ("3.15.0-118.1.beta", "beta"),
            ("3.16.0a1-slim", "a1"),
            ("3.16.0b2", "b2"),
            ("3.16.0rc1-slim", "rc1"),
            ("3.16.0-12.0.dev", "dev"),
            ("11.0-preview", "preview"),
            ("11.0.100-rc.2", "rc"),
            ("3.5.0-preview1-slim", "preview1"),
            ("4.0.0-rc-4-eclipse-temurin-21", "rc"),
            ("1.20.5-erlang-29.0-rc1-alpine-3.24.3", "rc1"),
            ("3.23.0_alpha20250612", "alpha20250612"),
            ("27-ea-jdk", "ea"),
            ("3.15.2-slim", None),
            ("26.13.0-bookworm-slim", None),
            ("3.24-alpine", None),
            ("20-alpine3.20", None),
            ("3.13-bullseye", None),
            ("2.10.0-debian13-slim", None),
            ("1.20.5-erlang-29.1.2-alpine-3.24.3", None),
            ("3-eclipse-temurin-27", None),
            ("6.4.2-jammy", None),
            ("3.12.1.post1", None),
            ("latest", None),
        ]:
            with self.subTest(tag=tag):
                self.assertEqual(marker, sync.prerelease_marker(tag))

    def test_every_current_client_pin_is_a_stable_release(self):
        versions = {name: pin for name, pin in self.catalog["pins"].items() if name.endswith(".version")}
        self.assertEqual(len(self.catalog["images"]), len(versions))
        for name, pin in sorted(versions.items()):
            with self.subTest(pin=name):
                references = sync.FROM.findall(self.read(pin["path"]))
                self.assertTrue(references)
                for reference in references:
                    tag = reference.split("@", 1)[0].rsplit("/", 1)[-1].partition(":")[2]
                    self.assertIsNone(sync.prerelease_marker(tag), reference)
        sync.refuse_prerelease_images(self.root, self.catalog)

    def test_new_images_and_recipes_cannot_silently_miss_the_inventory(self):
        for name in ["test/acceptance/clients/unknown.Dockerfile", "docs/client-recipes/src/unknown.json"]:
            path = self.root / name
            path.write_text("{}")
            with self.assertRaisesRegex(ValueError, "every .*(Dockerfile|recipe)"):
                sync.sync(self.root)
            path.unlink()

    def test_symlinks_and_traversal_are_rejected(self):
        for name in ["../outside", "/tmp/outside", ".", "", "docs/../outside"]:
            with self.assertRaises(ValueError):
                sync.safe_path(self.root, name)
        (self.root / "link").symlink_to(self.root / "go.mod")
        with self.assertRaises(ValueError):
            sync.safe_path(self.root, "link")


class PythonLockTests(unittest.TestCase):
    """The second source of #1439. pip trusts TUNA's mirror only as far as the
    hashes in each .txt file reach, and make deps-sync reads the .in pins, so a
    .txt file behind its .in file would install the old release while every
    inventory names the new one, and an install outside the loop would take
    PyPI as its only source."""

    def test_every_lock_pins_its_inputs_and_hashes_every_entry(self):
        self.assertEqual([CLIENTS + name for name in [
            "ansible.build-requirements.in", "ansible.requirements.in", "conan1.build-requirements.in",
            "conan1.requirements.in", "conan2.requirements.in", "frogml/requirements.in", "huggingface.requirements.in",
            "poetry.requirements.in", "python.requirements.in"]],
            sorted(str(p.relative_to(sync.ROOT)) for p in (sync.ROOT / CLIENTS).rglob("*requirements.in")))
        self.assertEqual([], lock_problems(sync.ROOT))

    def test_a_lagging_or_unhashed_lock_is_named(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            for name in ["python.requirements.in", "python.requirements.txt"]:
                (root / CLIENTS).mkdir(parents=True, exist_ok=True)
                shutil.copyfile(sync.ROOT / CLIENTS / name, root / CLIENTS / name)
            source = root / CLIENTS / "python.requirements.in"
            source.write_text(re.sub(r"(?m)^twine==\S+$", "twine==99.0.0", source.read_text()))
            lock = root / CLIENTS / "python.requirements.txt"
            lock.write_text(re.sub(r"(?m)^(uv==\S+ \\\n)(?:    --hash=\S+(?: \\)?\n)+", r"\1", lock.read_text()))
            problems = lock_problems(root)
            self.assertEqual(2, len(problems), problems)
            self.assertIn(CLIENTS + "python.requirements.txt: uv has no SHA-256", problems)
            self.assertTrue(any(p.startswith(CLIENTS + "python.requirements.txt: python.requirements.in pins "
                                             "twine==99.0.0 but the file has ") for p in problems), problems)
            (root / CLIENTS / "python.requirements.txt").unlink()
            self.assertEqual([CLIENTS + "python.requirements.txt: missing; run pip-lock.sh"], lock_problems(root))

    def test_every_python_install_takes_a_hashed_file_from_pypi_then_its_mirror(self):
        workflow = (sync.ROOT / ".github/workflows/quality-gate.yml").read_text()
        step = re.search(r"\n      - name: Hugging Face Hub and Xet clients \(pinned\)\n.*?(?=\n      - name: )",
                         workflow, re.DOTALL)[0]
        conan = re.search(r"\n      - name: Pinned Conan clients\n.*?(?=\n      - name: )", workflow, re.DOTALL)[0]
        sites = {
            CLIENTS + "python.Dockerfile": (
                (sync.ROOT / CLIENTS / "python.Dockerfile").read_text(),
                ["/tmp/python.requirements.txt", "/tmp/poetry.requirements.txt"]),
            CLIENTS + "ansible.Dockerfile": (
                (sync.ROOT / CLIENTS / "ansible.Dockerfile").read_text(), ["/tmp/ansible.requirements.txt"]),
            CLIENTS + "frogml/Dockerfile": (
                (sync.ROOT / CLIENTS / "frogml/Dockerfile").read_text(), ["/tmp/frogml.requirements.txt"]),
            "the Hugging Face step": (step, [CLIENTS + "huggingface.requirements.txt"]),
            "the Conan step": (conan, [CLIENTS + "conan2.requirements.txt", CLIENTS + "conan1.build-requirements.txt",
                                       CLIENTS + "conan1.requirements.txt"]),
        }
        for site, (text, locks) in sites.items():
            with self.subTest(site=site):
                self.assertEqual(locks, LOCKED_INSTALL.findall(text))
                self.assertEqual(len(locks), len(PIP.findall(text)), "a pip install outside the two-index loop")
        # bash -e carries on past a for loop whose last command failed in an
        # && list, so the step has to stop on the loop's status itself.
        self.assertIn("\n          done || exit 1\n", step)
        self.assertEqual(3, conan.count("\n          done || exit 1\n"))
        # pip installs nothing for a build without isolation, so an unhashed
        # setuptools could only come from a venv no hashed file filled first.
        self.assertEqual([("\"$RUNNER_TEMP/conan1/bin/pip", CLIENTS + "conan1.requirements.txt")],
                         NO_ISOLATION.findall(conan))
        build = conan.index("-r " + CLIENTS + "conan1.build-requirements.txt")
        self.assertLess(build, conan.index("-r " + CLIENTS + "conan1.requirements.txt"))
        self.assertIn("\"$RUNNER_TEMP/conan1/bin/pip\" install", conan[conan.rindex("for index", 0, build):build])


# One row of the inventory's Download sources table: the Dockerfile it links,
# then its Download, First source and Second source cells.
SOURCE_ROW = re.compile(r"^\| \[`[^`]+`\]\(\.\./\.\./([^)]+)\) \| (.*) \|$", re.MULTILINE)


def download_rows(template):
    """Maps each Dockerfile in the Download sources table to its Second source
    cells, one per row."""
    section = template[template.index("| Dockerfile | Download | First source | Second source |"):]
    section = section[:section.index("\n\n")]
    rows = {}
    for path, cells in SOURCE_ROW.findall(section):
        rows.setdefault(path, []).append(cells.split(" | ")[-1])
    return rows


def code(path):
    """A Dockerfile without its comment lines, which name hosts they do not fetch from."""
    return "\n".join(line for line in path.read_text().splitlines() if not line.lstrip().startswith("#"))


class DownloadSourceTests(unittest.TestCase):
    """#1321 and #1322 gave every CI download a second source where one
    exists, but nothing tied a new image to that rule, and the VS Code image
    kept one source until #1603. Every image that fetches a file while it
    builds has a row in the Download sources table, which names its second
    source or says why there is none, and an image that names one fetches
    through fetch-pinned.sh or the hashed pip loop, which try it."""

    def test_every_downloading_image_names_its_sources_and_tries_them(self):
        catalog = json.loads(sync.CATALOG.read_text())
        rows = download_rows(sync.CATALOG.with_name("image-inventory.md.in").read_text())
        downloading = sorted(path for path in catalog["images"] if URL.search(code(sync.ROOT / path)))
        self.assertEqual(downloading, sorted(rows), "an image that downloads a file needs a Download sources row")
        for path, seconds in sorted(rows.items()):
            if all(second.startswith("None.") for second in seconds):
                continue
            with self.subTest(image=path):
                text = code(sync.ROOT / path)
                self.assertTrue("fetch-pinned" in text or LOCKED_INSTALL.search(text),
                                "a second source that nothing tries")

    def test_an_image_without_a_second_source_retries_in_spaced_rounds(self):
        # #2110: the sbt image fetched its one source with plain curl, whose
        # retries span seconds, and failed CI on a GitHub release fault. One
        # source is only retried long enough by fetch-pinned's rounds.
        rows = download_rows(sync.CATALOG.with_name("image-inventory.md.in").read_text())
        single = sorted(path for path, seconds in rows.items() if all(s.startswith("None.") for s in seconds))
        self.assertTrue(single, "no single-source image left; drop this test")
        for path in single:
            with self.subTest(image=path):
                text = code(sync.ROOT / path)
                self.assertRegex(text, r"FETCH_PINNED_ROUNDS=[2-9] fetch-pinned ")
                self.assertNotRegex(text, r"\bcurl -", "a download outside fetch-pinned")


# An install or index update by APT, which needs the image's package sources.
APT = re.compile(r"\bapt(?:-get)? (?:update|install)\b")
# The images whose APT reads deb.debian.org, Debian's own CDN, which did not
# fail the way Canonical's hosts did (#1632). ubuntu-mirrors.sh refuses them:
# their sources name no Ubuntu host.
DEBIAN_APT = [CLIENTS + "bower.Dockerfile", CLIENTS + "chef.Dockerfile", CLIENTS + "cocoapods.Dockerfile"]
UBUNTU_MIRRORS = "COPY ubuntu-mirrors.sh /usr/local/bin/ubuntu-mirrors\nRUN ubuntu-mirrors\n"


class UbuntuMirrorTests(unittest.TestCase):
    """#1632. The native-clients job failed whenever GitHub's runners could not
    reach archive.ubuntu.com, the one host the Ubuntu images' APT read.
    ubuntu-mirrors.sh gives each Canonical host a second mirror, so an image on
    Ubuntu that runs apt-get without it first has no second source, and an
    inventory that names other mirrors than the script describes a fallback
    the build does not try."""

    def test_every_ubuntu_image_gives_apt_its_second_mirror_first(self):
        catalog = json.loads(sync.CATALOG.read_text())
        installing = [path for path in catalog["images"] if APT.search(code(sync.ROOT / path))]
        self.assertEqual(DEBIAN_APT, [path for path in installing if path in DEBIAN_APT],
                         "a Debian image that no longer runs apt-get")
        for path in installing:
            text = code(sync.ROOT / path)
            with self.subTest(image=path):
                if path in DEBIAN_APT:
                    self.assertNotIn("ubuntu-mirrors", text)
                    continue
                self.assertTrue(UBUNTU_MIRRORS in text, "apt-get with Canonical's host as its only source")
                self.assertLess(text.index(UBUNTU_MIRRORS), APT.search(text).start(),
                                "apt-get runs before ubuntu-mirrors")

    def test_the_inventory_names_the_mirrors_the_script_writes(self):
        script = (sync.ROOT / CLIENTS / "ubuntu-mirrors.sh").read_text()
        mirrors = re.findall(r"^mirror (\S+) (\S+) http://(\S+)/$", script, re.MULTILINE)
        self.assertEqual(["archive.ubuntu.com", "security.ubuntu.com", "ports.ubuntu.com"],
                         [host for host, _, _ in mirrors])
        template = sync.CATALOG.with_name("image-inventory.md.in").read_text()
        section = template[template.index("| Source in the base image | Second mirror |"):]
        rows = re.findall(r"^\| `([^`]+)`[^|]* \| `([^`]+)`", section[:section.index("\n\n")], re.MULTILINE)
        self.assertEqual([(host + "/" + path, second) for host, path, second in mirrors], rows)


if __name__ == "__main__":
    unittest.main()
