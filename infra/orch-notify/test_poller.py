import re, unittest
import poller

def ev(task, code="accepted", ts="2026-12-12T07:51:05Z", **kw):
    d = {"ts": ts, "task": task, "code": code, "repo": "film-cam"}
    if code == "accepted":
        d.update(attempt=1, new_task=task + 1)
    d.update(kw)
    return d

class Sender:
    def __init__(self, ok=True): self.ok, self.texts = ok, []
    def __call__(self, t):
        self.texts.append(t); return self.ok

NOLOG = lambda m: None

class PollerTest(unittest.TestCase):
    def test_first_run_sends_nothing(self):
        s = Sender()
        st = poller.process([ev(149), ev(151, "attempts_exhausted")], None, s, 1000, NOLOG)
        self.assertEqual(s.texts, [])
        self.assertEqual(len(st["seen"]), 2)

    def test_new_event_sent_once(self):
        s = Sender(); st = {"seen": [], "sent": []}
        st = poller.process([ev(149)], st, s, 1000, NOLOG)
        st = poller.process([ev(149)], st, s, 1100, NOLOG)
        self.assertEqual(s.texts, ["[orch] film-cam 작업 #149이 실패해 자동 수정 작업 #150을 만들었습니다 (수정 1/2)."])

    def test_exact_exhausted_text(self):
        s = Sender(); poller.process([ev(151, "attempts_exhausted")], {"seen": [], "sent": []}, s, 1, NOLOG)
        self.assertEqual(s.texts, ["[orch] film-cam 작업 #151: 자동 수정이 한도(2번)에 닿아 멈췄습니다. 콘솔에서 확인해 주세요."])

    def test_auto_merge_sentences(self):
        def m(code, task=149, **kw):
            return {"ts": "2026-12-13T01:02:03Z", "type": "auto_merge", "task": task, "code": code, "repo": "film-cam", **kw}
        s = Sender(); st = {"seen": [], "sent": []}
        poller.process([m("merged"), m("review_warn", 150)], st, s, 1, NOLOG)
        self.assertEqual(s.texts, [
            "[orch] film-cam 작업 #149이 자동 병합되었습니다.",
            "[orch] film-cam 작업 #150: 자동 병합을 하지 않았습니다. 자동 리뷰에 경고가 있습니다. 직접 확인해 주세요(사유 코드 review_warn)."])

    def test_auto_merge_not_merged_says_why_and_what_to_do(self):
        def r(code):
            return poller.render({"ts": "2026-12-15T01:02:03Z", "type": "auto_merge", "task": 160, "code": code, "repo": "film-cam"})
        self.assertEqual(r("cap_reached"), "[orch] film-cam 작업 #160: 자동 병합을 하지 않았습니다. 하루 자동 병합 상한에 걸렸습니다. 직접 확인해 주세요(사유 코드 cap_reached).")
        self.assertIn("변경이 너무 커서", r("too_large"))
        self.assertIn("병합할 수 없는 상태", r("not_mergeable"))
        for code in poller.MERGE_WHY:
            self.assertIn("사유 코드 " + code, r(code))
            self.assertIn("직접 확인해 주세요", r(code))
        # a code with no clause keeps the plain sentence; the merged and nothing-to-review sentences are untouched
        self.assertEqual(r("switch_off"), "[orch] film-cam 작업 #160: 자동 병합을 하지 않았습니다(사유 코드 switch_off). 직접 확인해 주세요.")
        self.assertEqual(r("merged"), "[orch] film-cam 작업 #160이 자동 병합되었습니다.")
        self.assertIn("리뷰할 변경이 없어", r("nothing_to_review"))
        # every clause belongs to a known merge code, and no clause can carry text the repo or code did not
        self.assertTrue(set(poller.MERGE_WHY) <= poller.MERGE_CODES)
        for why in poller.MERGE_WHY.values():
            self.assertNotIn("{", why)

    def test_auto_merge_nothing_to_review_has_its_own_sentence(self):
        s = Sender(); st = {"seen": [], "sent": []}
        poller.process([{"ts": "2026-12-14T02:16:21Z", "type": "auto_merge", "task": 154, "code": "nothing_to_review", "repo": "film-cam"}], st, s, 1, NOLOG)
        self.assertEqual(s.texts, ["[orch] film-cam 작업 #154: 리뷰할 변경이 없어(삭제·이름 변경 등) 자동 병합을 하지 않았습니다. 직접 확인해 주세요."])

    def test_auto_merge_unknown_code_or_type_dropped_and_keys_differ(self):
        base = {"ts": "2026-12-13T01:02:03Z", "task": 149, "repo": "film-cam"}
        self.assertIsNone(poller.render({**base, "type": "auto_merge", "code": "accepted"}))      # a revise code, not a merge code
        self.assertIsNone(poller.render({**base, "type": "auto_merge", "code": "x; rm -rf /"}))
        self.assertIsNone(poller.render({**base, "type": "other", "code": "merged"}))
        self.assertIsNone(poller.render({**base, "type": "auto_revise", "code": "merged"}))       # a merge code, not a revise code
        self.assertNotEqual(poller.event_key({**base, "type": "auto_merge", "code": "failed"}),
                            poller.event_key({**base, "type": "auto_revise", "code": "failed"}))
        # an event of the first feed version (no type) is still a revise event with the old key
        self.assertEqual(poller.event_key({**base, "code": "accepted"}), "2026-12-13T01:02:03Z|149|accepted")

    def test_plan_chain_sentences_and_keys(self):
        def p(code, ts="2026-12-14T10:00:00Z", **kw):
            return {"ts": ts, "type": "plan_chain", "plan": "p_0123456789abcdef", "code": code, "repo": "film-cam", **kw}
        s = Sender(); st = {"seen": [], "sent": []}
        poller.process([p("paused", reason="pr_closed"), p("done", ts="2026-12-14T11:00:00Z")], st, s, 1, NOLOG)
        self.assertEqual(s.texts, [
            "[orch] film-cam 계획서 p_0123456789abcdef: 체인이 멈췄습니다(사유 코드 pr_closed). 콘솔에서 확인해 주세요.",
            "[orch] film-cam 계획서 p_0123456789abcdef: 모든 조각이 끝났습니다."])
        self.assertNotEqual(poller.event_key(p("paused", reason="failed")), poller.event_key(p("paused", reason="pr_closed")))

    def test_plan_chain_unknown_reason_or_plan_id_dropped(self):
        base = {"ts": "2026-12-14T10:00:00Z", "type": "plan_chain", "repo": "film-cam"}
        self.assertIsNone(poller.render({**base, "plan": "p_0123456789abcdef", "code": "paused", "reason": "user"}))
        self.assertIsNone(poller.render({**base, "plan": "p_0123456789abcdef", "code": "paused", "reason": "x; rm"}))
        self.assertIsNone(poller.render({**base, "plan": "p_0123456789abcdef", "code": "submitted"}))
        self.assertIsNone(poller.render({**base, "plan": "p_1", "code": "done"}))
        self.assertIsNone(poller.render({**base, "plan": "p_0123456789abcdef", "code": "done", "repo": "bad name!"}))

    def test_a_poller_without_plan_support_does_not_die_on_plan_events(self):
        # the old render() path: an unknown type is dropped (None), never an exception
        self.assertIsNone(poller.render({"ts": "2026-12-14T10:00:00Z", "type": "something_new", "task": 1, "code": "x", "repo": "r"}))

    def test_failed_send_retried_next_run(self):
        bad = Sender(ok=False); st = {"seen": [], "sent": []}
        st = poller.process([ev(149)], st, bad, 1000, NOLOG)
        self.assertEqual(st["seen"], [])
        good = Sender(); poller.process([ev(149)], st, good, 1200, NOLOG)
        self.assertEqual(len(good.texts), 1)

    def test_unknown_code_and_bad_fields_dropped(self):
        s = Sender()
        bad = [ev(1, "weird"), ev(2, repo="a b\n{x}"), ev(3, ts="nope"), ev(4, "accepted", new_task=None), "str", ev(True)]
        poller.process(bad, {"seen": [], "sent": []}, s, 1, NOLOG)
        self.assertEqual(s.texts, [])

    def test_no_hourly_cap_every_event_is_sent(self):
        # the person asked for no cap: a burst of events is sent one by one, never folded into a summary
        s = Sender(); events = [ev(i, ts="2026-12-12T07:%02d:00Z" % i) for i in range(10)]
        stop = {"ts": "2026-12-14T13:59:00Z", "type": "plan_chain", "plan": "p_0123456789abcdef", "code": "paused", "reason": "cancelled", "repo": "film-cam"}
        st = poller.process(events + [stop], {"seen": [], "sent": []}, s, 1_700_000_000, NOLOG)
        self.assertEqual(len(s.texts), 11)
        self.assertTrue(all("더 있습니다" not in t for t in s.texts))
        self.assertTrue(any("체인이 멈췄습니다" in t for t in s.texts))
        s2 = Sender()
        poller.process(events + [stop], st, s2, 1_700_000_100, NOLOG)
        self.assertEqual(s2.texts, [], "a sent event is not sent again")

    def test_feed_parse_failure(self):
        with self.assertRaises(ValueError): poller.parse_feed("not json\n")
        self.assertEqual(poller.parse_feed(""), [])

    def test_seen_truncated(self):
        st = {"seen": ["k%d" % i for i in range(600)], "sent": []}
        st = poller.process([], st, Sender(), 1, NOLOG)
        self.assertEqual(len(st["seen"]), 500)

    def test_messages_have_no_control_chars(self):
        for code in poller.TEMPLATES:
            t = poller.render(ev(5, code))
            self.assertIsNotNone(t, code)
            self.assertFalse(re.search(r"[{}<>\n\r\x00-\x1f]", t), code)

if __name__ == "__main__":
    unittest.main()


class SendEnvTest(unittest.TestCase):
    def test_send_sets_path_with_homebrew_and_reports_failures(self):
        import subprocess, io, contextlib
        seen = {}
        class R:  # a failed run with stderr
            returncode, stderr = 127, "env: node: No such file or directory\n"
        def fake_run(cmd, **kw):
            seen["env"], seen["cmd"] = kw.get("env"), cmd
            return R()
        old = subprocess.run
        subprocess.run = fake_run
        buf = io.StringIO()
        try:
            with contextlib.redirect_stdout(buf):
                ok = poller.send_openclaw("[orch] x")
        finally:
            subprocess.run = old
        self.assertFalse(ok)
        self.assertTrue(seen["env"]["PATH"].startswith("/opt/homebrew/bin:"))
        self.assertIn("rc=127", buf.getvalue())
        self.assertIn("node: No such file", buf.getvalue())
        self.assertNotIn("[orch] x", buf.getvalue())
