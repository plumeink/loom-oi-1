package main

import (
	"image"
	"os"
	"testing"
	"time"
)

func deviceFixture(t *testing.T, ttl time.Duration) (*device, frame) {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	d, err := newDevice(root, "sandbox", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.close)
	req := frame{Handler: "capture_surface", Input: map[string]any{
		"operation_id": "job", "controller_generation": 1.0, "intent_revision": 1.0, "surface_id": "sandbox"}}
	req.Context.Identity = "user"
	req.Context.InstanceRef = "device"
	req.Context.Grant = executionGrant{Operation: "job", Generation: 1, Intent: 1,
		Expires: time.Now().Add(ttl).UnixMilli(), Program: "walk", Revision: "approved",
		Surface: "sandbox", InstanceRef: "device", Actions: []string{"capture_surface", "input_step", "stop_input", "get_input_state"},
		Keys: []string{"d", "w"}, MaxDuration: 500, MaxSteps: 2, MaxObservations: 240}
	return d, req
}

func invokeOK(t *testing.T, d *device, f frame) map[string]any {
	t.Helper()
	r, err := d.invoke(f)
	if err != nil {
		t.Fatal(f.Handler, err)
	}
	return r
}
func deny(t *testing.T, d *device, f frame) {
	t.Helper()
	if r, err := d.invoke(f); err == nil {
		t.Fatalf("accepted %s %+v", f.Handler, r)
	}
}
func observed(t *testing.T, d *device, f frame) frame {
	t.Helper()
	f.Handler = "capture_surface"
	r := invokeOK(t, d, f)
	f.Handler = "input_step"
	f.Input = map[string]any{"operation_id": "job", "controller_generation": 1.0,
		"intent_revision": float64(f.Context.Grant.Intent), "surface_id": "sandbox",
		"step_seq": 1.0, "keys": []any{"d"}, "frame_ref": r["frame_ref"],
		"layout_rev": 1.0, "duration_ms": 100.0}
	return f
}
func TestOneStepExactlyOnceAndIndependentRelease(t *testing.T) {
	d, f := deviceFixture(t, 3*time.Second)
	f = observed(t, d, f)
	ack := invokeOK(t, d, f)
	if ack["release_confirmed"] != false || ack["step_seq"] != int64(1) {
		t.Fatal(ack)
	}
	if r := invokeOK(t, d, f); r["step_seq"] != int64(1) || d.x != 4 {
		t.Fatal(r)
	}
	f.Input["keys"] = []any{"w"}
	deny(t, d, f)
	time.Sleep(180 * time.Millisecond)
	f.Handler = "get_input_state"
	if r := invokeOK(t, d, f); r["release_confirmed"] != true || r["fenced"] != false {
		t.Fatal(r)
	}
	f.Handler = "stop_input"
	if r := invokeOK(t, d, f); r["fenced"] != true {
		t.Fatal(r)
	}
	f.Handler = "capture_surface"
	deny(t, d, f)
}
func TestUpdateInvalidatesEarlierFrame(t *testing.T) {
	d, f := deviceFixture(t, 3*time.Second)
	previous := observed(t, d, f)
	invokeOK(t, d, previous)
	f.Context.Grant.Intent = 2
	f.Input["intent_revision"] = 2.0
	next := observed(t, d, f)
	deny(t, d, previous)
	next.Input["step_seq"] = 2.0
	ref := next.Input["frame_ref"]
	next.Input["frame_ref"] = previous.Input["frame_ref"]
	deny(t, d, next)
	next.Input["frame_ref"] = ref
	invokeOK(t, d, next)
	next.Input["step_seq"] = 3.0
	deny(t, d, next)
}
func TestHostRevokeStopBeforeAndRestart(t *testing.T) {
	for _, mode := range []string{"stop-first", "revoke-first", "revoke-during"} {
		t.Run(mode, func(t *testing.T) {
			d, f := deviceFixture(t, 3*time.Second)
			if mode == "stop-first" {
				f.Handler = "stop_input"
				invokeOK(t, d, f)
			} else {
				if mode == "revoke-during" {
					invokeOK(t, d, observed(t, d, f))
				}
				if err := d.revoke("job", 1); err != nil {
					t.Fatal(err)
				}
			}
			f.Handler = "get_input_state"
			if r := invokeOK(t, d, f); r["release_confirmed"] != true || r["fenced"] != true {
				t.Fatal(r)
			}
			f.Handler = "capture_surface"
			deny(t, d, f)
			d.close()
			restarted, err := newDevice(d.root, "sandbox", nil)
			if err != nil {
				t.Fatal(err)
			}
			defer restarted.close()
			deny(t, restarted, f)
		})
	}
}
func TestDeadlineBudgetOwnershipAndInvalidEvidence(t *testing.T) {
	d, f := deviceFixture(t, 350*time.Millisecond)
	step := observed(t, d, f)
	step.Input["duration_ms"] = 400.0
	deny(t, d, step)
	step.Input["duration_ms"] = 10.0
	step.Input["keys"] = []any{"a"}
	deny(t, d, step)
	step.Input["keys"] = []any{"d"}
	step.Input["step_seq"] = 2.0
	deny(t, d, step)
	step.Input["step_seq"] = 1.0
	step.Context.Identity = "intruder"
	deny(t, d, step)
	step.Context.Identity = "user"
	d.operations["job"].frameAt = time.Now().Add(-time.Second)
	deny(t, d, step)
	other := f
	other.Context.Grant.Operation = "other"
	other.Input = map[string]any{"operation_id": "other", "surface_id": "sandbox", "controller_generation": 1.0, "intent_revision": 1.0}
	deny(t, d, other)
	time.Sleep(400 * time.Millisecond)
	deny(t, d, f)
	f.Handler = "get_input_state"
	if r := invokeOK(t, d, f); r["reason"] != "expired" || r["fenced"] != true {
		t.Fatal(r)
	}
}
func TestReadOnlySamplesAndNoEscalation(t *testing.T) {
	d, f := deviceFixture(t, time.Second)
	d.mode = "desktop-readonly"
	d.capture = func() (*image.RGBA, error) { return image.NewRGBA(image.Rect(0, 0, 8, 8)), nil }
	f.Input["surface_id"] = d.mode
	f.Context.Grant.Surface = d.mode
	deny(t, d, f)
	f.Context.Grant.Actions = []string{"capture_surface", "get_input_state", "stop_input"}
	if len(invokeOK(t, d, f)["samples"].([][]int)) != 36 {
		t.Error("wrong image height")
	}
	f.Context.Grant.Actions = append(f.Context.Grant.Actions, "input_step")
	f.Handler = "input_step"
	deny(t, d, f)
}

