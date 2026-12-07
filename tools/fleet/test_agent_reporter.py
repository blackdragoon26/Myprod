"""Behavioral acceptance test for tools/fleet/agent_reporter.py.
Run from the repo root: python3 tools/fleet/test_agent_reporter.py -v
"""
import json
import os
import sqlite3
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from contextlib import closing
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, urlparse

REPORTER = Path(__file__).resolve().parent / "agent_reporter.py"
SECRET = "tok-SECRET-4f9a2c"
SCHEMA = """
CREATE TABLE tasks (
  id TEXT PRIMARY KEY, repo TEXT, base TEXT, base_sha TEXT, task TEXT,
  paths TEXT, acceptance TEXT, work_limit INTEGER, status TEXT,
  revisions INTEGER DEFAULT 0, created REAL
);
CREATE TABLE attempts (
  id TEXT PRIMARY KEY, task_id TEXT, kind TEXT, status TEXT,
  started REAL, ended REAL, tree_id TEXT, digest TEXT, verdict TEXT
);
CREATE TABLE patches (
  attempt_id TEXT PRIMARY KEY, task_id TEXT, base_sha TEXT,
  tree_id TEXT, digest TEXT, path TEXT
);
"""
LEAKS = [
    SECRET, "sk_live_abcdEFGH1234", "abc.def.ghi", "hunter2", "sk-ant-api03-ZZZZZZZZZZZZZZZZZZZZZZZZ",
    "ghp_" + "A" * 36, "b3BlbnNzaC1rZXktdjEAAAAA", "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ1In0.c2lnbmF0dXJl",
]


def make_fleet(root, tasks, attempts=(), logs=()):
    root.mkdir(parents=True)
    (root / "attempts").mkdir()
    with closing(sqlite3.connect(root / "fleet.db")) as c, c:
        c.executescript(SCHEMA)
        for tid, status, rev, created, text in tasks:
            c.execute("INSERT INTO tasks (id,repo,base,base_sha,task,paths,acceptance,work_limit,status,revisions,created)"
                      " VALUES (?,?,?,?,?,?,?,?,?,?,?)",
                      (tid, "/r", "HEAD", "0" * 40, text, "", "true", 1800, status, rev, created))
        for aid, tid, kind, status, started, ended in attempts:
            c.execute("INSERT INTO attempts (id,task_id,kind,status,started,ended) VALUES (?,?,?,?,?,?)",
                      (aid, tid, kind, status, started, ended))
    for provider, name, text, age in logs:
        d = root / "live" / provider
        d.mkdir(parents=True, exist_ok=True)
        p = d / name
        p.write_text(text)
        t = time.time() - age
        os.utime(p, (t, t))


T2_LOG = "".join(f"line {i}\n" for i in range(100)) + (
    f"curl https://c/report?token={SECRET}\n"
    "Authorization: Bearer abc.def.ghi\n"
    "export PASSWORD=x password=hunter2\n"
    "key sk-ant-api03-ZZZZZZZZZZZZZZZZZZZZZZZZ and ghp_" + "A" * 36 + "\n"
    "jwt eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ1In0.c2lnbmF0dXJl\n"
    "-----BEGIN OPENSSH PRIVATE KEY-----\n"
    "b3BlbnNzaC1rZXktdjEAAAAA\n"
    "-----END OPENSSH PRIVATE KEY-----\n"
    "\x1b[31mred\x1b[0m\n"
    + "x" * 1000 + "\n"
    "done-marker\n")


