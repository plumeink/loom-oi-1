"""Isolated Chat, One and RA with a loopback model and dropped acknowledgements."""

import base64
import json
import os
import secrets
import shutil
import socket
import sqlite3
import subprocess
import sys
import threading
import time
from contextlib import ExitStack, closing
from http.client import HTTPConnection
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path


def ephemeral():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class Model(BaseHTTPRequestHandler):
    """A local fixture. The Run and the time.query callback are real."""

    def log_message(self, *args):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        messages = body["messages"]
        last = max(i for i, m in enumerate(messages) if m["role"] == "user")
        current = messages[last]["content"].rsplit("\n本次事件\n", 1)[-1]
        msg = {"role": "assistant", "content": "仅供私人复查"}
        if "用途 v7" in current and not any(m["role"] == "tool" for m in messages[last:]):
            clock, = [t["function"]["name"] for t in body["tools"] if t["function"]["description"] == "Check clock"]
            msg = {
                "role": "assistant",
                "content": None,
                "tool_calls": [
                    {
                        "id": "fixture_" + secrets.token_hex(12),
                        "type": "function",
                        "function": {"name": clock, "arguments": "{}"},
                    }
                ],
            }
        data = json.dumps(
            {
                "id": secrets.token_hex(16),
                "choices": [
                    {
                        "index": 0,
                        "message": msg,
                        "finish_reason": "tool_calls" if "tool_calls" in msg else "stop",
                    }
                ],
                "usage": {"prompt_tokens": 20, "completion_tokens": 5, "total_tokens": 25},
            }
        ).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