func TestVisualSandboxKeepsCooldownAtDevice(t *testing.T) {
	d, f := deviceFixture(t, 4*time.Second)
	d.mode = "sandbox-vision"
	d.capture = func() (*image.RGBA, error) { t.Fatal("virtual device reached the desktop"); return nil, nil }
	f.Context.Grant.Surface = d.mode
	f.Context.Grant.Keys = []string{"q"}
	f.Input["surface_id"] = d.mode
	press := func(frameRef any, n float64) frame {
		step := f
		step.Handler = "input_step"
		step.Input = map[string]any{"operation_id": "job", "surface_id": d.mode, "controller_generation": 1.0,
			"step_seq": n, "duration_ms": 80.0, "layout_rev": 1.0, "intent_revision": 1.0, "frame_ref": frameRef, "keys": []any{"q"}}
		return step
	}
	for i := 1; i <= 19; i++ {
		snapshot := invokeOK(t, d, f)
		if len(snapshot) != 10 || len(snapshot["samples"].([][]int)) != 48 {
			t.Fatal("unexpected additional state or dimensions in observation")
		}
		seq := 1.0
		if i > 13 {
			seq = 2
		}
		step := press(snapshot["frame_ref"], seq)
		if i == 13 || i == 19 {
			invokeOK(t, d, step)
			if invokeOK(t, d, step)["step_seq"] != int64(seq) {
				t.Fatal("replay changed virtual state")
			}
		} else {
			deny(t, d, step)
		}
	}
	f.Handler = "stop_input"
	if r := invokeOK(t, d, f); r["release_confirmed"] != true || r["fenced"] != true {
		t.Fatal(r)
	}
}
