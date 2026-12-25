#!/usr/bin/env python3
"""Render deterministic OIC App and Workspace Bundle releases for Loom DevOps."""

from __future__ import annotations

import argparse
import hashlib
import io
import json
import re
import shutil
import subprocess
import sys
import zipfile
from pathlib import Path, PurePosixPath

ROOT = Path(__file__).resolve().parents[1]
REGULAR = ("code-mode", "file-store", "filesystem", "shell", "skills")
APPS = REGULAR + ("workspace",)
BUNDLE_MEMBERS = ("filesystem", "shell", "skills", "workspace")
MARKER = "__PACKAGE_SHA256__"


def read(path):
    return path.read_text(encoding="utf-8").replace("\r\n", "\n").rstrip("\n")


def action_names(text):
    parts = re.split(r"(?m)^actions:\s*$", text, maxsplit=1)
    section = parts[1] if len(parts) == 2 else ""
    section = re.split(r"(?m)^[A-Za-z_][A-Za-z0-9_]*:", section)[0]
    declarations = re.findall(r"(?m)^( +)([a-z0-9_]+):$", section)
    indent = min((len(spaces) for spaces, _ in declarations), default=0)
    names = [name for spaces, name in declarations if len(spaces) == indent]
    if not names or len(set(names)) != len(names):
        raise ValueError("app.yaml has no unique Action declarations")
    return sorted(names)


def service_contract(app, text):
    name = "workspace-manager" if app == "workspace" else app
    declared = action_names(text)
    match = re.search(r"(?m)^exports:\n  actions: \[([^\]]*)\]$", text)
    if not match:
        if app == "workspace":
            raise ValueError("Workspace has no explicit exports contract")
        return {"name": name, "actions": declared}
    actions = [item.strip() for item in match.group(1).split(",") if item.strip()]
    if not actions or len(set(actions)) != len(actions):
        raise ValueError(app + " has no unique exported Actions")
    if any(action not in declared for action in actions):
        raise ValueError(app + " exports an undeclared Action")
    return {"name": name, "actions": sorted(actions)}


def managed_manifest(app, text):
    if re.search(r"(?m)^exports:", text):
        service_contract(app, text)
        return (text + "\n").encode()
    service = service_contract(app, text)
    return (text + "\nexports:\n  actions: [" + ", ".join(service["actions"]) + "]\n").encode()


def runtime_path(text):
    start = re.search(r"(?m)^runtime:[ \t]*", text)
    block = re.split(r"(?m)^[A-Za-z_][A-Za-z0-9_]*:", text[start.end():], maxsplit=1)[0] if start else ""
    runtime = re.search(r"\./([A-Za-z0-9_./-]+)", block) if "command:" in block else None
    if not runtime or ".." in PurePosixPath(runtime.group(1)).parts:
        raise ValueError("runtime.command must name one package-relative binary")
    return runtime.group(1)


def app_entries(app, directory, prefix="", managed=True):
    text = read(directory / "app.yaml")
    app_start = re.search(r"(?m)^app:", text)
    runtime_start = re.search(r"(?m)^runtime:", text[app_start.end():]) if app_start else None
    block = text[app_start.end():app_start.end() + runtime_start.start()] if app_start and runtime_start else ""
    code = re.search(r"\bcode:\s*([a-z0-9-]+)", block)
    version = re.search(r"\bversion:\s*[\"']?([0-9][0-9A-Za-z_.+-]*)", block)
    if not code or code.group(1) != app or not version:
        raise ValueError(app + " lacks a matching code or explicit version")
    runtime = runtime_path(text)
    binary = directory / runtime
    if not binary.is_file():
        raise ValueError(app + " runtime is missing; build DevOps inputs first")
    manifest = managed_manifest(app, text) if managed else (text + "\n").encode()
    return {
        "name": app,
        "version": version.group(1),
        "service": service_contract(app, text) if managed else None,
    }, [
        (prefix + "app.yaml", manifest, 0o644),
        (prefix + runtime, binary.read_bytes(), 0o755),
    ]


