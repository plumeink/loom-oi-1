package ois

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestAppCredentialsPerService(t *testing.T) {
	t.Setenv("APP_CRED_REDIS", "redis://"+miniredis.RunT(t).Addr())
	t.Setenv("APP_FIRST", "secret-first")
	t.Setenv("APP_SECOND", "secret-second")
	t.Setenv("SERVICE_FIRST", "secret-first")
	t.Setenv("SERVICE_SECOND", "secret-second")
	scope := AppConsumer{
		Services:    []string{"first", "second"},
		Credentials: map[string]string{"first": "APP_FIRST", "second": "APP_SECOND"},
	}
	f := testFixture(t, func(cfg *Config) {
		cfg.Core = &CoreConfig{Realm: protocol.ID("cred_"), Endpoint: "ois", RedisURLEnv: "APP_CRED_REDIS"}
		ch := cfg.Channels["linux-151"]
		ch.AppConsumers = map[string]AppConsumer{"rules": scope, "oic": scope}
		cfg.Channels["linux-151"] = ch
		cfg.Services = map[string]Service{}
		for _, name := range scope.Services {
			cfg.Services[name] = Service{
				Access:  Access{CredentialEnv: "SERVICE_" + strings.ToUpper(name)},
				Actions: []ServiceAction{{Name: "record", Source: Source{Channel: "windows-local", App: "store", Action: name}}},
				Events:  []ServiceEvent{{Name: "change", Source: EventSource{"linux-151", "producer", name}}},
			}
		}
	})
	caller := f.connectWithApps("linux-151", []protocol.AppInfo{
		{App: "rules", Ready: true, WorkerIDs: []string{"worker"}},
		{App: "producer", Ready: true, Events: []protocol.EventInfo{{Name: "first"}, {Name: "second"}}},
	})
	target := f.connectWithApps("windows-local", []protocol.AppInfo{{App: "store", Ready: true, Actions: []protocol.ActionInfo{
		{Name: "first", Ready: true, InputSchema: map[string]any{"type": "object"}},
		{Name: "second", Ready: true, InputSchema: map[string]any{"type": "object"}},
	}}})
	send := func(frame protocol.Frame) {
		t.Helper()
		frame.CallID = protocol.ID("call_")
		if err := caller.WriteJSON(frame); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(frame protocol.Frame) map[string]any {
		t.Helper()
		send(frame)
		reply := readTestFrame(t, caller)
		var result map[string]any
		if reply.Error != nil || json.Unmarshal(reply.Result, &result) != nil || strings.Contains(string(reply.Result), "secret-") {
			t.Fatalf("%s failed: %+v", frame.Type, reply)
		}
		return result
	}
	accept := func(name string) {
		t.Helper()
		invoke := readTestFrame(t, target)
		if invoke.Action != name || invoke.Context.VMCPID != name || !strings.Contains(invoke.Context.AccessIdentity, "SERVICE_"+strings.ToUpper(name)) {
			t.Fatalf("wrong delivery: %+v", invoke)
		}
		if err := target.WriteJSON(protocol.ResultFrame(invoke.CallID, "done")); err != nil {
			t.Fatal(err)
		}
	}
	call := func(app, service, id string) {
		t.Helper()
		send(protocol.Frame{Type: "request", Target: "service", App: app, Service: service, Action: "record", ChildID: id})
		accept(service)
		if reply := readTestFrame(t, caller); reply.Error != nil || string(reply.Result) != `"done"` {
			t.Fatalf("failed %s call: %+v", service, reply)
		}
	}
	catalog := protocol.Frame{Type: "catalog", App: "oic"}
	if rows := ask(catalog)["services"].([]any); len(rows) != 2 {
		t.Fatal(rows)
	}
	call("rules", "first", "one")
	call("rules", "second", "two")
	call("oic", "second", "paired")
	ask(protocol.Frame{Type: "request_status", App: "oic", ChildID: "paired"})
	call("oic", "first", "paired")
	send(protocol.Frame{Type: "request_cancel", App: "oic", ChildID: "paired"})
	if r := readTestFrame(t, caller); r.Error == nil || r.Error.Code != "REQUEST_CONFLICT" {
		t.Fatalf("ambiguous cancellation: %+v", r)
	}
	sub := ask(protocol.Frame{Type: "subscribe", App: "rules", WorkerID: "worker", ChildID: "listen", Service: "first", Event: "change"})
	f.s.mu.RLock()
	principal := f.s.state.AppSubscriptions[sub["subscription_id"].(string)].Principal
	f.s.mu.RUnlock()
	if principal != secretDigest("secret-first") {
		t.Fatal("runtime subscription used the wrong source principal")
	}
	if rows := ask(protocol.Frame{Type: "subscriptions", App: "oic"})["app_subscriptions"].([]any); len(rows) != 1 {
		t.Fatal(rows)
	}
	ask(protocol.Frame{Type: "unsubscribe", App: "rules", WorkerID: "worker", SubscriptionID: sub["subscription_id"].(string)})
	ask(protocol.Frame{Type: "subscribe_action", App: "oic", Input: map[string]any{
		"id": "forward", "source": map[string]any{"service": "first", "event": "change"},
		"target": map[string]any{"service": "second", "action": "record"},
	}})
	ask(protocol.Frame{Type: "publish", App: "producer", Event: "first", EventID: "event"})
	accept("second")

	t.Setenv("APP_SECOND", "")
	call("rules", "first", "still-works")
	if rows := ask(catalog)["services"].([]any); len(rows) != 1 || rows[0].(map[string]any)["id"] != "first" {
		t.Fatal(rows)
	}
	if rows := ask(protocol.Frame{Type: "subscriptions", App: "oic"})["items"].([]any); rows[0].(map[string]any)["active"] != false {
		t.Fatal("target credential was not rechecked")
	}
	scope.CredentialEnv = "SERVICE_SECOND"
	const path = "/api/v1/channels/linux-151"
	update := func() {
		ch := Channel{ExpectedHostID: "linux-151", CredentialEnv: "OIS_TEST_LINUX", AppConsumers: map[string]AppConsumer{"rules": scope, "oic": scope}}
		f.must("PUT", path, "secret-admin", ch, 200)
	}
	update()
	send(protocol.Frame{Type: "request", Target: "service", App: "rules", Service: "second", Action: "record", ChildID: "missing"})
	if r := readTestFrame(t, caller); r.Error == nil || r.Error.Code != "FORBIDDEN" {
		t.Fatal("missing override fell back to the default credential")
	}
	delete(scope.Credentials, "second")
	update()
	call("rules", "second", "default")
}
