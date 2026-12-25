package ois

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestAppCredentialsPerInstance(t *testing.T) {
	t.Setenv("APP_CRED_REDIS", "redis://"+miniredis.RunT(t).Addr())
	t.Setenv("APP_FIRST", "secret-first")
	t.Setenv("APP_SECOND", "secret-second")
	t.Setenv("SERVICE_FIRST", "secret-first")
	t.Setenv("SERVICE_SECOND", "secret-second")
	first, second := testRef("windows-local", "first"), testRef("windows-local", "second")
	scope := AppConsumer{
		Instances:   []string{first, second},
		Credentials: map[string]string{first: "APP_FIRST", second: "APP_SECOND"},
	}
	f := testFixture(t, func(cfg *Config) {
		cfg.Core = &CoreConfig{Realm: protocol.ID("cred_"), Endpoint: "ois", RedisURLEnv: "APP_CRED_REDIS"}
		ch := cfg.Channels["linux-151"]
		ch.AppConsumers = map[string]AppConsumer{"rules": scope, "oic": scope}
		cfg.Channels["linux-151"] = ch
		for _, name := range []string{"first", "second"} {
			g := testGrant("windows-local", name)
			g.Access.CredentialEnv = "SERVICE_" + strings.ToUpper(name)
			cfg.InstanceGrants = append(cfg.InstanceGrants, g)
		}
	})
	caller := f.connectWithApps("linux-151", []protocol.AppInfo{{App: "rules", Ready: true, WorkerIDs: []string{"worker"}}})
	var stores []protocol.AppInfo
	for _, name := range []string{"first", "second"} {
		stores = append(stores, protocol.AppInfo{App: name, Ready: true, Actions: []protocol.ActionInfo{{Name: "record", Ready: true, InputSchema: map[string]any{"type": "object"}}}, Events: []protocol.EventInfo{{Name: "change"}}})
	}
	target := f.connectWithApps("windows-local", stores)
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
		if invoke.Action != "record" || invoke.App != name || invoke.Context.InstanceRef != testRef("windows-local", name) || !strings.Contains(invoke.Context.AccessIdentity, "SERVICE_"+strings.ToUpper(name)) {
			t.Fatalf("wrong delivery: %+v", invoke)
		}
		if err := target.WriteJSON(protocol.ResultFrame(invoke.CallID, "done")); err != nil {
			t.Fatal(err)
		}
	}
	call := func(app, service, id string) {
		t.Helper()
		send(protocol.Frame{Type: "request", Target: "instance", App: app, InstanceRef: testRef("windows-local", service), ExpectedSource: &Source{Channel: "windows-local", App: service, Action: "record"}, Action: "record", ChildID: id})
		accept(service)
		if reply := readTestFrame(t, caller); reply.Error != nil || string(reply.Result) != `"done"` {
			t.Fatalf("failed %s call: %+v", service, reply)
		}
	}
	catalog := protocol.Frame{Type: "catalog", App: "oic"}
	if rows := ask(catalog)["instances"].([]any); len(rows) != 2 {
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
	sub := ask(protocol.Frame{Type: "subscribe", App: "rules", WorkerID: "worker", ChildID: "listen", InstanceRef: first, Event: "change"})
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
		"id": "forward", "source": map[string]any{"instance_ref": first, "event": "change"},
		"target": map[string]any{"instance_ref": second, "action": "record"},
	}})
	if e := target.WriteJSON(protocol.Frame{Type: "publish", CallID: "pub", App: "first", Event: "change", EventID: "event"}); e != nil {
		t.Fatal(e)
	}
	if f := readTestFrame(t, target); f.Error != nil {
		t.Fatal(f.Error)
	}
	accept("second")

	t.Setenv("APP_SECOND", "")
	call("rules", "first", "still-works")
	if rows := ask(catalog)["instances"].([]any); len(rows) != 1 || rows[0].(map[string]any)["id"] != first {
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
	send(protocol.Frame{Type: "request", Target: "instance", App: "rules", InstanceRef: second, Action: "record", ChildID: "missing"})
	if r := readTestFrame(t, caller); r.Error == nil || r.Error.Code != "FORBIDDEN" {
		t.Fatal("missing override fell back to the default credential")
	}
	delete(scope.Credentials, second)
	update()
	call("rules", "second", "default")
}
