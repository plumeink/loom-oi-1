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


def select(row, *keys):
    return {name: row[name] for name in keys}


def source_ref(s):
    return key(s["service"], s["event"])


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
        self.listening = {}
        self.registrations = {}
        self.next_check = 0.0

    def one(self, sql, *args):
        return self.db.execute(sql, args).fetchone()

    def bound(self, role, raw):
        fields = ("service", "event", "view_id", "scope_id") if role == "sources" else ("service", "action")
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
        check(set(params["author"]) == {"issuer", "subject"})
        for v in params["author"].values():
            text(v)
        text(params["reply_to"])
        delay = params.get("wait_ms", 300000)
        check(type(delay) is int and 1000 <= delay <= 86400000)
        check(isinstance(spec["effects"], list) and set(spec["effects"]) <= EFFECTS)
        check({"ignore", "observe", "wait"} <= set(spec["effects"]))
        check(spec.get("budget", {}).get("max_model_calls_per_event", 0) in (0, 1))
        self.bound("sources", spec["source"])
        if spec["handler"] != {"builtin": "reply", "revision": "1"}:
            self.bound("handlers", spec["handler"])
        if "call_agent" in spec["effects"]:
            self.bound("targets", spec["target"])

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
        return {
            "rule_id": row["id"],
            "revision": row["rev"],
            "spec": json.loads(row["spec"]),
            "effective_revision": row["rev"] if row["state"] == "active" else None,
            "state": row["state"],
            "history_position": row["history"],
            "gap": row["gap"],
            "subscription": dict(stream) if stream and row["state"] == "active" else None,
            "waiting": waits,
            "pending": jobs,
            "non_contiguous": missing,
            "model_calls": 0,
        }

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
                    keep = (
                        prior["source"] == spec["source"]
                        and prior["params"]["reply_to"] == spec["params"]["reply_to"]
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
            result = {
                "rule_id": rid,
                "revision": rev,
                "state": state,
                "history_position": old["history"] if old else None,
                "pending_confirmation": self.one(
                    "SELECT count(*) FROM decisions WHERE rule=? AND status='unknown'", rid
                )[0],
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
                """SELECT * FROM decisions WHERE rule=COALESCE(?,rule)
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
                        "status": r["status"],
                        "receipt": json.loads(r["receipt"]) if r["receipt"] else None,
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
                "target": "service",
                "service": binding["service"],
                "action": action,
                "input": args,
                "expected_source": target,
                "expected_revision": binding.get("binding_revision", ""),
                "call_id": call_id or uuid.uuid4().hex,
            }
        )

    def verify(self, spec, catalog):
        self.validate(spec)
        for role, field in (("sources", "source"), ("handlers", "handler"), ("targets", "target")):
            if field == "handler" and "builtin" in spec[field]:
                continue
            if field == "target" and "call_agent" not in spec["effects"]:
                continue
            binding = self.bound(role, spec[field])
            service = catalog.get(binding["service"])
            check(service and service.get("ready"), "service unavailable")
            base = select(binding, "channel", "app")
            if field == "source":
                check(
                    any(
                        e["name"] == binding["event"]
                        and e["source"] == dict(base, event=binding["source_event"])
                        for e in service.get("events") or []
                    ),
                    "source changed",
                )
                names = ("get_message", "read_history")
            else:
                names = (binding["action"],)
            for name in names:
                item = next((x for x in service["actions"] if x["name"] == name), None)
                check(item and item["source"] == dict(base, action=name), "action changed")
                if field == "handler":
                    check(item.get("action_revision") == spec[field]["revision"], "handler changed")

    def catalog(self):
        response = self.rpc({"type": "catalog"})
        return {s["id"]: s for s in response["services"]}

    def tick(self):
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
                        "service": s["service"],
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
                self.history(r, spec)
                self.check_waits(r)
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
        if after is None:
            mid = spec["params"]["reply_to"]
            start = self.request(binding, "get_message", {"message_id": mid})
            check(start["scope_id"] == scope and start["message_id"] == mid, "original question unavailable")
            after = start["position"]
        check(type(after) is int and after > 0)
        page = self.request(binding, "read_history", {"scope_id": scope, "after": after, "limit": 25})
        check(len(page["messages"]) <= 25)
        with self.db:
            for msg in page["messages"]:
                check(msg["scope_id"] == scope and msg["position"] > after, "history order changed")
                after += 1
                self.enqueue(r, "history-" + key(scope, msg["message_id"]), msg)
            self.db.execute("UPDATE rules SET history=? WHERE id=? AND rev=?", (after, r["id"], r["rev"]))
        if page.get("has_more"):
            self.next_check = min(self.next_check, time.monotonic() + 0.2)

    def enqueue(self, r, event, msg):
        loc = select(msg, "message_id", "scope_id", "position")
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

    def judge(self, spec, msg):
        params = spec["params"]
        if msg.get("scope_id") != spec["source"]["scope_id"] or msg.get("author") != params["author"]:
            return "ignore", "outside the intended author or scope"
        if msg.get("reply_to_message_id") != params["reply_to"]:
            return "ignore", "not a reply to the tracked question"
        if msg.get("pending") or not isinstance(msg.get("content"), str) or not msg["content"].strip():
            return "wait", "message content not yet readable"
        if "builtin" in spec["handler"]:
            terms = params.get("required_terms", [])
            check(type(terms) is list and len(terms) <= 20)
            if (
                terms
                and all(text(term) in msg["content"] for term in terms)
                and "call_agent" in spec["effects"]
            ):
                return "call_agent", "all required terms observed"
            return "observe", "reply with insufficient evidence"
        binding = self.bound("handlers", spec["handler"])
        evidence = select(msg, "message_id", "scope_id", "author", "content", "reply_to_message_id")
        check(len(dump(evidence)) <= 32768, "message exceeds decision budget")
        output = self.request(
            binding,
            binding["action"],
            {"__program_revision": spec["handler"]["revision"], "event": evidence, "params": params},
        )
        check(isinstance(output, dict) and set(output) <= {"effect", "reason"}, "invalid proposal")
        check(output["effect"] in spec["effects"], "effect not allowed")
        return output["effect"], text(output["reason"], 300)

    def preview(self, a):
        rule = a["rule"]
        if "revision" in rule:
            row = self.load(rule["rule_id"])
            check(row["rev"] == rule["revision"], "revision unavailable")
            rule = json.loads(row["spec"])
        self.validate(rule)
        check(a.get("mode", "reuse") == "reuse", "paid recomputation not available")
        check(type(a["samples"]) is list and 0 < len(a["samples"]) <= 32)
        self.verify(rule, self.catalog())
        items = []
        for sample in a["samples"]:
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
                effect, reason = prior["effect"], prior["reason"]
            items.append({"effect": effect, "reason": reason, "handler": rule["handler"], "model_calls": 0})
        return {"preview": True, "items": items}

    def handle(self, job):
        spec, loc = json.loads(job["spec"]), json.loads(job["locator"])
        source = spec["source"]
        # Stable across history repair, delivery attempts and method changes.
        decision = key(
            select(source, "service", "view_id", "scope_id"),
            loc["message_id"],
            spec["purpose_ref"],
            select(spec["target"], "service", "action") if "call_agent" in spec["effects"] else None,
        )
        old = self.one("SELECT * FROM decisions WHERE id=?", decision)
        if old and old["status"] in ("sending", "unknown", "delivered", "expired"):
            with self.db:
                self.db.execute(
                    "DELETE FROM jobs WHERE rule=? AND revision=? AND event=?",
                    (job["rule"], job["revision"], job["event"]),
                )
            return
        try:
            binding = self.bound("sources", source)
            msg = self.request(binding, "get_message", {"message_id": loc["message_id"]})
            check(select(msg, *loc) == loc, "message reference changed")
            signature = key(msg, spec)
            if old and old["signature"] == signature and old["status"] == "recorded":
                with self.db:
                    self.db.execute(
                        "DELETE FROM jobs WHERE rule=? AND revision=? AND event=?",
                        (job["rule"], job["revision"], job["event"]),
                    )
                return
            effect, reason = self.judge(spec, msg)
            status = {"wait": "waiting", "call_agent": "sending"}.get(effect, "recorded")
            if status == "sending":
                self.verify(spec, self.catalog())
                target = self.bound("targets", spec["target"])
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
        if status != "sending":
            return
        try:
            # The proposal never chooses service, target, occasion or evidence.
            receipt = self.request(
                target,
                target["action"],
                {
                    "occasion_key": decision,
                    "content": dump({"message": loc, "purpose_ref": spec["purpose_ref"]}),
                },
                call_id="wake_" + decision,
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
