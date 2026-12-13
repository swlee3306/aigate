import json, os, sqlite3, tempfile, unittest
import feed


class FeedTest(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.db = os.path.join(self.d, "o.db")
        c = sqlite3.connect(self.db)
        c.execute("create table tasks(id integer primary key, repo text, prompt text)")
        c.execute("insert into tasks values(149,'/home/orch/repos/film-cam','SECRET PROMPT')")
        c.execute("insert into tasks values(7,'/x/bad name!','p')")
        c.commit(); c.close()
        self.led = os.path.join(self.d, "l.jsonl")

    def write(self, rows):
        with open(self.led, "w") as f:
            for r in rows:
                f.write((r if isinstance(r, str) else json.dumps(r)) + "\n")

    def ev(self, task, code="accepted", **kw):
        p = {"task": task, "code": code, **kw}
        return {"ts": "2026-12-12T07:51:05Z", "type": "auto_revise", "payload": p}

    def test_shape_and_repo(self):
        self.write([self.ev(149, attempt=1, new_task=150, detail="LEAK /secret/path")])
        out = feed.collect(self.led, self.db)
        self.assertEqual(out, [{"ts": "2026-12-12T07:51:05Z", "type": "auto_revise", "task": 149, "code": "accepted", "repo": "film-cam", "attempt": 1, "new_task": 150}])
        self.assertNotIn("LEAK", json.dumps(out))
        self.assertNotIn("SECRET", json.dumps(out))

    def test_auto_merge_events_carry_only_the_fixed_fields(self):
        self.write([{"ts": "2026-12-13T01:02:03Z", "type": "auto_merge", "payload": {"task": 149, "code": "merged", "detail": "LEAK /secret"}},
                    {"ts": "2026-12-13T01:03:03Z", "type": "auto_merge", "payload": {"task": 149, "code": "review_warn"}}])
        out = feed.collect(self.led, self.db)
        self.assertEqual(out, [
            {"ts": "2026-12-13T01:02:03Z", "type": "auto_merge", "task": 149, "code": "merged", "repo": "film-cam"},
            {"ts": "2026-12-13T01:03:03Z", "type": "auto_merge", "task": 149, "code": "review_warn", "repo": "film-cam"}])
        self.assertNotIn("LEAK", json.dumps(out))

    def test_bad_repo_name_is_question_mark(self):
        self.write([self.ev(7), self.ev(999)])
        self.assertEqual([e["repo"] for e in feed.collect(self.led, self.db)], ["?", "?"])

    def test_last_50_only_and_other_types_skipped(self):
        rows = [self.ev(149) for _ in range(60)] + [{"ts": "2026-12-12T07:51:05Z", "type": "task_submitted", "payload": {"task": 1}}, "garbage", '{"type":"auto_revise","payload":5}']
        self.write(rows)
        self.assertEqual(len(feed.collect(self.led, self.db)), 50)

    def test_missing_ledger_and_db(self):
        self.assertEqual(feed.collect(os.path.join(self.d, "none"), self.db), [])
        self.write([self.ev(149)])
        self.assertEqual(feed.collect(self.led, os.path.join(self.d, "none.db"))[0]["repo"], "?")

    def test_db_not_modified(self):
        before = os.stat(self.db).st_mtime_ns
        self.write([self.ev(149)])
        feed.collect(self.led, self.db)
        self.assertEqual(os.stat(self.db).st_mtime_ns, before)

    def test_invalid_fields_dropped(self):
        self.write([self.ev(True), self.ev(-1), self.ev(149, code="Bad Code!"), {"ts": "x", "type": "auto_revise", "payload": {"task": 1, "code": "failed"}}])
        self.assertEqual(feed.collect(self.led, self.db), [])


if __name__ == "__main__":
    unittest.main()
