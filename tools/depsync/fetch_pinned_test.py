"""fetch-pinned.sh must retry a source on any HTTP error before moving on.

GitHub answers a passing fault with HTTP 618, which curl's plain --retry
(timeouts, 408, 429 and 5xx only) never retries, so one such answer failed
CI (#2063). deploy/check.sh and test/terraform/run.sh fetch their pinned
tools and providers through the same script, so these cases cover them too.
"""
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import os
from pathlib import Path
import subprocess
import tempfile
import threading
import unittest

SCRIPT = Path(__file__).resolve().parents[2] / "test/acceptance/clients/fetch-pinned.sh"
BODY = b"pinned provider zip"
DIGEST = hashlib.sha256(BODY).hexdigest()


class Source:
    """A loopback host that answers 618 to its first `faults` requests
    (every request when faults is None), then 200 with `body`."""

    def __init__(self, faults, body=BODY):
        self.hits = 0
        source = self

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                source.hits += 1
                if source.faults is None or source.hits <= source.faults:
                    self.send_response(618)
                    self.send_header("Content-Length", "0")
                    self.end_headers()
                    return
                self.send_response(200)
                self.send_header("Content-Length", str(len(source.body)))
                self.end_headers()
                self.wfile.write(source.body)

            def log_message(self, *args):
                pass

        self.faults, self.body = faults, body
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = "http://127.0.0.1:%d/provider.zip" % self.server.server_port
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def close(self):
        self.server.shutdown()
        self.server.server_close()


class FetchPinnedRetryTest(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.file = Path(work.name) / "provider.zip.part"

    def source(self, faults, body=BODY):
        source = Source(faults, body)
        self.addCleanup(source.close)
        return source

    def fetch(self, *sources, **settings):
        env = dict(os.environ, no_proxy="*", NO_PROXY="*", **settings)
        return subprocess.run(["sh", str(SCRIPT), DIGEST, str(self.file), *(s.url for s in sources)],
                              env=env, capture_output=True, text=True, timeout=120)

    def test_two_618_answers_are_retried_and_the_third_answer_is_kept(self):
        source = self.source(faults=2)
        result = self.fetch(source)
        self.assertEqual(0, result.returncode, result.stderr)
        self.assertEqual(3, source.hits)
        self.assertEqual(BODY, self.file.read_bytes())

    def test_a_retried_answer_with_other_bytes_is_refused(self):
        source = self.source(faults=2, body=b"other bytes")
        result = self.fetch(source)
        self.assertEqual(1, result.returncode, result.stderr)
        self.assertEqual(3, source.hits)
        self.assertFalse(self.file.exists())

    def test_a_source_that_always_answers_618_fails_after_four_retries(self):
        source = self.source(faults=None)
        result = self.fetch(source)
        self.assertEqual(1, result.returncode, result.stderr)
        self.assertEqual(5, source.hits)
        self.assertFalse(self.file.exists())
        self.assertIn("no source gave", result.stderr)

    def test_the_second_source_is_tried_only_after_the_first_exhausts_its_retries(self):
        first, second = self.source(faults=None), self.source(faults=0)
        result = self.fetch(first, second)
        self.assertEqual(0, result.returncode, result.stderr)
        self.assertEqual((5, 1), (first.hits, second.hits))
        self.assertEqual(BODY, self.file.read_bytes())

    def test_a_single_source_down_for_a_whole_round_is_fetched_in_the_next(self):
        # Five tries make one round, so the sixth answer is the second round's.
        source = self.source(faults=5)
        result = self.fetch(source, FETCH_PINNED_ROUNDS="2", FETCH_PINNED_ROUND_DELAY="0")
        self.assertEqual(0, result.returncode, result.stderr)
        self.assertEqual(6, source.hits)
        self.assertEqual(BODY, self.file.read_bytes())
        self.assertIn("round 1 of 2", result.stderr)

    def test_a_source_down_through_every_round_fails(self):
        source = self.source(faults=None)
        result = self.fetch(source, FETCH_PINNED_ROUNDS="2", FETCH_PINNED_ROUND_DELAY="0")
        self.assertEqual(1, result.returncode, result.stderr)
        self.assertEqual(10, source.hits)
        self.assertFalse(self.file.exists())

    def test_a_round_setting_that_is_not_a_count_is_refused(self):
        source = self.source(faults=0)
        for rounds in ("0", "two", "-1"):
            result = self.fetch(source, FETCH_PINNED_ROUNDS=rounds)
            self.assertEqual(2, result.returncode, rounds)
        self.assertEqual(0, source.hits)


if __name__ == "__main__":
    unittest.main()
