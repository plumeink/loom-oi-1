"""Build OIS, OIC, the optional Registry and the Workspace application bundle."""
import argparse
import json
import re
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import zipfile


ROOT = Path(__file__).resolve().parents[1]


def build(target, arch, out, device=False):
    env = dict(os.environ, GOWORK="off", CGO_ENABLED="0")
    env.pop("GOOS", None)
    env.pop("GOARCH", None)
    cross = dict(env, GOOS=target, GOARCH=arch)
    ext = ".exe" if target == "windows" else ""

    # OIS/OIC share an optional Go workspace with loom-core. Nested App
    # modules remain self-contained even when not included in that workspace.
    root_env = dict(cross)
    if os.environ.get("GOWORK"):
        root_env["GOWORK"] = os.environ["GOWORK"]
    else:
        root_env.pop("GOWORK")

    def binary(cwd, name, pkg):
        subprocess.run(["go", "build", "-trimpath", "-o", str(out / (name + ext)), pkg],
                       cwd=cwd, env=root_env if cwd == ROOT else cross, check=True)

    for name in (("oic",) if device else ("ois", "oic")):
        binary(ROOT, name, "./cmd/" + name)
    manager = out / "apps/workspace"
    manager.mkdir(parents=True, exist_ok=True)
    binary(ROOT, "apps/workspace/runtime/oiapp-workspace", "./apps/workspace/cmd/worker")
    manifest = (ROOT / "apps/workspace/app.yaml").read_text(encoding="utf-8")
    (manager / "app.yaml").write_text(
        manifest.replace("./runtime/oiapp-workspace]", "./runtime/oiapp-workspace" + ext + "]"),
        encoding="utf-8")
    if not device:
        binary(ROOT, "apps/registry/runtime/oiapp-registry", "./apps/registry/cmd/worker")
        registry = (ROOT / "apps/registry/app.yaml").read_text(encoding="utf-8")
        (out / "apps/registry/app.yaml").write_text(
            registry.replace("./runtime/oiapp-registry]", "./runtime/oiapp-registry" + ext + "]"),
            encoding="utf-8")
    for name in ("filesystem", "shell"):
        subprocess.run(["go", "run", "./cmd/package", "-os", target, "-arch", arch,
                        "-out", str(out / "apps" / name)], cwd=ROOT / "apps" / name,
                       env=env, check=True)
    skills = ROOT / "apps/skills"
    binary(skills, "apps/skills/runtime/oiapp-skills", "./cmd/worker")
    manifest = (skills / "app.yaml").read_text(encoding="utf-8")
    (out / "apps/skills/app.yaml").write_text(
        manifest.replace("./runtime/oiapp-skills]", "./runtime/oiapp-skills" + ext + "]"),
        encoding="utf-8")
    bundle = out / "workspace-bundle"
    bundle.mkdir(exist_ok=True)
    for name in ("workspace", "filesystem", "shell", "skills"):
        shutil.copytree(out / "apps" / name, bundle / "apps" / name, dirs_exist_ok=True)
    shutil.copyfile(ROOT / "scripts/workspace/bundle.yaml", bundle / "bundle.yaml")
    if device:
        return
    for file in (ROOT / "scripts/standalone").iterdir():
        if file.is_file():
            (out / file.name).write_bytes(file.read_bytes().replace(b"\r\n", b"\n"))
    (out / "install.sh").chmod(0o755)
    if target == "linux":
        for name in ("Dockerfile", "start.sh", "oic.yaml"):
            source = ROOT / "scripts/workspace" / name
            (out / name).write_bytes(source.read_bytes().replace(b"\r\n", b"\n"))


def device_archive(out, arch, publisher=None, offer_code_mode=False):
    """Publish only the client and the official Bundle, never a configured host."""
    out.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory() as temp:
        stage = Path(temp)
        if publisher:
            env = dict(os.environ, GOOS="windows", GOARCH=arch, CGO_ENABLED="0")
            subprocess.run(["go", "build", "-trimpath", "-ldflags=-s -w", "-o", str(stage / "oic.exe"),
                            "./cmd/oic"], cwd=ROOT, env=env, check=True)
            folder = stage / "workspace-bundle"
            folder.mkdir()
            (folder / "bundle.yaml").write_text(json.dumps({
                "registry_join": 1, "publisher": publisher, "offer_code_mode": offer_code_mode,
            }), encoding="utf-8")
        else:
            build("windows", arch, stage, device=True)
        with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED, compresslevel=5) as archive:
            archive.write(stage / "oic.exe", "oic.exe")
            for file in sorted((stage / "workspace-bundle").rglob("*")):
                if file.is_file():
                    archive.write(file, file.relative_to(stage).as_posix())


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--os", choices=["linux", "windows", "darwin"], default="linux")
    parser.add_argument("--arch", choices=["amd64", "arm64"], default="amd64")
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--device-archive", action="store_true",
                        help="write a Windows OIC + Workspace zip to --out")
    parser.add_argument("--registry-publisher", help="fetch the latest Workspace from the invitation's Registry")
    parser.add_argument("--offer-code-mode", action="store_true", help="offer local Code Mode in the Registry installer")
    args = parser.parse_args()
    if args.registry_publisher is not None and (not args.device_archive or
            not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]{0,99}", args.registry_publisher)):
        parser.error("--registry-publisher needs --device-archive and a valid publisher")
    if args.offer_code_mode and not args.registry_publisher:
        parser.error("--offer-code-mode requires --registry-publisher")
    if args.device_archive:
        if args.os != "windows":
            parser.error("--device-archive requires --os windows")
        device_archive(args.out.resolve(), args.arch, args.registry_publisher, args.offer_code_mode)
    else:
        build(args.os, args.arch, args.out.resolve())
