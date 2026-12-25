"""Scoped Markdown worker. The Vault has one writer authority and a separate receipts DB."""
from contextlib import closing
from hashlib import sha256
import json
import os
from pathlib import Path, PurePosixPath
import re
import sqlite3
import sys
from tempfile import NamedTemporaryFile
import uuid

ACTIONS = ["search_notes", "read_note", "create_note", "update_note"]
MARKER = re.compile(r"^<!-- loom-note: ([a-f0-9]{32}) -->\r?\n")
HEAD = re.compile(r"^(#{1,6})[ \t]+([^\n]+)", re.M)
MAX = 196608


def demand(ok, code="INVALID_ARGUMENT"):
    if not ok:
        raise ValueError(code)


def digest(data):
    return sha256(data).hexdigest()


def safe(root, name):
    path = PurePosixPath(name)
    demand(not path.is_absolute() and path.suffix.lower() == ".md" and "\\" not in name and ":" not in name)
    current = root
    for part in path.parts:
        demand(not part.startswith(".") and part == part.strip(" .") and not os.path.isreserved(part)
               if hasattr(os.path, "isreserved") else not part.startswith("."))
        current = current / part
        demand(not current.is_symlink() and not getattr(current, "is_junction", lambda: False)(), "INVALID_PATH")
    demand(current.resolve().is_relative_to(root))
    return current


def read(root, path):
    safe(root, path.relative_to(root).as_posix())
    stat = path.stat()
    demand(stat.st_nlink == 1 and stat.st_size <= MAX, "UNSUPPORTED_FILE")
    raw = path.read_bytes()
    text = raw.decode()
    marker = MARKER.match(text)
    identity = f"{stat.st_dev}/{stat.st_ino}/{stat.st_ctime_ns}"
    ref = "note-" + marker[1] if marker else "loc-" + digest(identity.encode())
    body = text[marker.end():] if marker else text
    return dict(path=path.relative_to(root).as_posix(), ref=ref, persistent=bool(marker), revision=digest(raw),
                title=path.stem, markdown=body)


def notes(root):
    for base, dirs, files in os.walk(root, followlinks=False):
        dirs[:] = [d for d in dirs if not d.startswith(".") and not (Path(base)/d).is_symlink()
                   and not getattr(Path(base)/d, "is_junction", lambda: False)()]
        for name in sorted(files):
            if not name.startswith(".") and name.lower().endswith(".md"):
                yield read(root, Path(base) / name)


def locate(root, ref):
    found = [n for n in notes(root) if n["ref"] == ref]
    demand(len(found) == 1, "AMBIGUOUS_OR_MISSING_NOTE")
    return found[0]


def section_bounds(body, section):
    if not section:
        return 0, len(body)
    hits = [m for m in HEAD.finditer(body) if m[2].strip() == section]
    demand(len(hits) == 1, "AMBIGUOUS_OR_MISSING_SECTION")
    hit = hits[0]
    end = next((m.start() for m in HEAD.finditer(body, hit.end()) if len(m[1]) <= len(hit[1])), len(body))
    return hit.start(), end


