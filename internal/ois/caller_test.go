package ois

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/wyw-ai/loom-core/transport"
	"github.com/wyw-ai/loom-core/wire"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// The SDK provider chooses what a caller means. OIS only vouches for the
// peer that supplied the opaque claims, never a field in the arguments.
func TestNativeCallerForwarding(t *testing.T) {
	t.Run("allowed", func(t *testing.T) { checkNativeCaller(t, true) })
	t.Run("default", func(t *testing.T) { checkNativeCaller(t, false) })
}

func checkNativeCaller(t *testing.T, enabled bool) {
	url := "redis://" + miniredis.RunT(t).Addr()
	t.Setenv("TEST_CALLER_REDIS", url)
	t.Setenv("TEST_CALLER_DISCOVERY", url+"/0")
	t.Setenv("TEST_CALLER_KEY", "test-peer-secret")
	realm := protocol.ID("realm_")
	f := testFixture(t, func(cfg *Config) {
		cfg.Core = &CoreConfig{Realm: realm, Endpoint: "ois", RedisURLEnv: "TEST_CALLER_REDIS", Peers: map[string]CorePeer{
			"linux-151": {KeyEnv: "TEST_CALLER_KEY", ConsumerTokenEnv: "OIS_TEST_CONSUMER", RedisURLEnv: "TEST_CALLER_DISCOVERY", Channel: "linux-151", ForwardCaller: enabled},
		}}
	})
	f.s.mu.RLock()
	binding := f.s.nativeBindingLocked("secret-consumer")
	f.s.mu.RUnlock()
	if enabled && binding != nil {
		t.Fatal("assertion signing key disclosed through discovery")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := transport.Client(url)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	stream := transport.Stream{Client: client, Route: wire.Route{Realm: realm, From: "linux-151", To: "ois"}, Secret: []byte("test-peer-secret")}
	back := transport.Stream{Client: client, Route: stream.Route.Reverse(), Secret: stream.Secret}
	inbox := make(chan transport.Delivery, 8)
	defer cancel()
	go func() {
		err := back.Receive(ctx, "reader", time.Second, func(_ context.Context, d transport.Delivery) error { inbox <- d; return nil })
		if ctx.Err() == nil {
			inbox <- transport.Delivery{Invalid: err}
		}
	}()
	receive := func() wire.Envelope {
		t.Helper()
		select {
		case d := <-inbox:
			if d.Invalid != nil {
				t.Fatal(d.Invalid)
			}
			return d.Envelope
		case <-ctx.Done():
			t.Fatal("no SDK envelope")
			return wire.Envelope{}
		}
	}
	send := func(kind string, payload any) wire.Envelope {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().UTC().Add(5 * time.Second)
		cmd := wire.Envelope{V: 1, Realm: realm, From: "linux-151", To: "ois", Kind: "command", Type: kind, SchemaVersion: 1, MessageID: protocol.ID("m_"), RequestID: protocol.ID("r_"), CreatedAt: time.Now().UTC(), Deadline: &deadline, Payload: body}
		if err := stream.Send(ctx, cmd); err != nil {
			t.Fatal(err)
		}
		return receive()
	}
	if r := send("oi.register", map[string]any{"channel_id": "linux-151", "apps": fakeApps("bash")}); r.Status != "succeeded" {
		t.Fatalf("registration failed %s", r.Payload)
	}
	req := map[string]any{
		"instance_ref": testRef("linux-151", "bash"), "action": "exec_command", "arguments": map[string]any{"caller": "not-trusted"},
		"expected_source": Source{Channel: "linux-151", App: "bash", Action: "exec_command"},
		"caller":          map[string]string{"subject": "trusted-4"}}
	f.must(http.MethodPost, "/api/v1/exec", "secret-consumer", req, http.StatusBadRequest)
	down := send("oi.invoke", req)
	if !enabled {
		if down.Status != "rejected" {
			t.Fatalf("untrusted caller accepted %s", down.Payload)
		}
		return
	}
	var body struct {
		Caller    map[string]string `json:"caller"`
		Peer      string            `json:"caller_peer"`
		Principal string            `json:"principal"`
		Args      map[string]string `json:"arguments"`
	}
	if down.Kind != "command" || json.Unmarshal(down.Payload, &body) != nil || body.Caller["subject"] != "trusted-4" || body.Peer != "linux-151" || body.Principal != "consumer:"+testRef("linux-151", "bash")+":OIS_TEST_CONSUMER" || body.Args["caller"] != "not-trusted" {
		t.Fatalf("incorrect forwarded caller: %s", down.Payload)
	}
	if err := stream.Send(ctx, nativeReply(down, down.RequestID, outcome{result: json.RawMessage(`{"ok":true}`)})); err != nil {
		t.Fatal(err)
	}
	if r := receive(); r.Status != "succeeded" {
		t.Fatalf("caller did not receive result %s", r.Payload)
	}
	req["caller_peer"] = "other"
	if r := send("oi.invoke", req); r.Status != "rejected" {
		t.Fatalf("forged peer accepted %s", r.Payload)
	}
	delete(req, "caller_peer")
	req["caller"] = map[string]any{}
	if r := send("oi.invoke", req); r.Status != "rejected" {
		t.Fatalf("empty caller accepted %s", r.Payload)
	}
}
