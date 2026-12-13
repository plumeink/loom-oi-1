package ois

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gorilla/websocket"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func writeWorkerFrame(t *testing.T, conn *websocket.Conn, frame protocol.Frame) {
	t.Helper()
	if err := conn.WriteJSON(frame); err != nil {
		t.Fatal(err)
	}
}

func subscribeItem(worker, cursor string) protocol.Frame {
	return protocol.Frame{Type: "subscribe", CallID: "listen", ChildID: "listen", App: "rules", WorkerID: worker, Service: "feed", Event: "item", Cursor: cursor}
}

func publishItem(t *testing.T, conn *websocket.Conn, id string) {
	t.Helper()
	writeWorkerFrame(t, conn, protocol.Frame{Type: "publish", CallID: id, App: "source", Event: "item", EventID: id, Payload: map[string]any{"text": id}})
	if r := readTestFrame(t, conn); r.Error != nil || r.CallID != id {
		t.Fatalf("publish %s: %+v", id, r)
	}
}

func workerStatus(t *testing.T, f *fixture, event, want string) {
	t.Helper()
	var last map[string]any
	end := time.Now().Add(4 * time.Second)
	for time.Now().Before(end) {
		last = f.must("GET", "/api/v1/events/"+event, "secret-admin", nil, 200).data
		if last["status"] == want {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("%s: wanted %s, got %v", event, want, last)
}

func TestUnconfirmedWorkerDeliveryMovesToNewOwnerAfterRotation(t *testing.T) {
	t.Setenv("DELIVERY_REDIS", "redis://"+miniredis.RunT(t).Addr())
	t.Setenv("DELIVERY_DB", replicaDatabase(t))
	realm := protocol.ID("delivery_")
	setup := func(c *Config) {
		c.Core = &CoreConfig{Realm: realm, Endpoint: "ois", RedisURLEnv: "DELIVERY_REDIS", DatabaseEnv: "DELIVERY_DB"}
		c.Services = map[string]Service{"feed": {Events: []ServiceEvent{{Name: "item", Source: EventSource{"linux-151", "source", "item"}}}, Access: Access{CredentialEnv: "OIS_TEST_CONSUMER"}}}
		ch := c.Channels["windows-local"]
		ch.AppConsumers = map[string]AppConsumer{"rules": {CredentialEnv: "OIS_TEST_CONSUMER", Services: []string{"feed"}}}
		c.Channels["windows-local"] = ch
	}
	a, b := testFixture(t, setup), testFixture(t, setup)
	source := a.connectWithApps("linux-151", []protocol.AppInfo{{App: "source", Ready: true, Events: []protocol.EventInfo{{Name: "item"}}}})
	apps := []protocol.AppInfo{{App: "rules", Ready: true, WorkerIDs: []string{"first"}}}
	first := a.connectWithApps("windows-local", apps)
	writeWorkerFrame(t, first, subscribeItem("first", ""))
	var sub struct {
		ID     string `json:"subscription_id"`
		Cursor string `json:"cursor"`
	}
	if r := readTestFrame(t, first); r.Error != nil || json.Unmarshal(r.Result, &sub) != nil || sub.Cursor == "" {
		t.Fatalf("registration: %+v", r)
	}
	publishItem(t, source, "dropped")
	original := readTestFrame(t, first)
	if original.Type != "event" || original.PreviousCursor != sub.Cursor || original.SubscriptionID != sub.ID || original.EventID == "" {
		t.Fatalf("first delivery: %+v", original)
	}
	// Message reached the worker. Lose the ACK, rotate the grant and
	// reconnect the same process on another server, without resubscribing.
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	awaitCondition(t, func() bool { a.s.mu.RLock(); defer a.s.mu.RUnlock(); return a.s.live["windows-local"] == nil })
	t.Setenv("OIS_TEST_CONSUMER", "rotated")
	second := b.connectWithApps("windows-local", apps)
	retry := readTestFrame(t, second)
	if retry.EventID != original.EventID || retry.CallID == original.CallID || retry.Cursor != original.Cursor || retry.SubscriptionID != sub.ID {
		t.Fatalf("redelivery: %+v", retry)
	}
	writeWorkerFrame(t, second, protocol.ResultFrame(retry.CallID, "ok"))
	workerStatus(t, a, "dropped", "succeeded")
	publishItem(t, source, "rejected")
	rejected := readTestFrame(t, second)
	if rejected.PreviousCursor != retry.Cursor || rejected.Payload["text"] != "rejected" {
		t.Fatalf("post-rotation delivery: %+v", rejected)
	}
	writeWorkerFrame(t, second, protocol.Frame{Type: "error", CallID: rejected.CallID, Error: protocol.Err("INVALID_ARGUMENT", "rejected by worker")})
	workerStatus(t, a, "rejected", "rejected")
	publishItem(t, source, "slow")
	slow := readTestFrame(t, second)
	later := readTestFrame(t, second)
	if slow.Payload["text"] != "slow" || later.EventID != slow.EventID || later.CallID == slow.CallID {
		t.Fatalf("bad second attempt for slow worker: %+v / %+v", slow, later)
	}
	writeWorkerFrame(t, second, protocol.ResultFrame(slow.CallID, "durably saved"))
	workerStatus(t, a, "slow", "succeeded")
	publishItem(t, source, "no-ack")
	noAck := readTestFrame(t, second)
	duplicate := readTestFrame(t, second)
	if noAck.Payload["text"] != "no-ack" || noAck.EventID != duplicate.EventID || duplicate.CallID == noAck.CallID {
		t.Fatalf("missing ACK not retried: %+v / %+v", noAck, duplicate)
	}
	workerStatus(t, a, "no-ack", "delivered_unconfirmed")
}

func TestReplayMultiplePagesAndLiveBoundary(t *testing.T) {
	f := workerSubscriptionFixture(t)
	source := f.connectWithApps("linux-151", []protocol.AppInfo{{App: "source", Ready: true, Events: []protocol.EventInfo{{Name: "item"}}}})
	apps := []protocol.AppInfo{{App: "rules", Ready: true, WorkerIDs: []string{"first"}}}
	link := f.connectWithApps("windows-local", apps)
	publishItem(t, source, "before")
	writeWorkerFrame(t, link, subscribeItem("first", ""))
	var sub struct {
		Cursor string `json:"cursor"`
	}
	if r := readTestFrame(t, link); r.Error != nil || json.Unmarshal(r.Result, &sub) != nil || sub.Cursor == "" {
		t.Fatalf("registration: %+v", r)
	}
	updateApps(t, link, nil)
	for i := range 34 {
		publishItem(t, source, strconv.Itoa(i))
	}
	t.Setenv("OIS_TEST_CONSUMER", "rotated")
	apps[0].WorkerIDs = []string{"replacement"}
	updateApps(t, link, apps)
	writeWorkerFrame(t, link, subscribeItem("replacement", sub.Cursor))
	previous := map[string]protocol.Frame{}
	active := false
	for len(previous) < 35 || !active {
		r := readTestFrame(t, link)
		if r.Type == "request_result" && r.Error == nil && !active {
			active = true
			publishItem(t, source, "34")
			continue
		}
		if r.Type != "event" || r.WorkerID != "replacement" || r.Cursor == "" || r.EventID == "" {
			t.Fatalf("bad replay: %+v", r)
		}
		if prior, ok := previous[r.PreviousCursor]; ok && (prior.EventID != r.EventID || prior.Cursor != r.Cursor) {
			t.Fatalf("conflicting cursor chain: %+v / %+v", prior, r)
		}
		previous[r.PreviousCursor] = r
		writeWorkerFrame(t, link, protocol.ResultFrame(r.CallID, "ok"))
	}
	for i := range 35 {
		r := previous[sub.Cursor]
		if r.Payload["text"] != strconv.Itoa(i) {
			t.Fatalf("missing link at %d: %+v", i, r)
		}
		sub.Cursor = r.Cursor
	}
	store := f.s.native.store
	var jobs int
	if err := store.DB.QueryRow("SELECT COUNT(*) FROM loom_ois_deliveries WHERE ns=$1", store.Namespace).Scan(&jobs); err != nil || jobs != 35 {
		t.Fatalf("expected one durable delivery per publication since cursor, got %d (err=%v)", jobs, err)
	}
}

func TestSubscriptionCursorAndQuotaIsolation(t *testing.T) {
	f := workerSubscriptionFixture(t)
	apps := []protocol.AppInfo{{App: "rules", Ready: true, WorkerIDs: []string{"worker"}}}
	left := f.connectWithApps("linux-151", apps)
	right := f.connectWithApps("windows-local", apps)
	f.s.mu.Lock()
	next := cloneState(f.s.state)
	for i := range 1024 {
		next.AppSubscriptions["sub_"+strconv.Itoa(i)] = appSubscription{Channel: "linux-151", App: "rules", Worker: "worker"}
	}
	err := f.s.saveLocked(next)
	f.s.state = next
	f.s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	writeWorkerFrame(t, left, subscribeItem("worker", ""))
	if r := readTestFrame(t, left); r.Error == nil || r.Error.Code != "CAPACITY_EXCEEDED" {
		t.Fatalf("missing quota: %+v", r)
	}
	writeWorkerFrame(t, right, subscribeItem("worker", ""))
	first := readTestFrame(t, right)
	var sub struct {
		Cursor string `json:"cursor"`
	}
	if first.Error != nil || json.Unmarshal(first.Result, &sub) != nil || sub.Cursor == "" {
		t.Fatalf("another channel used the quota: %+v", first)
	}
	writeWorkerFrame(t, right, subscribeItem("worker", ""))
	if r := readTestFrame(t, right); string(r.Result) != string(first.Result) {
		t.Fatal("lost initial cursor on registration retry")
	}
	for link, cursor := range map[*websocket.Conn]string{left: sub.Cursor, right: "invalid"} {
		writeWorkerFrame(t, link, subscribeItem("worker", cursor))
		if r := readTestFrame(t, link); r.Error == nil || r.Error.Code != "INVALID_CURSOR" {
			t.Fatalf("accepted foreign/forged cursor: %+v", r)
		}
	}
}
