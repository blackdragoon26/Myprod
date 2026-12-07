"""Acceptance test: agent_reporter.py fixes from the PR #5 review.
Run from the repo root: python3 tools/fleet/test_agent_reporter_review.py -v
"""
import http.server
import importlib.util
import io
import os
import socket
import subprocess
import sys
import tempfile
import threading
import unittest
from contextlib import redirect_stderr
from pathlib import Path

HERE = Path(__file__).resolve().parent
SCRIPT = HERE / "agent_reporter.py"
spec = importlib.util.spec_from_file_location("agent_reporter", SCRIPT)
r = importlib.util.module_from_spec(spec)
spec.loader.exec_module(r)

CASES = [
    # *_AUTH_CONFIG variables and the JSON "auth" key
    ("""DOCKER_AUTH_CONFIG='{"auths":{"registry.example":{"auth":"dXNlcjpwYXNz"}}}'""",
     "dXNlcjpwYXNz", "DOCKER_AUTH_CONFIG='[redacted]'"),
    ('export REGISTRY_AUTH_CONFIG="{\\"auths\\":{}}" ok', "auths", 'REGISTRY_AUTH_CONFIG="[redacted]" ok'),
    ('{"auths":{"ghcr.io":{"auth":"Zm9vOmJhcg=="}}}', "Zm9vOmJhcg", '"auth":"[redacted]"'),
    # Bash ANSI-C quoting
    ("DB_PASSWORD=$'two words' deploy", "two words", "DB_PASSWORD=$'[redacted]' deploy"),
    ("API_TOKEN=$'a\\'b c' run", "b c", "API_TOKEN=$'[redacted]' run"),
    ("tool --password $'x y z' next", "x y z", "--password $'[redacted]' next"),
    # RFC 3986 userinfo sub-delimiters
    ("git clone https://user:pa&ss@git.example/repo", "pa&ss", "https://user:[redacted]@git.example/repo"),
    ("https://user:p;a,s!s$@h.example/x", "p;a,s!s$", "https://user:[redacted]@h.example/x"),
    ("https://us&er:s3cret@h.example/", "s3cret", "https://us&er:[redacted]@h.example/"),
]
KEEP = [
    "PATH=/usr/local/bin:/usr/bin",
    "see https://example.com/a?x=1&y=2 and mail me@host.example",
    "http://localhost:8787/api?a=b&c=d",
    "ssh://git@github.com/owner/repo.git",
    "author=me auth=ok",
    "password reset mail sent to the user's inbox",
    "price is $'5' today",
]


def _redact_all(text):
    return "\n".join(r._redact_block(text.splitlines(), None))


class RedactionTest(unittest.TestCase):
    def test_redacted(self):
        for src, secret, expect in CASES:
            out = r._redact(src, None)
            self.assertNotIn(secret, out, src)
            self.assertIn(expect, out, src)

    def test_untouched(self):
        for line in KEEP:
            self.assertEqual(r._redact(line, None), line)


class MultilineTest(unittest.TestCase):
    def test_summary_multiline_value(self):
        out = r._summary("DB_PASSWORD='first\nsecond' run", None)
        self.assertNotIn("first", out)
        self.assertNotIn("second", out)
        self.assertIn("DB_PASSWORD=", out)

    def test_summary_unterminated_value(self):
        out = r._summary('API_TOKEN="abc123 and more', None)
        self.assertNotIn("abc123", out)

    def test_summary_plain_unchanged(self):
        self.assertEqual(r._summary("Fix the parser\nsecond line", None), "Fix the parser")

    def _tail(self, body):
        with tempfile.TemporaryDirectory() as tmp:
            path = os.path.join(tmp, "x.log")
            with open(path, "w") as handle:
                handle.write(body)
            return r._tail(path, 40, None)

    def test_tail_multiline_single_quotes(self):
        lines = self._tail("start\nDB_PASSWORD='firsthalf\nsecondhalf' go\nend\n")
        joined = "\n".join(lines)
        self.assertNotIn("firsthalf", joined)
        self.assertNotIn("secondhalf", joined)
        self.assertEqual(lines[0], "start")
        self.assertEqual(lines[-1], "end")
        self.assertTrue(any(line.endswith(" go") for line in lines), lines)

    def test_tail_multiline_json(self):
        lines = self._tail('{"password": "line1\nline2"}\ndone\n')
        joined = "\n".join(lines)
        self.assertNotIn("line1", joined)
        self.assertNotIn("line2", joined)
        self.assertEqual(lines[-1], "done")

    def test_tail_unterminated_at_end(self):
        lines = self._tail("ok\nexport SECRET_KEY='abcdef123")
        self.assertNotIn("abcdef123", "\n".join(lines))
        self.assertEqual(lines[0], "ok")

    def test_tail_plain_unchanged(self):
        body = "it's fine\ndon't stop\nline three\n"
        self.assertEqual(self._tail(body), ["it's fine", "don't stop", "line three"])


