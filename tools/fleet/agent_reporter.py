#!/usr/bin/env python3
"""Snapshot local agent fleets and POST them to the Myprod fleet collector.

A fleet home is a directory holding ``fleet.db`` (sqlite: ``tasks`` and
``attempts``) together with ``live/<provider>/<stamp>.<task_id>.<kind>.log``
files. Every run builds one snapshot document::

    {"kind": "agent-fleets", "hostname": "...", "generated_at": 1700000000.0,
     "fleets": [...]}

Fleet homes are opened read-only: sqlite is opened through a ``mode=ro`` URI;
for a WAL database sqlite itself may create the standard ``fleet.db-wal`` and
``fleet.db-shm`` sidecar files, as any reader does. The reporter writes nothing
else there.

Usage
-----
Print one snapshot to stdout (does not need COLLECTOR_URL)::

    python3 tools/fleet/agent_reporter.py \
        --fleet phase2=~/.myprod-fleet --print

Send one snapshot; exit 0 on HTTP 2xx, 1 on any failure, 2 on bad usage::

    COLLECTOR_URL=http://127.0.0.1:8787 FLEET_TOKEN=... \
        python3 tools/fleet/agent_reporter.py --fleet phase2=~/.myprod-fleet --once

Report forever, one POST every --interval seconds (default 5), logging failures
to stderr without exiting::

    COLLECTOR_URL=http://127.0.0.1:8787 FLEET_TOKEN=... \
        nohup python3 tools/fleet/agent_reporter.py \
            --fleet phase2=~/.myprod-fleet \
            >> ~/fleet-reporter.log 2>&1 &

Environment
-----------
``COLLECTOR_URL``  base collector URL, required unless --print.
``FLEET_TOKEN``    sent as the ``token`` query parameter and redacted from every
                   summary and log line. It is never printed.

The POST target keeps the scheme and host of COLLECTOR_URL, replaces its path
with --path (default /report-agents) and appends ``?token=<url-encoded token>``.
Both http and https are accepted and each POST times out after 10 seconds.

Redaction covers task summaries and log lines; matched secrets become the exact
text ``[redacted]``. --max-bytes (default 200000) caps the submitted JSON: live
lines are dropped oldest first, then whole live entries, then tasks from the end
of each list. Counts and totals are always preserved.
"""

import argparse
import http.client
import json
import os
import re
import socket
import sqlite3
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

KIND = "agent-fleets"
REDACTED = "[redacted]"
DEFAULT_PATH = "/report-agents"
POST_TIMEOUT = 10
LOG_READ_BYTES = 256 * 1024
LINE_MAX_CHARS = 300
SUMMARY_MAX_CHARS = 120
MULTILINE_MAX_CHARS = 8192

