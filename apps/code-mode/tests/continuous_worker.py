"""Windows worker-level tests with isolated, in-memory pixel simulators."""

import json
import os
import subprocess
import tempfile
import threading
import time
import unittest
import uuid
from pathlib import Path
from queue import Empty, Queue

PROGRAM = Path(__file__).resolve().parents[1]
BUILD = Path(os.environ.get("CARGO_TARGET_DIR", "target"))
if not BUILD.is_absolute():
    BUILD = PROGRAM / BUILD
DEVICE = PROGRAM.parent / "computer-use"
ACTIONS = ("capture_surface", "input_step", "get_input_state", "stop_input")
DEPS = {
    name: {
        "instance_ref": "device",
        "action": name,
        "expected_source": {"channel": "host", "app": "computer-use", "action": name},
    }
    for name in ACTIONS
}
# Do not read hidden coordinates. Confirm the effect on a subsequent observation.
WALK = """
if input.intent.loop then
    return {keys={input.intent.direction},duration_ms=60,summary=input.intent.direction}
end
local start,goal
for i,p in ipairs(input.observation.samples[4]) do
    if p==255 then return {done=true,summary="arrived"} end
    if p==110 then start=i end
    if p==220 then goal=i end
end
if not start or not goal then return {summary="uncertain"} end
return {keys={start<goal and "d" or "a"},duration_ms=30,summary="walking"}
"""


def cleanup_after_exit(tmp):
    """Windows can retain an image mapping briefly after the process exits."""
    deadline = time.monotonic() + 3
    while True:
        try:
            tmp.cleanup()
            return
        except PermissionError as error:
            if getattr(error, "winerror", None) not in (5, 32) or time.monotonic() >= deadline:
                raise
            time.sleep(.08)


class Worker:
    def __init__(self, path, config):
        self.process = subprocess.Popen(
            [path], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, encoding="utf8"
        )
        self.queue = Queue()
        self.thread = threading.Thread(target=self.read, daemon=True)
        self.thread.start()
        try:
            self.send({"type": "start", "protocol": 1, "config": config})
            assert self.next()["type"] == "ready"
        except BaseException:
            self.close()
            raise

    def read(self):
        for line in self.process.stdout:
            self.queue.put(json.loads(line))

    def next(self):
        try:
            return self.queue.get(timeout=4)
        except Empty:
            raise AssertionError(f"missing worker response, exit={self.process.poll()}")

    def send(self, frame):
        self.process.stdin.write(json.dumps(frame) + "\n")
        self.process.stdin.flush()

    def close(self):
        try:
            self.process.stdin.close()
        except BrokenPipeError:
            pass
        try:
            self.process.wait(timeout=3)
        except subprocess.TimeoutExpired:
            self.process.kill()
            self.process.wait(timeout=3)
        self.thread.join(timeout=2)
        if self.thread.is_alive():
            raise AssertionError("worker output did not close after process exit")
        self.process.stdout.close()


