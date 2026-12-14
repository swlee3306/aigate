#!/usr/bin/env python3
"""orch-notify poller (Mac mini, docs/68 N-D3..N-D7). Python 3.9, stdlib only."""
import argparse
import json
import os
import re
import subprocess
import sys
import time

HOME = os.path.expanduser("~")
DIR = os.path.join(HOME, ".openclaw", "orch-notify")
STATE = os.path.join(DIR, "state.json")
KEY = os.path.join(HOME, ".ssh", "orch_notify_ed25519")
HOST = "ubuntu@192.168.1.200"
OPENCLAW = "/opt/homebrew/bin/openclaw"
TARGET = "user:000000000000000000"
MAX_SEEN = 500
HOURLY_CAP = 6

TEMPLATES = {
    "accepted": "[orch] {repo} 작업 #{task}이 실패해 자동 수정 작업 #{new_task}을 만들었습니다 (수정 {attempt}/2).",
    "attempts_exhausted": "[orch] {repo} 작업 #{task}: 자동 수정이 한도(2번)에 닿아 멈췄습니다. 콘솔에서 확인해 주세요.",
    "rerun_used": "[orch] {repo} 작업 #{task}: 같은 원인의 재실행을 이미 한 번 써서 멈췄습니다. 콘솔에서 확인해 주세요.",
    "rate_limited": "[orch] {repo} 작업 #{task}: 시간당 자동 작업 상한에 닿아 멈췄습니다.",
    "queue_full": "[orch] {repo} 작업 #{task}: 대기열이 가득 차 자동 수정을 만들지 못했습니다.",
    "invalid": "[orch] {repo} 작업 #{task}: 요청문이 너무 커서 자동 수정을 만들지 못했습니다.",
    "failed": "[orch] {repo} 작업 #{task}: 자동 수정을 만들지 못했습니다(내부 오류). 콘솔에서 확인해 주세요.",
}
# docs/69: the automatic merge. "merged" is the good news; every other code is one
# fixed sentence naming the code (only these codes are ever rendered).
MERGE_OK = "[orch] {repo} 작업 #{task}이 자동 병합되었습니다."
MERGE_NOT = "[orch] {repo} 작업 #{task}: 자동 병합을 하지 않았습니다(사유 코드 {code}). 직접 확인해 주세요."
MERGE_NOTHING = "[orch] {repo} 작업 #{task}: 리뷰할 변경이 없어(삭제·이름 변경 등) 자동 병합을 하지 않았습니다. 직접 확인해 주세요."
MERGE_CODES = frozenset([
    "nothing_to_review",
    "not_ok", "approval_history", "review_incomplete", "review_warn", "too_large", "size_unknown",
    "check_failed", "unsupported", "linked_task", "internal_error", "switch_off", "cap_reached", "not_open", "draft",
    "sha_mismatch", "not_mergeable", "forbidden", "api_error", "unknown", "bad_request", "registry_unavailable",
    "broker_unavailable",
])
# docs/75: a plan chain that stopped or finished. Only these reason codes are ever rendered.
PLAN_PAUSED = "[orch] {repo} 계획서 {plan}: 체인이 멈췄습니다(사유 코드 {reason}). 콘솔에서 확인해 주세요."
PLAN_DONE = "[orch] {repo} 계획서 {plan}: 모든 조각이 끝났습니다."
PLAN_REASONS = frozenset([
    "failed", "needs_approval", "cancelled", "error", "pr_closed", "stalled", "policy_off", "queue_blocked",
    "no_pr", "task_missing", "blocked_dependency", "nothing_merged", "submit_invalid", "bad_instruction",
    "sync_diverged", "sync_dirty", "sync_failed", "sync_ahead", "sync_detached", "sync_unsupported",
])
_PLAN_RE = re.compile(r"^p_[0-9a-f]{16}$")
_REPO_RE = re.compile(r"^[A-Za-z0-9._-]{1,40}$")
_TS_RE = re.compile(r"^[0-9T:.+\-Z]{10,40}$")


