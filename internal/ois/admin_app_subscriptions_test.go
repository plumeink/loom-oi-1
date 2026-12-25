package ois

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gorilla/websocket"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestAdminAppSubscriptions(t *testing.T) {
	t.Setenv("ADMIN_TEST_REDIS", "redis://"+miniredis.RunT(t).Addr())
	t.Setenv("ADMIN_TEST_DB", replicaDatabase(t))
	t.Setenv("ADMIN_FEED_KEY", "secret-consumer")
	realm := protocol.ID("test_")
	config := func(cfg *Config) {
		cfg.Core = &CoreConfig{Realm: realm, Endpoint: "ois", RedisURLEnv: "ADMIN_TEST_REDIS", DatabaseEnv: "ADMIN_TEST_DB"}
		cfg.InstanceGrants = []InstanceGrant{testGrant("linux-151", "wechat")}
		cfg.InstanceGrants[0].Access.CredentialEnv = "ADMIN_FEED_KEY"
		scope := AppConsumer{CredentialEnv: "OIS_TEST_CONSUMER", Instances: []string{testRef("linux-151", "wechat")}}
		for id, ch := range cfg.Channels {
			ch.AppConsumers = map[string]AppConsumer{"rules": scope, "oic": scope}
			cfg.Channels[id] = ch
		}
	}
	// Management requests may land on a different replica from the worker.
	f := testFixture(t, config)
	owner := testFixture(t, config)
	source := f.connectWithApps("linux-151", []protocol.AppInfo{{App: "wechat", Ready: true, Events: []protocol.EventInfo{{Name: "incoming"}}}})
	consumer := owner.connectWithApps("windows-local", []protocol.AppInfo{{App: "rules", Ready: true, WorkerIDs: []string{"a", "b"}}})
	ask := func(link *websocket.Conn, frame protocol.Frame) map[string]any {
		t.Helper()
		frame.CallID = protocol.ID("req_")
		if err := link.WriteJSON(frame); err != nil {
			t.Fatal(err)
		}
		reply := readTestFrame(t, link)
		var result map[string]any
		if reply.CallID != frame.CallID || reply.Error != nil || json.Unmarshal(reply.Result, &result) != nil {
			t.Fatalf("%s failed: %+v", frame.Type, reply)
		}
		return result
	}
	subscribe := func(worker string) string {
		return ask(consumer, protocol.Frame{Type: "subscribe", App: "rules", WorkerID: worker, ChildID: "listen", InstanceRef: testRef("linux-151", "wechat"), Event: "incoming"})["subscription_id"].(string)
	}
	const list = "/api/v1/app-subscriptions"
	const admin = "secret-admin"
	first, second := subscribe("a"), subscribe("b")
	path := list + "/" + first
	f.must("GET", list, "secret-consumer", nil, 401)
	f.must("DELETE", path, "secret-consumer", nil, 401)
	f.must("PUT", path, admin, map[string]any{}, 405)
	f.must("GET", list+"?limit=0", admin, nil, 400)
	f.must("GET", list+"?cursor=bad%21", admin, nil, 400)
	f.must("GET", "/api/v1/subscriptions/"+first, admin, nil, 404)
	page := f.must("GET", list+"?channel=windows-local&app=rules&limit=1", admin, nil, 200).data
	if len(page["items"].([]any)) != 1 || page["next_cursor"] != min(first, second) {
		t.Fatalf("bad page: %v", page)
	}
	page = f.must("GET", list+"?limit=1&cursor="+page["next_cursor"].(string), admin, nil, 200).data
	if rows := page["items"].([]any); len(rows) != 1 || rows[0].(map[string]any)["id"] != max(first, second) || page["next_cursor"] != nil {
		t.Fatalf("bad next page: %v", page)
	}
	if rows := f.must("GET", list+"?channel=linux-151", admin, nil, 200).data["items"].([]any); len(rows) != 0 {
		t.Fatalf("wrong channel: %v", rows)
	}
	view := f.must("GET", path, admin, nil, 200)
	row := view.data
	if row["id"] != first || row["channel"] != "windows-local" || row["app"] != "rules" || row["worker"] != "a" || row["instance_ref"] != testRef("linux-151", "wechat") || row["event"] != "incoming" || row["source"].(map[string]any)["event"] != "incoming" ||
		row["active"] != true || row["principal_matches"] != true || row["source_matches"] != true || row["worker_registered"] != true || row["principal_fingerprint"] == nil || row["last_delivery"] != nil {
		t.Fatalf("invalid view: %v", row)
	}
	if _, err := time.Parse(time.RFC3339Nano, row["created_at"].(string)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(view.raw, "secret-consumer") || strings.Contains(view.raw, secretDigest("secret-consumer")) || strings.Contains(view.raw, "OIS_TEST_CONSUMER") {
		t.Fatal("credential data in admin view")
	}
	local := ask(consumer, protocol.Frame{Type: "subscriptions", App: "oic"})["app_subscriptions"].([]any)
	if len(local) != 2 || local[0].(map[string]any)["principal_fingerprint"] != nil {
		t.Fatalf("OIC view: %v", local)
	}
	if remote := ask(source, protocol.Frame{Type: "subscriptions", App: "oic"})["app_subscriptions"].([]any); len(remote) != 0 {
		t.Fatalf("other channel leaked: %v", remote)
	}
	if mine := ask(consumer, protocol.Frame{Type: "subscriptions", App: "rules", WorkerID: "b"})["app_subscriptions"].([]any); len(mine) != 1 || mine[0].(map[string]any)["id"] != second {
		t.Fatalf("wrong worker in view: %v", mine)
	}
	f.must("DELETE", list+"/"+second+"?dry_run=true", admin, nil, 200)
	f.must("GET", list+"/"+second, admin, nil, 200)
	f.must("DELETE", list+"/"+second, admin, nil, 204)
	f.must("DELETE", list+"/"+second, admin, nil, 404)
	ask(source, protocol.Frame{Type: "publish", App: "wechat", Event: "incoming", EventID: "app-view-event", Payload: map[string]any{"text": "private-payload"}})
	evt := readTestFrame(t, consumer)
	if evt.Type != "event" || evt.SubscriptionID != first {
		t.Fatalf("wrong delivery: %+v", evt)
	}
	if err := consumer.WriteJSON(protocol.ResultFrame(evt.CallID, "private-result")); err != nil {
		t.Fatal(err)
	}
	awaitCondition(t, func() bool {
		reply := f.must("GET", path, admin, nil, 200)
		if strings.Contains(reply.raw, "private-") {
			t.Fatal("payload or result in trace")
		}
		last, _ := reply.data["last_delivery"].(map[string]any)
		return last["status"] == "succeeded" && last["position"] == float64(1)
	})
	t.Setenv("OIS_TEST_CONSUMER", "new-secret")
	if rows := ask(consumer, protocol.Frame{Type: "subscriptions", App: "oic"})["app_subscriptions"].([]any); len(rows) != 0 {
		t.Fatalf("service not granted to OIC: %v", rows)
	}
	ask(source, protocol.Frame{Type: "publish", App: "wechat", Event: "incoming", EventID: "app-view-rejection", Payload: map[string]any{"text": "private-payload"}})
	row = f.must("GET", path, admin, nil, 200).data
	last := row["last_delivery"].(map[string]any)
	if row["active"] != false || row["principal_matches"] != false || last["status"] != "rejected" || last["code"] != "FORBIDDEN" || last["position"] != float64(2) {
		t.Fatalf("missed latest rejection: %v", row)
	}
	t.Setenv("ADMIN_FEED_KEY", "new-secret")
	row = f.must("GET", path, admin, nil, 200).data
	if row["active"] != true || row["principal_matches"] != false {
		t.Fatalf("key rotation did not restore access: %v", row)
	}
	// Disconnected workers may reconnect. Operators can explicitly discard
	// such a subscription without having the worker's credentials.
	if err := consumer.Close(); err != nil {
		t.Fatal(err)
	}
	awaitCondition(t, func() bool {
		row := f.must("GET", path, admin, nil, 200).data
		return row["active"] == false && row["channel_online"] == false
	})
	f.must("DELETE", path, admin, nil, 204)
	f.must("GET", path, admin, nil, 404)
	if remaining := f.must("GET", list, admin, nil, 200).data["items"].([]any); len(remaining) != 0 {
		t.Fatalf("remaining subscriptions: %v", remaining)
	}
}

