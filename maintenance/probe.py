#!/usr/bin/env python3
"""Source-bound business probes for the base Loom OI Apps and Workspace."""

from __future__ import annotations

import argparse
import json
import os
import ssl
import sys
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlsplit

PROFILES = {
    "code-mode": ("list_programs", {}, "items"),
    "file-store": ("list_directory", {"store_dir": ".", "limit": 1}, "entries"),
    "filesystem": ("list_directory", {"path": ".", "limit": 1}, "entries"),
    "skills": ("list_skills", {"limit": 1}, "items"),
    "workspace": ("list_workspaces", {"limit": 1}, "workspaces"),
    "shell": ("exec_command", {"cmd": ":", "yield_time_ms": 1000, "max_output_tokens": 100}, "exit_code"),
}
LOOPBACK = ("127.0.0.1", "::1", "localhost")


class ProbeError(Exception):
    def __init__(self, code, **details):
        super().__init__(code)
        self.code, self.details = code, details


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


def validate_origin(url):
    parts = urlsplit(url)
    if (
        not parts.hostname or parts.username or parts.password or parts.query or parts.fragment
        or parts.path not in ("", "/")
        or not (parts.scheme == "https" or (parts.scheme == "http" and parts.hostname in LOOPBACK))
    ):
        raise SystemExit("OIS URL must be HTTPS without credentials or a path; HTTP is loopback only")


def business_status(app, result):
    if not isinstance(result, dict):
        raise ProbeError("bad_result")
    field = PROFILES[app][2]
    ready = type(result.get(field)) is int and result[field] == 0 and not result.get("session_id") if app == "shell" else isinstance(result.get(field), list)
    if not ready:
        raise ProbeError("degraded")
    return {"ok": True, "app": app}


def check(options):
    token = os.environ.get(options.token_env, "").strip()
    if not token:
        raise ProbeError("token_missing", env=options.token_env)
    action, arguments, _ = PROFILES[options.app]
    body = json.dumps({
        "service": options.service or ("workspace-manager" if options.app == "workspace" else options.app),
        "action": action, "arguments": arguments,
        "expected_source": {"channel": options.source_channel, "app": options.app, "action": action},
    }).encode()
    request = urllib.request.Request(
        options.ois_url.rstrip("/") + "/api/v1/exec", body,
        {"Authorization": "Bearer " + token, "Content-Type": "application/json"}, method="POST",
    )
    context = ssl.create_default_context(cafile=options.ca_file) if options.ca_file else None
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect, urllib.request.HTTPSHandler(context=context))
    try:
        with opener.open(request, timeout=options.timeout) as response:
            reply = json.loads(response.read(1024 * 1024))
    except urllib.error.HTTPError as error:
        raise ProbeError("ois_rejected", http=error.code) from None
    except (OSError, ValueError):
        raise ProbeError("ois_unreachable") from None
    if not isinstance(reply, dict) or reply.get("error"):
        error = reply.get("error") if isinstance(reply, dict) else None
        raise ProbeError("ois_error", ois_code=error.get("code") if isinstance(error, dict) else None)
    return business_status(options.app, reply.get("result"))


def serve(address, options):
    host, port = address.rsplit(":", 1)
    if host not in LOOPBACK:
        raise SystemExit("refusing to expose the probe on a non-loopback address")

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_GET(self):
            if self.path != "/health":
                self.send_response(404)
                self.end_headers()
                return
            try:
                summary, status = check(options), 200
            except ProbeError as exc:
                summary, status = {"ok": False, "error": {"code": exc.code, **exc.details}}, 503
            payload = json.dumps(summary).encode()
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(payload)))
            self.send_header("Cache-Control", "no-store")
            self.end_headers()
            self.wfile.write(payload)

    server = ThreadingHTTPServer((host, int(port)), Handler)
    server.daemon_threads = True
    return server


def build_parser():
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--once", action="store_true")
    mode.add_argument("--serve", metavar="HOST:PORT")
    parser.add_argument("--app", choices=tuple(PROFILES), default=os.environ.get("PROBE_APP"))
    parser.add_argument("--ois-url", default=os.environ.get("PROBE_OIS_URL"))
    parser.add_argument("--ca-file", default=os.environ.get("PROBE_CA_FILE"))
    parser.add_argument("--token-env", default=os.environ.get("PROBE_TOKEN_ENV", "PROBE_TOKEN"))
    parser.add_argument("--service", default=os.environ.get("PROBE_SERVICE"))
    parser.add_argument("--source-channel", default=os.environ.get("PROBE_SOURCE_CHANNEL"))
    parser.add_argument("--timeout", type=float, default=10.0)
    return parser


def main():
    options = build_parser().parse_args()
    if not options.app or not options.ois_url or not options.source_channel:
        raise SystemExit("--app, --ois-url and --source-channel are required")
    validate_origin(options.ois_url)
    if options.serve:
        serve(options.serve, options).serve_forever()
        return
    try:
        summary, status = check(options), 0
    except ProbeError as exc:
        summary, status = {"ok": False, "error": {"code": exc.code, **exc.details}}, 1
    print(json.dumps(summary))
    sys.exit(status)


if __name__ == "__main__":
    main()
