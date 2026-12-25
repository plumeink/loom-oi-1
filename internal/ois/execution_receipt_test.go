package ois

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestExecutionDeviceReceiptRequiresBoundWorker(t *testing.T) {
	s := &Server{executions: map[string]*execution{}, executionReports: map[string]executionReport{}}
	from, to := &connection{s: s, channel: "from"}, &connection{s: s, channel: "to"}
	x := &execution{origin: from, device: to, stopped: "operator revoked",
		grant: protocol.ExecutionGrant{ControllerGeneration: 3, MaxSteps: 20},
		route: protocol.ExecutionRoute{
			Controller: Source{Channel: "from", App: "controller"}, ControllerWorkers: []string{"first"},
			DeviceWorkers: []string{"second"}, ReleaseActions: []string{"release"},
			Targets: map[string]Source{"release": {Channel: "to", App: "surface", Action: "stop_input"}},
		}}
	s.executions["a"] = x
	receipt := func() protocol.Frame {
		return protocol.Frame{Type: "execution_report", OperationID: "a", ControllerGeneration: 3, App: "surface", Action: "stop_input", WorkerID: "second",
			Payload: map[string]any{"fenced": true, "release_confirmed": true, "device_steps": json.Number("2")}}
	}
	check := func(c *connection, f protocol.Frame, valid bool) {
		t.Helper()
		got := c.executionRequest(context.Background(), f)
		if (got.err == nil) != valid {
			t.Fatalf("unexpected decision %v %v", f, got.err)
		}
	}
	check(from, receipt(), false)
	for _, mutate := range []func(*protocol.Frame){
		func(f *protocol.Frame) { f.WorkerID = "first" },
		func(f *protocol.Frame) { f.App = "other" },
		func(f *protocol.Frame) { f.Action = "input_step" },
		func(f *protocol.Frame) { f.ControllerGeneration-- },
		func(f *protocol.Frame) { f.Payload["device_steps"] = json.Number("21") },
		func(f *protocol.Frame) { f.Payload["device_steps"] = json.Number("1.2") },
		func(f *protocol.Frame) { delete(f.Payload, "release_confirmed") },
	} {
		f := receipt()
		mutate(&f)
		check(to, f, false)
	}
	if x.release != nil {
		t.Fatal("forged release recorded")
	}
	check(to, receipt(), true)
	check(to, receipt(), true)
	changed := receipt()
	changed.Payload["device_steps"] = json.Number("3")
	check(to, changed, false)
	changed = receipt()
	changed.Payload["release_confirmed"] = false
	check(to, changed, false)
	if x.release == nil || !x.release.Confirmed || x.release.Steps != 2 || x.stopped != "operator revoked" {
		t.Fatal("release proof changed the original stop reason or accepted conflicting data")
	}
}

func TestExecutionPolicyObservationRights(t *testing.T) {
	policy := ExecutionPolicy{InstanceRef: "surface", Start: "start", Update: "update", Status: "get", Stop: "stop", SurfaceID: "demo",
		Actions: []string{"read", "write", "release"}, ObservationActions: []string{"read"}, ReleaseActions: []string{"release"},
		MaxMove: 8, MaxSteps: 20, MaxObservations: 30, MaxDurationMS: 20, TTLMS: 1000}
	s := &Server{}
	s.cfg.ExecutionPolicies = map[string]ExecutionPolicy{"controller": policy}
	if err := s.validateExecutionPolicies(); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*ExecutionPolicy){
		func(p *ExecutionPolicy) { p.MaxObservations = 0 },
		func(p *ExecutionPolicy) { p.ObservationActions = nil },
		func(p *ExecutionPolicy) { p.ObservationActions = []string{"other"} },
		func(p *ExecutionPolicy) { p.ObservationActions = []string{"release"} },
		func(p *ExecutionPolicy) { p.Buttons = []string{"other"} },
		func(p *ExecutionPolicy) { p.MaxMove = 1025 },
	} {
		invalid := policy
		mutate(&invalid)
		s.cfg.ExecutionPolicies["controller"] = invalid
		if s.validateExecutionPolicies() == nil {
			t.Fatalf("accepted excessive rights %+v", invalid)
		}
	}
}