def _int(v):
    return v if isinstance(v, int) and not isinstance(v, bool) and 0 <= v < 10**9 else None


def event_key(ev):
    t = ev.get("type", "auto_revise")
    if t == "plan_chain":
        return "%s|%s|%s|%s|%s" % (t, ev.get("ts"), ev.get("plan"), ev.get("code"), ev.get("reason", ""))
    if t == "auto_revise":  # the key of the first version: state files stay valid
        return "%s|%s|%s" % (ev["ts"], ev["task"], ev["code"])
    return "%s|%s|%s|%s" % (t, ev["ts"], ev["task"], ev["code"])


def render(ev):
    """Return the fixed sentence for a valid event, else None (event dropped)."""
    if not isinstance(ev, dict):
        return None
    code = ev.get("code")
    kind = ev.get("type", "auto_revise")
    if kind == "plan_chain":
        return render_plan(ev)
    if kind == "auto_merge":
        tpl = (MERGE_OK if code == "merged" else MERGE_NOTHING if code == "nothing_to_review"
               else MERGE_NOT if code in MERGE_CODES else None)
    elif kind == "auto_revise":
        tpl = TEMPLATES.get(code) if isinstance(code, str) else None
    else:
        tpl = None
    if tpl is None:
        return None
    ts, repo = ev.get("ts"), ev.get("repo")
    task, new_task, attempt = _int(ev.get("task")), _int(ev.get("new_task")), _int(ev.get("attempt"))
    if not isinstance(ts, str) or not _TS_RE.match(ts) or task is None:
        return None
    if not isinstance(repo, str) or not (_REPO_RE.match(repo) or repo == "?"):
        return None
    if code == "accepted" and (new_task is None or attempt is None or attempt > 9):
        return None
    return tpl.format(repo=repo, task=task, new_task=new_task, attempt=attempt, code=code)


def render_plan(ev):
    code, reason, plan, repo, ts = ev.get("code"), ev.get("reason", ""), ev.get("plan"), ev.get("repo"), ev.get("ts")
    if not isinstance(ts, str) or not _TS_RE.match(ts) or not isinstance(plan, str) or not _PLAN_RE.match(plan):
        return None
    if not isinstance(repo, str) or not (_REPO_RE.match(repo) or repo == "?"):
        return None
    if code == "done":
        return PLAN_DONE.format(repo=repo, plan=plan)
    if code == "paused" and reason in PLAN_REASONS:
        return PLAN_PAUSED.format(repo=repo, plan=plan, reason=reason)
    return None


def parse_feed(text):
    events = []
    for line in text.splitlines():
        line = line.strip()
        if not line:
            continue
        d = json.loads(line)  # raises ValueError -> feed failure
        if not isinstance(d, dict):
            raise ValueError("not an object")
        events.append(d)
    return events


def load_state(path):
    try:
        with open(path, "r", encoding="utf-8") as f:
            s = json.load(f)
        if isinstance(s, dict) and isinstance(s.get("seen"), list):
            return s
    except Exception:
        pass
    return None


def save_state(path, s):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    tmp = path + ".tmp"
    with open(tmp, "w", encoding="utf-8") as f:
        json.dump(s, f)
    os.chmod(tmp, 0o600)
    os.replace(tmp, path)


def good_news(ev):
    """True for the events that need nothing from a person: an automatic merge that went through, a finished plan."""
    kind, code = ev.get("type", "auto_revise"), ev.get("code")
    return (kind == "auto_merge" and code == "merged") or (kind == "plan_chain" and code == "done")


