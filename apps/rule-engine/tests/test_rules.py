import importlib.util
import json
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from rule_engine import Rules, material

SCOPE = {"instance_ref": "inst-chat-a", "event": "message_received", "view_id": "jev", "scope_id": "api"}
AUTHOR = {"issuer": "chat.local", "subject": "hansion"}
QUESTION = {"scope_id": "api", "message_id": "v7", "position": 15}
MSG = {
    "scope_id": "api",
    "message_id": "answer",
    "position": 16,
    "author": AUTHOR,
    "reply_to_message_id": "v7",
    "content": "用 next_cursor，末页为空。",
}
SPEC = {
    "rule_id": "follow",
    "purpose_ref": "v7-answer",
    "enabled": True,
    "source": SCOPE,
    "params": {"author": AUTHOR, "reply_to": "v7", "required_terms": ["next_cursor", "末页"]},
    "handler": {"builtin": "reply", "revision": "1"},
    "target": {"instance_ref": "inst-one-a", "action": "call_agent"},
    "effects": ["wait", "ignore", "observe", "call_agent"],
}


class Trial(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.config = {
            "db": str(Path(tmp.name, "rules.sqlite")),
            "operator": "test",
            "sources": [dict(SCOPE, channel="c", app="chat")],
            "targets": [{"instance_ref": "inst-one-a", "action": "call_agent", "channel": "c", "app": "one"}],
        }
        self.body = dict(MSG)
        self.history = []
        self.wakes = []
        self.deliveries = []
        self.subscribed = []
        self.denied = False
        self.lost = False
        self.calls = []
        self.signal = None
        self.rules = Rules(self.config, self.rpc)
        self.addCleanup(lambda: self.rules.db.close())

    def rpc(self, f):
        if f["type"] == "catalog":
            if self.denied:
                raise ValueError("denied")

            def row(ref, app, actions):
                return {
                    "id": ref,
                    "ready": True,
                    "actions": [
                        {"name": n, "source": {"channel": "c", "app": app, "action": n}} for n in actions
                    ],
                }

            events = [
                {"name": "message_received", "source": {"channel": "c", "app": "chat", "event": "message_received"}}
            ]
            return {
                "instances": [
                    dict(row("inst-chat-a", "chat", ["get_message", "read_history"]), events=events),
                    row("inst-one-a", "one", ["call_agent", "get_attention", "revoke_attention"]),
                    row("model-use", "model-use", ["evaluate_signal", "get_operation"]),
                ]
            }
        if f["type"] == "subscribe":
            self.assertEqual(f["instance_ref"], SCOPE["instance_ref"])
            self.assertEqual(f["event"], SCOPE["event"])
            cursor = f.get("cursor", "zero")
            self.subscribed.append(cursor)
            return {"subscription_id": "sub", "cursor": cursor, "active": True}
        if f["type"] == "unsubscribe":
            self.subscribed.append(None)
            return {}
        self.assertEqual((f["type"], f["target"]), ("request", "instance"))
        app = {"inst-chat-a": "chat", "inst-one-a": "one", "model-use": "model-use"}[f["instance_ref"]]
        self.assertEqual(f["expected_source"], {"channel": "c", "app": app, "action": f["action"]})
        if f["action"] == "get_message":
            if f["input"]["message_id"] == "v8":
                return dict(QUESTION, message_id="v8", position=17)
            return QUESTION if f["input"]["message_id"] == "v7" else self.body
        if f["action"] == "read_history":
            return {
                "messages": [m for m in self.history if m["position"] > f["input"]["after"]],
                "has_more": False,
            }
        if f["action"] in ("get_attention", "revoke_attention"):
            revoke = f["action"] == "revoke_attention"
            result = getattr(self, "result", "received")
            self.calls.append((f["action"], f["input"]["occasion_key"]))
            if result == "absent":
                return dict(f["input"], state=result)
            return dict(
                f["input"],
                delivery_id="delivered",
                revoked=revoke,
                ra=getattr(self, "ra", {}),
                state="withdrawn" if revoke else result,
            )
        if f["instance_ref"] == "model-use":
            return self.signal(f)
        self.assertEqual(f["action"], "call_agent")
        self.assertEqual(set(f["input"]), {"content", "occasion_key"})
        self.deliveries.append(f)
        self.wakes.append(f["input"]["occasion_key"])
        if self.lost:
            raise TimeoutError()
        return {"delivery_id": "delivered"}

    def call(self, name, **args):
        return self.rules.call("test", name, args)

    def apply(self):
        result = self.call("apply_rule", request_id="install", spec=SPEC)
        self.rules.tick()
        return result

    def state(self):
        return self.call("get_rule", rule_id="follow")

    def decisions(self):
        return self.call("list_decisions", rule_id="follow")["items"]

    def restart(self):
        self.rules.db.close()
        self.rules = Rules(self.config, self.rpc)
        self.rules.tick()

    def poll(self):
        with self.rules.db:
            self.rules.db.execute("UPDATE dispatch SET due=1 WHERE due IS NOT NULL")
        self.rules.tick()

    def accept(self, prev, cursor, event):
        self.rules.accept(
            {
                "subscription_id": "sub",
                "instance_ref": "inst-chat-a",
                "event": "message_received",
                "event_id": event,
                "previous_cursor": prev,
                "cursor": cursor,
                "payload": MSG,
            }
        )

    def message_rule(self, **kwargs):
        self.config["sources"][0].update(
            receiver={"issuer": "ra.lab", "subject": "test"}, deployment="chat-main", ra_target="inst-one-a"
        )
        self.config["targets"][0]["mode"] = "ra"
        params = {"after_position": 15, "required_terms": ["next_cursor"]}
        params.update(kwargs)
        return dict(SPEC, params=params, handler={"builtin": "message", "revision": "1"})

    def test_group_filters_no_reply_or_author_and_reject_own_echo(self):
        rule = self.message_rule()
        plain = {k: v for k, v in MSG.items() if k != "reply_to_message_id"}
        actor = self.config["sources"][0]["receiver"]
        def preview(spec, *messages):
            rows = self.call("preview_rule", rule=spec, samples=[{"mock": m} for m in messages])
            return [r["effect"] for r in rows["items"]]

        self.assertEqual(
            preview(rule, plain, dict(plain, content={"text": "next_cursor"}), dict(plain, position=15),
                    dict(plain, scope_id="other"), dict(plain, author=actor), dict(plain, content="no")),
            ["call_agent", "call_agent", "ignore", "ignore", "ignore", "observe"],
        )
        mention = self.message_rule(required_terms=[], mention=actor)
        self.assertEqual(preview(mention, plain, dict(plain, mentions=[actor]),
                                 dict(plain, mentions=[dict(actor, issuer="other")])),
                         ["ignore", "call_agent", "ignore"])
        author = self.message_rule(author=AUTHOR)
        self.assertEqual(preview(author, plain, dict(plain, author=dict(AUTHOR, issuer="other"))),
                         ["call_agent", "ignore"])
        self.assertTrue(material(plain).startswith("chat_"))
        self.assertEqual(self.wakes, [])

    def test_group_requires_explicit_boundary_binding_and_intent(self):
        rule = self.message_rule()
        for extra in [
            {"after_position": -1}, {"after_position": True}, {"after_position": 2**63},
            {"review_due_ms": 1}, {"reply_to": "v7"}, {"required_terms": []},
            {"author": {"subject": "test"}}, {"mention": AUTHOR},
        ]:
            with self.subTest(extra=extra), self.assertRaises(ValueError):
                self.rules.validate(dict(rule, params={**rule["params"], **extra}))
        self.config["sources"][0].pop("receiver")
        with self.assertRaises(ValueError):
            self.rules.validate(rule)
        self.config["targets"][0].pop("mode")
        for field in ["author", "reply_to"]:
            with self.subTest(field=field), self.assertRaises(ValueError):
                self.rules.validate(dict(SPEC, params={k: v for k, v in SPEC["params"].items() if k != field}))

    def test_group_entry_pinned_to_receiver_even_with_multiple_authorized_targets(self):
        spec = self.message_rule()
        other = dict(self.config["targets"][0], instance_ref="inst-other")
        self.config["targets"].append(other)
        switched = dict(spec, target={"instance_ref": "inst-other", "action": "call_agent"})
        with self.assertRaisesRegex(ValueError, "not bound"):
            self.rules.validate(switched)
        self.config["targets"][0].pop("mode")
        with self.assertRaisesRegex(ValueError, "assigned"):
            self.rules.validate(spec)

    def test_ordinary_message_deduplicates_live_history_and_two_purposes(self):
        first = self.message_rule()
        second = dict(first, rule_id="other", purpose_ref="another", params={"after_position": 15, "author": AUTHOR})
        for spec in (first, second):
            self.call("apply_rule", request_id=spec["rule_id"], spec=spec)
        self.body.pop("reply_to_message_id")
        self.rules.tick()
        self.accept("zero", "one", "first")
        self.history = [self.body]
        self.rules.next_check = 0
        while self.rules.tick():
            pass
        self.assertEqual(self.wakes, [["chat", "chat-main", "api"]])
        self.assertEqual(self.state()["history_position"], 16)
        results = self.call("list_decisions")["items"]
        self.assertEqual(sorted(d["status"] for d in results), ["coalesced", "delivered"])
        self.assertFalse(self.state()["pending_confirmation"])
        self.restart()
        self.accept("one", "two", "replay")
        while self.rules.tick():
            pass
        self.assertEqual(len(self.wakes), 1)
        self.body = dict(self.body, position=17, message_id="next")
        self.history.append(self.body)
        self.restart()
        while self.rules.tick():
            pass
        self.assertEqual(self.wakes, [["chat", "chat-main", "api"]] * 2)
        self.assertNotEqual(self.deliveries[0]["call_id"], self.deliveries[1]["call_id"])
        content = json.loads(self.deliveries[-1]["input"]["content"])
        self.assertEqual(content, {"type": "chat.message_received", "message": {
            "message_id": "next", "scope_id": "api", "position": 17}})
        self.assertNotIn("get_attention", self.calls)

    def test_group_replay_on_lost_ack_uses_original_request_and_rechecks_grants(self):
        self.call("apply_rule", request_id="first", spec=self.message_rule())
        self.lost = True
        self.history = [MSG]
        self.rules.tick()
        self.assertEqual(self.decisions()[0]["status"], "unknown")
        self.denied = True
        self.poll()
        self.assertEqual(len(self.wakes), 1)
        self.denied = self.lost = False
        self.poll()
        self.assertEqual(len(self.wakes), 2)
        self.assertEqual(self.deliveries[0], self.deliveries[1])
        self.assertEqual(self.decisions()[0]["status"], "delivered")
        self.assertFalse(self.state()["pending_confirmation"])

    def test_group_pause_after_lost_ack_never_resubmits(self):
        spec = self.message_rule()
        self.call("apply_rule", request_id="first", spec=spec)
        self.lost = True
        self.history = [MSG]
        self.rules.tick()
        self.call("apply_rule", request_id="pause", spec=dict(spec, enabled=False), expected_revision=1)
        self.poll()
        self.assertEqual(len(self.wakes), 1)
        self.assertEqual(self.decisions()[0]["status"], "unknown")
        self.assertEqual(self.calls, [])

    def test_group_lookback_starts_at_zero_and_resumes(self):
        spec = self.message_rule(after_position=0)
        self.call("apply_rule", request_id="first", spec=spec)
        self.rules.tick()
        self.assertEqual(self.state()["history_position"], 0)
        self.body = dict(self.body, position=1)
        self.history = [self.body]
        self.restart()
        self.assertEqual(self.state()["history_position"], 1)
        self.assertEqual(len(self.wakes), 1)

    def test_same_event_from_another_instance_cannot_advance_the_stream(self):
        self.apply()
        before = self.state()["subscription"]
        with self.assertRaises(ValueError):
            self.rules.accept(dict(SCOPE, instance_ref="inst-chat-b", subscription_id="sub",
                                   event_id="wrong", previous_cursor="zero", cursor="next", payload=MSG))
        self.assertEqual(self.state()["subscription"], before)
        self.assertFalse(self.wakes or self.decisions())

    def test_preview_has_no_effects(self):
        mocks = [
            dict(MSG, reply_to_message_id="else"),
            dict(MSG, content=None),
            dict(MSG, content="收到"),
            MSG,
            dict(MSG, author=dict(AUTHOR, issuer="another")),
        ]
        results = self.call("preview_rule", rule=SPEC, samples=[{"mock": m} for m in mocks])
        self.assertEqual(
            [r["effect"] for r in results["items"]], ["ignore", "wait", "observe", "call_agent", "ignore"]
        )
        self.assertFalse(self.wakes or self.subscribed or self.call("list_decisions")["items"])

    def test_ownership_cas_pause_resume_and_remove(self):
        first = self.apply()
        self.assertEqual(first, self.call("apply_rule", request_id="install", spec=SPEC))
        with self.assertRaises(ValueError):
            self.rules.call("other", "get_rule", {"rule_id": "follow"})
        with self.assertRaises(ValueError):
            self.call("apply_rule", request_id="install", spec=dict(SPEC, enabled=False))
        with self.assertRaises(ValueError):
            self.call("apply_rule", request_id="retry", spec=SPEC, expected_revision=9)
        self.denied = True
        self.call("apply_rule", spec=dict(SPEC, enabled=False), request_id="pause", expected_revision=1)
        self.rules.tick()
        self.assertEqual(self.state()["state"], "paused")
        self.assertEqual(self.subscribed, ["zero", None])
        self.call("apply_rule", spec=SPEC, request_id="resume", expected_revision=2)
        self.rules.tick()
        self.assertEqual(self.state()["state"], "blocked")
        self.call("remove_rule", rule_id="follow", request_id="remove", expected_revision=3)
        self.assertFalse(self.call("list_rules")["items"])

    def test_worker_handoff_fences_second_process_and_requires_same_owner(self):
        program = Path(__file__).resolve().parents[1] / "worker.py"

        def start(operator):
            proc = subprocess.Popen(
                [sys.executable, "-B", "-X", "utf8", str(program)],
                stdin=subprocess.PIPE,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
                encoding="utf8",
            )
            self.addCleanup(proc.__exit__, None, None, None)
            self.addCleanup(proc.kill)
            init = {"type": "start", "protocol": 1, "config": dict(self.config, operator=operator)}
            proc.stdin.write(json.dumps(init) + "\n")
            proc.stdin.flush()
            return proc

        first = start("test")
        self.assertEqual(json.loads(first.stdout.readline())["type"], "ready")
        duplicate = start("test")
        self.assertNotEqual(duplicate.wait(5), 0)
        self.assertIn("locked", duplicate.stderr.read())
        first.kill()
        first.wait(5)
        impostor = start("unrelated")
        self.assertNotEqual(impostor.wait(5), 0)
        self.assertIn("state owner changed", impostor.stderr.read())
        second = start("test")
        self.assertEqual(json.loads(second.stdout.readline())["type"], "ready")
        second.communicate('{"type":"stop"}\n', timeout=5)
        self.assertEqual(second.returncode, 0)

    def test_out_of_order_restart_and_history_overlap(self):
        self.apply()
        self.accept("first", "later", "e2")
        self.assertEqual(self.state()["subscription"]["cursor"], "zero")
        self.rules.db.close()
        self.rules = Rules(self.config, self.rpc)
        self.rules.tick()
        self.accept("zero", "first", "e1")
        self.accept("zero", "first", "e1")
        self.assertEqual(self.state()["subscription"]["cursor"], "later")
        self.history = [MSG]
        self.rules.next_check = 0
        while self.rules.tick():
            pass
        self.assertEqual(len(self.wakes), 1)
        self.assertEqual(self.state()["history_position"], 16)
        self.assertEqual(self.call("list_decisions")["items"][0]["status"], "delivered")

    def test_unknown_is_never_resent(self):
        self.lost = True
        self.apply()
        self.accept("zero", "first", "e1")
        self.rules.tick()
        self.lost = False
        self.accept("first", "next", "e2")
        self.rules.tick()
        self.assertEqual(len(self.wakes), 1)
        self.assertEqual(self.call("list_decisions")["items"][0]["status"], "unknown")

    def test_waiting_rechecks_evidence_without_a_second_event(self):
        self.body["content"] = None
        self.apply()
        self.accept("zero", "first", "e1")
        self.rules.tick()
        self.assertEqual(self.state()["waiting"], 1)
        self.body = MSG
        with self.rules.db:
            self.rules.db.execute("UPDATE waits SET retry_ms=1")
        self.rules.next_check = 0
        self.rules.tick()
        self.assertEqual(len(self.wakes), 1)
        self.assertEqual(self.state()["waiting"], 0)

    def test_one_subscription_two_rules_one_purpose(self):
        self.apply()
        self.call("apply_rule", request_id="parallel", spec=dict(SPEC, rule_id="copy"))
        self.rules.tick()
        self.assertEqual(self.subscribed, ["zero"])
        self.accept("zero", "first", "e1")
        while self.rules.tick():
            pass
        self.assertEqual(len(self.wakes), 1)
        self.call("remove_rule", rule_id="follow", expected_revision=1, request_id="retire")
        self.rules.tick()
        self.assertEqual(self.subscribed, ["zero"])
        self.assertEqual(self.call("get_rule", rule_id="copy")["state"], "active")
        self.poll()
        self.assertEqual(self.calls[-1], ("get_attention", self.wakes[0]))
        self.call("remove_rule", rule_id="copy", expected_revision=1, request_id="retire-copy")
        self.poll()
        self.assertEqual(self.calls[-1], ("revoke_attention", self.wakes[0]))
        self.assertEqual(self.decisions()[0]["status"], "withdrawn")

    def test_unknown_recovered_after_restart_and_bad_completion_not_counted(self):
        self.lost = True
        self.apply()
        self.accept("zero", "first", "e1")
        self.rules.tick()
        self.restart()
        self.poll()
        self.assertEqual(self.decisions()[0]["receipt"]["delivery_id"], "delivered")
        self.result = "completed"
        self.poll()
        self.assertTrue(self.decisions()[0]["reconciliation"]["pending"])
        self.assertEqual(self.decisions()[0]["receipt"]["state"], "received")
        self.ra = {"run_id": "run", "delivery_id": "ra-notice", "event_id": "event", "status": "completed"}
        self.poll()
        self.assertEqual(self.decisions()[0]["receipt"]["ra"], self.ra)
        self.assertFalse(self.decisions()[0]["reconciliation"]["pending"])
        self.assertEqual(len(self.wakes), 1)

    def test_confirmed_absence_retries_same_key_once_receipt_prevents_replay(self):
        self.lost = True
        self.apply()
        self.accept("zero", "first", "e1")
        self.rules.tick()
        self.lost = False
        self.result = "absent"
        self.poll()
        self.poll()
        self.assertEqual(self.wakes, [self.wakes[0]] * 2)
        self.assertEqual(self.decisions()[0]["reconciliation"]["error"], "delivery unresolved")

    def test_binding_change_never_replays_or_queries_a_different_target(self):
        self.lost = True
        self.apply()
        self.accept("zero", "first", "e1")
        self.rules.tick()
        self.config["targets"][0]["channel"] = "another"
        self.poll()
        self.assertFalse(self.calls)
        self.assertEqual(len(self.wakes), 1)
        self.assertEqual(self.decisions()[0]["reconciliation"]["error"], "attention binding changed")

    def test_history_gap_fences_due_review_and_late_history_wins(self):
        self.history = [dict(MSG, position=18)]
        spec = dict(SPEC, params=dict(SPEC["params"], review_due_ms=1))
        self.call("apply_rule", request_id="due", spec=spec)
        self.rules.tick()
        self.assertEqual(self.state()["gap"], "history gap")
        self.assertFalse(self.wakes)
        self.history = [MSG]
        self.restart()
        self.rules.next_check = 0
        self.rules.tick()
        self.assertTrue(self.state()["history_at_tail"])
        self.assertEqual(len(self.wakes), 1)
        self.assertEqual(self.decisions()[0]["evidence"]["message_id"], "answer")

    def test_no_event_review_once_and_separate_interest_survives_pause(self):
        spec = dict(SPEC, params=dict(SPEC["params"], review_due_ms=1))
        self.call("apply_rule", request_id="due", spec=spec)
        self.call("apply_rule", request_id="other", spec=dict(spec, rule_id="other", purpose_ref="other"))
        self.rules.tick()
        self.restart()
        self.assertEqual(len(set(self.wakes)), 2)
        self.assertEqual(len(self.wakes), 2)
        self.call("apply_rule", spec=dict(spec, enabled=False), request_id="pause", expected_revision=1)
        self.poll()
        self.assertEqual(self.decisions()[0]["status"], "withdrawn")
        self.assertEqual(self.call("list_decisions", rule_id="other")["items"][0]["status"], "delivered")

    def test_same_id_switches_question_despite_old_receipt_and_delayed_duplicate(self):
        self.apply()
        self.accept("zero", "first", "e1")
        self.rules.tick()
        self.result = "completed"
        self.ra = dict(run_id="old", delivery_id="notice", event_id="event", status="completed")
        self.poll()
        original = self.decisions()[0]
        self.assertEqual(original["receipt"]["ra"]["run_id"], "old")
        spec = dict(SPEC, params=dict(SPEC["params"], reply_to="v8", review_due_ms=1))
        changed = self.call("apply_rule", request_id="switch", expected_revision=1, spec=spec)
        self.assertIsNone(changed["history_position"])
        self.accept("first", "second", "e2")
        self.restart()
        self.rules.next_check = 0
        self.rules.tick()
        self.restart()
        self.assertEqual(len(set(self.wakes)), 2)
        self.assertEqual(len(self.wakes), 2)
        rows = {d["revision"]: d for d in self.decisions()}
        self.assertEqual(rows[1]["receipt"], original["receipt"])
        self.assertEqual(rows[2]["evidence"]["message_id"], "v8")

    def test_deadline_change_replaces_timer_but_preserves_real_reply(self):
        due = dict(SPEC, params=dict(SPEC["params"], review_due_ms=1))
        self.call("apply_rule", request_id="due", spec=due)
        self.rules.tick()
        (old,) = self.wakes
        later = dict(SPEC, params=dict(SPEC["params"], review_due_ms=2))
        self.call("apply_rule", request_id="change", expected_revision=1, spec=later)
        self.restart()
        self.assertIn(("revoke_attention", old), self.calls)
        self.assertEqual(len(set(self.wakes)), 2)
        self.history = [MSG]
        self.restart()
        self.assertEqual(len(self.wakes), 3)
        answer = self.wakes[-1]
        self.call(
            "apply_rule",
            request_id="again",
            expected_revision=2,
            spec=dict(SPEC, params=dict(SPEC["params"], review_due_ms=3)),
        )
        self.restart()
        self.poll()
        self.restart()
        self.assertEqual(len(self.wakes), 3)
        self.assertNotIn(("revoke_attention", answer), self.calls)
        self.assertIn(("get_attention", answer), self.calls)

    def test_legacy_receipts_migrate_only_current_replies_once(self):
        self.apply()
        self.accept("zero", "first", "e1")
        self.rules.tick()
        due = dict(SPEC, rule_id="other", params=dict(SPEC["params"], reply_to="v8", review_due_ms=1))
        self.call("apply_rule", request_id="second", spec=due)
        self.restart()
        self.assertEqual(len(self.wakes), 2)
        # Recreate the pre-upgrade schema only in this temporary test ledger.
        self.rules.db.executescript("DROP TABLE answers; DROP TABLE migrations;")
        self.restart()
        rows = self.rules.db.execute("SELECT rule, revision FROM answers").fetchall()
        self.assertEqual([tuple(r) for r in rows], [("follow", 1)])
        self.call("apply_rule", request_id="switch", expected_revision=1, spec=dict(due, rule_id="follow"))
        self.restart()
        self.assertIsNone(self.rules.one("SELECT 1 FROM answers"))
        self.assertEqual(len(self.wakes), 2)

    def test_switch_back_rechecks_previously_observed_response_after_restart(self):
        self.history = [MSG]
        observed = dict(SPEC, params=dict(SPEC["params"], required_terms=["another term"], review_due_ms=1))
        self.call("apply_rule", request_id="one", spec=observed)
        self.restart()
        self.assertEqual(self.decisions()[0]["effect"], "observe")
        other = dict(SPEC, params=dict(SPEC["params"], reply_to="v8"))
        self.call("apply_rule", request_id="two", expected_revision=1, spec=other)
        self.restart()
        self.call("apply_rule", request_id="back", expected_revision=2, spec=observed)
        self.restart()
        self.restart()
        self.assertEqual(len(self.decisions()), 1)
        self.assertFalse(self.wakes)

    def test_shared_timer_withdraws_only_when_last_rule_stops(self):
        due = dict(SPEC, params=dict(SPEC["params"], review_due_ms=1))
        self.call("apply_rule", request_id="one", spec=due)
        self.call("apply_rule", request_id="two", spec=dict(due, rule_id="two"))
        self.rules.tick()
        (timer,) = self.wakes
        self.call("remove_rule", rule_id="follow", request_id="first-stop", expected_revision=1)
        self.restart()
        self.poll()
        self.assertNotIn(("revoke_attention", timer), self.calls)
        self.call("remove_rule", rule_id="two", request_id="second-stop", expected_revision=1)
        self.restart()
        self.assertIn(("revoke_attention", timer), self.calls)
        self.assertEqual(self.wakes, [timer])

    def test_full_mention_required_and_recompute_needs_explicit_grant(self):
        who = {"issuer": "chat.local", "subject": "jev"}
        rule = dict(SPEC, params=dict(SPEC["params"], mention=who))
        samples = [
            {"mock": dict(MSG, mentions=[dict(who, issuer="other")], content="@jev " + MSG["content"])},
            {"mock": dict(MSG, mentions=[who])},
        ]
        args = {"rule": rule, "samples": samples, "mode": "recompute", "request_id": "trial"}
        with self.assertRaises(ValueError):
            self.call("preview_rule", **args)
        self.config["allow_recompute"] = True
        preview = self.call("preview_rule", **args)
        self.assertEqual([item["effect"] for item in preview["items"]], ["ignore", "call_agent"])
        with self.assertRaises(ValueError):
            self.call("preview_rule", **dict(args, samples=[samples[0]]))
        self.assertFalse(self.wakes or self.decisions())

    def test_model_use_lost_receipt_replay_and_separate_preview_budget(self):
        path = Path(__file__).resolve().parents[4] / "loom-oi-apps/apps/model-use/worker.py"
        if not path.is_file() or not importlib.util.find_spec("jsonschema"):
            self.skipTest("requires sibling model-use and its jsonschema dependency")
        module_spec = importlib.util.spec_from_file_location("fixture_model_use", path)
        worker = importlib.util.module_from_spec(module_spec)
        module_spec.loader.exec_module(worker)
        provider_calls = []

        class Provider(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_POST(self):
                provider_calls.append(json.loads(self.rfile.read(int(self.headers["Content-Length"]))))
                answer = json.dumps({"answer": "yes", "evidence": [0], "uncertainty": "low"})
                body = json.dumps(
                    {"choices": [{"message": {"content": answer}}], "usage": {"total_tokens": 42}}
                ).encode()
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

        server = ThreadingHTTPServer(("127.0.0.1", 0), Provider)
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.body = dict(MSG, content="与上次一致。")
        signal = {"instance_ref": "model-use", "action": "evaluate_signal", "revision": "v1", "model_ref": "m"}
        self.config.update(
            allow_recompute=True,
            signals=[
                dict(
                    signal,
                    app="model-use",
                    channel="c",
                    grant_id="local-v7",
                    max_live_calls=1,
                    max_preview_calls=1,
                    question="回答与原问题一致吗",
                    source=SCOPE,
                    purpose_ref=SPEC["purpose_ref"],
                    expires_ms=int(time.time() * 1000) + 60000,
                )
            ],
        )
        rule = dict(SPEC, signal=signal, budget={"max_model_calls_per_event": 1})
        grant = {
            "instance_ref": "model-use",
            "identity": "test",
            "routes": ["m"],
            "actions": ["evaluate_signal", "get_operation"],
            "materials": {
                material(self.body): {
                    "text": self.body["content"],
                    "expires": time.time() + 60,
                    "actions": ["evaluate_signal"],
                }
            },
        }
        config = {
            "db": str(Path(self.config["db"]).with_name("model.db")),
            "grants": [grant],
            "routes": {
                "m": {
                    "model": "fixture",
                    "revision": "v1",
                    "location": "local",
                    "actions": ["evaluate_signal"],
                    "max_chars": 4096,
                    "base_url": f"http://127.0.0.1:{server.server_port}",
                }
            },
        }
        operations = []

        def infer(f):
            operations.append(f["action"])
            result = worker.execute(
                config,
                {
                    "context": {"instance_ref": "model-use", "access_identity": "test"},
                    "handler": f["action"],
                    "input": f["input"],
                },
            )
            if len(operations) == 1:
                raise TimeoutError()
            return result

        self.signal = infer
        self.call("apply_rule", request_id="install", spec=rule)
        self.rules.tick()
        self.accept("zero", "first", "e1")
        self.rules.tick()
        self.assertEqual(self.state()["waiting"], 1)
        with self.rules.db:
            self.rules.db.execute("UPDATE waits SET retry_ms=1")
        self.restart()
        self.assertEqual(len(self.wakes), 1)
        self.assertEqual(operations, ["evaluate_signal", "get_operation"])
        self.assertEqual(self.decisions()[0]["inference"]["usage"]["total_tokens"], 42)
        samples = [{"event_ref": "e1"}]
        reuse = self.call("preview_rule", rule=rule, samples=samples)
        self.assertEqual(reuse["items"][0]["model_calls"], 0)
        self.assertEqual(len(provider_calls), 1)
        preview = {"rule": rule, "samples": samples, "mode": "recompute", "request_id": "preview"}
        self.assertEqual(self.call("preview_rule", **preview)["items"][0]["model_calls"], 1)
        self.assertEqual(self.call("preview_rule", **preview)["items"][0]["model_calls"], 0)
        with self.assertRaises(ValueError):
            self.call("preview_rule", **dict(preview, request_id="another"))
        self.assertEqual(self.state()["model_calls"], 1)
        self.assertEqual(self.state()["preview_model_calls"], 1)
        self.assertEqual(len(self.wakes), 1)
        self.assertEqual(len(provider_calls), 2)


if __name__ == "__main__":
    unittest.main()
