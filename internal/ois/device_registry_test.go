package ois

import (
	"testing"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestDeviceRegistryScope(t *testing.T) {
	t.Setenv("REGISTRY_READ", "instance_ref")
	t.Setenv("REGISTRY_HOST", "host")
	s := &Server{cfg: Config{DeviceRegistry: &RegistrySource{Channel: "store", App: "registry", CredentialEnv: "REGISTRY_READ"}}, state: persisted{InstanceID: "test",
		Channels: map[string]Channel{
			"reader": {ExpectedHostID: "laptop"},
			"guest":  {ExpectedHostID: "other"},
			"store":  {ExpectedHostID: "registry", CredentialEnv: "REGISTRY_HOST"},
		},
		HostTokens: map[string]string{"reader": "authenticated"},
		Bindings:   map[string]instanceBinding{},
	}}
	svc := instanceBinding{Access: Access{CredentialEnv: "REGISTRY_READ", RequireHTTPS: true}}
	for _, action := range []string{"search_packages", "resolve_package", "list_versions", "get_package", "search_bundles", "get_bundle"} {
		svc.Actions = append(svc.Actions, BoundAction{Name: action, Source: Source{Channel: "store", App: "registry", Action: action}})
	}
	s.state.Published = map[string]hostPublication{"catalog": {Host: "registry", Channel: "store", App: "registry", Automatic: true}}
	s.cfg.InstanceGrants = []InstanceGrant{{Channel: "store", App: "registry", All: true, Access: svc.Access}}
	s.cfg.Channels = s.state.Channels
	s.state.Bindings["catalog"] = svc
	s.state.Bindings["other"] = svc
	o := appOrigin{"reader", "laptop", "oic"}
	for _, m := range svc.Actions {
		if _, ok := s.registryScopeLocked(o, "catalog", m.Name, &m.Source); !ok {
			t.Fatal("denied read", m.Name)
		}
	}
	if _, ok := s.appScopeLocked(o, "catalog"); ok {
		t.Fatal("widened generic consumer scope")
	}
	if s.deviceRegistryLocked("guest", "other") != nil || s.deviceRegistryLocked("reader", "other") != nil {
		t.Fatal("granted anonymous or mismatched channel")
	}
	source := svc.Actions[0].Source
	request := protocol.Frame{Type: "request", App: "oic", ChildID: "query", Target: "registry", InstanceRef: "catalog", Action: source.Action, ExpectedSource: &source}
	c := &connection{s: s, channel: "reader", hostID: "laptop", secureDevice: true, registered: true}
	s.live = map[string]*connection{"reader": c}
	for _, modify := range []func(*protocol.Frame){
		func(f *protocol.Frame) { f.InstanceRef = "other" },
		func(f *protocol.Frame) { f.App = "worker" },
		func(f *protocol.Frame) { f.Type = "catalog" },
		func(f *protocol.Frame) { f.Type = "publish" },
		func(f *protocol.Frame) { f.Action = "publish_package" },
		func(f *protocol.Frame) { f.ExpectedSource = nil },
		func(f *protocol.Frame) { f.ExpectedSource = &svc.Actions[1].Source },
		func(f *protocol.Frame) { f.Target = "instance" },
		func(f *protocol.Frame) { f.ParentCallID = "upstream" },
	} {
		f := request
		modify(&f)
		if res := c.activeRequest(t.Context(), f); res.err == nil || res.err.Code != "FORBIDDEN" {
			t.Fatal("request outside scope accepted", f, res.err)
		}
	}
	c.secureDevice = false
	if res := c.activeRequest(t.Context(), request); res.err == nil || res.err.Code != "FORBIDDEN" {
		t.Fatal("insecure channel accepted")
	}
	svc.Actions[0].Source.Action = "publish_package"
	if s.deviceRegistryLocked("reader", "laptop") != nil {
		t.Fatal("write alias advertised")
	}
	svc.Actions[0].Source = source
	previous := s.cfg.DeviceRegistry
	s.cfg.DeviceRegistry = nil
	if s.deviceRegistryLocked("reader", "laptop") != nil {
		t.Fatal("deployment did not opt in")
	}
	s.cfg.DeviceRegistry = previous
	t.Setenv("REGISTRY_READ", "")
	if s.deviceRegistryLocked("reader", "laptop") != nil {
		t.Fatal("missing credential widened access")
	}
}
