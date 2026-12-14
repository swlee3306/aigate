#!/usr/bin/env python3
"""orch-notify-feed: read-only feed of auto_revise, auto_merge and plan_chain events (docs/68 N-D1, docs/69, docs/75).

Runs on orch-vm as user orch via a forced SSH command. Prints at most the last
50 such ledger events, one JSON object per line, with only: ts, type, task,
code, attempt, new_task, repo (last folder name). Never prints prompts, failure
details or paths. Missing/unreadable ledger -> empty output, exit 0.
"""
import json
import re
import sqlite3
import sys

LEDGER = "/home/orch/orchd/gate-home/.aigate/ledger/orchd.jsonl"
DB = "/home/orch/orchd/state/orchd.db"
MAX_EVENTS = 50
TYPES = ("auto_revise", "auto_merge", "plan_chain")
_PLAN_RE = re.compile(r"^p_[0-9a-f]{16}$")
_REASON_RE = re.compile(r"^[a-z_]{1,32}$")
_REPO_RE = re.compile(r"^[A-Za-z0-9._-]{1,40}$")


def repo_name(db_path, task):
    try:
        con = sqlite3.connect("file:%s?mode=ro" % db_path, uri=True, timeout=3)
        try:
            row = con.execute("select repo from tasks where id=?", (task,)).fetchone()
        finally:
            con.close()
    except Exception:
        return "?"
    if not row or not isinstance(row[0], str):
        return "?"
    name = row[0].rstrip("/").split("/")[-1]
    return name if _REPO_RE.match(name) else "?"


def _int(v):
    return v if isinstance(v, int) and not isinstance(v, bool) and 0 <= v < 10**9 else None


def plan_event(ts, p):
    """docs/75: only a chain that stopped or finished (never the person's own pause), with fixed fields."""
    code, reason, plan, repo = p.get("code"), p.get("reason", ""), p.get("plan"), p.get("repo")
    if code not in ("paused", "done") or not isinstance(plan, str) or not _PLAN_RE.match(plan):
        return None
    if not isinstance(ts, str) or not re.match(r"^[0-9T:.+\-Z]{10,40}$", ts):
        return None
    if code == "paused" and (not isinstance(reason, str) or not _REASON_RE.match(reason) or reason == "user"):
        return None
    if not isinstance(repo, str) or not _REPO_RE.match(repo):
        repo = "?"
    ev = {"ts": ts, "type": "plan_chain", "plan": plan, "code": code, "repo": repo}
    if code == "paused":
        ev["reason"] = reason
    return ev


def collect(ledger_path, db_path):
    try:
        with open(ledger_path, "r", encoding="utf-8", errors="replace") as f:
            lines = f.readlines()
    except Exception:
        return []
    events = []
    for line in lines:
        if not any('"%s"' % t in line for t in TYPES):
            continue
        try:
            d = json.loads(line)
        except Exception:
            continue
        if not isinstance(d, dict) or d.get("type") not in TYPES:
            continue
        p = d.get("payload")
        if not isinstance(p, dict):
            continue
        if d["type"] == "plan_chain":
            ev = plan_event(d.get("ts"), p)
            if ev:
                events.append(ev)
            continue
        task, code = _int(p.get("task")), p.get("code")
        if task is None or not isinstance(code, str) or not re.match(r"^[a-z_]{1,32}$", code):
            continue
        ts = d.get("ts")
        if not isinstance(ts, str) or not re.match(r"^[0-9T:.+\-Z]{10,40}$", ts):
            continue
        ev = {"ts": ts, "type": d["type"], "task": task, "code": code, "repo": repo_name(db_path, task)}
        for k in ("attempt", "new_task"):
            if _int(p.get(k)) is not None:
                ev[k] = p[k]
        events.append(ev)
    return events[-MAX_EVENTS:]


def main():
    for ev in collect(LEDGER, DB):
        sys.stdout.write(json.dumps(ev, ensure_ascii=False, separators=(",", ":")) + "\n")
    return 0


if __name__ == "__main__":
    sys.exit(main())
