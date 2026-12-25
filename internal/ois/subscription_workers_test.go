package ois

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/wyw-ai/loom-oi/internal/oic"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func workerSubscriptionFixture(t *testing.T) *fixture {
	t.Setenv("WORKER_TEST_REDIS", "redis://"+miniredis.RunT(t).Addr())
	return testFixture(t, func(cfg *Config) {
		// Bulk replay and real subprocess starts can span several seconds
		// on slow disks. Timeout behavior has its own short-deadline fixture.
		cfg.Server.RequestTimeoutMS = 15000
		cfg.Core = &CoreConfig{Realm: protocol.ID("test_"), Endpoint: "ois", RedisURLEnv: "WORKER_TEST_REDIS"}
		cfg.InstanceGrants = []InstanceGrant{testGrant("linux-151", "source")}
		grant := AppConsumer{CredentialEnv: "OIS_TEST_CONSUMER", Instances: []string{testRef("linux-151", "source")}}
		for id, ch := range cfg.Channels {
			ch.AppConsumers = map[string]AppConsumer{"rules": grant, "oic": grant}
			cfg.Channels[id] = ch
		}
	})
}

func itemPublisher() protocol.AppInfo {
	return protocol.AppInfo{App: "source", Ready: true, Events: []protocol.EventInfo{{Name: "item"}}}
}

func TestWorkerSubscriptionsFollowFullRegistration(t *testing.T) {
	f := workerSubscriptionFixture(t)
	const channel = "windows-local"
	apps := []protocol.AppInfo{{App: "rules", Ready: true, WorkerIDs: []string{"first", "second"}}}
	link := f.connectWithApps("linux-151", append(apps, itemPublisher()))
	subscribe := func(app, worker string, allowed bool) {
		t.Helper()
		id := protocol.ID("req_")
		if err := link.WriteJSON(protocol.Frame{Type: "subscribe", CallID: id, ChildID: id, App: app, WorkerID: worker, InstanceRef: testRef("linux-151", "source"), Event: "item"}); err != nil {
			t.Fatal(err)
		}
		reply := readTestFrame(t, link)
		if reply.CallID != id || (allowed && reply.Error != nil) || (!allowed && (reply.Error == nil || reply.Error.Code != "FORBIDDEN")) {
			t.Fatalf("subscribe %s: %+v", worker, reply)
		}
	}
	check := func(want ...string) {
		t.Helper()
		f.s.mu.RLock()
		defer f.s.mu.RUnlock()
		var got []string
		for _, sub := range f.s.state.AppSubscriptions {
			got = append(got, sub.Channel+"/"+sub.Worker)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("subscriptions: %v, want %v", got, want)
		}
	}
	subscribe("rules", "first", true)
	link = f.connectWithApps(channel, apps)
	subscribe("rules", "first", true)
	subscribe("rules", "second", true)
	subscribe("oic", "cli", true)
	apps[0].WorkerIDs = []string{"second"}
	updateApps(t, link, apps)
	check("linux-151/first", "windows-local/cli", "windows-local/second")
	subscribe("rules", "first", false) // Delayed request from the dead process.

	if err := link.Close(); err != nil {
		t.Fatal(err)
	}
	awaitCondition(t, func() bool {
		f.s.mu.RLock()
		defer f.s.mu.RUnlock()
		return f.s.live[channel] == nil
	})
	check("linux-151/first", "windows-local/cli", "windows-local/second")
	link = f.connectWithApps(channel, apps)
	check("linux-151/first", "windows-local/second") // New link, same process.

	apps[0].WorkerIDs = []string{}
	updateApps(t, link, apps)
	check("linux-151/first")
	subscribe("rules", "second", false)
	apps[0].WorkerIDs = []string{"third"}
	updateApps(t, link, apps)
	subscribe("rules", "third", true)
	check("linux-151/first", "windows-local/third")
	updateApps(t, link, nil) // App unloaded.
	check("linux-151/first")
}

