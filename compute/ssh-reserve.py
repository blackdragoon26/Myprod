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
    token = Path(sys.argv[1]).read_text().strip()
    if not re.fullmatch(r"wc1_[0-9a-f]{64}", token):
        sys.exit("compute requester credential unavailable")
    conn = http.client.HTTPSConnection("api.sankalpjha.dev", timeout=30)
    conn.request("POST", "/__poolctl/api/workspaces", json.dumps({"architecture": match[1], "name": match[2]}),
                 {"Content-Type": "application/json", "Authorization": "Bearer " + token})
    response = conn.getresponse()
    result = json.load(response)
    if response.status not in (200, 201):
        sys.exit(result.get("error", "workspace acquisition failed"))
    print(json.dumps({"id": result["workspace"]["id"], "token": result["token"]}))

if __name__ == "__main__":
    main()
