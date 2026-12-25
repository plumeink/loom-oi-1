package main

import (
	"bytes"
	"encoding/json"
	"image"
	"testing"
	"time"
)

func syntheticFixture(t *testing.T) (*device, frame) {
	t.Helper()
	d, f := deviceFixture(t, 5*time.Second)
	d.capture = func() (*image.RGBA, error) { t.Fatal("entered physical capture backend"); return nil, nil }
	d.mode = "sandbox-desktop"
	f.Context.Grant.Surface = d.mode
	f.Context.Grant.Keys = []string{"w", "a", "s", "d"}
	f.Context.Grant.MaxMove = 10
	f.Context.Grant.MaxSteps = 12
	f.Context.Grant.Buttons = []string{"left", "right"}
	f.Input["surface_id"] = d.mode
	return d, f
}

func desktopProposal(f frame, snap map[string]any, input map[string]any) frame {
	f.Handler = "input_step"
	for k, v := range f.Input {
		input[k] = v
	}
	input["duration_ms"] = 450.0
	input["frame_ref"] = snap["frame_ref"]
	input["layout_rev"] = float64(snap["layout_rev"].(int64))
	input["step_seq"] = float64(snap["observed_after_step"].(int64) + 1)
	f.Input = input
	return f
}

func TestDesktopGrantAndInterrupt(t *testing.T) {
	d, f := syntheticFixture(t)
	first := invokeOK(t, d, f)
	for _, args := range []map[string]any{
		{}, {"keys": []any{"a", "d"}}, {"keys": []any{"d", "d"}}, {"keys": []any{"x"}},
		{"click": "middle"}, {"click": "left", "keys": []any{"d"}},
		{"click": "left", "move": map[string]any{"dx": 1.0, "dy": 1.0}},
		{"move": map[string]any{"dx": 3.5, "dy": 0.0}},
		{"move": map[string]any{"dx": 11.0, "dy": -2.0}},
		{"move": map[string]any{"dx": 0.0, "dy": 0.0}},
	} {
		deny(t, d, desktopProposal(f, first, args))
	}
	chord := desktopProposal(f, first, map[string]any{"keys": []any{"d", "w"}, "move": map[string]any{"dx": 7.0, "dy": -1.0}})
	for i := 0; i < 2; i++ {
		r := invokeOK(t, d, chord)
		if len(r["held"].([]string)) != 2 || r["moves"] != int64(1) || r["key_steps"] != int64(1) {
			t.Fatalf("invalid dual input receipt %v", r)
		}
	}
	next := invokeOK(t, d, f)
	if next["observed_after_step"] != int64(1) || next["samples"].([][]int)[16][12] != 255 {
		t.Fatal("missing post-input evidence")
	}
	d.mu.Lock()
	d.changeDesktop("relayout")
	d.mu.Unlock()
	deny(t, d, desktopProposal(f, next, map[string]any{"click": "left"}))
	latest := invokeOK(t, d, f)
	if latest["layout_rev"] == next["layout_rev"] {
		t.Fatal("layout revision was not advanced")
	}
	click := desktopProposal(f, latest, map[string]any{"click": "left"})
	if r := invokeOK(t, d, click); r["clicks"] != int64(1) || r["release_confirmed"] != false {
		t.Fatal(r)
	}
	d.mu.Lock()
	d.changeDesktop("takeover")
	d.changeDesktop("focus")
	d.mu.Unlock()
	deny(t, d, click)
	deny(t, d, f)
	f.Handler = "get_input_state"
	if r := invokeOK(t, d, f); r["fenced"] != true || r["release_confirmed"] != true || r["reason"] != "takeover" {
		t.Fatal(r)
	}
}

func TestDesktopClockDoesNotRequirePolling(t *testing.T) {
	d, f := syntheticFixture(t)
	if err := d.configureEvents([]desktopEvent{{70, "blur"}}); err != nil {
		t.Fatal(err)
	}
	capture := invokeOK(t, d, f)
	invokeOK(t, d, desktopProposal(f, capture, map[string]any{"keys": []any{"w"}}))
	time.Sleep(160 * time.Millisecond)
	f.Handler = "get_input_state"
	if r := invokeOK(t, d, f); r["reason"] != "blur" || r["release_confirmed"] != true || r["released_at_ms"].(int64)-r["sent_at_ms"].(int64) >= 450 {
		t.Fatal(r)
	}
}

func TestDesktopReadOnlyDoesNotLockControl(t *testing.T) {
	d, f := syntheticFixture(t)
	reader := f
	reader.Context.Grant.ReadOnly = true
	reader.Context.Grant.MaxObservations = 2
	deny(t, d, reader)
	reader.Context.Grant.Actions = []string{"capture_surface", "stop_input", "get_input_state"}
	reader.Context.Grant.Operation = "viewer"
	reader.Input = map[string]any{"surface_id": d.mode, "operation_id": "viewer", "intent_revision": 1.0, "controller_generation": 1.0}
	original := invokeOK(t, d, reader)
	deny(t, d, desktopProposal(reader, original, map[string]any{"keys": []any{"a"}}))
	invokeOK(t, d, desktopProposal(f, invokeOK(t, d, f), map[string]any{"move": map[string]any{"dx": 5.0, "dy": -3.0}}))
	if invokeOK(t, d, reader)["samples"].([][]int)[15][9] != 255 {
		t.Fatal("viewer did not observe controller's move")
	}
	deny(t, d, reader)
	reader.Handler = "get_input_state"
	if r := invokeOK(t, d, reader); r["reason"] != "observation budget exhausted" || r["step_seq"] != int64(0) {
		t.Fatal(r)
	}
	invokeOK(t, d, f)
}

func TestSandboxNeverCapturesPhysicalDesktop(t *testing.T) {
	for _, surface := range []string{"sandbox", "sandbox-vision", "sandbox-desktop"} {
		in, out := new(bytes.Buffer), new(bytes.Buffer)
		e := json.NewEncoder(in)
		e.Encode(map[string]any{"type": "start", "protocol": 1, "config": map[string]any{"output_root": t.TempDir(), "action_surface": surface}})
		e.Encode(map[string]any{"type": "invoke", "handler": "screenshot", "input": map[string]any{}, "call_id": "a", "context": map[string]any{"access_identity": "user", "instance_ref": "service"}})
		if err := serve(in, out, func() (*image.RGBA, error) { t.Error("unexpected desktop call"); return nil, nil }); err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(out.Bytes(), []byte("CONTROL_DENIED")) {
			t.Fatal(out.String())
		}
	}
}