_ANSI = re.compile(r"\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]")
_BEARER = re.compile(r"(?i)\b(bearer)(\s+)([^\s,;\"']+)")
_BASIC = re.compile(r"(?i)\b(authorization:[ \t]*basic)([ \t]+)([^\s,;\"']+)")
_CRED_SUFFIX = r"(?:token|secret|password|passwd|pwd|api[_-]?key|(?:secret|access|private)[_-]key|auth[_-]config)"
_CRED_IDENT = r"[A-Za-z0-9_.-]*" + _CRED_SUFFIX
_CRED_NAME = r"(\"" + _CRED_IDENT + r"\"|'" + _CRED_IDENT + r"'|(?<![A-Za-z0-9_.-])(?<!://)" + _CRED_IDENT + r")"
_CREDENTIAL = re.compile(
    r"(?i)"
    + _CRED_NAME
    + r"([ \t]*[:=][ \t]*)"
    + r"(?:"
    + r"\"((?:\\.|[^\"\\])+)\""
    + r"|\$'((?:\\.|[^'\\])+)'"
    + r"|'((?:\\.|[^'\\])+|[^']+)'"
    + r"|\"((?:\\.|[^\"\\\r\n])+\\?)$"
    + r"|\$'((?:\\.|[^'\\\r\n])+\\?)$"
    + r"|'([^'\r\n]+)$"
    + r"|(?!\$')([^\s,;\"'&]+)"
    + r")"
)
_JSON_AUTH = re.compile(
    r"(?i)"
    r"(\"auth\")"
    r"([ \t]*:[ \t]*)"
    r"(?:\"((?:\\.|[^\"\\])+)\"|\"((?:\\.|[^\"\\\r\n])+\\?)$)"
)
_MULTILINE_CRED = re.compile(
    r"(?i)"
    + _CRED_NAME
    + r"([ \t]*[:=][ \t]*)"
    + r"(?:"
    + r"\"((?:\\[\s\S]|[^\"\\]){1,%d})\"" % MULTILINE_MAX_CHARS
    + r"|\$'((?:\\[\s\S]|[^'\\]){1,%d})'" % MULTILINE_MAX_CHARS
    + r"|'([^']{1,%d})'" % MULTILINE_MAX_CHARS
    + r")"
)
_MULTILINE_JSON_AUTH = re.compile(
    r"(?i)"
    r"(\"auth\")"
    r"([ \t]*:[ \t]*)"
    r"\"((?:\\[\s\S]|[^\"\\]){1,%d})\"" % MULTILINE_MAX_CHARS
)
_FLAG_SUFFIX = r"(?:token|secret|password|passwd|api[_-]?key)"
_CLI_FLAG = re.compile(
    r"(?i)"
    r"(?<![A-Za-z0-9_./=-])(-{1,2}(?:[A-Za-z0-9][A-Za-z0-9_.-]*)?" + _FLAG_SUFFIX + r")"
    r"(=|[ \t]+(?![:=]))"
    r"(?:"
    r"\"((?:\\.|[^\"\\])+)\""
    r"|\$'((?:\\.|[^'\\])+)'"
    r"|'((?:\\.|[^'\\])+|[^']+)'"
    r"|\"((?:\\.|[^\"\\\r\n])+\\?)$"
    r"|\$'((?:\\.|[^'\\\r\n])+\\?)$"
    r"|'([^'\r\n]+)$"
    r"|(?!\$')([^\s\"'-][^\s\"']*)"
    r")"
)
_COOKIE = re.compile(r"(?i)(?<![A-Za-z0-9_.-])((?:set-)?cookie:[ \t]*)(\S[^\r\n]*)")
_URL_CRED = re.compile(
    r"(?<![A-Za-z0-9+.-])([A-Za-z][A-Za-z0-9+.-]*://[^\s/?#@:\"<>\\\[\]{}]*:)"
    r"([^\s/?#@\"<>\\\[\]{}]+)(@)"
)
_SK_LIVE = re.compile(r"sk_(?:live|test)_[A-Za-z0-9]+")
_SK_KEY = re.compile(r"\bsk-[A-Za-z0-9_-]{20,}")
_GH_TOKEN = re.compile(r"\b(?:ghp|gho|ghs|github_pat)_[A-Za-z0-9_]{16,}")
_AKIA = re.compile(r"\bAKIA[0-9A-Z]{16}\b")
_JWT = re.compile(r"\beyJ[A-Za-z0-9_-]*\.eyJ[A-Za-z0-9_-]*\.[A-Za-z0-9_-]+")
_BEGIN_KEY = re.compile(r"-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----")
_END_KEY = re.compile(r"-----END [A-Z0-9 ]*PRIVATE KEY-----")
_BASE64_LINE = re.compile(r"^[A-Za-z0-9+/=]{20,}$")

# Talk to the collector directly; proxy environment variables are ignored so a
# local report is never routed through an unrelated proxy.
_OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))


class _SnapshotTooLarge(Exception):
    pass


def main(argv=None):
    args, fleets = _parse_args(sys.argv[1:] if argv is None else argv)
    token = os.environ.get("FLEET_TOKEN") or None

    if args.print_snapshot:
        try:
            payload = _snapshot(fleets, args, token)
        except _SnapshotTooLarge as exc:
            _note(str(exc))
            return 1
        sys.stdout.write(payload.decode("utf-8") + "\n")
        sys.stdout.flush()
        return 0

    base = os.environ.get("COLLECTOR_URL")
    if not base:
        _note("COLLECTOR_URL is not set")
        return 2
    if urllib.parse.urlsplit(base).scheme not in ("http", "https"):
        _note("COLLECTOR_URL must start with http:// or https://")
        return 2

    url = _collector_url(base, args.path, token)
    if args.once:
        try:
            payload = _snapshot(fleets, args, token)
        except _SnapshotTooLarge as exc:
            _note(str(exc))
            return 1
        ok, detail = _post(url, payload, token)
        if ok:
            return 0
        _note("post failed: %s" % detail)
        return 1

    interval = args.interval if args.interval > 0 else 1.0
    try:
        while True:
            try:
                payload = _snapshot(fleets, args, token)
            except _SnapshotTooLarge as exc:
                _note(str(exc))
            except Exception as exc:
                _note("snapshot failed: %s" % _scrub(exc, token))
            else:
                try:
                    ok, detail = _post(url, payload, token)
                except Exception as exc:
                    _note("post failed: %s" % _scrub(exc, token))
                else:
                    if not ok:
                        _note("post failed: %s" % detail)
            time.sleep(interval)
    except KeyboardInterrupt:
        return 0


