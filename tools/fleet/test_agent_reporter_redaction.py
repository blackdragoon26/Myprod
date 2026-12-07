"""Acceptance test: agent_reporter.py redacts env-style, JSON and header credentials.
Run from the repo root: python3 tools/fleet/test_agent_reporter_redaction.py -v
"""
import json
import os
import sqlite3
import subprocess
import sys
import tempfile
import time
import unittest
from contextlib import closing
from pathlib import Path

REPORTER = Path(__file__).resolve().parent / "agent_reporter.py"
SCHEMA = """
CREATE TABLE tasks (id TEXT PRIMARY KEY, repo TEXT, base TEXT, base_sha TEXT, task TEXT, paths TEXT,
  acceptance TEXT, work_limit INTEGER, status TEXT, revisions INTEGER DEFAULT 0, created REAL);
CREATE TABLE attempts (id TEXT PRIMARY KEY, task_id TEXT, kind TEXT, status TEXT, started REAL, ended REAL,
  tree_id TEXT, digest TEXT, verdict TEXT);
"""
# (line written to the log, secret that must not survive, text that must survive)
CASES = [
    ("NOMAD_TOKEN=5e1f0c2a-uuid-0000-aaaa", "5e1f0c2a-uuid-0000-aaaa", "NOMAD_TOKEN="),
    ("export CLERK_SECRET_KEY=whsec_abcdef123", "whsec_abcdef123", "CLERK_SECRET_KEY="),
    ("OPENAI_API_KEY=shortkey1", "shortkey1", "OPENAI_API_KEY="),
    ("FLEET_TOKEN: other-value-77", "other-value-77", "FLEET_TOKEN"),
    ("DB_PASSWORD='p4ss w0rd'", "p4ss", "DB_PASSWORD="),
    ('{"token": "jsonsecret99", "ok": true}', "jsonsecret99", '"ok": true'),
    ('{"client_secret":"cs-abc-123"}', "cs-abc-123", "client_secret"),
    ("X-Api-Key: hdrkey555", "hdrkey555", "X-Api-Key"),
    ("x-auth-token: hdrtok666", "hdrtok666", "x-auth-token"),
    ("Cookie: __session=sess777abc; theme=dark", "sess777abc", "Cookie"),
    ("git clone https://user:pat888xyz@github.com/o/r.git", "pat888xyz", "github.com/o/r.git"),
    ("aws_secret_access_key = wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "wJalrXUtnFEMI/K7MDENG", "aws_secret_access_key"),
]
KEEP = [
    "running tests: 12 passed, token count 4000",
    "the tokenizer splits words; secretary of state",
    "max_tokens=4096 in config",
    "PATH=/usr/bin:/bin",
]


class RedactionTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.home = Path(tmp.name) / "fleet"
        (self.home / "live" / "vibe").mkdir(parents=True)
        with closing(sqlite3.connect(self.home / "fleet.db")) as c, c:
            c.executescript(SCHEMA)
            c.execute("INSERT INTO tasks (id,task,status,revisions,created) VALUES (?,?,?,?,?)",
                      ("t1", "Deploy with NOMAD_TOKEN=5e1f0c2a-uuid-0000-aaaa now", "running", 0, 1.0))
        log = self.home / "live" / "vibe" / "1207-170000.t1.worker.log"
        log.write_text("\n".join([c[0] for c in CASES] + KEEP) + "\n")
        t = time.time() - 5
        os.utime(log, (t, t))

    def snapshot(self):
        env = {k: v for k, v in os.environ.items() if k not in ("COLLECTOR_URL", "FLEET_TOKEN")}
        r = subprocess.run([sys.executable, str(REPORTER), "--fleet", f"f={self.home}", "--print"],
                           env=env, capture_output=True, text=True, timeout=60)
        self.assertEqual(r.returncode, 0, r.stderr)
        return r.stdout, json.loads(r.stdout)

    def test_credentials_redacted(self):
        out, snap = self.snapshot()
        lines = snap["fleets"][0]["live"][0]["lines"]
        self.assertEqual(len(lines), len(CASES) + len(KEEP))
        for (src, secret, survive), line in zip(CASES, lines):
            self.assertNotIn(secret, line, src)
            self.assertIn("[redacted]", line, src)
            self.assertIn(survive, line, src)
        for secret in (c[1] for c in CASES):
            self.assertNotIn(secret, out)

    def test_harmless_lines_untouched(self):
        _, snap = self.snapshot()
        lines = snap["fleets"][0]["live"][0]["lines"]
        self.assertEqual(lines[len(CASES):], KEEP)

    def test_summary_redacted(self):
        _, snap = self.snapshot()
        summary = snap["fleets"][0]["tasks"][0]["summary"]
        self.assertNotIn("5e1f0c2a", summary)
        self.assertIn("NOMAD_TOKEN=[redacted]", summary)


if __name__ == "__main__":
    unittest.main()