// A real worker issues its subscription immediately after ready, then
// exits without unsubscribing. Its process ID must not consume quota.
func TestStartupSubscriberProcess(t *testing.T) {
	if os.Args[len(os.Args)-1] != "startup-subscriber" {
		return
	}
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	var start, reply protocol.Frame
	if in.Decode(&start) != nil || start.Type != "start" {
		os.Exit(2)
	}
	out.Encode(protocol.Frame{Type: "ready", Protocol: 1, Handlers: []string{"probe"}})
	out.Encode(protocol.Frame{Type: "subscribe", CallID: "listen", InstanceRef: testRef("linux-151", "source"), Event: "item"})
	if in.Decode(&reply) != nil || reply.Type != "result" || reply.CallID != "listen" || os.WriteFile("receipt", reply.Result, 0600) != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

func TestStartupSubscriptionReclaimedAfterWorkerExit(t *testing.T) {
	f := workerSubscriptionFixture(t)
	source := f.connectWithApps("linux-151", []protocol.AppInfo{itemPublisher()})
	dir := t.TempDir()
	write := func(name string, data any) string {
		t.Helper()
		path := filepath.Join(dir, name)
		body, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	type obj = map[string]any
	manifest := write("app.yaml", obj{"version": 2, "app": obj{"code": "rules"},
		"runtime": obj{"command": []string{exe, "-test.run=^TestStartupSubscriberProcess$", "--", "startup-subscriber"}},
		"actions": obj{"probe": obj{"description": "Probe", "input_schema": obj{"type": "object"}}}})
	h, err := oic.New(write("oic.yaml", obj{"version": 1, "host": obj{"id": "windows-local"}, "channel": obj{"id": "windows-local"},
		"ois": obj{"url": f.http.URL, "credential_env": "OIS_TEST_WINDOWS"}}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close(context.Background()) })
	var prev string
	for attempt := range 3 {
		if _, err := h.Load(manifest); err != nil {
			t.Fatal(err)
		}
		if attempt == 0 {
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- h.Run(ctx) }()
			t.Cleanup(func() { cancel(); <-done })
		}
		// Wait for the real subprocess, including -race exit handling and
		// propagation of the updated worker snapshot, within the fixture budget.
		awaitConditionWithin(t, time.Duration(f.s.cfg.Server.RequestTimeoutMS)*time.Millisecond, func() bool {
			data, _ := os.ReadFile(filepath.Join(dir, "receipt"))
			var receipt struct {
				ID string `json:"subscription_id"`
			}
			if json.Unmarshal(data, &receipt) != nil || receipt.ID == "" || receipt.ID == prev {
				return false
			}
			f.s.mu.RLock()
			defer f.s.mu.RUnlock()
			for _, app := range f.s.snapshots["windows-local"].Apps {
				if app.App == "rules" && !app.Ready && app.WorkerIDs != nil && len(app.WorkerIDs) == 0 && len(f.s.state.AppSubscriptions) == 0 {
					prev = receipt.ID
					return true
				}
			}
			return false
		})
		if err := h.Unload("rules"); err != nil {
			t.Fatal(err)
		}
	}
	if err := source.WriteJSON(protocol.Frame{Type: "publish", App: "source", CallID: "publish", EventID: "after-exit", Event: "item"}); err != nil {
		t.Fatal(err)
	}
	if result := readTestFrame(t, source); result.Error != nil || result.CallID != "publish" {
		t.Fatalf("publish: %+v", result)
	}
	store := f.s.native.store
	var deliveries int
	if err := store.DB.QueryRow("SELECT COUNT(*) FROM loom_ois_deliveries WHERE ns=$1", store.Namespace).Scan(&deliveries); err != nil || deliveries != 0 {
		t.Fatalf("deliveries after process exit = %d, err %v", deliveries, err)
	}
}
