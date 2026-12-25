"""One trusted operator per process and database. No direct network access."""

import hashlib
import json
import sqlite3
import time
import uuid
from pathlib import Path

ACTIONS = ("list_rules", "get_rule", "apply_rule", "preview_rule", "list_decisions", "remove_rule")
EFFECTS = {"ignore", "observe", "wait", "call_agent"}
FAILURES = (
    ValueError,
    TypeError,
    LookupError,
    AttributeError,
    OverflowError,
    RecursionError,
    sqlite3.Error,
    OSError,
)


def check(ok, message="invalid input"):
    if not ok:
        raise ValueError(message)


def text(s, limit=160):
    check(type(s) is str and 0 < len(s) <= limit and s.strip() == s)
    return s


def dump(value):
    return json.dumps(value, ensure_ascii=False, sort_keys=True, allow_nan=False, separators=(",", ":"))


def key(*args):
    return hashlib.sha256(dump(args).encode()).hexdigest()


def now_ms():
    return int(time.time() * 1000)


def select(row, *keys):
    return {name: row[name] for name in keys}


def source_ref(s):
    return key(s["instance_ref"], s["event"])


REVIEW = {"builtin": "review", "revision": "1"}


def question_scope(spec):
    p = spec["params"]
    return (
        spec["source"],
        spec["purpose_ref"],
        p.get("reply_to"),
        p.get("after_position"),
        p.get("author"),
        p.get("mention"),
        spec.get("target"),
    )


def actor(value):
    check(type(value) is dict and set(value) == {"issuer", "subject"}, "invalid actor")
    for name in value.values():
        check(not any(c.isspace() for c in text(name)), "invalid actor")
    return value


def evidence_for(msg):
    data = select(msg, "scope_id", "message_id", "author", "content")
    if "reply_to_message_id" in msg:
        data["reply_to_message_id"] = msg["reply_to_message_id"]
    return data


def material(msg):
    """Only a registered, revision-specific material can be resolved by model-use."""
    return "chat_" + key(evidence_for(msg))


def direct(binding):
    return binding.get("mode") == "ra"


def public_error(exc):
    if isinstance(exc, ValueError) and type(exc) is ValueError:
        return str(exc)[:120]
    return "rule dependency or state unavailable"


