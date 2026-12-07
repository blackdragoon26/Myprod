"""Acceptance test: agent_reporter.py redacts Basic auth headers and credential CLI flags.
Run from the repo root: python3 tools/fleet/test_agent_reporter_redaction2.py -v
"""
import importlib.util
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location("agent_reporter", Path(__file__).resolve().parent / "agent_reporter.py")
r = importlib.util.module_from_spec(spec)
spec.loader.exec_module(r)

CASES = [
    ("Authorization: Basic dXNlcjpwYXNzd29yZA==", "dXNlcjpwYXNzd29yZA", "Authorization: Basic [redacted]"),
    ("authorization: basic Zm9vOmJhcg==", "Zm9vOmJhcg", "authorization: basic [redacted]"),
    ("vault login --token s.abcdef123", "s.abcdef123", "vault login --token [redacted]"),
    ("tool --api-key=k12345 --verbose", "k12345", "tool --api-key=[redacted] --verbose"),
    ("cli -p hunter2 --password 'two words'", "two words", "--password '[redacted]'"),
    ("nomad job run -token 5e1f-uuid x.hcl", "5e1f-uuid", "-token [redacted] x.hcl"),
    ("app --client-secret abc999", "abc999", "--client-secret [redacted]"),
]
KEEP = [
    "pytest --tb=short -q",
    "run with --tokens 4000 --max-tokens 8000",
    "Basic usage: see README",
    "git commit -s -m 'add token parser'",
]


class Redaction2Test(unittest.TestCase):
    def test_redacted(self):
        for src, secret, expect in CASES:
            out = r._redact(src, None)
            self.assertNotIn(secret, out, src)
            self.assertIn(expect, out, src)

    def test_untouched(self):
        for line in KEEP:
            self.assertEqual(r._redact(line, None), line)


if __name__ == "__main__":
    unittest.main()
