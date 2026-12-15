"""Start an isolated real Chat deployment and One. No model or external account is used."""

import base64
import json
import os
import secrets
import shutil
import socket
import sqlite3
import subprocess
import sys
import time
from contextlib import ExitStack, closing
from http.client import HTTPConnection
from pathlib import Path


def ephemeral():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def test(stack, root, chat, one):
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

    chat_key, attention = secrets.token_hex(32), secrets.token_hex(32)
    (root / "chat.token").write_text(chat_key, encoding="ascii")
    (root / "attention.token").write_text(attention, encoding="ascii")
    port = ephemeral()
    proc = service(
        [sys.executable, "-B", str(chat / "server.py"), "--db", str(root / "chat.db"), "--port", str(port)],
        ONE_ISSUER="chat.local",
        ONE_CHAT_TOKEN=chat_key,
    )
    check_health(proc, port)

    def send(user, **args):
        actor = json.dumps({"issuer": "chat.local", "subject": user}).encode()
        with closing(HTTPConnection("127.0.0.1", port, timeout=3)) as conn:
            conn.request(
                "POST",
                "/api/action/send_message",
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
    policy = json.dumps({"v7": {"receiver": "alice", "scope": first["scope_id"]}})
    proc = service(
        [shutil.copy2(one, root)],
        ONE_LISTEN=f"127.0.0.1:{one_port}",
        ONE_DB=str(root / "one.sqlite"),
        ONE_ISSUER="chat.local",
        ONE_CREATOR="creator",
        ONE_TOKEN=secrets.token_hex(32),
        ONE_RA_TOKEN=secrets.token_hex(32),
        ONE_RA_OWNER="test",
        ONE_RA_URL=f"http://127.0.0.1:{ephemeral()}",
        ONE_MODEL="test",
        ONE_CHAT_URL=f"http://127.0.0.1:{port}",
        ONE_CHAT_TOKEN=chat_key,
        ONE_ATTENTION_TOKEN=attention,
        ONE_ATTENTION_JSON=policy,
    )
    check_health(proc, one_port)
    print(json.dumps({**first, "chat_port": port, "one_port": one_port}), flush=True)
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
    print(json.dumps(answer), flush=True)
    if not sys.stdin.readline():
        return
    with closing(sqlite3.connect(root / "rules.sqlite")) as db:
        locators = [json.loads(r[0]) for r in db.execute("SELECT locator FROM inbox WHERE contiguous=1")]
        assert answer in locators, locators
    with closing(sqlite3.connect(root / "one.sqlite")) as db:
        rows = db.execute("SELECT occasion,delivery,event_body FROM attention").fetchall()
        assert len(rows) == 1, rows
        key, delivery, body = rows[0]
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
        assert db.execute("SELECT count(*) FROM attention").fetchone()[0] == 1
        print(json.dumps({"decision_id": key, "delivery_id": delivery}), flush=True)


if __name__ == "__main__":
    with ExitStack() as stack:
        test(stack, *[Path(arg).resolve() for arg in sys.argv[1:]])