class Capture(BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def do_POST(self):
        n = int(self.headers.get("Content-Length", "0"))
        self.server.seen.append({"path": urlparse(self.path).path, "query": parse_qs(urlparse(self.path).query),
                                 "ctype": self.headers.get("Content-Type", ""), "body": self.rfile.read(n)})
        self.send_response(self.server.code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", "11")
        self.end_headers()
        self.wfile.write(b'{"ok":true}')


class ReporterTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.t = Path(tmp.name)
        self.a = self.t / "fleet-a"
        self.b = self.t / "fleet-b-missing"
        make_fleet(self.a, [
            ("t1", "queued", 0, 1000.0, "queued one"),
            ("t2", "running", 1, 2000.0, "Fix   the thing sk_live_abcdEFGH1234\nsecond line"),
            ("t3", "ready", 1, 3000.0, "ready three"),
            ("t4", "escalated", 2, 4000.0, "escalated four"),
            ("t5", "ready", 0, 5000.0, "y" * 400),
        ], attempts=[
            ("worker_t2_a", "t2", "worker", "done", 2500.0, 2600.0),
            ("worker_t2_b", "t2", "worker", "launching", 6000.0, None),
        ], logs=[
            ("codex", "1207-165214.t2.worker.log", T2_LOG, 10),
            ("codex", "1201-000000.t1.worker.log", "old\n", 7200),
            ("vibe", "1207-170000.t3.review.log", "reviewing\nverdict pending\n", 5),
        ])

    def run_reporter(self, *args, env=None, timeout=60):
        e = {k: v for k, v in os.environ.items() if k not in ("COLLECTOR_URL", "FLEET_TOKEN")}
        e["FLEET_TOKEN"] = SECRET
        e.update(env or {})
        return subprocess.run([sys.executable, str(REPORTER), *args], env=e, capture_output=True,
                              text=True, timeout=timeout)

    def fleets(self, *extra):
        return ["--fleet", f"phase2={self.a}", "--fleet", f"phase3={self.b}", *extra]

    def snapshot(self, *extra):
        r = self.run_reporter(*self.fleets(*extra), "--print")
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        return r, json.loads(r.stdout)

    def test_snapshot_counts_and_tasks(self):
        _, snap = self.snapshot()
        self.assertEqual(snap["kind"], "agent-fleets")
        self.assertIsInstance(snap["hostname"], str)
        self.assertTrue(snap["hostname"])
        self.assertLess(abs(time.time() - snap["generated_at"]), 60)
        self.assertEqual([f["name"] for f in snap["fleets"]], ["phase2", "phase3"])
        a, b = snap["fleets"]
        self.assertIs(a["available"], True)
        self.assertEqual(a["counts"], {"queued": 1, "running": 1, "ready": 2, "escalated": 1})
        self.assertEqual(a["total_tasks"], 5)
        self.assertEqual([t["id"] for t in a["tasks"]], ["t5", "t4", "t3", "t2", "t1"])
        t2 = next(t for t in a["tasks"] if t["id"] == "t2")
        self.assertEqual(t2["status"], "running")
        self.assertEqual(t2["revisions"], 1)
        self.assertEqual(t2["created"], 2000.0)
        self.assertEqual(t2["last_activity"], 6000.0)
        self.assertTrue(t2["summary"].startswith("Fix the thing"), t2["summary"])
        self.assertNotIn("second line", t2["summary"])
        t1 = next(t for t in a["tasks"] if t["id"] == "t1")
        self.assertEqual(t1["last_activity"], 1000.0)
        for t in a["tasks"]:
            self.assertLessEqual(len(t["summary"]), 120)
            self.assertNotIn("\n", t["summary"])
        self.assertIs(b["available"], False)
        self.assertIsInstance(b.get("error"), str)
        self.assertEqual((b["counts"], b["total_tasks"], b["tasks"], b["live"]), ({}, 0, [], []))

    def test_live_tails(self):
        _, snap = self.snapshot()
        live = snap["fleets"][0]["live"]
        self.assertEqual([l["file"] for l in live], ["1207-170000.t3.review.log", "1207-165214.t2.worker.log"])
        t3, t2 = live
        self.assertEqual((t3["provider"], t3["task_id"], t3["kind"]), ("vibe", "t3", "review"))
        self.assertEqual(t3["lines"], ["reviewing", "verdict pending"])
        self.assertEqual((t2["provider"], t2["task_id"], t2["kind"]), ("codex", "t2", "worker"))
        self.assertIsInstance(t2["mtime"], float)
        self.assertLessEqual(len(t2["lines"]), 40)
        self.assertEqual(t2["lines"][-1], "done-marker")
        self.assertIn("red", t2["lines"])
        for line in t2["lines"]:
            self.assertLessEqual(len(line), 300)
            self.assertNotIn("\x1b", line)

    def test_secrets_redacted(self):
        r, snap = self.snapshot()
        blob = r.stdout + r.stderr
        for leak in LEAKS:
            self.assertNotIn(leak, blob)
        self.assertIn("[redacted]", json.dumps(snap["fleets"][0]["live"]))
        t2 = next(t for t in snap["fleets"][0]["tasks"] if t["id"] == "t2")
        self.assertIn("[redacted]", t2["summary"])

    def test_limits(self):
        _, snap = self.snapshot("--tail-lines", "5", "--max-tasks", "2")
        a = snap["fleets"][0]
        self.assertEqual([t["id"] for t in a["tasks"]], ["t5", "t4"])
        self.assertEqual(a["total_tasks"], 5)
        self.assertEqual(sum(a["counts"].values()), 5)
        t2 = next(l for l in a["live"] if l["task_id"] == "t2")
        self.assertEqual(t2["lines"][-1], "done-marker")
        self.assertLessEqual(len(t2["lines"]), 5)
        _, snap = self.snapshot("--live-window", "1")
        self.assertEqual(snap["fleets"][0]["live"], [])

    def test_max_bytes(self):
        big = self.t / "fleet-big"
        make_fleet(big, [("b1", "running", 0, 1.0, "big")],
                   logs=[("vibe", f"1207-17000{i}.b1.worker.log", "".join(("%03d" % j) * 90 + "\n" for j in range(60)), i)
                         for i in range(5)])
        r = self.run_reporter("--fleet", f"big={big}", "--fleet", f"phase2={self.a}", "--max-bytes", "4000", "--print")
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertLessEqual(len(r.stdout.encode()), 4000)
        snap = json.loads(r.stdout)
        self.assertEqual(snap["fleets"][0]["counts"], {"running": 1})
        self.assertEqual(snap["fleets"][1]["total_tasks"], 5)

    def test_read_only(self):
        db = self.a / "fleet.db"
        before = db.read_bytes()
        listing = sorted(os.listdir(self.a))
        os.chmod(db, 0o444)
        os.chmod(self.a, 0o555)
        self.addCleanup(os.chmod, self.a, 0o755)
        self.addCleanup(os.chmod, db, 0o644)
        _, snap = self.snapshot()
        self.assertIs(snap["fleets"][0]["available"], True)
        self.assertEqual(db.read_bytes(), before)
        self.assertEqual(sorted(os.listdir(self.a)), listing)

    def serve(self, code):
        srv = ThreadingHTTPServer(("127.0.0.1", 0), Capture)
        srv.seen, srv.code = [], code
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.server_close)
        self.addCleanup(srv.shutdown)
        return srv

    def test_post_once(self):
        srv = self.serve(200)
        url = {"COLLECTOR_URL": f"http://127.0.0.1:{srv.server_address[1]}"}
        r = self.run_reporter(*self.fleets("--once"), env=url)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertEqual(len(srv.seen), 1)
        hit = srv.seen[0]
        self.assertEqual(hit["path"], "/report-agents")
        self.assertEqual(hit["query"].get("token"), [SECRET])
        self.assertTrue(hit["ctype"].startswith("application/json"), hit["ctype"])
        body = json.loads(hit["body"])
        self.assertEqual(body["kind"], "agent-fleets")
        self.assertEqual(body["fleets"][0]["counts"]["ready"], 2)
        r = self.run_reporter(*self.fleets("--once", "--path", "/report"), env=url)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertEqual(srv.seen[-1]["path"], "/report")
        for leak in LEAKS:
            self.assertNotIn(leak, r.stdout + r.stderr)

    def test_post_failure_and_usage(self):
        srv = self.serve(500)
        r = self.run_reporter(*self.fleets("--once"), env={"COLLECTOR_URL": f"http://127.0.0.1:{srv.server_address[1]}"})
        self.assertEqual(r.returncode, 1, r.stdout + r.stderr)
        self.assertNotIn(SECRET, r.stdout + r.stderr)
        r = self.run_reporter(*self.fleets("--once"))
        self.assertEqual(r.returncode, 2, r.stdout + r.stderr)
        self.assertNotIn(SECRET, r.stdout + r.stderr)


if __name__ == "__main__":
    unittest.main()