class Rules:
    """The worker serializes state changes. RPC waits do not block the transport."""

    def __init__(self, config, rpc):
        self.identity = text(config["operator"], 512)
        check(not self.identity.startswith("anonymous:"), "dedicated operator required")
        self.config = config
        self.rpc = rpc
        path = Path(config["db"])
        check(path.is_absolute())
        path.parent.mkdir(parents=True, exist_ok=True)
        self.db = sqlite3.connect(path, timeout=4)
        self.db.row_factory = sqlite3.Row
        self.db.executescript(Path(__file__).with_name("state.sql").read_text(encoding="utf8"))
        with self.db:
            owner = self.one("SELECT identity FROM owner")
            if owner:
                check(owner[0] == self.identity, "state owner changed")
            else:
                self.db.execute("INSERT INTO owner VALUES(?)", (self.identity,))
            self.db.execute("UPDATE streams SET subscription=NULL")
            self.db.execute("UPDATE rules SET state='saved' WHERE state IN ('active','blocked')")
            self.db.execute("UPDATE decisions SET status='unknown' WHERE status='sending'")
            # Existing ledgers can prove an answer only in the current
            # revision. Never infer a reply from a previous timer receipt.
            if not self.one("SELECT 1 FROM migrations WHERE name='answers'"):
                self.db.execute(
                    """INSERT OR IGNORE INTO answers SELECT d.rule,d.revision,d.id
                    FROM rules r JOIN decisions d ON d.rule=r.id AND d.revision=r.rev
                    WHERE r.removed=0 AND d.effect IN ('call_agent','observe','wait')
                    AND d.status<>'retired' AND d.handler<>?""",
                    (dump(REVIEW),),
                )
                self.db.execute("INSERT INTO migrations VALUES('answers')")
        self.listening = {}
        self.registrations = {}
        self.next_check = 0.0

    def one(self, sql, *args):
        return self.db.execute(sql, args).fetchone()

    def bound(self, role, raw):
        fields = ("instance_ref", "event", "view_id", "scope_id") if role == "sources" else ("instance_ref", "action")
        check(isinstance(raw, dict))
        wanted = select(raw, *fields)
        for v in wanted.values():
            text(v)
        options = [o for o in self.config.get(role, []) if select(o, *fields) == wanted]
        check(len(options) == 1, "binding denied")
        chosen = options[0]
        if role == "handlers":
            rev = text(raw.get("revision"))
            check(chosen.get("revision", rev) == rev, "handler not approved")
        return chosen

    def validate(self, spec):
        check(type(spec) is dict and len(dump(spec)) <= 8192)
        text(spec["rule_id"])
        text(spec["purpose_ref"])
        check(type(spec["enabled"]) is bool)
        params = spec["params"]
        check(type(params) is dict)
        source = self.bound("sources", spec["source"])
        ordinary = "after_position" in params
        if ordinary:
            after = params["after_position"]
            check(type(after) is int and 0 <= after < 2**63, "invalid history boundary")
            check("reply_to" not in params and "review_due_ms" not in params, "mixed rule boundaries")
            receiver = actor(source.get("receiver"))
            if "author" in params:
                check(actor(params["author"]) != receiver, "cannot wake on own messages")
            if "mention" in params:
                check(params["mention"] == receiver, "mention must match receiver")
        else:
            actor(params.get("author"))
            text(params.get("reply_to"))
        delay = params.get("wait_ms", 300000)
        check(type(delay) is int and 1000 <= delay <= 86400000)
        if "review_due_ms" in params:
            due = params["review_due_ms"]
            check(type(due) is int and 0 < due <= 9007199254740991)
        check(isinstance(spec["effects"], list) and set(spec["effects"]) <= EFFECTS)
        check({"ignore", "observe", "wait"} <= set(spec["effects"]))
        limit = spec.get("budget", {}).get("max_model_calls_per_event", 0)
        check(type(limit) is int and limit in (0, 1))
        if "signal" in spec:
            check(limit == 1, "model budget required")
            self.signal_binding(spec)
        if "mention" in params:
            actor(params["mention"])
        if "builtin" in spec["handler"]:
            expected = "message" if ordinary else "reply"
            check(spec["handler"] == {"builtin": expected, "revision": "1"}, "invalid builtin")
            terms = params.get("required_terms", [])
            check(type(terms) is list and len(terms) <= 20)
            for term in terms:
                text(term)
            if ordinary and "call_agent" in spec["effects"]:
                check(terms or "mention" in params or "author" in params, "missing message filter")
        else:
            self.bound("handlers", spec["handler"])
        if "call_agent" in spec["effects"]:
            check(spec["target"]["action"] == "call_agent")
            target = self.bound("targets", spec["target"])
            if ordinary and "ra_target" in source:
                check(direct(target), "chat view assigned to fixed RA entry")
            if direct(target):
                check(ordinary, "direct group routing requires after_position")
                check(source.get("ra_target") == target["instance_ref"], "RA entry not bound to this chat view")
                text(source.get("deployment"))
                check(len(dump(["chat", source["deployment"], source["scope_id"]]).encode()) <= 512)

    def call(self, operator, method, args):
        check(operator == self.identity and method in ACTIONS, "operator denied")
        check(type(args) is dict and len(dump(args)) < 160000)
        if method in ("remove_rule", "apply_rule"):
            return self.write(method, args)
        if method == "get_rule":
            return self.get(self.load(args["rule_id"]))
        if method == "preview_rule":
            return self.preview(args)
        return self.list(method, args)

    def load(self, rid):
        row = self.one("SELECT * FROM rules WHERE id=? AND removed=0", text(rid))
        check(row, "rule unavailable")
        return row

    def get(self, row):
        stream = self.one("SELECT * FROM streams WHERE source=?", row["source"])
        jobs = self.one("SELECT count(*) FROM jobs WHERE rule=?", row["id"])[0]
        waits = self.one("SELECT count(*) FROM decisions WHERE rule=? AND status='waiting'", row["id"])[0]
        missing = self.one("SELECT count(*) FROM inbox WHERE source=? AND contiguous=0", row["source"])[0]
        coverage = self.one("SELECT * FROM coverage WHERE rule=? AND revision=?", row["id"], row["rev"])
        return {
            "rule_id": row["id"],
            "revision": row["rev"],
            "spec": json.loads(row["spec"]),
            "effective_revision": row["rev"] if row["state"] == "active" else None,
            "state": row["state"],
            "history_position": row["history"],
            "history_checked_at_ms": coverage["checked_ms"] if coverage else None,
            "history_at_tail": bool(coverage and coverage["complete"] and not row["gap"]),
            "pending_confirmation": self.pending_confirmation(row["id"]),
            "gap": row["gap"],
            "subscription": dict(stream) if stream and row["state"] == "active" else None,
            "waiting": waits,
            "pending": jobs,
            "non_contiguous": missing,
            "model_calls": self.one("SELECT count(*) FROM inference WHERE rule=? AND mode='live'", row["id"])[
                0
            ],
            "preview_model_calls": self.one(
                "SELECT count(*) FROM inference WHERE rule=? AND mode='preview'", row["id"]
            )[0],
        }

    def pending_confirmation(self, rid):
        return self.one(
            """SELECT count(*) FROM decisions d LEFT JOIN dispatch p ON p.decision=d.id
            WHERE d.rule=? AND (d.status='unknown' OR p.due IS NOT NULL)""",
            rid,
        )[0]

    def write(self, method, a):
        request = text(a["request_id"])
        signature = key(a)
        remove = method == "remove_rule"
        with self.db:
            self.db.execute("BEGIN IMMEDIATE")
            prev = self.one("SELECT * FROM receipts WHERE action=? AND request_id=?", method, request)
            if prev:
                check(prev["signature"] == signature, "request conflict")
                return json.loads(prev["response"])
            rid = text(a["rule_id"] if remove else a["spec"]["rule_id"])
            old = self.one("SELECT * FROM rules WHERE id=?", rid)
            if old:
                check(
                    not old["removed"]
                    and type(a.get("expected_revision")) is int
                    and old["rev"] == a["expected_revision"],
                    "stale or retired rule",
                )
            else:
                check(not remove and a.get("expected_revision") is None, "stale or missing rule")
            rev = old["rev"] + 1 if old else 1
            keep = keep_timer = False
            if remove:
                self.db.execute("UPDATE rules SET state='removed',rev=?,removed=1 WHERE id=?", (rev, rid))
                state = "removed"
            else:
                spec = a["spec"]
                pausing = (
                    old and not spec["enabled"] and spec == {**json.loads(old["spec"]), "enabled": False}
                )
                if not pausing:
                    self.validate(spec)
                state = "saved" if spec["enabled"] else "paused"
                src = source_ref(spec["source"])
                if old:
                    prior = json.loads(old["spec"])
                    keep = question_scope(prior) == question_scope(spec)
                    keep_timer = keep and prior["params"].get("review_due_ms") == spec["params"].get(
                        "review_due_ms"
                    )
                    self.db.execute(
                        "UPDATE rules SET rev=?,spec=?,source=?,state=?,history=?,gap=NULL WHERE id=?",
                        (rev, dump(spec), src, state, old["history"] if keep else None, rid),
                    )
                    if keep and state == "saved":
                        self.db.execute("UPDATE jobs SET revision=? WHERE rule=?", (rev, rid))
                else:
                    self.db.execute(
                        "INSERT INTO rules(id,rev,source,spec,state) VALUES(?,?,?,?,?)",
                        (rid, rev, src, dump(spec), state),
                    )
            self.db.execute("DELETE FROM jobs WHERE rule=? AND revision<>?", (rid, rev))
            self.db.execute("UPDATE decisions SET status='retired' WHERE rule=? AND status='waiting'", (rid,))
            self.db.execute("DELETE FROM waits WHERE rule=?", (rid,))
            if keep:
                self.db.execute("UPDATE answers SET revision=? WHERE rule=?", (rev, rid))
            else:
                self.db.execute("DELETE FROM answers WHERE rule=?", (rid,))
            # Deadline edits withdraw the old timer, not a real answer that
            # is still being processed. A different question drops both.
            if keep and state == "saved":
                if not keep_timer:
                    self.db.execute(
                        "DELETE FROM interests WHERE rule=? AND decision IN (SELECT id FROM decisions WHERE handler=?)",
                        (rid, dump(REVIEW)),
                    )
                self.db.execute("UPDATE interests SET revision=? WHERE rule=?", (rev, rid))
            else:
                self.db.execute("DELETE FROM interests WHERE rule=?", (rid,))
            self.db.execute("""UPDATE dispatch SET withdraw=1,due=0 WHERE due IS NOT NULL AND withdraw=0
                AND NOT EXISTS(SELECT 1 FROM interests i WHERE i.decision=dispatch.decision)""")
            result = {
                "rule_id": rid,
                "revision": rev,
                "state": state,
                "history_position": old["history"] if old and (keep or remove) else None,
                "pending_confirmation": self.pending_confirmation(rid),
            }
            self.db.execute(
                "INSERT INTO receipts VALUES(?,?,?,?)", (method, request, signature, dump(result))
            )
        self.next_check = 0.0
        return result

    def list(self, method, a):
        scope = key(self.identity, method, {k: v for k, v in a.items() if k != "cursor"})
        offset = 0
        if "cursor" in a:
            sig, rest = text(a["cursor"]).split(".")
            offset = int(rest)
            check(offset >= 0 and sig == key(scope, offset), "cursor does not match query")
        limit = a.get("limit", 20)
        check(type(limit) is int and 1 <= limit <= 40)
        rows = []
        if method == "list_rules":
            for r in self.db.execute("SELECT * FROM rules WHERE removed=0 ORDER BY id"):
                spec = json.loads(r["spec"])
                if a.get("query", "") not in r["id"] or a.get("state", r["state"]) != r["state"]:
                    continue
                if any(spec["source"].get(k) != v for k, v in a.get("source", {}).items()):
                    continue
                last = self.one(
                    "SELECT effect,status,updated FROM decisions WHERE rule=? ORDER BY updated DESC LIMIT 1",
                    r["id"],
                )
                rows.append(
                    {
                        "rule_id": r["id"],
                        "revision": r["rev"],
                        "state": r["state"],
                        "purpose_ref": spec["purpose_ref"],
                        "last": dict(last) if last else None,
                    }
                )
                if len(rows) > offset + limit:
                    break
            rows = rows[offset:]
        else:
            q = self.db.execute(
                """SELECT d.*,p.attempts,p.withdraw,p.last_error,p.due FROM decisions d
                   LEFT JOIN dispatch p ON p.decision=d.id WHERE rule=COALESCE(?,rule)
                   AND event=COALESCE(?,event) ORDER BY updated DESC,id LIMIT ? OFFSET ?""",
                (a.get("rule_id"), a.get("event_ref"), limit + 1, offset),
            )
            for r in q:
                rows.append(
                    {
                        "decision_id": r["id"],
                        "rule_id": r["rule"],
                        "revision": r["revision"],
                        "event_ref": r["event"],
                        "evidence": json.loads(r["evidence"]),
                        "handler": json.loads(r["handler"]),
                        "effect": r["effect"],
                        "reason": r["reason"],
                        "inference": self.inference_receipt(r["id"], "live"),
                        "status": r["status"],
                        "receipt": json.loads(r["receipt"]) if r["receipt"] else None,
                        "reconciliation": {
                            "attempts": r["attempts"],
                            "withdrawing": bool(r["withdraw"]),
                            "pending": r["due"] is not None,
                            "error": r["last_error"],
                        }
                        if r["attempts"] is not None
                        else None,
                        "updated_at_ms": r["updated"],
                    }
                )
        n = offset + limit
        return {"items": rows[:limit], "next_cursor": f"{key(scope, n)}.{n}" if len(rows) > limit else None}

    def request(self, binding, action, args, call_id=None):
        target = {"channel": binding["channel"], "app": binding["app"], "action": action}
        return self.rpc(
            {
                "type": "request",
                "target": "instance",
                "instance_ref": binding["instance_ref"],
                "action": action,
                "input": args,
                "expected_source": target,
                "expected_revision": binding.get("binding_revision", ""),
                "call_id": call_id or uuid.uuid4().hex,
            }
        )

    def verify(self, spec, catalog):
        self.validate(spec)
        for role, field in (
            ("sources", "source"),
            ("handlers", "handler"),
            ("targets", "target"),
            ("signals", "signal"),
        ):
            if field == "signal" and "signal" not in spec:
                continue
            if field == "handler" and "builtin" in spec[field]:
                continue
            if field == "target" and "call_agent" not in spec["effects"]:
                continue
            binding = self.bound(role, spec[field])
            instance = catalog.get(binding["instance_ref"])
            check(instance and instance.get("ready"), "instance unavailable")
            base = select(binding, "channel", "app")
            if field == "source":
                check(
                    any(
                        e["name"] == binding["event"]
                        and e["source"] == dict(base, event=binding["event"])
                        for e in instance.get("events") or []
                    ),
                    "source changed",
                )
                names = ("get_message", "read_history")
            elif field == "signal":
                names = ("evaluate_signal", "get_operation")
            else:
                names = (
                    (binding["action"], "get_attention", "revoke_attention")
                    if field == "target" and not direct(binding)
                    else (binding["action"],)
                )
            for name in names:
                item = next((x for x in instance["actions"] if x["name"] == name), None)
                check(item and item["source"] == dict(base, action=name), "action changed")
                if field == "handler":
                    check(item.get("action_revision") == spec[field]["revision"], "handler changed")

    def catalog(self):
        response = self.rpc({"type": "catalog"})
        return {s["id"]: s for s in response["instances"]}

    def tick(self):
        self.recover()
        if time.monotonic() >= self.next_check:
            self.next_check = time.monotonic() + 3
            self.reconcile()
        job = self.one("""SELECT j.*, r.spec FROM jobs j JOIN rules r ON j.rule=r.id AND j.revision=r.rev
                          WHERE r.state='active' ORDER BY j.rowid LIMIT 1""")
        if job:
            self.handle(job)
            return True
        return False

    def reconcile(self):
        active = self.db.execute("SELECT * FROM rules WHERE state IN ('active','saved','blocked')").fetchall()
        needed = {r["source"] for r in active}
        for src in list(self.listening):
            if src not in needed:
                self.rpc({"type": "unsubscribe", "subscription_id": self.listening[src]})
                del self.listening[src]
                self.registrations.pop(src, None)
                with self.db:
                    self.db.execute("UPDATE streams SET subscription=NULL WHERE source=?", (src,))
        if not active:
            return
        try:
            catalog = self.catalog()
        except FAILURES:
            catalog = {}
        for r in active:
            spec = json.loads(r["spec"])
            try:
                self.verify(spec, catalog)
                src = r["source"]
                if src not in self.listening:
                    s = spec["source"]
                    packet = {
                        "type": "subscribe",
                        "instance_ref": s["instance_ref"],
                        "event": s["event"],
                        "call_id": self.registrations.setdefault(src, uuid.uuid4().hex),
                    }
                    prev = self.one("SELECT cursor FROM streams WHERE source=?", src)
                    if prev:
                        packet.update(cursor=prev[0])
                    reply = self.rpc(packet)
                    check(reply.get("active"), "subscription not active")
                    sub, cursor = text(reply["subscription_id"]), text(reply["cursor"], 8192)
                    with self.db:
                        self.db.execute(
                            """INSERT INTO streams VALUES(?,?,?,?)
                          ON CONFLICT(source) DO UPDATE SET subscription=excluded.subscription""",
                            (src, cursor, cursor, sub),
                        )
                    self.listening[src] = sub
                question = self.history(r, spec)
                self.check_waits(r)
                if question:
                    self.review(r, spec, question)
                state, gap = "active", None
            except FAILURES as exc:
                state, gap = "blocked", public_error(exc)
            with self.db:
                self.db.execute(
                    "UPDATE rules SET state=?,gap=? WHERE id=? AND rev=?", (state, gap, r["id"], r["rev"])
                )

    def check_waits(self, row):
        now = int(time.time() * 1000)
        with self.db:
            pending = self.db.execute(
                "SELECT * FROM waits WHERE rule=? AND revision=? AND retry_ms<=?",
                (row["id"], row["rev"], now),
            ).fetchall()
            for w in pending:
                if w["deadline_ms"] <= now:
                    self.db.execute(
                        """UPDATE decisions SET status='expired',reason='evidence not confirmed before deadline'
                                      WHERE id=? AND status='waiting'""",
                        (w["decision"],),
                    )
                    self.db.execute("DELETE FROM waits WHERE decision=?", (w["decision"],))
                else:
                    self.enqueue(row, w["event"], json.loads(w["locator"]))
                    self.db.execute(
                        "UPDATE waits SET retry_ms=? WHERE decision=?", (now + 3000, w["decision"])
                    )

    def history(self, r, spec):
        binding = self.bound("sources", spec["source"])
        scope = binding["scope_id"]
        after = r["history"]
        prior = self.one("SELECT question FROM coverage WHERE rule=? AND revision=?", r["id"], r["rev"])
        if "after_position" in spec["params"]:
            question = None
            if after is None:
                after = spec["params"]["after_position"]
        elif after is None or not prior:
            mid = spec["params"]["reply_to"]
            start = self.request(binding, "get_message", {"message_id": mid})
            check(start["scope_id"] == scope and start["message_id"] == mid, "original question unavailable")
            question = select(start, "scope_id", "message_id", "position")
            if after is None:
                after = start["position"]
        else:
            question = json.loads(prior["question"])
        check(type(after) is int and after >= 0)
        page = self.request(binding, "read_history", {"scope_id": scope, "after": after, "limit": 25})
        check(len(page["messages"]) <= 25 and type(page["has_more"]) is bool)
        check(not page["has_more"] or page["messages"], "history gap")
        with self.db:
            for msg in page["messages"]:
                check(msg["scope_id"] == scope and msg["position"] == after + 1, "history gap")
                after += 1
                self.enqueue(r, "history-" + key(scope, msg["message_id"]), msg)
            self.db.execute("UPDATE rules SET history=? WHERE id=? AND rev=?", (after, r["id"], r["rev"]))
            self.db.execute(
                "INSERT OR REPLACE INTO coverage VALUES(?,?,?,?,?)",
                (r["id"], r["rev"], now_ms(), int(not page["has_more"]), dump(question)),
            )
        if page.get("has_more"):
            self.next_check = min(self.next_check, time.monotonic() + 0.2)
            return None
        return question

    def review(self, row, spec, question):
        due = spec["params"].get("review_due_ms")
        if not due or now_ms() < due:
            return
        rid = row["id"]
        if self.one("SELECT 1 FROM jobs WHERE rule=?", rid) or self.one(
            "SELECT 1 FROM waits WHERE rule=?", rid
        ):
            return
        if self.one("SELECT 1 FROM answers WHERE rule=? AND revision=?", rid, row["rev"]):
            return
        # This is an observation at a specific checked boundary, never a
        # claim that silence proves intent. One re-reads history on admission.
        decision = key("review", spec["source"], question, spec["purpose_ref"], due, spec.get("target"))
        if self.one("SELECT 1 FROM decisions WHERE id=?", decision):
            if "call_agent" in spec["effects"]:
                with self.db:
                    self.db.execute(
                        """INSERT OR IGNORE INTO interests SELECT decision,?,? FROM dispatch
                            WHERE decision=? AND withdraw=0 AND due IS NOT NULL""",
                        (rid, row["rev"], decision),
                    )
            return
        wake = "call_agent" in spec["effects"]
        with self.db:
            self.db.execute(
                "INSERT INTO decisions VALUES(?,?,?,?,?,?,?,?,?,?,NULL,?)",
                (
                    decision,
                    rid,
                    row["rev"],
                    "review-" + decision,
                    dump(question),
                    key(question, spec),
                    dump(REVIEW),
                    "call_agent" if wake else "observe",
                    "history checked through current tail, reply not confirmed",
                    "sending" if wake else "recorded",
                    now_ms(),
                ),
            )
            if wake:
                target = self.bound("targets", spec["target"])
                content = dump(
                    {"message": question, "purpose_ref": spec["purpose_ref"], "review_due_ms": due}
                )
                self.stage(decision, target, content, rid, row["rev"])
        if wake:
            self.send(decision, target, content)

    def enqueue(self, r, event, msg):
        loc = select(msg, "message_id", "scope_id", "position")
        if loc["position"] <= json.loads(r["spec"])["params"].get("after_position", 0):
            return
        self.db.execute("INSERT OR IGNORE INTO jobs VALUES(?,?,?,?)", (r["id"], r["rev"], event, dump(loc)))

    def accept(self, frame):
        src = source_ref(frame)
        check(
            src in self.listening and self.listening[src] == frame["subscription_id"],
            "subscription unavailable",
        )
        event, cursor, prev = (
            text(frame["event_id"], 512),
            text(frame["cursor"], 8192),
            text(frame["previous_cursor"], 8192),
        )
        msg = frame["payload"]
        loc = {
            "message_id": text(msg["message_id"]),
            "scope_id": text(msg["scope_id"]),
            "position": msg["position"],
        }
        check(type(loc["position"]) is int and loc["position"] > 0 and prev != cursor)
        if not any(
            item["scope_id"] == loc["scope_id"] and source_ref(item) == src for item in self.config["sources"]
        ):
            loc = {"out_of_scope": key(loc)}
        with self.db:
            old = self.one("SELECT * FROM inbox WHERE source=? AND event=?", src, event)
            if old:
                check(old["locator"] == dump(loc) and old["cursor"] == cursor, "event conflict")
                return
            self.db.execute("INSERT INTO inbox VALUES(?,?,?,?,?,0)", (src, event, prev, cursor, dump(loc)))
            tail = self.one("SELECT cursor FROM streams WHERE source=?", src)[0]
            while True:
                row = self.one(
                    "SELECT * FROM inbox WHERE source=? AND previous=? AND contiguous=0", src, tail
                )
                if not row:
                    break
                payload = json.loads(row["locator"])
                for r in self.db.execute(
                    "SELECT * FROM rules WHERE source=? AND state IN ('active','blocked','saved')", (src,)
                ):
                    if json.loads(r["spec"])["source"]["scope_id"] == payload.get("scope_id"):
                        self.enqueue(r, row["event"], payload)
                self.db.execute(
                    "UPDATE inbox SET contiguous=1 WHERE source=? AND event=?", (src, row["event"])
                )
                tail = row["cursor"]
            self.db.execute("UPDATE streams SET cursor=? WHERE source=?", (tail, src))

    def mismatch(self, spec, msg):
        params = spec["params"]
        if msg.get("scope_id") != spec["source"]["scope_id"]:
            return "different scope"
        if "author" in params and msg.get("author") != params["author"]:
            return "different author"
        if "after_position" in params:
            position = msg.get("position")
            if type(position) is not int or position <= params["after_position"]:
                return "before handoff"
            if actor(msg.get("author")) == self.bound("sources", spec["source"])["receiver"]:
                return "own message"
        elif msg.get("reply_to_message_id") != params["reply_to"]:
            return "not a reply to the tracked question"
        if "mention" in params and params["mention"] not in msg.get("mentions", []):
            return "recipient not mentioned"
        return None

    def judge(self, spec, msg):
        params = spec["params"]
        mismatch = self.mismatch(spec, msg)
        if mismatch:
            return "ignore", mismatch
        content = msg.get("content")
        if "after_position" in params and isinstance(content, dict):
            content = content.get("text")
        if msg.get("pending") or not isinstance(content, str) or not content.strip():
            return "wait", "message content not yet readable"
        if "builtin" in spec["handler"]:
            terms = params.get("required_terms", [])
            if (terms or "after_position" in params) and all(term in content for term in terms):
                if "call_agent" in spec["effects"]:
                    return "call_agent", "message conditions matched"
            return "observe", "insufficient evidence"
        binding = self.bound("handlers", spec["handler"])
        evidence = evidence_for(msg)
        if "after_position" in params:
            evidence.update(position=msg["position"], mentions=msg.get("mentions", []))
        check(len(dump(evidence)) <= 32768, "message exceeds decision budget")
        output = self.request(
            binding,
            binding["action"],
            {"__program_revision": spec["handler"]["revision"], "event": evidence, "params": params},
        )
        check(isinstance(output, dict) and set(output) <= {"effect", "reason"}, "invalid proposal")
        check(output["effect"] in spec["effects"], "effect not allowed")
        return output["effect"], text(output["reason"], 300)

    def signal_binding(self, spec):
        signal = spec["signal"]
        binding = self.bound("signals", signal)
        check(
            signal["action"] == "evaluate_signal"
            and binding["app"] == "model-use"
            and binding["purpose_ref"] == spec["purpose_ref"]
            and binding["source"] == spec["source"]
            and text(signal["revision"]) == binding["revision"]
            and text(signal["model_ref"]) == binding["model_ref"]
            and type(binding["expires_ms"]) is int
            and binding["expires_ms"] > now_ms(),
            "signal scope or revision unavailable",
        )
        text(binding["grant_id"])
        text(binding["question"], 1024)
        return binding

    def inference_receipt(self, decision, mode):
        row = self.one(
            "SELECT request,state,usage,created_ms FROM inference WHERE decision=? AND mode=?", decision, mode
        )
        if row:
            return {
                "request_id": row["request"],
                "status": row["state"],
                "usage": json.loads(row["usage"] or "null"),
                "created_at_ms": row["created_ms"],
            }

    def infer(self, spec, msg, decision, mode):
        """Reserve before issuing. Outstanding requests can only be queried,
        including when a process dies before the provider can acknowledge.
        """
        binding = self.signal_binding(spec)
        grant = binding["grant_id"]
        limit = binding.get("max_" + mode + "_calls", 0)
        check(type(limit) is int and limit > 0, "model mode denied")
        request = key("inference", self.identity, mode, decision)
        args = {
            "request_id": request,
            "model_ref": binding["model_ref"],
            "question": binding["question"],
            "choices": ["yes", "no"],
            "evidence": [material(msg)],
        }
        signature = key(args, spec)
        with self.db:
            self.db.execute("BEGIN IMMEDIATE")
            prior = self.one("SELECT * FROM inference WHERE request=?", request)
            if prior:
                check(
                    prior["signature"] == signature and prior["binding"] == dump(binding),
                    "inference scope changed",
                )
            else:
                held = self.one("SELECT count(*) FROM inference WHERE grant_id=? AND mode=?", grant, mode)[0]
                check(held < limit, "inference budget exhausted")
                self.db.execute(
                    "INSERT INTO inference VALUES(?,?,?,?,?,?,?,'unconfirmed',NULL,?)",
                    (request, decision, spec["rule_id"], mode, grant, dump(binding), signature, now_ms()),
                )
        try:
            if prior:
                answer = self.request(binding, "get_operation", {"request_id": request})
            else:
                answer = self.request(binding, "evaluate_signal", args)
            check(
                answer["request_id"] == request
                and answer["model_ref"] == binding["model_ref"]
                and answer["revision"] == binding["revision"]
                and answer["attempts"] == 1
                and answer["status"] in ("completed", "invalid_output", "pending", "unconfirmed"),
                "wrong operation",
            )
            usage = answer.get("usage")
            check(
                usage is None
                or (
                    type(usage) is dict
                    and len(usage) <= 16
                    and all(type(v) is int and v >= 0 for v in usage.values())
                )
            )
            self.signal_binding(spec)
            with self.db:
                self.db.execute(
                    "UPDATE inference SET state=?,usage=? WHERE request=?",
                    (answer["status"], dump(usage), request),
                )
            if answer["status"] == "completed":
                result = answer["result"]
                if result["answer"] is None:
                    return "wait", "signal evidence insufficient"
                check(result["answer"] in ("yes", "no") and result["evidence"] == [0], "unsupported signal")
                if result["answer"] == "yes" and "call_agent" in spec["effects"]:
                    return "call_agent", "registered evidence supported the signal"
                return "observe", "signal did not authorize a wake"
        except FAILURES:
            pass
        return "wait", "inference result not confirmed"

    def preview(self, a):
        rule = a["rule"]
        if "revision" in rule:
            row = self.load(rule["rule_id"])
            check(row["rev"] == rule["revision"], "revision unavailable")
            rule = json.loads(row["spec"])
        self.validate(rule)
        mode = a.get("mode", "reuse")
        check(mode in ("reuse", "recompute"))
        if mode == "recompute":
            check(self.config.get("allow_recompute") is True, "recomputation denied")
            request = text(a["request_id"])
            with self.db:
                prior = self.one(
                    "SELECT signature FROM receipts WHERE action='preview_rule' AND request_id=?", request
                )
                check(not prior or prior[0] == key(a), "request conflict")
                self.db.execute(
                    "INSERT OR IGNORE INTO receipts VALUES('preview_rule',?,?,'{}')", (request, key(a))
                )
        check(type(a["samples"]) is list and 0 < len(a["samples"]) <= 32)
        self.verify(rule, self.catalog())
        items = []
        for idx, sample in enumerate(a["samples"]):
            receipt = None
            calls = 0
            if set(sample) == {"mock"}:
                msg = sample["mock"]
                effect, reason = self.judge(rule, msg)
            else:
                check(set(sample) == {"event_ref"})
                prior = self.one(
                    "SELECT * FROM decisions WHERE rule=? AND event=?",
                    rule["rule_id"],
                    text(sample["event_ref"], 512),
                )
                active = self.load(rule["rule_id"])
                check(
                    prior and active["rev"] == prior["revision"] and json.loads(active["spec"]) == rule,
                    "no reusable decision",
                )
                loc = json.loads(prior["evidence"])
                binding = self.bound("sources", rule["source"])
                msg = self.request(binding, "get_message", {"message_id": loc["message_id"]})
                check(select(msg, *loc) == loc, "prior evidence changed")
                if mode == "reuse":
                    check(key(msg, rule) == prior["signature"], "prior evidence changed")
                    effect, reason = prior["effect"], prior["reason"]
                else:
                    effect, reason = self.judge(rule, msg)
            if mode == "recompute" and effect == "observe" and "signal" in rule:
                ref = key("preview", request, idx)
                calls = int(not self.inference_receipt(ref, "preview"))
                effect, reason = self.infer(rule, msg, ref, "preview")
                receipt = self.inference_receipt(ref, "preview")
            items.append(
                {
                    "effect": effect,
                    "reason": reason,
                    "handler": rule["handler"],
                    "model_calls": calls,
                    "inference": receipt,
                    "evidence": {k: msg.get(k) for k in ("scope_id", "message_id", "position")},
                }
            )
        return {"preview": True, "items": items}

    def handle(self, job):
        spec, loc = json.loads(job["spec"]), json.loads(job["locator"])
        source = spec["source"]
        try:
            binding = self.bound("sources", source)
            target = self.bound("targets", spec["target"]) if "call_agent" in spec["effects"] else None
            identity = select(source, "instance_ref", "view_id", "scope_id")
            if "after_position" in spec["params"]:
                identity.update(receiver=binding["receiver"], deployment=binding.get("deployment"))
            decision = key(
                identity,
                loc["message_id"],
                spec["purpose_ref"],
                select(target, "instance_ref", "action") if target else None,
            )
            old = self.one("SELECT * FROM decisions WHERE id=?", decision)
            msg = self.request(binding, "get_message", {"message_id": loc["message_id"]})
            check(select(msg, *loc) == loc, "message reference changed")
            if old and old["status"] in ("sending", "unknown", "delivered", "expired", "withdrawn", "coalesced"):
                # A delayed notification for an old question can carry the
                # same purpose and message key. Re-check the actual reply.
                with self.db:
                    if not self.mismatch(spec, msg):
                        self.remember_answer(job, decision)
                        if old["effect"] == "call_agent":
                            self.db.execute(
                                """INSERT OR IGNORE INTO interests SELECT decision,?,? FROM dispatch
                                   WHERE decision=? AND withdraw=0 AND due IS NOT NULL""",
                                (job["rule"], job["revision"], decision),
                            )
                    self.db.execute(
                        "DELETE FROM jobs WHERE rule=? AND revision=? AND event=?",
                        (job["rule"], job["revision"], job["event"]),
                    )
                return
            signature = key(msg, spec)
            if old and old["signature"] == signature and old["status"] == "recorded":
                with self.db:
                    if old["effect"] == "observe" and not self.mismatch(spec, msg):
                        self.remember_answer(job, decision)
                    self.db.execute(
                        "DELETE FROM jobs WHERE rule=? AND revision=? AND event=?",
                        (job["rule"], job["revision"], job["event"]),
                    )
                return
            effect, reason = self.judge(spec, msg)
            if effect == "observe" and "signal" in spec:
                self.verify(spec, self.catalog())
                effect, reason = self.infer(spec, msg, decision, "live")
            status = {"wait": "waiting", "call_agent": "sending"}.get(effect, "recorded")
            if status == "sending":
                self.verify(spec, self.catalog())
        except FAILURES as exc:
            # Retain the durable job. A recovered binding can read the evidence again.
            with self.db:
                self.db.execute(
                    "UPDATE rules SET state='blocked',gap=? WHERE id=? AND rev=?",
                    (public_error(exc), job["rule"], job["revision"]),
                )
            return
        with self.db:
            self.db.execute(
                "DELETE FROM jobs WHERE rule=? AND revision=? AND event=?",
                (job["rule"], job["revision"], job["event"]),
            )
            self.db.execute(
                """INSERT OR REPLACE INTO decisions
                VALUES(?,?,?,?,?,?,?,?,?,?,NULL,?)""",
                (
                    decision,
                    job["rule"],
                    job["revision"],
                    job["event"],
                    dump(loc),
                    signature,
                    dump(spec["handler"]),
                    effect,
                    reason,
                    status,
                    int(time.time() * 1000),
                ),
            )
            if effect in ("call_agent", "observe", "wait"):
                self.remember_answer(job, decision)
            if status == "waiting":
                now = int(time.time() * 1000)
                self.db.execute(
                    "INSERT OR IGNORE INTO waits VALUES(?,?,?,?,?,?,?)",
                    (
                        decision,
                        job["rule"],
                        job["revision"],
                        job["event"],
                        job["locator"],
                        now + 3000,
                        now + spec["params"].get("wait_ms", 300000),
                    ),
                )
            else:
                self.db.execute("DELETE FROM waits WHERE decision=?", (decision,))
            if status == "sending":
                if direct(target):
                    # Evaluate independent purposes separately but admit just one
                    # wake per actual message, receiver and authorized RA target.
                    request = key("chat", binding["deployment"], binding["receiver"], loc["scope_id"],
                                  loc["message_id"], target["instance_ref"], target["action"])
                    primary = self.one("SELECT decision FROM ra_wakes WHERE request=?", request)
                    if primary:
                        self.db.execute(
                            "UPDATE decisions SET status='coalesced',receipt=? WHERE id=?",
                            (dump({"decision_id": primary["decision"]}), decision),
                        )
                        return
                    self.db.execute("INSERT INTO ra_wakes VALUES(?,?,?)", (request, decision, dump(binding)))
                    content = dump({"type": "chat.message_received", "message": loc})
                else:
                    content = dump({"message": loc, "purpose_ref": spec["purpose_ref"]})
                self.stage(decision, target, content, job["rule"], job["revision"])
        if status != "sending":
            return
        self.send(decision, target, content)

    def remember_answer(self, job, decision):
        self.db.execute(
            "INSERT OR REPLACE INTO answers VALUES(?,?,?)", (job["rule"], job["revision"], decision)
        )

    def stage(self, decision, target, content, rule, rev):
        self.db.execute(
            "INSERT INTO dispatch(decision,binding,content,due) VALUES(?,?,?,0)",
            (decision, dump(target), content),
        )
        self.db.execute("INSERT OR IGNORE INTO interests VALUES(?,?,?)", (decision, rule, rev))

    def send(self, decision, target, content):
        with self.db:
            self.db.execute("UPDATE dispatch SET attempts=attempts+1 WHERE decision=?", (decision,))
        try:
            # The proposal never chooses instance, target, occasion or evidence.
            request = occasion = decision
            if direct(target):
                wake = self.one("SELECT * FROM ra_wakes WHERE decision=?", decision)
                source = json.loads(wake["source"])
                request = wake["request"]
                occasion = ["chat", source["deployment"], source["scope_id"]]
            receipt = self.request(
                target,
                target["action"],
                {"occasion_key": occasion, "content": content},
                call_id="wake_" + request,
            )
            delivery = text(receipt["delivery_id"], 256)
            final, ack = "delivered", dump({"delivery_id": delivery})
        except FAILURES:
            final, ack = "unknown", None
        with self.db:
            self.db.execute(
                "UPDATE decisions SET status=?,receipt=?,updated=? WHERE id=?",
                (final, ack, int(time.time() * 1000), decision),
            )
            # RA's receipt proves admission only. It has no One attention endpoint.
            due = None if direct(target) and ack else now_ms() + 500
            self.db.execute("UPDATE dispatch SET due=? WHERE decision=?", (due, decision))

    def recover(self):
        """Read the same bound receiver first, including after an operator pause.
        Missing replies, changed bindings and previously acknowledged work are
        never permission to issue a new logical delivery.
        """
        row = self.one(
            """SELECT p.*,d.receipt,d.signature,d.rule,d.revision FROM dispatch p
            JOIN decisions d ON p.decision=d.id WHERE p.due<=?
            ORDER BY p.withdraw DESC,p.due,p.decision LIMIT 1""",
            now_ms(),
        )
        if not row:
            return
        decision = row["decision"]
        due = now_ms() + 2000
        try:
            binding = json.loads(row["binding"])
            check(self.bound("targets", binding) == binding, "attention binding changed")
            prior = json.loads(row["receipt"] or "{}")
            if direct(binding):
                if row["withdraw"] or row["attempts"] >= 4:
                    # Never revoke a Run or infer failure when an ACK was lost.
                    with self.db:
                        self.db.execute(
                            "UPDATE dispatch SET due=NULL,last_error='admission unconfirmed' WHERE decision=?",
                            (decision,),
                        )
                    return
                state = "absent"  # Resubmit the identical OIC request after rechecking authorization.
            else:
                action = "revoke_attention" if row["withdraw"] else "get_attention"
                receipt = self.request(binding, action, {"occasion_key": decision})
                check(receipt["occasion_key"] == decision, "wrong occasion receipt")
                if row["withdraw"]:
                    check(receipt.get("revoked") is True, "withdrawal not confirmed")
                state = receipt["state"]
            if state == "absent":
                check(not prior and not row["withdraw"] and row["attempts"] < 4, "delivery unresolved")
                active = self.load(row["rule"])
                check(active["state"] == "active" and active["rev"] == row["revision"], "rule inactive")
                spec = json.loads(active["spec"])
                self.verify(spec, self.catalog())
                content = json.loads(row["content"])
                loc = content["message"]
                source = self.bound("sources", spec["source"])
                if direct(binding):
                    wake = self.one("SELECT source FROM ra_wakes WHERE decision=?", decision)
                    check(source == json.loads(wake["source"]), "chat receiver changed")
                msg = self.request(source, "get_message", {"message_id": loc["message_id"]})
                check(
                    select(msg, *loc) == loc
                    and key(loc if "review_due_ms" in content else msg, spec) == row["signature"],
                    "evidence changed",
                )
                self.send(decision, binding, row["content"])
                return
            check(
                state
                in (
                    "received",
                    "queued",
                    "dispatching",
                    "retrying",
                    "running",
                    "completed",
                    "failed",
                    "withdrawn",
                    "unconfirmed",
                    "cancelled",
                ),
                "invalid execution receipt",
            )
            if state != "withdrawn" or prior:
                delivery = text(receipt["delivery_id"], 256)
                check(prior.get("delivery_id", delivery) == delivery, "notice receipt changed")
            if state == "completed":
                run = receipt["ra"]
                check(
                    run["status"] == "completed"
                    and all(text(run[k], 256) for k in ("event_id", "delivery_id", "run_id")),
                    "missing RA result",
                )
            if state in ("completed", "failed", "withdrawn", "cancelled"):
                due = None
            status = "withdrawn" if state in ("withdrawn", "cancelled") else "delivered"
            with self.db:
                self.db.execute(
                    "UPDATE decisions SET status=?,receipt=?,updated=? WHERE id=?",
                    (status, dump(receipt), now_ms(), decision),
                )
                self.db.execute("UPDATE dispatch SET due=?,last_error=NULL WHERE decision=?", (due, decision))
        except FAILURES as exc:
            with self.db:
                self.db.execute(
                    "UPDATE dispatch SET due=?,last_error=? WHERE decision=?",
                    (now_ms() + 3000, public_error(exc), decision),
                )
