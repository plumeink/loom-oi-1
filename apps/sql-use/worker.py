"""One SQLite database per isolated instance. Only the worker controls transactions."""
import argparse
from contextlib import closing
from hashlib import sha256
import json
import os
from pathlib import Path
import sqlite3 as db
import sys
import time


def encode(obj):
    return json.dumps(obj, sort_keys=True, separators=(",", ":"), ensure_ascii=False, allow_nan=False)


def authorize(grant):
    allowed = set(grant["rights"])
    def check(op, name, column, schema, cause):
        if schema not in (None, "main") or (name or "").lower().startswith("_oi_"):
            return db.SQLITE_DENY
        if op in (db.SQLITE_SELECT, db.SQLITE_RECURSIVE, db.SQLITE_READ):
            ok = "read" in allowed
        elif op == db.SQLITE_FUNCTION:
            ok = (column or "").lower() not in ("load_extension", "writefile", "readfile")
        elif op in (db.SQLITE_UPDATE, db.SQLITE_INSERT, db.SQLITE_DELETE):
            if name == "sqlite_master" or (name or "").startswith("sqlite_autoindex_"):
                ok = "create" in allowed
            else:
                ok = "write" in allowed
        elif op in (db.SQLITE_CREATE_TABLE, db.SQLITE_CREATE_VIEW, db.SQLITE_CREATE_INDEX,
                    db.SQLITE_REINDEX):
            ok = "create" in allowed
        elif op == db.SQLITE_PRAGMA:
            ok = name in ("table_info", "table_xinfo", "table_list", "index_list", "index_info") and "read" in allowed and not (column or "").lower().startswith("_oi_")
        else:
            ok = False
        return db.SQLITE_OK if ok else db.SQLITE_DENY
    return check


def execute(path, grant, op, args):
    sql, values = args["sql"], args.get("params", [])
    if (not isinstance(sql, str) or len(sql) > 16384 or not sql.strip()
            or not isinstance(values, list) or len(values) > 128
            or not all(x is None or type(x) in (str, int, float, bool) for x in values)
            or set(args) - {"sql", "params"} or not op):
        raise ValueError("invalid arguments")
    key = sha256(encode([grant["identity"], grant["instance_ref"], op]).encode()).hexdigest()
    signature = sha256(encode([args, sorted(grant["rights"])]).encode()).hexdigest()
    with closing(db.connect(path, timeout=4, isolation_level=None, cached_statements=0)) as c:
        c.execute("PRAGMA trusted_schema=OFF")
        c.execute("PRAGMA temp_store=MEMORY")
        c.execute("PRAGMA max_page_count=32768")
        c.execute("CREATE TABLE IF NOT EXISTS _oi_ops(k TEXT PRIMARY KEY, signature TEXT, reply TEXT)")
        c.setlimit(db.SQLITE_LIMIT_LENGTH, 1048576)
        c.setlimit(db.SQLITE_LIMIT_COLUMN, 256)
        c.setlimit(db.SQLITE_LIMIT_ATTACHED, 0)
        c.setlimit(db.SQLITE_LIMIT_VARIABLE_NUMBER, 128)
        c.execute("BEGIN IMMEDIATE")
        row = c.execute("SELECT signature,reply FROM _oi_ops WHERE k=?", (key,)).fetchone()
        if row:
            if row[0] != signature:
                raise ValueError("operation already committed with different input or grant")
            return json.loads(row[1])
        until = time.monotonic() + 1.25
        c.set_progress_handler(lambda: time.monotonic() > until, 1000)
        c.set_authorizer(authorize(grant))
        cur = c.execute(sql, values)
        cols = [item[0] for item in cur.description or ()]
        rows, size, truncated = [], 0, False
        for data in cur:
            size += len(encode(data).encode())
            if len(rows) >= 500 or size > 262144:
                truncated = True
                break
            rows.append(data)
        cur.close()
        c.set_authorizer(None)
        c.set_progress_handler(None, 0)
        receipt = dict(columns=cols, rows=rows, affected_rows=c.total_changes, truncated=truncated,
                       operation_ref=key)
        c.execute("INSERT INTO _oi_ops VALUES(?,?,?)", (key, signature, encode(receipt)))
        c.execute("COMMIT")
        return receipt


def emit(data):
    sys.stdout.buffer.write((encode(data) + "\n").encode())
    sys.stdout.buffer.flush()


def main():
    if len(sys.argv) > 1:
        cli = argparse.ArgumentParser()
        cli.add_argument("action", choices=["exec"])
        cli.add_argument("--db", required=True)
        cli.add_argument("--operation", required=True)
        args = cli.parse_args()
        grant = dict(instance_ref="local", identity="local", rights=["read", "write", "create"])
        emit(execute(args.db, grant, args.operation, json.load(sys.stdin.buffer)))
        return
    start = json.loads(sys.stdin.buffer.readline(1 << 20))
    config = start["config"]
    if start["type"] != "start" or start["protocol"] != 1 or not Path(config["db"]).is_absolute():
        raise ValueError("invalid service configuration")
    emit(dict(type="ready", protocol=1, handlers=["execute"]))
    for line in sys.stdin.buffer:
        cid = ""
        try:
            frame = json.loads(line)
            if frame["type"] == "cancel":
                continue
            cid = frame["call_id"]
            ctx = frame["context"]
            grant, = [g for g in config["allowed_callers"] if g["identity"] == ctx["access_identity"]
                      and g["instance_ref"] == ctx["instance_ref"]]
            if frame["type"] != "invoke" or frame["handler"] != "execute":
                raise ValueError("unknown handler")
            output = execute(config["db"], grant, ctx.get("idempotency_key") or cid, frame["input"])
            emit(dict(type="result", call_id=cid, result=output))
        except (KeyError, TypeError, ValueError, OverflowError, db.Error, RecursionError) as exc:
            emit(dict(type="error", call_id=cid, error=dict(code="SQL_REJECTED",
                 message=str(exc)[:200] if isinstance(exc, db.Error) else "invalid input, grant or operation key")))


if __name__ == "__main__":
    if os.name != "nt":
        os.umask(0o077)
    main()
