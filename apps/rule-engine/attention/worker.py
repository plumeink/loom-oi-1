"""Restricted One attention adapter. Only the preconfigured local endpoint is reachable."""

import json
import re
import sys
from http.client import HTTPConnection, HTTPException
from pathlib import Path


def submit(cfg, frame):
    args = frame["input"]
    if (
        frame["context"]["access_identity"] != cfg["operator"]
        or frame["handler"] != "call_agent"
        or set(args) != {"occasion_key", "content"}
        or not re.fullmatch("[a-f0-9]{64}", args["occasion_key"])
        or len(args["content"]) > 4096
    ):
        raise ValueError("denied")
    token = Path(cfg["token_file"]).read_text(encoding="ascii").strip()
    if len(token) < 32 or any(c.isspace() for c in token):
        raise ValueError("invalid credential")
    conn = HTTPConnection("127.0.0.1", cfg["port"], timeout=4)
    try:
        conn.request(
            "POST",
            "/internal/attention",
            json.dumps(args).encode(),
            {"Authorization": "Bearer " + token, "Content-Type": "application/json"},
        )
        response = conn.getresponse()
        if response.status != 200:
            raise ValueError("delivery unconfirmed")
        delivery = json.loads(response.read(4096))["delivery_id"]
        if not isinstance(delivery, str) or not 0 < len(delivery) <= 256:
            raise ValueError("invalid receipt")
        return {"delivery_id": delivery}
    finally:
        conn.close()


def run():
    init = json.loads(sys.stdin.readline())
    cfg = init["config"]
    if (
        init["type"] != "start"
        or init["protocol"] != 1
        or not Path(cfg["token_file"]).is_absolute()
        or type(cfg["port"]) is not int
        or not 0 < cfg["port"] <= 65535
        or not cfg["operator"]
        or cfg["operator"].startswith("anonymous:")
    ):
        raise SystemExit("restricted One binding required")
    print(json.dumps({"type": "ready", "protocol": 1, "handlers": ["call_agent"]}), flush=True)
    for line in sys.stdin:
        f = json.loads(line)
        if f["type"] in ("stop", "shutdown"):
            break
        if f["type"] != "invoke":
            continue
        try:
            result = {"type": "result", "result": submit(cfg, f)}
        except (ValueError, TypeError, LookupError, OSError, HTTPException):
            result = {
                "type": "error",
                "error": {
                    "code": "ATTENTION_UNCONFIRMED",
                    "message": "attention delivery denied or unconfirmed",
                },
            }
        print(json.dumps({**result, "call_id": f["call_id"]}), flush=True)


if __name__ == "__main__":
    run()