def _parse_args(argv):
    parser = argparse.ArgumentParser(
        prog="agent_reporter.py",
        description="Snapshot local agent fleets and report them to the fleet collector.",
    )
    parser.add_argument("--fleet", action="append", default=[], metavar="NAME=PATH",
                        help="fleet home to snapshot; repeat for several fleets")
    parser.add_argument("--print", dest="print_snapshot", action="store_true",
                        help="write one snapshot as JSON to stdout and exit")
    parser.add_argument("--once", action="store_true",
                        help="POST one snapshot: exit 0 on 2xx, 1 on any failure")
    parser.add_argument("--interval", type=float, default=5.0,
                        help="seconds between POSTs when running forever (default 5)")
    parser.add_argument("--path", default=DEFAULT_PATH,
                        help="collector path replacing the COLLECTOR_URL path (default %s)" % DEFAULT_PATH)
    parser.add_argument("--max-tasks", type=int, default=50,
                        help="maximum tasks per fleet (default 50)")
    parser.add_argument("--max-logs", type=int, default=6,
                        help="maximum live log entries per fleet (default 6)")
    parser.add_argument("--live-window", type=float, default=600.0,
                        help="live log age limit in seconds (default 600)")
    parser.add_argument("--tail-lines", type=int, default=40,
                        help="log lines per live entry (default 40)")
    parser.add_argument("--max-bytes", type=int, default=200000,
                        help="maximum snapshot size in bytes (default 200000)")
    args = parser.parse_args(argv)
    return args, [_parse_fleet(value, parser) for value in args.fleet]


def _parse_fleet(value, parser):
    name, sep, path = value.partition("=")
    name, path = name.strip(), path.strip()
    if not sep or not name or not path:
        parser.error("--fleet expects NAME=PATH, got %r" % value)
    return name, os.path.expanduser(path)


def _snapshot(fleets, args, token):
    now = time.time()
    document = {
        "kind": KIND,
        "hostname": socket.gethostname(),
        "generated_at": now,
        "fleets": [_fleet_payload(name, path, args, token, now) for name, path in fleets],
    }
    return _fit(document, args.max_bytes)


def _fleet_payload(name, home, args, token, now):
    db_path = os.path.join(home, "fleet.db")
    if not os.path.isfile(db_path):
        return _unavailable(name, "fleet.db not found")
    try:
        conn = sqlite3.connect(_read_only_uri(db_path), uri=True, timeout=5)
    except sqlite3.Error as exc:
        return _unavailable(name, "cannot open fleet.db: %s" % _one_line(exc))
    try:
        counts, total, tasks = _read_tasks(conn, args.max_tasks, token)
    except sqlite3.Error as exc:
        return _unavailable(name, "cannot read fleet.db: %s" % _one_line(exc))
    finally:
        conn.close()
    return {
        "name": name,
        "available": True,
        "counts": counts,
        "total_tasks": total,
        "tasks": tasks,
        "live": _read_live(home, now, args, token),
    }


def _unavailable(name, message):
    return {
        "name": name,
        "available": False,
        "error": message,
        "counts": {},
        "total_tasks": 0,
        "tasks": [],
        "live": [],
    }


def _read_only_uri(path):
    return "file:%s?mode=ro" % urllib.parse.quote(os.path.abspath(path), safe="/")


def _read_tasks(conn, max_tasks, token):
    tables = {row[0] for row in conn.execute("SELECT name FROM sqlite_master WHERE type = 'table'")}
    if "tasks" not in tables:
        raise sqlite3.OperationalError("no tasks table")
    columns = {row[1] for row in conn.execute("PRAGMA table_info(tasks)")}

    counts = {}
    for status, count in conn.execute(
            "SELECT %s, COUNT(*) FROM tasks GROUP BY status" % _field(columns, "status", "''")):
        key = _status(status)
        counts[key] = counts.get(key, 0) + int(count)
    total = sum(counts.values())

    sql = "SELECT %s FROM tasks ORDER BY %s LIMIT ?" % (", ".join([
        _field(columns, "id", "''"),
        _field(columns, "status", "''"),
        _field(columns, "revisions", "0"),
        _field(columns, "created", "0"),
        _field(columns, "task", "''"),
    ]), "created DESC" if "created" in columns else "id")
    rows = conn.execute(sql, (max(0, max_tasks),)).fetchall()

    activity = _attempt_activity(conn, tables)
    tasks = []
    for task_id, status, revisions, created, text in rows:
        created_at = _number(created)
        last_activity = created_at
        seen = activity.get(_text(task_id))
        if seen is not None and seen > last_activity:
            last_activity = seen
        tasks.append({
            "id": _text(task_id),
            "status": _status(status),
            "revisions": _integer(revisions),
            "created": created_at,
            "last_activity": last_activity,
            "summary": _summary(text, token),
        })
    return counts, total, tasks