class _Garbage(threading.Thread):
    """Accepts connections and answers each with an invalid HTTP status line."""

    def __init__(self):
        super().__init__(daemon=True)
        self.sock = socket.socket()
        self.sock.bind(("127.0.0.1", 0))
        self.sock.listen(5)
        self.port = self.sock.getsockname()[1]

    def run(self):
        while True:
            try:
                conn, _ = self.sock.accept()
            except OSError:
                return
            conn.recv(65536)
            conn.sendall(b"garbage\r\n\r\n")
            conn.close()


class _Counter(http.server.BaseHTTPRequestHandler):
    hits = 0

    def do_POST(self):
        type(self).hits += 1
        self.rfile.read(int(self.headers.get("Content-Length", "0")))
        self.send_response(200)
        self.end_headers()

    def log_message(self, *args):
        pass


class TransportTest(unittest.TestCase):
    def test_bad_status_line_is_a_failure_not_a_crash(self):
        server = _Garbage()
        server.start()
        ok, detail = r._post("http://127.0.0.1:%d/report-agents" % server.port, b"{}", None)
        server.sock.close()
        self.assertFalse(ok)
        self.assertIsInstance(detail, str)

    def test_forever_loop_survives_unexpected_errors(self):
        calls = []

        def fake_post(url, payload, token):
            calls.append(url)
            if len(calls) == 1:
                raise RuntimeError("boom")
            raise KeyboardInterrupt

        old_post, old_sleep = r._post, r.time.sleep
        old_env = os.environ.get("COLLECTOR_URL")
        r._post, r.time.sleep = fake_post, lambda s: None
        os.environ["COLLECTOR_URL"] = "http://127.0.0.1:9"
        try:
            with redirect_stderr(io.StringIO()):
                code = r.main(["--interval", "0.01"])
        finally:
            r._post, r.time.sleep = old_post, old_sleep
            if old_env is None:
                os.environ.pop("COLLECTOR_URL", None)
            else:
                os.environ["COLLECTOR_URL"] = old_env
        self.assertEqual(code, 0)
        self.assertEqual(len(calls), 2)


class MaxBytesTest(unittest.TestCase):
    def _run(self, *args, env=None):
        full_env = dict(os.environ)
        full_env.pop("FLEET_TOKEN", None)
        full_env.update(env or {})
        return subprocess.run([sys.executable, str(SCRIPT)] + list(args), capture_output=True,
                              text=True, timeout=30, env=full_env)

    def test_print_too_small_fails(self):
        result = self._run("--print", "--max-bytes", "1")
        self.assertEqual(result.returncode, 1)
        self.assertEqual(result.stdout.strip(), "")
        self.assertIn("max-bytes", result.stderr)

    def test_print_default_fits(self):
        result = self._run("--print")
        self.assertEqual(result.returncode, 0)
        self.assertIn('"kind":"agent-fleets"', result.stdout)

    def test_once_too_small_does_not_post(self):
        _Counter.hits = 0
        server = http.server.HTTPServer(("127.0.0.1", 0), _Counter)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            url = "http://127.0.0.1:%d" % server.server_address[1]
            small = self._run("--once", "--max-bytes", "1", env={"COLLECTOR_URL": url})
            self.assertEqual(small.returncode, 1)
            self.assertEqual(_Counter.hits, 0)
            fits = self._run("--once", env={"COLLECTOR_URL": url})
            self.assertEqual(fits.returncode, 0, fits.stderr)
            self.assertEqual(_Counter.hits, 1)
        finally:
            server.shutdown()
            server.server_close()


class HousekeepingTest(unittest.TestCase):
    def test_docstring_mentions_wal_sidecars(self):
        doc = r.__doc__ or ""
        self.assertNotIn("nothing is created", doc)
        self.assertIn("-wal", doc)
        self.assertIn("-shm", doc)

    def test_pycache_ignored(self):
        root = HERE.parent.parent
        result = subprocess.run(["git", "check-ignore", "-q", "tools/fleet/__pycache__/x.cpython-314.pyc"],
                                cwd=root, capture_output=True)
        self.assertEqual(result.returncode, 0, "tools/fleet/__pycache__/ is not ignored")


if __name__ == "__main__":
    unittest.main()
