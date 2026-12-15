package integration

import (
	"os"
	"testing"
	"time"
)

// Packaged Code Mode and computer-use, through a real OIS and one or two OICs.
// No actual desktop or input devices. Pixel-level assertions live in continuous_worker.py.
func TestExecutionWorkersVision(t *testing.T) {
	programs, device := os.Getenv("LOOM_TEST_CODE_MODE"), os.Getenv("LOOM_TEST_COMPUTER_USE")
	if programs == "" || device == "" {
		t.Skip("set LOOM_TEST_CODE_MODE and LOOM_TEST_COMPUTER_USE to local worker binaries")
	}
	for _, remote := range []bool{false, true} {
		t.Run(map[bool]string{false: "same-host", true: "cross-host"}[remote], func(t *testing.T) {
			srv := runExecutionScenario(t, remote, map[string][]string{"code-mode": {programs}, "computer-use": {device}}, false, "sandbox-vision")
			args := executionObject{"operation_id": "demo"}
			wait := func(match func(executionObject) bool) executionObject {
				t.Helper()
				var state executionObject
				for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
					state = programAction(t, srv, "get_program_state", args, 200)
					if match(state) {
						return state
					}
					if state["status"] != "running" && state["status"] != "stopping" {
						break
					}
					time.Sleep(25 * time.Millisecond)
				}
				t.Fatalf("unexpected visual program state: %v", state)
				return nil
			}
			started := time.Now()
			progress := wait(func(r executionObject) bool {
				n, _ := r["rounds"].(float64)
				return n >= 21
			})
			if n := progress["steps"].(float64); n < 8 || progress["samples"] != nil {
				t.Fatalf("expected pursuit, evasive movement and ability use with no raw pixels, got %v", progress)
			}
			t.Logf("first %.0f observations and %.0f inputs took %s", progress["rounds"], progress["steps"], time.Since(started))
			update := executionObject{"operation_id": "demo", "expected_intent_revision": 1, "intent_revision": 2, "request_id": "other",
				"intent": executionObject{"target": "fern", "standoff": 1, "reserve": true}}
			programAction(t, srv, "update_program", update, 200)
			changed := wait(func(r executionObject) bool {
				return r["effective_intent_revision"] == float64(2) && r["summary"] == "hold:fern"
			})
			if changed["steps"].(float64) < progress["steps"].(float64)+6 {
				t.Fatalf("did not change direction: %v", changed)
			}
			const path = "/api/v1/executions/demo"
			status := executionHTTP(t, srv, "GET", path, "device-secret", nil, 200)
			report := status["report"].(executionObject)
			field, unused := "local_calls", "remote_calls"
			if remote {
				field, unused = unused, field
			}
			if status["local"] == remote || report[unused] != float64(0) || report[field].(float64) < 20 || report["errors"] != float64(0) {
				t.Fatalf("unexpected delivery: %v", status)
			}
			executionHTTP(t, srv, "DELETE", path, "device-secret", nil, 202)
			stopped := wait(func(r executionObject) bool { return r["status"] == "revoked" || r["status"] == "stopped" })
			if stopped["fenced"] != true || stopped["release_confirmed"] != true {
				t.Fatalf("interruption did not release the virtual input: %v", stopped)
			}
		})
	}
}
