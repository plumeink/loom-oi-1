"""Protocol v2 event subscriber on the v1 JSON Lines transport."""

import json
import sqlite3
import sys
import threading
import uuid
from contextlib import closing
from pathlib import Path
from queue import Empty, Full, Queue

from rule_engine import ACTIONS, FAILURES, Rules, check, public_error


def run():
    first = json.loads(sys.stdin.readline())
    check(first["type"] == "start" and first["protocol"] == 1)
    # One executor owns this ledger, including while there is no RPC in flight.
    # A process exit releases the OS lock. Never transfer by copying a live DB.
    path = Path(first["config"]["db"])
    check(path.is_absolute())
    path.parent.mkdir(parents=True, exist_ok=True)
    with closing(sqlite3.connect(str(path) + ".owner", timeout=0)) as lease:
        lease.execute("BEGIN EXCLUSIVE")
        serve(first)


def serve(first):
    requests = Queue(maxsize=128)
    stop = threading.Event()
    send_lock = threading.Lock()
    pending = {}

    def send(packet):
        data = json.dumps(packet, ensure_ascii=False, separators=(",", ":"))
        check(len(data.encode()) < 1000000, "reply too large")
        with send_lock:
            print(data, flush=True)

    def rpc(frame):
        call = frame.setdefault("call_id", "rule_" + uuid.uuid4().hex)
        reply = pending[call] = Queue(maxsize=1)
        try:
            send(frame)
            try:
                result = reply.get(timeout=5)
            except Empty:
                raise ValueError("dependency outcome unknown")
            check(result["type"] == "result", "dependency denied or unavailable")
            return result["result"]
        finally:
            pending.pop(call, None)

    rules = Rules(first["config"], rpc)

    # The reader keeps accepting child replies while a rule is evaluating.
    def read():
        try:
            for line in sys.stdin:
                packet = json.loads(line)
                kind = packet["type"]
                if kind in ("stop", "shutdown"):
                    break
                call = packet.get("call_id")
                if kind in ("result", "error"):
                    q = pending.get(call)
                    if q and q.empty():
                        q.put_nowait(packet)
                elif kind in ("invoke", "event"):
                    try:
                        requests.put_nowait(packet)
                    except Full:
                        send(
                            {
                                "type": "error",
                                "call_id": call,
                                "error": {"code": "BUSY", "message": "queue full"},
                            }
                        )
        finally:
            stop.set()

    send({"type": "ready", "protocol": 1, "handlers": ACTIONS})
    threading.Thread(target=read, daemon=True).start()
    busy = False
    while not stop.is_set():
        try:
            frame = requests.get(timeout=0.001 if busy else 0.1)
        except Empty:
            frame = None
        if frame:
            try:
                if frame["type"] == "event":
                    rules.accept(frame)
                    result = True
                else:
                    result = rules.call(
                        frame["context"]["access_identity"], frame["handler"], frame.get("input", {})
                    )
                send({"type": "result", "call_id": frame["call_id"], "result": result})
            except FAILURES as exc:
                send(
                    {
                        "type": "error",
                        "call_id": frame["call_id"],
                        "error": {"code": "RULE_ERROR", "message": public_error(exc)},
                    }
                )
        try:
            busy = rules.tick()
        except FAILURES as exc:
            print(public_error(exc), file=sys.stderr, flush=True)
            busy = False
    rules.db.close()


if __name__ == "__main__":
    run()