def apply(root, action, a, key):
    if action == "search_notes":
        query, limit = a["query"].casefold(), a.get("limit", 20)
        demand(1 <= limit <= 100)
        results = []
        for n in notes(root):
            body = n.pop("markdown")
            match = body.casefold().find(query)
            if match >= 0 or query in n["path"].casefold():
                if len(results) >= limit:
                    return dict(items=results, truncated=True)
                results.append({**n, "snippet":body[max(0, match-64):match+128]})
        return dict(items=results, truncated=False)
    if action == "read_note":
        n = locate(root, a["ref"])
        left, right = section_bounds(n["markdown"], a.get("section"))
        n["markdown"] = n["markdown"][left:right]
        return n
    new = action == "create_note"
    if new:
        path = safe(root, a["path"])
        path.parent.mkdir(parents=True, exist_ok=True)
        ref = uuid.uuid4().hex
        body = a["markdown"]
    else:
        n = locate(root, a["ref"])
        demand(a["expected_revision"] == n["revision"], "CONFLICT")
        path = safe(root, n["path"])
        ref = n["ref"][5:] if n["persistent"] else uuid.uuid4().hex
        body = n["markdown"]
        edit = a["edit"]
        left, right = section_bounds(body, edit.get("section"))
        part = body[left:right]
        if edit["op"] == "append":
            part += edit["markdown"]
        else:
            demand(edit["op"] == "replace" and edit["old"] and part.count(edit["old"]) == 1, "EDIT_CONFLICT")
            part = part.replace(edit["old"], edit["new"])
        body = body[:left] + part + body[right:]
    demand("<!-- loom-note:" not in body)
    data = (f"<!-- loom-note: {ref} -->\n" + body).encode()
    demand(len(data) <= MAX)
    with NamedTemporaryFile(dir=path.parent, delete=False, prefix=".writing-") as temp:
        temp.write(data)
        temp.flush()
        os.fsync(temp.fileno())
    tempname = Path(temp.name)
    try:
        if new:
            os.link(tempname, path)
        else:
            demand(read(root, path) == n, "CONFLICT")
            os.replace(tempname, path)
    finally:
        tempname.unlink(missing_ok=True)
    return dict(ref="note-"+ref, persistent=True, revision=digest(data), path=path.relative_to(root).as_posix(),
                operation_ref=key)


def execute(config, frame):
    ctx = frame["context"]
    action = frame["handler"]
    identity = ctx["access_identity"]
    instance_ref = ctx["instance_ref"]
    grants = [g for g in config["allowed_callers"] if identity == g["identity"] and instance_ref == g["instance_ref"]]
    demand(len(grants) == 1 and action in ACTIONS and action in grants[0]["actions"], "ACCESS_DENIED")
    root = Path(config["vault"]).resolve(strict=True)
    db = Path(config["receipts"]).resolve()
    demand(root.is_dir() and not db.is_relative_to(root))
    key = digest(json.dumps([str(root), identity, instance_ref, ctx.get("idempotency_key") or frame["call_id"]]).encode())
    args = frame["input"]
    sig = digest(json.dumps([action, args], sort_keys=True).encode())
    with closing(sqlite3.connect(db, timeout=4, isolation_level=None)) as c:
        c.execute("CREATE TABLE IF NOT EXISTS commits (id TEXT PRIMARY KEY, fingerprint TEXT, reply TEXT)")
        c.execute("BEGIN IMMEDIATE")
        existing = c.execute("SELECT fingerprint,reply FROM commits WHERE id=?", (key,)).fetchone()
        if existing:
            demand(existing[0] == sig, "CONFLICT")
            return json.loads(existing[1])
        result = apply(root, action, args, key)
        if action in ("create_note", "update_note"):
            c.execute("INSERT INTO commits VALUES(?,?,?)", (key, sig, json.dumps(result)))
        c.execute("COMMIT")
        return result


def emit(data):
    sys.stdout.buffer.write(json.dumps(data, ensure_ascii=False).encode() + b"\n")
    sys.stdout.buffer.flush()


def main():
    start = json.loads(sys.stdin.buffer.readline(1 << 20))
    demand(start["type"] == "start" and start["protocol"] == 1)
    config = start["config"]
    emit(dict(type="ready", protocol=1, handlers=ACTIONS))
    for raw in sys.stdin.buffer:
        cid = ""
        try:
            frame = json.loads(raw)
            if frame["type"] == "cancel":
                continue
            demand(frame["type"] == "invoke")
            cid = frame["call_id"]
            result = execute(config, frame)
            emit(dict(type="result", call_id=cid, result=result))
        except (ValueError, OSError, TypeError, KeyError, AttributeError, RecursionError, sqlite3.Error) as exc:
            code = str(exc) if isinstance(exc, ValueError) and re.fullmatch(r"[A-Z_]+", str(exc)) else "NOTE_REJECTED"
            emit(dict(type="error", call_id=cid, error=dict(code=code, message="Check grant, path and revision before retry")))


if __name__ == "__main__":
    if os.name != "nt":
        os.umask(0o077)
    main()