def collect(app, input_root):
    if app in REGULAR:
        info, entries = app_entries(app, input_root / app)
        return info, entries
    if app != "workspace":
        raise ValueError("unsupported DevOps App")
    directory = input_root / app
    bundle_text = read(directory / "bundle.yaml")
    version = re.search(r'^bundle:.*\bversion: "([^"]+)"', bundle_text, re.M)
    if not version or not re.search(r"^bundle:.*\bcode: workspace\b", bundle_text, re.M):
        raise ValueError("invalid Workspace Bundle identity")
    entries = [("bundle.yaml", (bundle_text + "\n").encode(), 0o644)]
    manager = None
    for member in BUNDLE_MEMBERS:
        info, child = app_entries(member, directory / "apps" / member, "apps/" + member + "/", managed=False)
        entries.extend(child)
        if member == "workspace":
            manager = service_contract(member, read(directory / "apps/workspace/app.yaml"))
    return {"name": "bundle:workspace", "version": version.group(1), "service": manager, "members": list(BUNDLE_MEMBERS)}, entries


def archive(entries):
    names = [name for name, _, _ in entries]
    if len(names) != len(set(names)):
        raise ValueError("duplicate package entry")
    buffer = io.BytesIO()
    with zipfile.ZipFile(buffer, "w", compression=zipfile.ZIP_DEFLATED, compresslevel=9) as output:
        for name, data, mode in sorted(entries):
            item = zipfile.ZipInfo(name, date_time=(1980, 1, 1, 0, 0, 0))
            item.compress_type = zipfile.ZIP_DEFLATED
            item.create_system = 3
            item.external_attr = (0o100000 | mode) << 16
            output.writestr(item, data)
    return buffer.getvalue()


def render_manifest(app, digest):
    text = (ROOT / "deploy" / app / "deployment.yaml").read_text(encoding="utf-8")
    if text.count(MARKER) != 1:
        raise ValueError("deployment template must contain one package digest placeholder")
    document = json.loads(text.replace(MARKER, digest))
    expected = "bundle:workspace" if app == "workspace" else app
    if document["project"] != app or document["artifacts"]["app"]["package"] != expected or document["artifacts"]["app"]["version"] != digest:
        raise ValueError("invalid rendered deployment")
    return (json.dumps(document, indent=2) + "\n").encode()


def provenance():
    def git(*args):
        try:
            result = subprocess.run(["git", "-C", str(ROOT), *args], capture_output=True, text=True, check=True, timeout=30)
        except (OSError, subprocess.SubprocessError):
            return None
        return result.stdout.strip() or None

    commit = git("rev-parse", "HEAD")
    return {"git_commit": commit, "git_dirty": commit is not None and git("status", "--porcelain") is not None}


def build(app, output, input_root=ROOT / "dist/devops-input"):
    output.mkdir(parents=True, exist_ok=False)
    try:
        info, entries = collect(app, Path(input_root))
        data = archive(entries)
        digest = hashlib.sha256(data).hexdigest()
        filename = "%s-%s-linux-amd64.zip" % (app if app != "workspace" else "workspace-bundle", info["version"])
        package = output / filename
        package.write_bytes(data)
        (output / "SHA256SUMS").write_text(digest + "  " + filename + "\n", encoding="ascii", newline="\n")
        source = output / "source"
        source.mkdir()
        with zipfile.ZipFile(io.BytesIO(data)) as zipped:
            for name in zipped.namelist():
                target = source / name
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_bytes(zipped.read(name))
        for name in ("README.md", "docs/devops.md", "maintenance/probe.py", "maintenance/README.md"):
            target = source / name
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes((ROOT / name).read_bytes())
        (source / "deploy").mkdir()
        (source / "deploy/deployment.json").write_bytes(render_manifest(app, digest))
        release = {
            "app": app, "package": info["name"], "version": info["version"],
            "platform": "linux", "arch": "amd64", "sha256": digest, "package_file": filename,
            "service": info["service"], "entries": sorted(name for name, _, _ in entries),
            **({"bundle_members": info["members"]} if app == "workspace" else {}), **provenance(),
        }
        (source / "RELEASE.json").write_text(json.dumps(release, indent=2) + "\n", encoding="utf-8", newline="\n")
    except BaseException:
        shutil.rmtree(output, ignore_errors=True)
        raise
    return dict(release, ok=True, zip=str(package), snapshot=str(source))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app", choices=APPS + ("all",), default="all")
    parser.add_argument("--input", type=Path, default=ROOT / "dist/devops-input")
    parser.add_argument("--output", type=Path, default=ROOT / "dist/devops")
    args = parser.parse_args()
    results = []
    for app in APPS if args.app == "all" else (args.app,):
        info, _ = collect(app, args.input)
        results.append(build(app, args.output / (app + "-" + info["version"]), args.input))
    print(json.dumps(results, indent=2))
    return 0


if __name__ == "__main__":
    sys.exit(main())
