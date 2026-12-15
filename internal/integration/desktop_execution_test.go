package integration

import (
	"os"
	"slices"
	"testing"
	"time"
)

// No window system, input device, microphone, player account or external service.
func TestExecutionWorkersDesktop(t *testing.T) {
	programs, device := os.Getenv("LOOM_TEST_CODE_MODE"), os.Getenv("LOOM_TEST_COMPUTER_USE")
	if programs == "" || device == "" {
		t.Skip("set local worker paths")
	}
	for _, remote := range []bool{false, true} {
		t.Run(map[bool]string{false: "same-host", true: "cross-host"}[remote], func(t *testing.T) {
			srv := runExecutionScenario(t, remote, map[string][]string{"code-mode": {programs}, "computer-use": {device}}, false, "sandbox-desktop")
			query := func(id string) executionObject {
				return programAction(t, srv, "get_program_state", executionObject{"operation_id": id}, 200)
			}
			wait := func(id string, match func(executionObject) bool) executionObject {
				t.Helper()
				var r executionObject
				for until := time.Now().Add(5 * time.Second); time.Now().Before(until); {
					r = query(id)
					if match(r) {
						return r
					}
					if r["status"] != "running" && r["status"] != "stopping" {
						break
					}
					time.Sleep(18 * time.Millisecond)
				}
				t.Fatalf("unexpected state of %s: %v", id, r)
				return nil
			}
			summary := func(id string) executionObject {
				return executionHTTP(t, srv, "GET", "/api/v1/executions/"+id, "device-secret", nil, 200)
			}
			checkRelease := func(id string, steps any) {
				t.Helper()
				for until := time.Now().Add(time.Second); time.Now().Before(until); {
					r := summary(id)
					if r["active"] == false && r["fenced"] == true && r["release_confirmed"] == true && r["device_steps"] == steps {
						return
					}
					time.Sleep(5 * time.Millisecond)
				}
				t.Fatalf("missing device proof for %s %v", id, summary(id))
			}
			revision := query("demo")["revision"]
			start := func(id string, read bool, intent executionObject) {
				args := startInput(id, revision)
				args["surface_id"] = "sandbox-desktop"
				args["read_only"] = read
				args["intent"] = intent
				args["interval_ms"] = 32
				programAction(t, srv, "start_program", args, 200)
			}
			stop := func(id string) executionObject {
				t.Helper()
				began := time.Now()
				programAction(t, srv, "stop_program", executionObject{"operation_id": id}, 200)
				r := wait(id, func(v executionObject) bool { return v["fenced"] == true && v["release_confirmed"] == true })
				if summary(id)["active"] != false {
					t.Fatalf("stop left grant active for %s", id)
				}
				t.Logf("%s stop through verified release %s", id, time.Since(began))
				checkRelease(id, r["device_steps"])
				return r
			}

			start("viewer", true, executionObject{"watch": true})
			viewer := summary("viewer")["grant"].(executionObject)
			if viewer["read_only"] != true || viewer["keys"] != nil || viewer["buttons"] != nil || viewer["max_move"] != nil ||
				slices.Contains(viewer["actions"].([]any), any("input_step")) {
				t.Fatalf("excessive observation grant %v", viewer)
			}
			first := wait("demo", func(r executionObject) bool { return r["summary"] == "selected" })
			if first["steps"] != first["observed_after_step"] || first["layout_rev"] != float64(1) {
				t.Fatalf("click lacked later confirmation %v", first)
			}
			wait("viewer", func(r executionObject) bool { return r["summary"] == "visible selection" && r["steps"] == float64(0) })
			second := wait("demo", func(r executionObject) bool {
				return r["summary"] == "selected" && r["layout_rev"] == float64(2) && r["steps"].(float64) > first["steps"].(float64)
			})
			if second["observed_after_step"] != second["steps"] || second["samples"] != nil || second["frame_age_ms"].(float64) > 250 {
				t.Fatal(second)
			}
			selected := stop("demo")
			if selected["clicks"] != float64(2) || selected["moves"].(float64) < 8 || selected["device_steps"] != selected["steps"] {
				t.Fatal(selected)
			}
			t.Logf("selected twice across two layouts, %.0f observations, %.0f moves, last device frame age %.0f ms",
				selected["observations"], selected["moves"], selected["frame_age_ms"])
			if r := stop("viewer"); r["device_steps"] != float64(0) {
				t.Fatal(r)
			}

			start("held", false, executionObject{"exercise": true})
			walk := func(r executionObject) bool { return r["steps"].(float64) >= 2 }
			wait("held", walk)
			held := stop("held")
			if held["key_steps"] != held["moves"] || held["moves"].(float64) < 2 {
				t.Fatal(held)
			}
			programAction(t, srv, "update_program", executionObject{"operation_id": "held", "request_id": "late",
				"intent_revision": 2, "expected_intent_revision": 1, "intent": executionObject{}}, 403)
			start("focus", false, executionObject{"exercise": true})
			wait("focus", walk)
			interrupted := wait("focus", func(r executionObject) bool { return r["status"] == "interrupted" })
			if interrupted["device_reason"] != "blur" || interrupted["fenced"] != true || interrupted["release_confirmed"] != true {
				t.Fatal(interrupted)
			}
			checkRelease("focus", interrupted["device_steps"])
			programAction(t, srv, "update_program", executionObject{"operation_id": "focus", "request_id": "late",
				"intent_revision": 2, "expected_intent_revision": 1, "intent": executionObject{}}, 403)
			if replay := query("held"); replay["device_steps"] != held["device_steps"] {
				t.Fatalf("stopped operation changed %v", replay)
			}
			t.Logf("focus lost, %.0f simultaneous chord and displacement steps, release confirmed", interrupted["key_steps"])
		})
	}
}
