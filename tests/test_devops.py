import hashlib
import importlib
import importlib.util
import json
import os
import shutil
import sys
import tempfile
import threading
import unittest
import zipfile
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]


def load(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


release = load("loom_devops_release", ROOT / "deploy/release.py")
probe = load("loom_devops_probe", ROOT / "maintenance/probe.py")


def devops_sdk():
    folder = os.environ.get("LOOM_DEVOPS_USE_DIR")
    if not folder:
        return None
    sys.path.insert(0, folder)
    try:
        return importlib.import_module("sdk.manifest")
    except ImportError:
        return None


def make_input(root):
    for app in release.REGULAR:
        target = root / app
        target.mkdir(parents=True)
        source = ROOT / "apps" / app / ("app.yaml.tmpl" if app == "shell" else "app.yaml")
        text = source.read_text(encoding="utf-8")
        if app == "shell":
            text = text.replace("{{.Binary}}", "oiapp-shell").replace("{{.Interpreter}}", "shell")
        (target / "app.yaml").write_text(text, encoding="utf-8", newline="\n")
        runtime = release.runtime_path(text)
        binary = target / runtime
        binary.parent.mkdir(parents=True, exist_ok=True)
        binary.write_bytes(b"test-linux-runtime-" + app.encode())
    bundle = root / "workspace"
    (bundle / "apps").mkdir(parents=True)
    for app in ("filesystem", "shell", "skills"):
        shutil.copytree(root / app, bundle / "apps" / app)
    workspace = bundle / "apps/workspace"
    workspace.mkdir(parents=True)
    shutil.copyfile(ROOT / "apps/workspace/app.yaml", workspace / "app.yaml")
    runtime = workspace / "runtime/oiapp-workspace"
    runtime.parent.mkdir(parents=True)
    runtime.write_bytes(b"test-linux-runtime-workspace")
    shutil.copyfile(ROOT / "scripts/workspace/bundle.yaml", bundle / "bundle.yaml")


class ReleaseTests(unittest.TestCase):
    def test_all_releases_are_deterministic_and_sdk_compatible(self):
        sdk = devops_sdk()
        for app in release.APPS:
            with self.subTest(app=app), tempfile.TemporaryDirectory() as folder:
                root = Path(folder)
                inputs = root / "inputs"
                inputs.mkdir()
                make_input(inputs)
                first = release.build(app, root / "first", inputs)
                second = release.build(app, root / "second", inputs)
                self.assertEqual(Path(first["zip"]).read_bytes(), Path(second["zip"]).read_bytes())
                self.assertEqual(first["sha256"], hashlib.sha256(Path(first["zip"]).read_bytes()).hexdigest())
                with zipfile.ZipFile(first["zip"]) as archive:
                    self.assertEqual(archive.namelist(), sorted(archive.namelist()))
                    if app == "workspace":
                        self.assertEqual(first["bundle_members"], ["filesystem", "shell", "skills", "workspace"])
                        self.assertEqual(first["package"], "bundle:workspace")
                        self.assertIn("bundle.yaml", archive.namelist())
                        self.assertEqual(len(archive.namelist()), 9)
                        self.assertIn("service:", archive.read("apps/workspace/app.yaml").decode())
                        self.assertNotIn("service:", archive.read("apps/filesystem/app.yaml").decode())
                    else:
                        self.assertEqual(archive.namelist(), sorted(set(archive.namelist())))
                        manifest = archive.read("app.yaml").decode()
                        self.assertIn("\nservice:\n  name: " + app + "\n", manifest)
                        self.assertEqual(manifest.partition("\nservice:\n")[2].count("    - "), len(release.action_names(manifest)))
                document = json.loads((Path(first["snapshot"]) / "deploy/deployment.json").read_text())
                self.assertEqual(document["artifacts"]["app"]["version"], first["sha256"])
                if sdk:
                    runtime = importlib.import_module("providers.runtime")
                    source = Path(first["snapshot"])
                    spec = sdk.manifest(source, "deploy/deployment.json", app)
                    site = {"sources": {"src": {"project": app, "revisions": {"r1": {"path": str(source), "digest": sdk.snapshot(source)}}}}}
                    record = {"spec": spec, "digest": sdk.snapshot(source), "revision": "r1", "source": "src", "project": app, "manifest": "deploy/deployment.json"}
                    self.assertEqual(runtime.build(site, record), {"app": first["sha256"]})

    def test_code_mode_manifest_matches_cargo_version(self):
        cargo = (ROOT / "apps/code-mode/Cargo.toml").read_text()
        manifest = (ROOT / "apps/code-mode/app.yaml").read_text()
        self.assertIn('version="0.1.0"', cargo.replace(" ", ""))
        self.assertIn('version: "0.1.0"', manifest)

    def test_output_is_not_overwritten(self):
        with tempfile.TemporaryDirectory() as folder:
            output = Path(folder) / "out"
            output.mkdir()
            with self.assertRaises(FileExistsError):
                release.build("shell", output, Path(folder) / "missing")


RESULTS = {
    "code-mode": {"items": []},
    "file-store": {"entries": []},
    "filesystem": {"entries": []},
    "skills": {"items": []},
    "workspace": {"workspaces": []},
    "shell": {"exit_code": 0},
}


class FakeOis(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        self.server.requests.append((self.path, self.headers.get("Authorization"), body))
        reply = self.server.reply
        if reply is None:
            reply = {"result": RESULTS[body["expected_source"]["app"]]}
        payload = json.dumps(reply).encode()
        self.send_response(200)
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)


class ProbeTests(unittest.TestCase):
    def setUp(self):
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), FakeOis)
        self.server.requests = []
        self.server.reply = None
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.origin = "http://127.0.0.1:%d" % self.server.server_address[1]

    def tearDown(self):
        self.server.shutdown()
        self.server.server_close()

    def options(self, app):
        return probe.build_parser().parse_args(["--once", "--app", app, "--ois-url", self.origin, "--source-channel", "test-oic"])

    def test_every_profile_is_source_bound(self):
        for app in probe.PROFILES:
            with self.subTest(app=app), mock.patch.dict(os.environ, {"PROBE_TOKEN": "test-secret"}):
                self.assertEqual(probe.check(self.options(app)), {"ok": True, "app": app})
            path, authorization, body = self.server.requests[-1]
            action, arguments, _ = probe.PROFILES[app]
            self.assertEqual((path, authorization), ("/api/v1/exec", "Bearer test-secret"))
            self.assertEqual(body["arguments"], arguments)
            self.assertEqual(body["expected_source"], {"channel": "test-oic", "app": app, "action": action})
            self.assertEqual(body["service"], "workspace-manager" if app == "workspace" else app)
        self.assertEqual(self.server.requests[-1][2]["arguments"]["cmd"], ":")

    def test_degraded_and_protocol_failures(self):
        for app, result in (("filesystem", {}), ("shell", {"session_id": "unfinished"}), ("code-mode", {"items": None})):
            self.server.reply = {"result": result}
            with mock.patch.dict(os.environ, {"PROBE_TOKEN": "test-secret"}):
                with self.assertRaises(probe.ProbeError) as caught:
                    probe.check(self.options(app))
            self.assertEqual(caught.exception.code, "degraded")
        self.server.reply = {"error": {"code": "BINDING_CHANGED"}}
        with mock.patch.dict(os.environ, {"PROBE_TOKEN": "test-secret"}):
            with self.assertRaises(probe.ProbeError) as caught:
                probe.check(self.options("skills"))
        self.assertEqual(caught.exception.code, "ois_error")

    def test_missing_token_and_restricted_origins(self):
        with mock.patch.dict(os.environ, {}, clear=True):
            with self.assertRaises(probe.ProbeError) as caught:
                probe.check(self.options("workspace"))
        self.assertEqual(caught.exception.code, "token_missing")
        with self.assertRaises(SystemExit):
            probe.serve("0.0.0.0:0", self.options("workspace"))
        with self.assertRaises(SystemExit):
            probe.validate_origin("http://ois.example.org")


if __name__ == "__main__":
    unittest.main()
