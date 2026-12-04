"""Exercise the image's bootstrap retry driver without a JVM or network."""

import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


SCRIPT = Path(__file__).resolve().parents[2] / "test/acceptance/clients/sbt-bootstrap.sh"
CENTRAL = "repo1.maven.org"
MIRROR = "maven-central.storage-download.googleapis.com"

TIMEOUT = """#!/usr/bin/env python3
import json, os, sys
from pathlib import Path

args = sys.argv[1:]
config = next(arg.split("=", 1)[1] for arg in args if arg.startswith("-Dsbt.repository.config="))
text = Path(config).read_text()
with Path("calls.jsonl").open("a") as calls:
    calls.write(json.dumps({"args": args, "repositories": text}) + "\\n")
status = int(Path("statuses").read_text().split()[len(Path("calls.jsonl").read_text().splitlines()) - 1])
if status == 0:
    host = text.split("https://")[1].split("/")[0]
    artifact = Path(os.environ["COURSIER_CACHE"]) / "https" / host / "maven2/org/scala-sbt/tool.jar"
    artifact.parent.mkdir(parents=True, exist_ok=True)
    artifact.write_bytes(b"bootstrap bytes")
    artifact.with_name(".optional.pom.error").write_text("cached 404")
elif status == 1:
    print("launcher download failed: HTTP 429", file=sys.stderr)
sys.exit(status)
"""


class SbtBootstrapTest(unittest.TestCase):
    def run_bootstrap(self, *statuses):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.work = Path(temp.name)
        bin_dir = self.work / "bin"
        bin_dir.mkdir()
        for name, contents in (("timeout", TIMEOUT), ("sleep", '#!/bin/sh\necho "$1" >> sleeps\n')):
            executable = bin_dir / name
            executable.write_text(contents)
            executable.chmod(0o755)
        (self.work / "statuses").write_text(" ".join(map(str, statuses)))
        self.cache = self.work / "cache"
        self.boot = self.work / "boot"
        self.seed = self.cache / "https" / CENTRAL / "maven2/org/scala-sbt/tool.jar"
        self.seed.parent.mkdir(parents=True)
        self.seed.with_name("previous.jar").write_bytes(b"existing cache")
        env = dict(os.environ, PATH=str(bin_dir) + os.pathsep + os.environ["PATH"])
        result = subprocess.run(["sh", str(SCRIPT), "pinned-sbt", str(self.boot), str(self.cache)],
                                cwd=self.work, env=env, text=True, capture_output=True, timeout=10)
        self.calls = [json.loads(line) for line in (self.work / "calls.jsonl").read_text().splitlines()]
        self.sleeps = (self.work / "sleeps").read_text().splitlines() if (self.work / "sleeps").exists() else []
        return result

    def assert_sources(self, *hosts):
        self.assertEqual([call["repositories"] for call in self.calls], [
            f"[repositories]\nbootstrap-central: https://{host}/maven2/\n" for host in hosts
        ])
        for call in self.calls:
            args = call["args"]
            self.assertEqual(args[:6], ["-k", "15", "180", "pinned-sbt", "--server", "-batch"])
            self.assertIn("-Dsbt.boot.directory=" + str(self.boot), args)
            self.assertIn("-Dsbt.override.build.repos=true", args)
            self.assertIn("-Dsun.net.client.defaultConnectTimeout=15000", args)
            self.assertIn("-Dsun.net.client.defaultReadTimeout=30000", args)
            self.assertEqual(args[-1], "about")

    def test_primary_success_does_not_try_the_mirror(self):
        result = self.run_bootstrap(0)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assert_sources(CENTRAL)
        self.assertEqual(self.sleeps, [])
        self.assertEqual(self.seed.read_bytes(), b"bootstrap bytes")

    def test_primary_rate_limit_uses_mirror_and_seeds_canonical_cache(self):
        result = self.run_bootstrap(1, 0)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("HTTP 429", result.stderr)
        self.assert_sources(CENTRAL, MIRROR)
        self.assertEqual(self.sleeps, ["20"])
        self.assertEqual(self.seed.read_bytes(), b"bootstrap bytes")
        self.assertEqual(self.seed.with_name("previous.jar").read_bytes(), b"existing cache")
        self.assertFalse(self.seed.with_name(".optional.pom.error").exists())

    def test_timeouts_exhaust_bounded_attempts_and_fail_the_build(self):
        result = self.run_bootstrap(124, 124, 124)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assert_sources(CENTRAL, MIRROR, CENTRAL)
        self.assertEqual(self.sleeps, ["20", "40"])
        self.assertIn("failed after three attempts", result.stderr)
        self.assertFalse(self.seed.exists())


if __name__ == "__main__":
    unittest.main()
