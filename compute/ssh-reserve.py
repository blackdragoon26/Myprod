#!/usr/bin/python3 -I
"""Forced SSH command for a dedicated compute requester account."""
import http.client
import json
import os
from pathlib import Path
import re
import sys

def main():
    match = re.fullmatch(r"reserve (arm64|amd64) ([a-z0-9][a-z0-9-]{0,62})", os.environ.get("SSH_ORIGINAL_COMMAND", ""))
    if not match:
        sys.exit("usage: ssh myprod-compute reserve ARCH WORKSPACE")
    try:
        token = Path(sys.argv[1]).read_text().strip()
    except (IndexError, OSError, UnicodeError):
        sys.exit("compute requester credential unavailable")
    if not re.fullmatch(r"wc1_[0-9a-f]{64}", token):
        sys.exit("compute requester credential unavailable")
    conn = http.client.HTTPSConnection("api.sankalpjha.dev", timeout=30)
    try:
        conn.request("POST", "/__poolctl/api/workspaces", json.dumps({"architecture": match[1], "name": match[2]}),
                     {"Content-Type": "application/json", "Authorization": "Bearer " + token})
        response = conn.getresponse()
        raw = response.read((2 << 20) + 1)
        if len(raw) > 2 << 20:
            sys.exit("workspace response exceeds expected size")
    except (OSError, http.client.HTTPException):
        sys.exit("workspace acquisition unavailable")
    finally:
        conn.close()
    try:
        result = json.loads(raw)
    except (ValueError, RecursionError):
        result = None
    if response.status not in (200, 201):
        detail = result.get("error") if isinstance(result, dict) else None
        if isinstance(detail, str) and 0 < len(detail) <= 200 and detail.isprintable():
            sys.exit(detail)
        sys.exit(f"workspace acquisition failed (HTTP {response.status})")
    workspace = result.get("workspace") if isinstance(result, dict) else None
    if not isinstance(workspace, dict) or not isinstance(workspace.get("id"), str) or not workspace["id"]:
        sys.exit("invalid workspace acquisition response")
    if not isinstance(result.get("token"), str) or not re.fullmatch(r"ws1_[0-9a-f]{64}", result["token"]):
        sys.exit("invalid workspace acquisition response")
    print(json.dumps({"id": workspace["id"], "token": result["token"]}))

if __name__ == "__main__":
    main()
