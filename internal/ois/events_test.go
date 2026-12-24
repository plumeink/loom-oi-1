package ois

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestEventActionDelivery(t *testing.T) {
	url := os.Getenv("LOOM_TEST_REDIS_URL")
	if url == "" {
		url = "redis://" + miniredis.RunT(t).Addr()
	}
	t.Setenv("EVENT_TEST_REDIS", url)
	f := testFixture(t, func(cfg *Config) {
		cfg.Core = &CoreConfig{Realm: protocol.ID("test_"), Endpoint: "ois", RedisURLEnv: "EVENT_TEST_REDIS"}
		cfg.InstanceGrants = []InstanceGrant{testGrant("linux-151", "wechat"), testGrant("windows-local", "today-use")}
		cfg.Subscriptions = map[string]ActionSubscription{}
		linux := cfg.Channels["linux-151"]
		linux.AppConsumers = map[string]AppConsumer{"wechat": {CredentialEnv: "OIS_TEST_CONSUMER", Instances: []string{testRef("windows-local", "today-use")}}}
		cfg.Channels["linux-151"] = linux
	})
	source := f.connectWithApps("linux-151", []protocol.AppInfo{{App: "wechat", Ready: true, Events: []protocol.EventInfo{{Name: "incoming"}}}})
	target := f.connectWithApps("windows-local", []protocol.AppInfo{{App: "today-use", Ready: true, Actions: []protocol.ActionInfo{{Name: "record_message", Ready: true, InputSchema: map[string]any{"type": "object"}}}}})
	sub := ActionSubscription{CredentialEnv: "OIS_TEST_CONSUMER", InputMapping: map[string]string{"text": "content"}}
	sub.Source.InstanceRef, sub.Source.Event = testRef("linux-151", "wechat"), "incoming"
	sub.Target.InstanceRef, sub.Target.Action = testRef("windows-local", "today-use"), "record_message"
	f.must("PUT", "/api/v1/subscriptions/wechat-to-today", "secret-admin", sub, 201)
	if bad := f.request("PUT", "/api/v1/subscriptions/spoof", "secret-consumer", sub, nil); bad.status != 401 {
		t.Fatalf("consumer granted admin %d", bad.status)
	}
	event := protocol.Frame{Type: "publish", CallID: "publish", App: "wechat", Event: "incoming", EventID: "stable-event", Payload: map[string]any{"sender": "private-sender", "content": "817"}}
	send := func(e protocol.Frame) protocol.Frame {
		t.Helper()
		if err := source.WriteJSON(e); err != nil {
			t.Fatal(err)
		}
		r := readTestFrame(t, source)
		if r.Type != "request_result" || r.CallID != e.CallID {
			t.Fatalf("wrong callback: %+v", r)
		}
		return r
	}
	check := func(duplicate bool) {
		t.Helper()
		reply := send(event)
		var doc map[string]any
		if json.Unmarshal(reply.Result, &doc) != nil || doc["accepted"] != true || doc["duplicate"] != duplicate {
			t.Fatalf("publish %+v %s", reply, reply.Result)
		}
	}
	check(false)
	check(true)
	invoke := readTestFrame(t, target)
	if invoke.Type != "invoke" || invoke.App != "today-use" || invoke.Action != "record_message" || len(invoke.Input) != 1 || invoke.Input["text"] != "817" {
		t.Fatalf("unexpected legacy input: %+v", invoke)
	}
	if err := target.WriteJSON(protocol.ResultFrame(invoke.CallID, "ok")); err != nil {
		t.Fatal(err)
	}
	awaitCondition(t, func() bool {
		r := f.must("GET", "/api/v1/events/stable-event", "secret-admin", nil, 200)
		if strings.Contains(r.raw, "private-sender") || strings.Contains(r.raw, "817") && strings.Contains(r.raw, "content") {
			t.Fatal("event payload leaked")
		}
		return r.data["status"] == "succeeded" && r.data["call_id"] == invoke.CallID
	})
	f.must("GET", "/api/v1/events/stable-event", "secret-consumer", nil, 401)
	event.Payload["content"] = "altered"
	if r := send(event); r.Error == nil || r.Error.Code != "EVENT_CONFLICT" {
		t.Fatalf("modified replay %+v", r)
	}
	event.EventID = "another"
	event.Event = "forged"
	if r := send(event); r.Error == nil {
		t.Fatal("undeclared event accepted")
	}
	f.must("DELETE", "/api/v1/subscriptions/wechat-to-today", "secret-admin", nil, 204)
	event.Event = "incoming"
	check(false)
	drift := Source{Channel: "windows-local", App: "fake", Action: "record_message"}
	ask := protocol.Frame{Type: "request", CallID: "up", ChildID: "child", App: "wechat", InstanceRef: testRef("windows-local", "today-use"), Action: "record_message", Target: "instance", ExpectedSource: &drift}
	if r := send(ask); r.Error == nil || r.Error.Code != "BINDING_CHANGED" {
		t.Fatalf("binding drift %+v", r)
	}
	ask.InstanceRef = "workbench"
	if r := send(ask); r.Error == nil || r.Error.Code != "FORBIDDEN" {
		t.Fatalf("unauthorized app dependency %+v", r)
	}
	ask.ExpectedSource = &Source{Channel: "windows-local", App: "today-use", Action: "record_message"}
	ask.InstanceRef = testRef("windows-local", "today-use")
	ask.Input = map[string]any{"text": "call"}
	if err := source.WriteJSON(ask); err != nil {
		t.Fatal(err)
	}
	invoke = readTestFrame(t, target)
	if invoke.Action != "record_message" || invoke.Input["text"] != "call" {
		t.Fatalf("unexpected delivery %+v", invoke)
	}
	if err := target.WriteJSON(protocol.ResultFrame(invoke.CallID, "child-result")); err != nil {
		t.Fatal(err)
	}
	r := readTestFrame(t, source)
	if string(r.Result) != `"child-result"` || r.CallID != "up" {
		t.Fatalf("unexpected reply %+v", r)
	}
}