def _field(columns, name, fallback):
    return name if name in columns else "%s AS %s" % (fallback, name)


def _attempt_activity(conn, tables):
    if "attempts" not in tables:
        return {}
    activity = {}
    for task_id, started, ended in conn.execute("SELECT task_id, started, ended FROM attempts"):
        key = _text(task_id)
        for value in (started, ended):
            if value is None:
                continue
            stamp = _number(value)
            if key not in activity or stamp > activity[key]:
                activity[key] = stamp
    return activity


def _read_live(home, now, args, token):
    candidates = []
    for provider, provider_path, is_dir in _scan(os.path.join(home, "live")):
        if not is_dir:
            continue
        for name, path, entry_is_dir in _scan(provider_path):
            if entry_is_dir or not name.endswith(".log"):
                continue
            try:
                mtime = os.stat(path).st_mtime
            except OSError:
                continue
            if now - mtime > args.live_window:
                continue
            candidates.append((mtime, provider, name, path))
    candidates.sort(key=lambda item: (-item[0], item[1], item[2]))

    live = []
    for mtime, provider, name, path in candidates[:max(0, args.max_logs)]:
        task_id, kind = _split_log_name(name)
        live.append({
            "provider": provider,
            "task_id": task_id,
            "kind": kind,
            "file": name,
            "mtime": float(mtime),
            "lines": _tail(path, args.tail_lines, token),
        })
    return live


def _scan(path):
    try:
        with os.scandir(path) as entries:
            return [(entry.name, entry.path, entry.is_dir()) for entry in entries]
    except OSError:
        return []


def _split_log_name(name):
    stem = name[:-4] if name.endswith(".log") else name
    parts = stem.split(".")
    kind = parts[-1] if parts else ""
    return ".".join(parts[1:-1]), kind


def _tail(path, count, token):
    if count <= 0:
        return []
    try:
        with open(path, "rb") as handle:
            handle.seek(0, os.SEEK_END)
            offset = max(0, handle.tell() - LOG_READ_BYTES)
            handle.seek(offset)
            chunk = handle.read(LOG_READ_BYTES)
    except OSError:
        return []
    text = chunk.decode("utf-8", "replace")
    if offset:
        newline = text.find("\n")
        text = "" if newline < 0 else text[newline + 1:]
    text = _redact_multiline(text)
    lines = [_ANSI.sub("", line).replace("\x1b", "") for line in text.splitlines()]
    return [line[:LINE_MAX_CHARS] for line in _redact_block(lines, token)[-count:]]


def _redact_block(lines, token):
    out = []
    inside = False
    for line in lines:
        if inside:
            out.append(REDACTED)
            if _END_KEY.search(line):
                inside = False
            continue
        if _BEGIN_KEY.search(line):
            out.append(REDACTED)
            inside = True
            continue
        if _END_KEY.search(line):
            index = len(out) - 1
            while index >= 0 and _BASE64_LINE.match(out[index].strip()):
                out[index] = REDACTED
                index -= 1
            out.append(REDACTED)
            continue
        out.append(_redact(line, token))
    return out


def _redact_credential(match):
    prefix = match.group(1) + match.group(2)
    if match.group(3) is not None:
        return prefix + '"' + REDACTED + '"'
    if match.group(4) is not None:
        return prefix + "$'" + REDACTED + "'"
    if match.group(5) is not None:
        return prefix + "'" + REDACTED + "'"
    if match.group(6) is not None:
        return prefix + '"' + REDACTED
    if match.group(7) is not None:
        return prefix + "$'" + REDACTED
    if match.group(8) is not None:
        return prefix + "'" + REDACTED
    return prefix + REDACTED


def _redact_json_auth(match):
    prefix = match.group(1) + match.group(2)
    if match.group(3) is not None:
        return prefix + '"' + REDACTED + '"'
    return prefix + '"' + REDACTED