@unittest.skipUnless(os.name == "nt", "Windows device worker required")
class WorkerCase(unittest.TestCase):
    surface = "sandbox"
    code = WALK

    @classmethod
    def setUpClass(cls):
        tmp = tempfile.TemporaryDirectory()
        cls.addClassCleanup(cleanup_after_exit, tmp)
        cls.device = Path(tmp.name, "device.exe")
        subprocess.run(["go", "build", "-o", cls.device, "./cmd/worker"], cwd=DEVICE, check=True)
        subprocess.run(["cargo", "build", "--locked", "--offline"], cwd=PROGRAM, check=True)

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(cleanup_after_exit, tmp)
        self.screen = Worker(self.device, {"output_root": tmp.name, "action_surface": self.surface})
        self.addCleanup(self.screen.close)
        self.root = tmp.name
        self.setup_lua()
        self.op = str(uuid.uuid4())
        self.messages = []
        self.observations = []
        self.suppress = set()
        self.stale = set()
        self.grant = None
        doc = {
            "id": "walk",
            "description": "Walk",
            "schema": {"input": {"type": "object"}, "output": {"type": "object"}},
            "code": self.code,
            "dependencies": DEPS,
        }
        self.revision = self.call("save_program", doc)["revision"]
        self.grant = {
            "operation_id": self.op,
            "controller_generation": 123,
            "intent_revision": 1,
            "expires_at_ms": int(time.time() * 1000) + 7000,
            "instance_ref": "device",
            "surface_id": self.surface,
            "actions": ACTIONS,
            "keys": ["a", "d"],
            "max_steps": 100,
            "max_observations": 240,
            "max_duration_ms": 100,
            "program_id": "walk",
            "revision": self.revision,
        }
        self.args = {
            "operation_id": self.op,
            "program_id": "walk",
            "revision": self.revision,
            "input": {},
            "interval_ms": 50,
            "surface_id": self.surface,
            "intent_revision": 1,
            "intent": {"loop": True, "direction": "d"},
        }

    def setup_lua(self):
        self.lua = Worker(
            BUILD / "debug/loom-code-mode.exe",
            {"state_dir": self.root, "approved_dependencies": {"walk": DEPS}},
        )
        self.addCleanup(self.lua.close)

    def relay(self, packet):
        if packet["type"] == "register_actions":
            self.lua.send({"type": "result", "call_id": packet["call_id"], "result": {"registered": True}})
            return
        self.assertEqual(packet["type"], "request")
        self.assertEqual(packet["target"], "instance")
        self.assertEqual(packet["operation_id"], self.op)
        name = packet["action"]
        self.assertEqual(packet["expected_source"], DEPS[name]["expected_source"])
        self.messages.append((name, packet["input"]))
        if name in self.suppress:
            return
        self.screen.send(
            {
                "type": "invoke",
                "handler": name,
                "input": packet["input"],
                "call_id": packet["call_id"],
                "context": {
                    "access_identity": "device-user",
                    "instance_ref": "device",
                    "execution_grant": self.grant,
                },
            }
        )
        response = self.screen.next()
        if name in self.stale and response["type"] == "result":
            response["result"]["controller_generation"] -= 1
        if name == "capture_surface" and response["type"] == "result":
            self.observations.append(response["result"])
        self.lua.send(response)

    def call(self, method, args=None, *, actor="tester", fails=False):
        token = uuid.uuid4().hex
        self.lua.send(
            {
                "type": "invoke",
                "call_id": token,
                "handler": method,
                "input": args or {"operation_id": self.op},
                "context": {"access_identity": actor, "instance_ref": "programs", "execution_grant": self.grant},
            }
        )
        while True:
            packet = self.lua.next()
            if packet["call_id"] == token:
                self.assertEqual(packet["type"], "error" if fails else "result", packet)
                return packet.get("result")
            self.relay(packet)

    def until(self, match):
        deadline = time.monotonic() + 3
        while time.monotonic() < deadline:
            result = self.call("get_program_state")
            if match(result):
                return result
            time.sleep(0.012)
        self.fail(f"last state={result}, device requests={self.messages[-2:]}")


