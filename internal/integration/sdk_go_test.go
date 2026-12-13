package integration

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/wyw-ai/loom-oi/sdk/oic"
)

// Every host interaction in this test uses the public SDK, in-process, with
// a real OIS and no worker, CLI, OIC daemon or host installation.
func TestEmbeddedGoOIC(t *testing.T) {
	t.Setenv("GO_PEER", "embedded-host-token")
	t.Setenv("GO_CONSUMER", "embedded-consumer-token")
	t.Setenv("GO_REDIS", "redis://"+miniredis.RunT(t).Addr())
	d, ca := testOIS(t, `core: {realm: embedded, endpoint: ois, redis_url_env: GO_REDIS}
channels:
 host:
  expected_host_id: embedded
  credential_env: GO_PEER
  app_consumers:
   bridge: {credential_env: GO_CONSUMER, services: [echo]}
services:
 echo:
  access: {credential_env: GO_CONSUMER}
  actions: [{name: echo, source: {channel: host, app: bridge, action: echo}}]
  events: [{name: changed, source: {channel: host, app: bridge, event: changed}}]
`)
	res, err := d.server.Client().Get(d.server.URL + "/.well-known/loom-oi")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var info struct {
		Instance string `json:"instance_id"`
	}
	if err := json.NewDecoder(res.Body).Decode(&info); err != nil || info.Instance == "" {
		t.Fatalf("discovery: %v, %+v", err, info)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg := oic.Config{URL: d.server.URL, CAFile: ca, HostID: "embedded", ChannelID: "host", InstanceID: info.Instance, Credential: func(context.Context) (string, error) { return "embedded-host-token", nil }}
	s, err := oic.Dial(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	finished := make(chan error, 1)
	events := make(chan oic.Frame, 2)
	var calls atomic.Int32
	go func() {
		finished <- s.Serve(ctx, oic.Handlers{
			Invoke: func(_ context.Context, f oic.Frame) oic.Frame {
				calls.Add(1)
				if f.Context.VMCPID != "echo" || f.Context.AccessIdentity == "" || f.Context.ActionRevision != "v1" || f.Action != "echo" {
					return oic.Failure("DENIED", "unexpected caller or operation")
				}
				return oic.Result(f.Input)
			},
			Event: func(_ context.Context, f oic.Frame) oic.Frame {
				events <- f
				return oic.Result(map[string]any{"accepted": true})
			},
		})
	}()
	register := func(apps []oic.AppInfo) {
		t.Helper()
		ack := make(chan struct{}, 1)
		if err := s.Register(oic.HostInfo{ID: "embedded", Name: "Embedded host", OS: "windows"}, apps, func(oic.Frame) { ack <- struct{}{} }); err != nil {
			t.Fatal(err)
		}
		select {
		case <-ack:
		case err := <-finished:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	schema := map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "string"}}}
	register([]oic.AppInfo{{App: "bridge", Ready: true, Actions: []oic.ActionInfo{{Name: "echo", Ready: true, Revision: "v1", InputSchema: schema}}, Events: []oic.EventInfo{{Name: "changed", Schema: schema}}}})
	src := oic.Source{Channel: "host", App: "bridge", Action: "echo"}
	payload := map[string]any{"value": "accepted"}
	reply, err := s.Call(ctx, "bridge", "call1", "echo", "echo", src, "", payload)
	if err != nil || string(reply.Result) != `{"value":"accepted"}` {
		t.Fatalf("call: %s %v", reply.Result, err)
	}
	drift := src
	drift.Channel = "other"
	if _, err = s.Call(ctx, "bridge", "call2", "echo", "echo", drift, "", payload); err == nil {
		t.Fatal("accepted source drift")
	}
	if _, err = s.Call(ctx, "bridge", "call3", "other", "echo", src, "", payload); err == nil {
		t.Fatal("accepted ungranted service")
	}
	sub, err := s.Subscribe(ctx, "bridge", "embedded-worker", "sub1", "echo", "changed", "")
	if err != nil {
		t.Fatal(err)
	}
	var subscription struct {
		ID     string `json:"subscription_id"`
		Cursor string `json:"cursor"`
	}
	if json.Unmarshal(sub.Result, &subscription) != nil || subscription.ID == "" || subscription.Cursor == "" {
		t.Fatalf("subscription: %s", sub.Result)
	}
	if _, err = s.Publish(ctx, "bridge", "changed", "event1", payload); err != nil {
		t.Fatal(err)
	}
	select {
	case f := <-events:
		if f.SubscriptionID != subscription.ID || f.Event != "changed" || f.WorkerID != "embedded-worker" || f.Payload["value"] != "accepted" || f.PreviousCursor != subscription.Cursor || f.Cursor == "" {
			t.Fatalf("event: %+v", f)
		}
		subscription.Cursor = f.Cursor
	case err := <-finished:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err = s.Unsubscribe(ctx, "bridge", "embedded-worker", subscription.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Publish(ctx, "bridge", "changed", "event2", map[string]any{"value": "missed"}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Subscribe(ctx, "bridge", "replacement", "sub2", "echo", "changed", subscription.Cursor); err != nil {
		t.Fatal(err)
	}
	select {
	case f := <-events:
		if f.PreviousCursor != subscription.Cursor || f.Cursor == "" || f.Payload["value"] != "missed" || f.WorkerID != "replacement" {
			t.Fatalf("replay: %+v", f)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	register(nil)
	if _, err = s.Call(ctx, "bridge", "call4", "echo", "echo", src, "", payload); err == nil {
		t.Fatal("accepted an inactive app")
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d invocations, wanted 1", n)
	}
	s.Close()
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