def _redact_multiline_match(match):
    prefix = match.group(1) + match.group(2)
    for idx, open_q, close_q in ((3, '"', '"'), (4, "$'", "'"), (5, "'", "'")):
        value = match.group(idx)
        if value is not None:
            if ("\n" not in value and "\r" not in value) or len(value) > MULTILINE_MAX_CHARS:
                return match.group(0)
            return prefix + open_q + REDACTED + close_q
    return match.group(0)


def _redact_multiline_auth(match):
    value = match.group(3)
    if ("\n" not in value and "\r" not in value) or len(value) > MULTILINE_MAX_CHARS:
        return match.group(0)
    return match.group(1) + match.group(2) + '"' + REDACTED + '"'


def _redact_multiline(text):
    if "\n" not in text and "\r" not in text:
        return text
    text = _MULTILINE_CRED.sub(_redact_multiline_match, text)
    return _MULTILINE_JSON_AUTH.sub(_redact_multiline_auth, text)


def _redact(text, token):
    if not text:
        return text
    if token:
        text = text.replace(token, REDACTED)
    text = _COOKIE.sub(lambda m: m.group(1) + REDACTED, text)
    text = _URL_CRED.sub(lambda m: m.group(1) + REDACTED + m.group(3), text)
    text = _BEARER.sub(lambda m: m.group(1) + m.group(2) + REDACTED, text)
    text = _BASIC.sub(lambda m: m.group(1) + m.group(2) + REDACTED, text)
    text = _CLI_FLAG.sub(_redact_credential, text)
    text = _JSON_AUTH.sub(_redact_json_auth, text)
    text = _CREDENTIAL.sub(_redact_credential, text)
    for pattern in (_SK_LIVE, _SK_KEY, _GH_TOKEN, _AKIA, _JWT):
        text = pattern.sub(REDACTED, text)
    return text


def _summary(text, token):
    lines = _redact_multiline(_text(text)).splitlines()
    first = lines[0] if lines else ""
    return _redact(" ".join(first.split()), token)[:SUMMARY_MAX_CHARS]


def _status(value):
    return _text(value) or "unknown"


def _text(value):
    return "" if value is None else str(value).strip()


def _number(value):
    try:
        return float(value)
    except (TypeError, ValueError):
        return 0.0


def _integer(value):
    try:
        return int(value)
    except (TypeError, ValueError):
        return 0


def _one_line(value):
    return " ".join(str(value).split())


def _fit(document, max_bytes):
    limit = max(0, max_bytes)
    data = _encode(document)
    while len(data) + 1 > limit and _shrink(document):
        data = _encode(document)
    if len(data) + 1 > limit:
        raise _SnapshotTooLarge("snapshot exceeds --max-bytes (%d > %d)" % (len(data) + 1, limit))
    return data


def _encode(document):
    return json.dumps(document, separators=(",", ":")).encode("utf-8")


def _shrink(document):
    for fleet in document["fleets"]:
        for entry in fleet["live"]:
            if len(entry["lines"]) > 1:
                entry["lines"] = entry["lines"][1:]
                return True
    for fleet in document["fleets"]:
        if fleet["live"]:
            fleet["live"] = fleet["live"][:-1]
            return True
    for fleet in document["fleets"]:
        if fleet["tasks"]:
            fleet["tasks"] = fleet["tasks"][:-1]
            return True
    return False


def _collector_url(base, path, token):
    parsed = urllib.parse.urlsplit(base)
    target = path if path.startswith("/") else "/" + path
    query = "token=" + urllib.parse.quote(token, safe="") if token else ""
    return urllib.parse.urlunsplit((parsed.scheme, parsed.netloc, target, query, ""))


def _post(url, payload, token):
    request = urllib.request.Request(url, data=payload, method="POST")
    request.add_header("Content-Type", "application/json")
    try:
        with _OPENER.open(request, timeout=POST_TIMEOUT) as response:
            status = response.getcode()
    except urllib.error.HTTPError as exc:
        exc.close()
        return False, "HTTP %s" % exc.code
    except urllib.error.URLError as exc:
        return False, _scrub("cannot reach collector: %s" % exc.reason, token)
    except (http.client.HTTPException, OSError, ValueError) as exc:
        return False, _scrub("post error: %s" % exc, token)
    if 200 <= int(status or 0) < 300:
        return True, ""
    return False, "HTTP %s" % status


def _scrub(text, token):
    return _redact(_one_line(text), token)


def _note(message):
    sys.stderr.write("agent_reporter: %s\n" % message)
    sys.stderr.flush()


if __name__ == "__main__":
    sys.exit(main())