class Continuous(WorkerCase):
    def setUp(self):
        super().setUp()
        self.call("publish_program", {"id": "walk", "revision": self.revision})

    def test_observe_move_verify_replay_and_restart(self):
        self.args["intent"] = {}
        self.call("start_program", self.args)
        self.call("start_program", self.args)
        self.call("start_program", {**self.args, "input": {"extra": 1}}, fails=True)
        self.call("get_program_state", actor="other", fails=True)
        final = self.until(lambda r: r["status"] == "completed")
        self.assertEqual(final["steps"], 7)
        self.assertEqual(final["rounds"], 8)
        self.assertEqual(final["observed_after_step"], 7)
        cursor = self.call("get_program_state", {"operation_id": self.op, "after": 2})
        self.assertEqual((cursor["persisted_through"], cursor["coalesced"]), (8, 5))
        self.assertEqual(final["summary"], "arrived")
        self.assertTrue(final["fenced"] and final["release_confirmed"])
        self.assertNotIn("samples", json.dumps(final))
        self.lua.close()
        self.setup_lua()
        self.assertEqual(self.call("start_program", self.args), final)
        self.assertEqual(
            [f["step_seq"] for name, f in self.messages if name == "input_step"], list(range(1, 8))
        )

    def test_adjust_intent_and_stop(self):
        self.call("start_program", self.args)
        self.until(lambda r: r["steps"] >= 1)
        self.grant["intent_revision"] = 2
        change = {
            "operation_id": self.op,
            "request_id": "turn",
            "intent_revision": 2,
            "expected_intent_revision": 1,
            "intent": {"loop": True, "direction": "a"},
        }
        self.call("update_program", change)
        self.call("update_program", change)
        self.call("update_program", {**change, "intent": {}}, fails=True)
        self.until(lambda r: r["effective_intent_revision"] == 2 and r.get("summary") == "a")
        final = self.call("stop_program")
        self.assertEqual(final["status"], "stopped")
        self.assertTrue(final["release_confirmed"])
        self.assertEqual(final, self.call("stop_program"))
        for action, args in self.messages:
            if action == "input_step":
                self.assertEqual(args["keys"], ["d" if args["intent_revision"] == 1 else "a"])

    def test_observation_budget_leaves_a_verification_frame(self):
        self.grant["max_observations"] = 2
        self.call("start_program", self.args)
        result = self.until(lambda r: r["status"] == "observation_budget_exhausted")
        self.assertEqual((result["observations"], result["steps"], result["observed_after_step"]), (2, 1, 1))
        self.assertTrue(result["fenced"] and result["release_confirmed"])

    def test_foreign_observation_cannot_trigger_input(self):
        self.stale.add("capture_surface")
        self.call("start_program", self.args)
        result = self.until(lambda r: r["status"] == "failed")
        self.assertFalse(any(name == "input_step" for name, _ in self.messages))
        self.assertTrue(result["release_confirmed"])

    def test_foreign_step_and_release_do_not_confirm(self):
        self.stale.update(["input_step", "stop_input", "get_input_state"])
        self.call("start_program", self.args)
        result = self.until(lambda r: r["status"] == "failed")
        self.assertEqual(sum(name == "input_step" for name, _ in self.messages), 1)
        self.assertFalse(result["release_confirmed"])

    def test_expiry(self):
        self.grant["expires_at_ms"] = int(time.time() * 1000) + 320
        self.call("start_program", self.args)
        result = self.until(lambda r: r["status"] == "expired")
        self.assertTrue(result["fenced"] and result["release_confirmed"])
        self.assertEqual(result["steps"], result["device_steps"])

    def delay_last_input(self, *, stale=False):
        # Let the observation return immediately, then delay only command
        # delivery. The real Go worker receives a 60 ms hold with 40 ms left.
        self.grant["expires_at_ms"] = int(time.time() * 1000) + 225
        relay = self.relay

        def delayed(packet):
            if packet.get("action") == "input_step":
                if stale:
                    packet["input"]["frame_ref"] = "stale"
                time.sleep(max(0, (self.grant["expires_at_ms"] - 40) / 1000 - time.time()))
            relay(packet)

        self.relay = delayed
        self.call("start_program", self.args)
        state = self.until(lambda r: r["status"] not in ("running", "stopping"))
        self.assertEqual(sum(action == "input_step" for action, _ in self.messages), 1)
        self.assertEqual(state["steps"], 0)
        return state

    def test_expiry_in_transit_does_not_retry(self):
        state = self.delay_last_input()
        self.assertEqual(state["status"], "expired")
        self.assertEqual(state["device_steps"], 0)
        self.assertTrue(state["fenced"] and state["release_confirmed"])

    def test_late_stale_frame_still_fails(self):
        state = self.delay_last_input(stale=True)
        self.assertEqual(state["status"], "failed")
        self.assertEqual(state["device_steps"], 0)
        self.assertTrue(state["fenced"] and state["release_confirmed"])

    def test_expiry_is_not_release(self):
        self.stale.update(["stop_input", "get_input_state"])
        state = self.delay_last_input()
        self.assertEqual(state["status"], "expired")
        self.assertFalse(state["release_confirmed"])

    def test_independent_revoke(self):
        self.call("start_program", self.args)
        self.until(lambda r: r["steps"] > 0)
        frame = {"type": "revoke", "operation_id": self.op, "controller_generation": 123}
        self.screen.send(frame)
        self.lua.send(frame)
        result = self.until(lambda r: r["status"] == "revoked")
        self.assertTrue(result["release_confirmed"])

    def test_reject_ungranted_read_only_and_stop_first(self):
        grant = self.grant
        self.grant = {}
        self.call("start_program", self.args, fails=True)
        self.grant = grant
        self.call("stop_program")
        self.call("start_program", self.args, fails=True)
        self.assertFalse(self.messages)

    def test_observer_cannot_escalate(self):
        self.call("start_program", {**self.args, "read_only": True})
        self.until(lambda r: r["status"] == "failed")
        self.assertNotIn("input_step", [n for n, _ in self.messages])

    def test_lost_release_receipt(self):
        self.call("start_program", self.args)
        self.until(lambda r: r["steps"] >= 1)
        self.suppress = {"stop_input", "get_input_state"}
        self.call("stop_program")
        result = self.until(lambda r: r["status"] == "stopped")
        self.assertFalse(result["release_confirmed"])
        self.assertIn("unconfirmed", result["gap"])

    def test_restart_does_not_resume(self):
        self.call("start_program", self.args)
        self.until(lambda r: r["steps"] >= 1)
        self.lua.close()
        self.setup_lua()
        self.assertEqual(self.call("start_program", self.args)["status"], "unknown")


