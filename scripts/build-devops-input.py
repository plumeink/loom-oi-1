#!/usr/bin/env python3
"""Build clean Linux amd64 package inputs without changing App source trees."""

import argparse
import os
import platform
import shutil
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
APPS = ("code-mode", "file-store", "filesystem", "shell", "skills", "workspace")


def run(argv, cwd, env=None):
    subprocess.run(argv, cwd=cwd, env=env, check=True)


def go_env(cross=True):
    env = dict(os.environ, GOWORK="off")
    if cross:
        env.update(CGO_ENABLED="0", GOOS="linux", GOARCH="amd64")
    else:
        env.pop("GOOS", None)
        env.pop("GOARCH", None)
    return env


def go_binary(app, output):
    output.parent.mkdir(parents=True, exist_ok=True)
    run(["go", "build", "-trimpath", "-buildvcs=false", "-o", str(output), "./cmd/worker"], ROOT / "apps" / app, go_env())


def go_package(app, output):
    run(["go", "run", "./cmd/package", "-os", "linux", "-arch", "amd64", "-out", str(output)], ROOT / "apps" / app, go_env(False))


def copy_manifest(app, output):
    output.mkdir(parents=True, exist_ok=True)
    shutil.copyfile(ROOT / "apps" / app / "app.yaml", output / "app.yaml")


def build_regular(app, output, code_mode_binary=None):
    if app in ("filesystem", "shell"):
        go_package(app, output)
        return
    copy_manifest(app, output)
    if app in ("file-store", "skills"):
        go_binary(app, output / "runtime" / ("oiapp-" + app))
        return
    if app != "code-mode":
        raise ValueError("unsupported App")
    if code_mode_binary:
        binary = code_mode_binary
    elif os.name == "posix" and platform.machine() == "x86_64":
        run(["cargo", "build", "--release", "--locked"], ROOT / "apps/code-mode")
        binary = ROOT / "apps/code-mode/target/release/loom-code-mode"
    else:
        raise ValueError("supply --code-mode-binary built for Linux amd64")
    if not binary.is_file():
        raise ValueError("Code Mode binary is missing")
    shutil.copyfile(binary, output / "loom-code-mode")


def build_workspace(output):
    for app in ("workspace", "skills"):
        target = output / "apps" / app
        copy_manifest(app, target)
        if app == "workspace":
            binary = target / "runtime/oiapp-workspace"
            binary.parent.mkdir(parents=True, exist_ok=True)
            run(["go", "build", "-trimpath", "-buildvcs=false", "-o", str(binary), "./apps/workspace/cmd/worker"], ROOT, go_env())
        else:
            go_binary(app, target / "runtime/oiapp-skills")
    for app in ("filesystem", "shell"):
        go_package(app, output / "apps" / app)
    shutil.copyfile(ROOT / "scripts/workspace/bundle.yaml", output / "bundle.yaml")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app", choices=APPS + ("all",), default="all")
    parser.add_argument("--output", type=Path, default=ROOT / "dist/devops-input")
    parser.add_argument("--code-mode-binary", type=Path)
    args = parser.parse_args()
    output = args.output.resolve()
    output.mkdir(parents=True, exist_ok=False)
    try:
        for app in APPS if args.app == "all" else (args.app,):
            target = output / app
            if app == "workspace":
                build_workspace(target)
            else:
                build_regular(app, target, args.code_mode_binary)
    except BaseException:
        shutil.rmtree(output, ignore_errors=True)
        raise
    return 0


if __name__ == "__main__":
    sys.exit(main())
