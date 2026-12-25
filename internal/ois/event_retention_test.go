package ois

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestEventRetentionAndReplayFloor(t *testing.T) {
	t.Setenv("RETENTION_TEST_REDIS", "redis://"+miniredis.RunT(t).Addr())
	t.Setenv("RETENTION_TEST_DB", replicaDatabase(t))
	src := EventSource{"linux-151", "source", "item"}
	f := testFixture(t, func(c *Config) {
		c.Core = &CoreConfig{Realm: protocol.ID("test_"), Endpoint: "ois", RedisURLEnv: "RETENTION_TEST_REDIS", DatabaseEnv: "RETENTION_TEST_DB"}
		c.Server.EventHistoryLimit = 2
		c.InstanceGrants = []InstanceGrant{testGrant("linux-151", "source")}
		ch := c.Channels["windows-local"]
		ch.AppConsumers = map[string]AppConsumer{"rules": {CredentialEnv: "OIS_TEST_CONSUMER", Instances: []string{testRef("linux-151", "source")}}}
		c.Channels["windows-local"] = ch
	})
	source := f.connectWithApps(src.Channel, []protocol.AppInfo{{App: src.App, Ready: true, Events: []protocol.EventInfo{{Name: src.Event}}}})
	link := f.connectWithApps("windows-local", []protocol.AppInfo{{App: "rules", Ready: true, WorkerIDs: []string{"reader"}}})
	writeWorkerFrame(t, link, subscribeItem("reader", ""))
	var start struct{ Cursor string }
	if r := readTestFrame(t, link); r.Error != nil || json.Unmarshal(r.Result, &start) != nil || start.Cursor == "" {
		t.Fatalf("subscribe: %+v", r)
	}
	var boundary string
	for _, id := range []string{"one", "two", "three"} {
		publishItem(t, source, id)
		r := readTestFrame(t, link)
		if r.Type != "event" || r.Payload["text"] != id {
			t.Fatalf("wanted %s: %+v", id, r)
		}
		if id == "one" {
			boundary = r.Cursor
		}
		writeWorkerFrame(t, link, protocol.ResultFrame(r.CallID, "ok"))
		workerStatus(t, f, id, "succeeded")
	}
	ctx := context.Background()
	if n, err := f.s.trimEventHistory(ctx, 2); err != nil || n != 1 {
		t.Fatalf("trimmed %d: %v", n, err)
	}
	if n, err := f.s.trimEventHistory(ctx, 2); err != nil || n != 0 {
		t.Fatalf("second trim %d: %v", n, err)
	}
	store := f.s.native.store
	for _, table := range []string{"loom_ois_events", "loom_ois_deliveries", "loom_ois_event_names"} {
		var n int
		if err := store.DB.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE ns=$1", store.Namespace).Scan(&n); err != nil || n != 2 {
			t.Fatalf("%s: retained %d: %v", table, n, err)
		}
	}
	publishItem(t, source, "one") // trimming projections must not clear Core dedup.
	status := f.must("GET", "/api/v1/event-retention", "secret-admin", nil, 200).data
	if status["removed_through"] != float64(1) || status["retained"] != float64(2) || status["limit"] != float64(2) {
		t.Fatalf("retention: %v", status)
	}
	f.must("GET", "/api/v1/events/one", "secret-admin", nil, 404)
	f.s.mu.RLock()
	origin := f.s.originLocked(src)
	f.s.mu.RUnlock()
	binding := storage.Digest("events", origin, testRef("linux-151", "source"), "item", "secret-consumer")
	expired := f.s.eventCursor(binding, 0)
	r := f.request("GET", "/api/v1/consumer/events?instance_ref="+testRef("linux-151", "source")+"&event=item", "secret-consumer", nil, map[string]string{"Last-Event-ID": expired})
	if r.status != 410 || r.errorCode() != "CURSOR_EXPIRED" {
		t.Fatalf("SSE accepted stale position: %v", r)
	}
	sub := subscribeItem("reader", start.Cursor)
	sub.ChildID = "fresh-registration"
	writeWorkerFrame(t, link, sub)
	if r := readTestFrame(t, link); r.Error == nil || r.Error.Code != "CURSOR_EXPIRED" {
		t.Fatalf("worker accepted stale position: %+v", r)
	}
	sub.Cursor = boundary
	writeWorkerFrame(t, link, sub)
	for i := 0; i < 3; i++ {
		r := readTestFrame(t, link)
		if r.Error != nil {
			t.Fatalf("boundary rejected: %+v", r)
		}
		if r.Type == "event" {
			writeWorkerFrame(t, link, protocol.ResultFrame(r.CallID, "ok"))
		}
	}
}

func TestRetentionPinsUnstagedReplayAndPreservesQuietSource(t *testing.T) {
	f := workerSubscriptionFixture(t)
	s := f.s
	ctx := context.Background()
	store := s.native.store
	quiet := EventSource{"linux-151", "source", "quiet"}
	s.mu.RLock()
	origin := s.originLocked(quiet)
	s.mu.RUnlock()
	for _, q := range []string{
		"INSERT INTO loom_ois_event_head(ns,seq) VALUES($1,3)",
		"INSERT INTO loom_ois_events(ns,seq,source,event_id,payload) VALUES($1,1,'" + origin + "','x','{}'),($1,2,'a','y','{}'),($1,3,'a','z','{}')",
	} {
		if _, err := store.DB.Exec(q, store.Namespace); err != nil {
			t.Fatal(err)
		}
	}
	// Model a pending replay while its worker is offline.
	s.native.cancel()
	s.native.wg.Wait()
	if _, err := store.DB.Exec("INSERT INTO loom_ois_replay(ns,subscription,after_seq,through_seq) VALUES($1,'pin',1,3)", store.Namespace); err != nil {
		t.Fatal(err)
	}
	if n, err := s.trimEventHistory(ctx, 1); err != nil || n != 1 {
		t.Fatalf("pin: %d: %v", n, err)
	}
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	s.mu.RLock()
	head, err := s.sourceHead(ctx, tx, quiet)
	s.mu.RUnlock()
	if err != nil || head != 1 {
		t.Fatalf("quiet source head reset: %d, %v", head, err)
	}
}