class Selection(WorkerCase):
    surface = "sandbox-desktop"
    # No device outside this test. Deliberately ignore the caller and lie
    # about the result to exercise the host, not the Lua sample's good will.
    code = """
local probe=input.settings.probe
if probe=="observe" and input.intent.watch then
    return {move={dx=1,dy=0},duration_ms=10}
end
if probe=="repeat" then return {click="left",duration_ms=10,summary="selected"} end
if probe=="claim" then return {done=true,summary="selected"} end
if probe then return {summary="selected"} end
""" + (PROGRAM / "examples/desktop-select.lua").read_text("utf8")

    def setUp(self):
        super().setUp()
        self.grant.update(keys=[], buttons=["left"], max_move=8, max_duration_ms=25)
        self.args.update(interaction_guard="sandbox-selection", interval_ms=30,
                         intent={"watch": False, "finish": True})
        self.call("publish_program", {"id": "walk", "revision": self.revision})

    def rejected(self, steps):
        state = self.until(lambda r: r["status"] == "failed")
        self.assertFalse(state["selection_verified"])
        self.assertNotEqual(state["summary"], "selected")
        self.assertTrue(state["fenced"] and state["release_confirmed"])
        self.assertEqual(state["device_steps"], steps)
        self.assertEqual(sum(name == "input_step" for name, _ in self.messages), steps)

    def test_observe_update_blocks_input_and_untrusted_summary(self):
        self.args.update(input={"probe": "observe"}, intent={"watch": False, "finish": False})
        self.call("start_program", self.args)
        state = self.until(lambda r: r["rounds"] >= 1)
        self.assertFalse(state["selection_verified"])
        self.assertNotEqual(state["summary"], "selected")
        self.grant["intent_revision"] = 2
        change = {"operation_id": self.op, "request_id": "watch", "intent_revision": 2,
                  "expected_intent_revision": 1, "intent": {"watch": True, "finish": False}}
        self.call("update_program", {**change, "intent": {}}, fails=True)
        self.call("update_program", change)
        self.rejected(0)

    def test_single_click_cannot_retry_after_miss(self):
        self.args.update(input={"probe": "repeat"})
        self.call("start_program", self.args)
        self.rejected(1)

    def test_false_completion_is_not_a_receipt(self):
        self.args.update(input={"probe": "claim"})
        self.call("start_program", self.args)
        self.rejected(0)

    def test_confirm_only_after_real_click_and_later_frame(self):
        self.call("start_program", self.args)
        state = self.until(lambda r: r["status"] == "completed")
        self.assertTrue(state["selection_verified"] and state["release_confirmed"])
        self.assertEqual(state["summary"], "selected")
        self.assertEqual(state["clicks"], 1)
        self.assertEqual(state["observed_after_step"], state["device_steps"])
        # A subsequent task sees the highlight but did not cause it.
        self.op = uuid.uuid4().hex
        self.args["operation_id"] = self.grant["operation_id"] = self.op
        self.grant["controller_generation"] += 1
        self.call("start_program", self.args)
        again = self.until(lambda r: r["status"] == "already_selected")
        self.assertFalse(again["selection_verified"])
        self.assertEqual(again["steps"], 0)