func TestAnonymousManagementDoesNotExposeAppSubscriptions(t *testing.T) {
	f := testFixture(t, func(cfg *Config) { cfg.Admin = AdminConfig{} })
	f.must("GET", "/api/v1/channels", "", nil, 200)
	f.must("GET", "/api/v1/app-subscriptions", "", nil, 401)
	f.must("DELETE", "/api/v1/app-subscriptions/sub_missing", "", nil, 401)
}

func TestAdminChannelIdentityReleasesRuntimeSubscriptions(t *testing.T) {
	const admin = "secret-admin"
	const path = "/api/v1/channels/device"
	const subs = "/api/v1/app-subscriptions/"
	for _, method := range []string{"PUT", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			ch := Channel{ExpectedHostID: "original", CredentialEnv: "OIS_TEST_LINUX"}
			f := testFixture(t, func(cfg *Config) { cfg.Channels["device"] = ch })
			f.s.mu.Lock()
			f.s.state.AppSubscriptions = map[string]appSubscription{
				"subscriber": {Channel: "device", Source: EventSource{Channel: "linux-151"}},
				"publisher":  {Channel: "windows-local", Source: EventSource{Channel: "device"}},
				"unrelated":  {Channel: "windows-local", Source: EventSource{Channel: "linux-151"}},
			}
			f.s.mu.Unlock()
			ch.CredentialEnv = "OIS_TEST_WINDOWS"
			f.must("PUT", path, admin, ch, 200)
			f.must("GET", subs+"subscriber", admin, nil, 200)
			f.must("GET", subs+"publisher", admin, nil, 200)
			if method == "DELETE" {
				f.must(method, path, admin, nil, 204)
			} else {
				ch.ExpectedHostID = "replacement"
				f.must(method, path, admin, ch, 200)
			}
			f.must("GET", subs+"subscriber", admin, nil, 404)
			f.must("GET", subs+"publisher", admin, nil, 404)
			f.must("GET", subs+"unrelated", admin, nil, 200)
		})
	}
}