class DropReceipt(BaseHTTPRequestHandler):
    """Both requests commit at One. Only get_attention can recover the receipts."""

    def log_message(self, *args):
        pass

    def do_POST(self):
        body = self.rfile.read(int(self.headers["Content-Length"]))
        headers = {"Authorization": self.headers["Authorization"], "Content-Type": "application/json"}
        with closing(HTTPConnection("127.0.0.1", self.server.one, timeout=3)) as connection:
            connection.request("POST", self.path, body, headers)
            result = connection.getresponse()
            data = result.read()
        if self.path == "/internal/attention" and result.status == 200:
            self.server.lost.append(json.loads(data)["delivery_id"])
            self.close_connection = True
            return
        self.send_response(result.status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


def test(stack, root, chat, one, ra):
    def service(cmd, **settings):
        env = {
            k: v
            for k, v in os.environ.items()
            if k.upper()
            in {
                "PATH",
                "SYSTEMROOT",
                "WINDIR",
                "TEMP",
                "TMP",
                "TMPDIR",
                "USERPROFILE",
                "LOCALAPPDATA",
                "HOME",
            }
        }
        proc = subprocess.Popen(cmd, cwd=root, env={**env, **settings}, stdout=subprocess.DEVNULL)
        stack.callback(proc.wait)
        stack.callback(proc.terminate)
        return proc

    def check_health(proc, port):
        for _ in range(100):
            if proc.poll() is not None:
                break
            with closing(HTTPConnection("127.0.0.1", port, timeout=0.4)) as c:
                try:
                    c.request("GET", "/health")
                    if c.getresponse().status == 200:
                        return
                except OSError:
                    pass
            time.sleep(0.04)
        raise RuntimeError("local test process failed to start")

    sys.path.insert(0, str(chat / "tests"))
    from pg_fixture import isolated_database
    database = isolated_database(stack)
    with (root / "chat.pg").open("x", encoding="utf-8") as secret:
        os.chmod(secret.name, 0o600)
        secret.write(database)
    bus = {key: os.environ[key] for key in ("LOOM_REDIS_URL", "LOOM_REDIS_STREAM", "LOOM_EVENT_BUS")}
    chat_key, attention = secrets.token_hex(32), secrets.token_hex(32)
    (root / "chat.token").write_text(chat_key, encoding="ascii")
    (root / "attention.token").write_text(attention, encoding="ascii")
    port = ephemeral()
    proc = service(
        [sys.executable, "-B", str(chat / "server.py"), "--port", str(port)],
        ONE_ISSUER="chat.local",
        ONE_CHAT_TOKEN=chat_key, LOOM_DATABASE_URL=database, **bus,
    )
    check_health(proc, port)

    def send(user, action="send_message", **args):
        actor = json.dumps({"issuer": "chat.local", "subject": user}).encode()
        with closing(HTTPConnection("127.0.0.1", port, timeout=3)) as conn:
            conn.request(
                "POST",
                "/api/action/" + action,
                json.dumps(args).encode(),
                {
                    "Authorization": "Bearer " + chat_key,
                    "X-Loom-Actor": base64.urlsafe_b64encode(actor).decode().rstrip("="),
                },
            )
            result = conn.getresponse()
            assert result.status == 200, result.status
            return json.loads(result.read())

    first = send("alice", to={"issuer": "chat.local", "subject": "hansion"}, content="第七版接口用哪个游标？")
    one_port = ephemeral()
    policy = json.dumps(
        {
            "v7": {
                "receiver": "alice",
                "scope": first["scope_id"],
                "question": first["message_id"],
                "author": {"issuer": "chat.local", "subject": "hansion"},
            }
        }
    )
    model = stack.enter_context(ThreadingHTTPServer(("127.0.0.1", 0), Model))
    threading.Thread(target=model.serve_forever, daemon=True).start()
    stack.callback(model.shutdown)
    bearer, host = secrets.token_hex(32), secrets.token_hex(32)
    ra_port = ephemeral()
    reg = {
        "url": f"http://127.0.0.1:{one_port}/internal/tools",
        "token_env": "ONE_HOST_TOKEN",
        "owner": "test",
        "tools": [
            {
                "id": "time.query",
                "description": "Check clock",
                "input_schema": {"type": "object", "properties": {}, "additionalProperties": False},
            }
        ],
    }
    agent = service(
        [shutil.copy2(ra, root)],
        LOOM_HOME=str(root / "ra"),
        **bus,
        LOOM_BIND=f"127.0.0.1:{ra_port}",
        LOOM_DEFAULT_MODEL="test",
        ONE_HOST_TOKEN=host,
        LOOM_HOST_TOOLS_JSON=json.dumps([reg]),
        LOOM_ALLOWED_BUILTINS_JSON=json.dumps(
            {
                "test": [
                    "inbox_status",
                    "pull_messages",
                    "set_matter_model",
                    "start_matter",
                    "forward_to_matter",
                ]
            }
        ),
        LOOM_AUTH_JSON=json.dumps({bearer: {"owner": "test"}}),
        LOOM_MODEL_ROUTES=json.dumps(
            {"test": {"base_url": f"http://127.0.0.1:{model.server_port}", "model": "fixture"}}
        ),
    )
    check_health(agent, ra_port)
    proc = service(
        [shutil.copy2(one, root)],
        ONE_LISTEN=f"127.0.0.1:{one_port}",
        ONE_DB=str(root / "one.sqlite"),
        ONE_ISSUER="chat.local",
        ONE_CREATOR="creator",
        ONE_TOKEN=secrets.token_hex(32),
        ONE_RA_TOKEN=bearer,
        ONE_HOST_TOKEN=host,
        ONE_TOOLS_JSON=json.dumps([{"id": "time.query"}]),
        ONE_AUTONOMY="1",
        ONE_DAILY_REVIEWS="6",
        ONE_RA_OWNER="test",
        ONE_RA_URL=f"http://127.0.0.1:{ra_port}",
        ONE_MODEL="test",
        ONE_CHAT_URL=f"http://127.0.0.1:{port}",
        ONE_CHAT_TOKEN=chat_key,
        ONE_ATTENTION_TOKEN=attention,
        ONE_ATTENTION_JSON=policy,
    )
    check_health(proc, one_port)
    proxy = stack.enter_context(ThreadingHTTPServer(("127.0.0.1", 0), DropReceipt))
    proxy.one, proxy.lost = one_port, []
    threading.Thread(target=proxy.serve_forever, daemon=True).start()
    stack.callback(proxy.shutdown)
    group = send("alice", "create_group", title="project",
                 members=[{"issuer": "chat.local", "subject": name} for name in ("hansion", "bob")])["scope_id"]
    receiver = [{"issuer": "chat.local", "subject": "alice"}]
    boundary = send("bob", scope_id=group, content="already processed", mentions=receiver)
    print(json.dumps({**first, "chat_port": port, "one_port": proxy.server_port, "group": boundary}), flush=True)
    if not sys.stdin.readline():
        return
    send("hansion", scope_id=first["scope_id"], content="晚上一起玩？")
    args = {
        "reply_to": first["message_id"],
        "content": "用 next_cursor，末页为空。",
        "idempotency_key": "answer",
    }
    answer = send("hansion", **args)
    assert answer == send("hansion", **args)
    send("alice", scope_id=group, content="own message")
    send("hansion", scope_id=group, content="no mention")
    mention = send("bob", scope_id=group, content="please reproduce", mentions=receiver)
    print(json.dumps({**answer, "group": mention}), flush=True)
    if not sys.stdin.readline():
        return
    with closing(sqlite3.connect(root / "rules.sqlite")) as db:
        locators = [json.loads(r[0]) for r in db.execute("SELECT locator FROM inbox WHERE contiguous=1")]
        assert answer in locators, locators
    with closing(sqlite3.connect(root / "one.sqlite")) as db:
        rows = db.execute("SELECT occasion,delivery,event_body FROM attention").fetchall()
        assert len(rows) == 2, rows
        assert sorted(proxy.lost) == sorted(r[1] for r in rows), proxy.lost
        key, delivery, body = next(r for r in rows if answer["message_id"] in r[2])
        assert answer["message_id"] in body and "next_cursor" in body
        for purpose, status in [("v7", 200), ("unbound", 403)]:
            content = json.dumps({"purpose_ref": purpose, "message": answer})
            with closing(HTTPConnection("127.0.0.1", one_port, timeout=3)) as conn:
                conn.request(
                    "POST",
                    "/internal/attention",
                    json.dumps({"occasion_key": key, "content": content}).encode(),
                    {"Authorization": "Bearer " + attention, "Content-Type": "application/json"},
                )
                result = conn.getresponse()
                assert result.status == status, result.status
                if result.status == 200:
                    assert json.loads(result.read())["delivery_id"] == delivery
        assert db.execute("SELECT count(*) FROM attention").fetchone()[0] == 2
        assert db.execute("SELECT count(*) FROM messages").fetchone()[0] == 0
        assert (
            db.execute(
                "SELECT count(*) FROM turns WHERE turn_id LIKE 'attention-%' AND state='completed'"
            ).fetchone()[0]
            == 2
        )
        matches = db.execute(
            """SELECT t.run_id,r.call_id FROM turns t JOIN receipts r ON r.run=t.run_id
            WHERE t.event_body=? AND r.tool='time.query'""",
            (body,),
        ).fetchall()
        assert len(matches) == 1, matches
        print(
            json.dumps(
                {
                    "decision_id": key,
                    "delivery_id": delivery,
                    "run_id": matches[0][0],
                    "call_id": matches[0][1],
                }
            ),
            flush=True,
        )


if __name__ == "__main__":
    with ExitStack() as stack:
        test(stack, *[Path(arg).resolve() for arg in sys.argv[1:]])