def process(events, state, send, now, log):
    """Pure core. send(text)->bool. Returns the new state. state None = first run."""
    if state is None:
        seen = [event_key(e) for e in events if render(e)]
        log("first run: recorded %d events, sent nothing" % len(seen))
        return {"seen": seen[-MAX_SEEN:], "sent": [], "last_ok": now}
    seen = list(state["seen"])
    sent = [t for t in state.get("sent", []) if isinstance(t, (int, float)) and now - t < 3600]
    summary_at = state.get("summary_at", 0)
    pending = []
    for e in events:
        text = render(e)
        if text is None:
            log("dropped event (code=%r)" % (e.get("code") if isinstance(e, dict) else None))
            continue
        k = event_key(e)
        if k not in seen:
            pending.append((k, text, good_news(e)))
    # only when the hourly cap cannot hold them all: what needs a person goes first, good news ("merged", "all
    # slices done") last (otherwise the feed order is kept)
    if len(pending) > HOURLY_CAP - len(sent):
        pending.sort(key=lambda p: p[2])
    pending = [(k, text) for k, text, _ in pending]
    overflow = 0
    for k, text in pending:
        if len(sent) < HOURLY_CAP:
            if send(text):
                sent.append(now)
                seen.append(k)
            else:
                log("send failed, will retry: %s" % k)
        else:
            overflow += 1
            seen.append(k)
    if overflow and now - summary_at >= 3600:
        if send("[orch] 알림 %d건이 더 있습니다. 콘솔을 확인해 주세요." % overflow):
            summary_at = now
    return {"seen": seen[-MAX_SEEN:], "sent": sent, "summary_at": summary_at, "last_ok": now}


def fetch_feed():
    cmd = ["/usr/bin/ssh", "-i", KEY, "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes",
           "-o", "ConnectTimeout=10", "-o", "StrictHostKeyChecking=yes", HOST]
    r = subprocess.run(cmd, capture_output=True, text=True, timeout=40)
    if r.returncode != 0:
        raise RuntimeError("ssh exit %d" % r.returncode)
    return r.stdout


def send_openclaw(text, dry_run=False):
    cmd = [OPENCLAW, "message", "send", "--channel", "discord", "--target", TARGET, "-m", text]
    if dry_run:
        cmd.append("--dry-run")
    # launchd runs with PATH=/usr/bin:/bin:/usr/sbin:/sbin; openclaw is a node script
    # (#!/usr/bin/env node) under /opt/homebrew/bin, so PATH is set explicitly.
    env = dict(os.environ, PATH="/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin")
    try:
        r = subprocess.run(cmd, capture_output=True, text=True, timeout=60, env=env)
    except Exception as e:
        print(time.strftime("%Y-%m-%d %H:%M:%S"), "send error: %s" % type(e).__name__, flush=True)
        return False
    if r.returncode != 0:
        # exit code and the first 120 printable characters of stderr (never the message)
        tail = "".join(c for c in (r.stderr or "").strip().splitlines()[-1:][0:1][0] if c.isprintable())[:120] if (r.stderr or "").strip() else ""
        print(time.strftime("%Y-%m-%d %H:%M:%S"), "send failed: rc=%d %s" % (r.returncode, tail), flush=True)
    return r.returncode == 0


def main(argv=None):
    ap = argparse.ArgumentParser()
    ap.add_argument("--dry-run", action="store_true", help="print texts, send nothing, do not save state")
    ap.add_argument("--test-message", action="store_true", help="send one fixed test DM and exit")
    a = ap.parse_args(argv)

    def log(m):
        print(time.strftime("%Y-%m-%d %H:%M:%S"), m, flush=True)

    if a.test_message:
        return 0 if send_openclaw("[orch] 알림 시험입니다", a.dry_run) else 1
    try:
        events = parse_feed(fetch_feed())
    except Exception as ex:
        log("feed failed: %s" % type(ex).__name__)
        return 1
    state = load_state(STATE)
    if a.dry_run:
        process(events, state, lambda t: (log("DRY: " + t) or True), time.time(), log)
        return 0
    new = process(events, state, lambda t: send_openclaw(t), time.time(), log)
    save_state(STATE, new)
    return 0


if __name__ == "__main__":
    sys.exit(main())
