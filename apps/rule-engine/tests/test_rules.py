import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from rule_engine import Rules

SCOPE = {"service": "chat", "event": "message_received", "view_id": "jev", "scope_id": "api"}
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
    "target": {"service": "one", "action": "call_agent"},
    "effects": ["wait", "ignore", "observe", "call_agent"],
}


class Trial(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.config = {
            "db": str(Path(tmp.name, "rules.sqlite")),
            "operator": "test",
            "sources": [dict(SCOPE, channel="c", app="chat", source_event="incoming")],
            "targets": [{"service": "one", "action": "call_agent", "channel": "c", "app": "one"}],
        }
        self.body = dict(MSG)
        self.history = []
        self.wakes = []
        self.subscribed = []
        self.denied = False
        self.lost = False
        self.rules = Rules(self.config, self.rpc)
        self.addCleanup(lambda: self.rules.db.close())

    def rpc(self, f):
        if f["type"] == "catalog":
            if self.denied:
                raise ValueError("denied")

            def row(name, actions):
                return {
                    "id": name,
                    "ready": True,
                    "actions": [
                        {"name": n, "source": {"channel": "c", "app": name, "action": n}} for n in actions
                    ],
                }

            events = [
                {"name": "message_received", "source": {"channel": "c", "app": "chat", "event": "incoming"}}
            ]
            return {
                "services": [
                    dict(row("chat", ["get_message", "read_history"]), events=events),
                    row("one", ["call_agent"]),
                ]
            }
        if f["type"] == "subscribe":
            cursor = f.get("cursor", "zero")
            self.subscribed.append(cursor)
            return {"subscription_id": "sub", "cursor": cursor, "active": True}
        if f["type"] == "unsubscribe":
            self.subscribed.append(None)
            return {}
        if f["action"] == "get_message":
            return QUESTION if f["input"]["message_id"] == "v7" else self.body
        if f["action"] == "read_history":
            return {
                "messages": [m for m in self.history if m["position"] > f["input"]["after"]],
                "has_more": False,
            }
        self.assertEqual(f["action"], "call_agent")
        self.assertEqual(set(f["input"]), {"content", "occasion_key"})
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

    def accept(self, prev, cursor, event):
        self.rules.accept(
            {
                "subscription_id": "sub",
                "service": "chat",
                "event": "message_received",
                "event_id": event,
                "previous_cursor": prev,
                "cursor": cursor,
                "payload": MSG,
            }
        )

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


if __name__ == "__main__":
    unittest.main()