class Visual(WorkerCase):
    surface = "sandbox-vision"
    code = (PROGRAM / "examples/visual-follow.lua").read_text("utf8")

    def setUp(self):
        super().setUp()
        self.grant["keys"] = list("wasdq")
        self.args.update(
            interval_ms=35,
            input=json.loads((PROGRAM / "examples/visual-follow.json").read_text("utf8")),
            intent={"target": "river", "reserve": False, "standoff": 1},
        )

    def change(self, **changes):
        self.grant["intent_revision"] += 1
        version = self.grant["intent_revision"]
        self.args["intent"].update(changes)
        self.call(
            "update_program",
            {
                "request_id": "intent-" + str(version),
                "operation_id": self.op,
                "intent_revision": version,
                "expected_intent_revision": version - 1,
                "intent": self.args["intent"],
            },
        )
        self.until(lambda r: r["effective_intent_revision"] == version)

    def actions(self, revision):
        frame_number = {o["frame_ref"]: i for i, o in enumerate(self.observations, 1)}
        return {
            frame_number[m["frame_ref"]]: m["keys"][0]
            for a, m in self.messages
            if a == "input_step" and m["intent_revision"] == revision
        }

    def teaching_frames(self):
        # Granted observation-only calibration run. The user/agent marks a few
        # patches on approved frames; never expose simulation state to Lua.
        grant = {
            **self.grant,
            "operation_id": "calibrate",
            "actions": [a for a in ACTIONS if a != "input_step"],
        }

        def device(handler):
            self.screen.send(
                {
                    "type": "invoke",
                    "handler": handler,
                    "call_id": uuid.uuid4().hex,
                    "input": {
                        k: grant[k]
                        for k in ("operation_id", "surface_id", "intent_revision", "controller_generation")
                    },
                    "context": {
                        "access_identity": "device-user",
                        "instance_ref": "device",
                        "execution_grant": grant,
                    },
                }
            )
            packet = self.screen.next()
            self.assertEqual(packet["type"], "result")
            return packet["result"]

        frames = []
        try:
            for i in range(14):
                samples = device("capture_surface")["samples"]
                if i in (0, 1, 12, 13):
                    frames.append(samples)
        finally:
            self.assertTrue(device("stop_input")["release_confirmed"])
        return frames

    def test_teach_test_on_new_observations_and_apply(self):
        frames = self.teaching_frames()

        def pair(x):
            return [{"frame": 1, "x": x, "y": 23}, {"frame": 2, "x": x + 1, "y": 24}]

        labels = {
            "cursor": pair(47),
            "river": pair(63),
            "fern": pair(31),
            "dark": [{"frame": 1, "x": 31, "y": 46}, {"frame": 2, "x": 44, "y": 46}],
            "bright": [{"frame": 3, "x": 31, "y": 46}, {"frame": 4, "x": 44, "y": 46}],
        }
        code = (PROGRAM / "examples/visual-teach.lua").read_text("utf8")
        request = {"code": code, "input": {"frames": frames, "labels": labels, "tolerance": 4}}
        learned = self.call("execute", request)
        self.assertEqual(set(learned["templates"]), set(labels))
        self.assertNotIn("frames", learned)
        labels["conflict"] = labels["river"]
        self.call("execute", request, fails=True)
        self.args["input"].update(learned)
        # Replay in test_program without any device authority or input.
        trial = {
            "observation": {"samples": frames[0]},
            "intent": self.args["intent"],
            "settings": self.args["input"],
            "state": {},
        }
        result = self.call("test_program", {"id": "walk", "revision": self.revision, "input": trial})
        self.assertEqual(result["result"]["summary"], "confirming")
        self.assertEqual(result["children"], [])
        # Now exercise the learned templates in a fresh scene with unseen
        # translations, zoom levels, occlusion, a false match and a moving target.
        self.call("publish_program", {"id": "walk", "revision": self.revision})
        self.call("start_program", self.args)
        self.until(lambda r: r["rounds"] >= 21)
        keys = self.actions(1)
        self.assertEqual([keys[i] for i in (2, 3, 9, 13, 19)], list("ddwqq"))
        self.assertTrue(self.call("stop_program")["release_confirmed"])

    def test_visual_follow_evade_reserve_and_interrupt(self):
        self.call("publish_program", {"id": "walk", "revision": self.revision})
        self.call("start_program", self.args)
        self.until(lambda r: r["rounds"] >= 21)
        for obs in self.observations:
            self.assertEqual(
                set(obs),
                {
                    "surface_id",
                    "controller_generation",
                    "intent_revision",
                    "frame_ref",
                    "frame_seq",
                    "focused",
                    "observed_after_step",
                    "samples",
                    "layout_rev",
                    "captured_at_ms",
                },
            )
            self.assertEqual((len(obs["samples"]), len(obs["samples"][0])), (48, 96))
        keys = self.actions(1)
        self.assertEqual({k: v for k, v in keys.items() if k <= 8}, {2: "d", 3: "d"})
        self.assertEqual(keys[9], "w")
        self.assertIn("s", keys.values())
        self.assertEqual([n for n, k in keys.items() if k == "q"][:2], [13, 19])
        self.change(target="fern", reserve=True)
        self.until(lambda r: r.get("summary") == "hold:fern" and len(self.actions(2)) >= 6)
        self.assertIn("a", self.actions(2).values())
        self.assertNotIn("q", self.actions(2).values())
        self.change(pause=True)
        paused = self.until(lambda r: r.get("summary") == "paused")
        self.until(lambda r: r["rounds"] >= paused["rounds"] + 2)
        self.assertFalse(self.actions(3))
        final = self.call("stop_program")
        self.assertTrue(final["fenced"] and final["release_confirmed"])
        self.assertNotIn("samples", json.dumps(final))
        self.assertEqual(final["steps"], len(self.actions(1)) + len(self.actions(2)))

    def test_unrecognised_target_and_revoke(self):
        self.call("publish_program", {"id": "walk", "revision": self.revision})
        self.args["intent"]["target"] = "unknown"
        self.call("start_program", self.args)
        self.until(lambda r: r["rounds"] >= 12)
        frame = {"type": "revoke", "operation_id": self.op, "controller_generation": 123}
        self.screen.send(frame)
        self.lua.send(frame)
        final = self.until(lambda r: r["status"] == "revoked")
        self.assertTrue(final["release_confirmed"])
        # Even if no target was recognized, the safety response is independent.
        self.assertEqual(self.actions(1), {9: "w"})

    def test_counterfactuals_have_no_side_effects(self):
        # Test a different layout, no safe exit, lost self and contradictory
        # skill indicators. No actual call to the simulator is needed for replay.
        def replay(unsafe, visible=True, conflict=False):
            pixels = [[14] * 40 for _ in range(21)]
            if visible:
                pixels[10][17:20] = [148, 97, 148]
            pixels[10][21:24] = [208, 181, 208]
            pixels[0][7:10] = [244, 34, 244]
            if conflict:
                pixels[0][17:20] = [244, 80, 244]
            for dx, dy in unsafe:
                pixels[11 + 4 * dy][17 + 4 * dx] = 68
            trial = {
                "observation": {"samples": pixels},
                "settings": self.args["input"],
                "intent": self.args["intent"],
                "state": {"dx": 1, "dy": 0, "stable": 1},
            }
            result = self.call("test_program", {"id": "walk", "revision": self.revision, "input": trial})
            self.assertEqual(result["children"], [])
            return result["result"]

        blocked = [(0, 0), (0, 1), (0, -1), (1, 0)]
        self.assertEqual(replay(blocked)["keys"], ["a"])
        self.assertNotIn("keys", replay(blocked + [(-1, 0)]))
        self.assertNotIn("keys", replay(blocked, visible=False))
        self.assertNotIn("keys", replay([], conflict=True))
        self.assertEqual(replay([])["keys"], ["q"])
        self.assertEqual(self.messages, [])


if __name__ == "__main__":
    unittest.main()
