package ois

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-core/wire"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func startDrain(t *testing.T, s *Server, ctx context.Context) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- s.Shutdown(ctx) }()
	awaitCondition(t, func() bool {
		s.mu.RLock()
		defer s.mu.RUnlock()
		return s.draining
	})
	return done
}

func TestDrainHTTPKeepsAcceptedCallAndRefusesNewWork(t *testing.T) {
	f := testFixture(t, nil)
	c := f.connect("linux-151")
	response := f.asyncExec("linux_exec_command", map[string]any{"cmd": "slow"})
	frame := readTestFrame(t, c)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := startDrain(t, f.s, ctx)
	if r := awaitReply(t, f.asyncExec("linux_exec_command", map[string]any{"cmd": "new"})); r.status != 503 {
		t.Fatalf("new command accepted during drain: %+v", r)
	}
	if err := c.WriteJSON(protocol.ResultFrame(frame.CallID, map[string]any{"output": "waited"})); err != nil {
		t.Fatal(err)
	}
	if r := awaitReply(t, response); r.status != 200 || r.data["call_id"] != frame.CallID {
		t.Fatalf("original response lost: %+v", r)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestDrainPersistsNativeOutcomeEvenOnDeadline(t *testing.T) {
	for _, expected := range []string{"succeeded", "unknown"} {
		t.Run(expected, func(t *testing.T) {
			t.Setenv("TEST_OIS_REDIS", "redis://"+miniredis.RunT(t).Addr())
			t.Setenv("TEST_OIS_KEY", "test-key-not-a-credential")
			f := testFixture(t, func(cfg *Config) {
				cfg.Core = &CoreConfig{Realm: "drain", Endpoint: "ois", RedisURLEnv: "TEST_OIS_REDIS",
					Peers: map[string]CorePeer{"sender": {KeyEnv: "TEST_OIS_KEY", ConsumerTokenEnv: "OIS_TEST_CONSUMER"}}}
			})
			c := f.connect("windows-local")
			deadline := time.Now().UTC().Add(10 * time.Second)
			cmd := wire.Envelope{V: 1, Realm: "drain", From: "sender", To: "ois", Kind: "command", Type: "oi.invoke", SchemaVersion: 1,
				MessageID: "first", RequestID: "read", CreatedAt: time.Now().UTC(), Deadline: &deadline, RoutingKey: "channel:windows-local",
				Payload: json.RawMessage(`{"instance_ref":"` + testRef("windows-local", "powershell") + `","action":"exec_command","arguments":{"cmd":"slow"},"expected_source":{"channel":"windows-local","app":"powershell","action":"exec_command"}}`)}
			principal := secretDigest("secret-consumer")
			accept := func(command wire.Envelope) {
				t.Helper()
				raw, err := json.Marshal(command)
				if err != nil {
					t.Fatal(err)
				}
				if err := f.s.native.store.Accept(t.Context(), command, raw, principal); err != nil {
					t.Fatal(err)
				}
			}
			accept(cmd)
			frame := readTestFrame(t, c)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			done := startDrain(t, f.s, ctx)
			next := cmd
			next.MessageID, next.RequestID = "next", "next"
			accept(next)
			if expected == "unknown" {
				cancel()
			} else if err := c.WriteJSON(protocol.ResultFrame(frame.CallID, map[string]any{"output": "waited"})); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			// Re-open the actual journal after shutdown. The old owner must
			// not claim the next request or repeat the original invocation.
			store, err := storage.Open(t.Context(), f.s.cfg.Server.DataFile+".core.db", "drain/ois")
			if err != nil {
				t.Fatal(err)
			}
			defer store.DB.Close()
			result, err := store.LocalResponse(t.Context(), storage.RequestKey(cmd, principal))
			if err != nil || result.Status != expected || result.RequestID != cmd.RequestID {
				t.Fatalf("expected %s for original call, got %+v (%v)", expected, result, err)
			}
			stage, _, err := store.CheckRequest(t.Context(), storage.RequestKey(next, principal), false)
			if err != nil || stage != "pending" {
				t.Fatalf("next call %s (%v)", stage, err)
			}
		})
	}
}
