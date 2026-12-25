package ois

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/wyw-ai/loom-core/transport"
	"github.com/wyw-ai/loom-core/wire"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func replicaDatabase(t *testing.T) string {
	t.Helper()
	address := os.Getenv("LOOM_TEST_POSTGRES_URL")
	if address == "" {
		path := filepath.ToSlash(filepath.Join(t.TempDir(), "shared.db"))
		if runtime.GOOS == "windows" {
			path = "/" + path
		}
		u := &url.URL{Scheme: "file", Path: path}
		query := u.Query()
		query.Add("_pragma", "busy_timeout=10000")
		query.Add("_pragma", "journal_mode=WAL")
		u.RawQuery = query.Encode()
		return u.String()
	}
	db, err := sql.Open("pgx", address)
	if err != nil {
		t.Fatal(err)
	}
	schema := protocol.ID("ois_test_")
	if _, err = db.Exec("CREATE SCHEMA " + schema); err != nil {
		db.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
		db.Close()
	})
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

func TestReplicaDatabaseSQLitePragmas(t *testing.T) {
	t.Setenv("LOOM_TEST_POSTGRES_URL", "")
	db, err := sql.Open("sqlite", replicaDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var mode string
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Fatalf("journal mode = %q", mode)
	}
	var timeout int
	if err := db.QueryRow("PRAGMA busy_timeout").Scan(&timeout); err != nil {
		t.Fatal(err)
	}
	if timeout != 10000 {
		t.Fatalf("busy timeout = %d", timeout)
	}
}

func TestReplicaReconnect(t *testing.T) {
	address := os.Getenv("LOOM_TEST_REDIS_URL")
	if address == "" {
		address = "redis://" + miniredis.RunT(t).Addr()
	}
	t.Setenv("REPLICA_REDIS", address)
	t.Setenv("REPLICA_DB", replicaDatabase(t))
	t.Setenv("REPLICA_KEY", "replica-test-key")
	realm := protocol.ID("replica_")
	cfg := func(c *Config) {
		c.Core = &CoreConfig{Realm: realm, Endpoint: "ois", RedisURLEnv: "REPLICA_REDIS", DatabaseEnv: "REPLICA_DB", Peers: map[string]CorePeer{"agent": {KeyEnv: "REPLICA_KEY", ConsumerTokenEnv: "OIS_TEST_CONSUMER"}}}
		c.InstanceGrants = append(c.InstanceGrants, testGrant("windows-local", "filesystem"))
	}
	b := testFixture(t, cfg)
	c := testFixture(t, cfg)
	if b.s.state.InstanceID != c.s.state.InstanceID || b.s.native.instance == c.s.native.instance {
		t.Fatal("replicas do not share the right identities")
	}
	apps := []protocol.AppInfo{{App: "filesystem", Ready: true, Actions: []protocol.ActionInfo{{Name: "read_file", Ready: true, InputSchema: map[string]any{"type": "object"}}}}}
	conn := b.connectWithApps("windows-local", apps)
	b.s.mu.RLock()
	owner := b.s.live["windows-local"].ownership
	b.s.mu.RUnlock()
	client, err := transport.Client(address)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sender := transport.Stream{Client: client, Secret: []byte("replica-test-key"), Route: wire.Route{Realm: realm, From: "agent", To: "ois"}}
	receiver := sender
	receiver.Route = sender.Route.Reverse()
	replies := make(chan wire.Envelope, 4)
	go func() {
		_ = receiver.Receive(ctx, "agent-1", time.Second, func(ctx context.Context, d transport.Delivery) error { replies <- d.Envelope; return nil })
	}()
	issue := func(n int) {
		t.Helper()
		id := fmt.Sprintf("read-%d", n)
		deadline := time.Now().UTC().Add(5 * time.Second)
		e := wire.Envelope{V: 1, SchemaVersion: 1, Realm: realm, From: "agent", To: "ois", RequestID: id, Kind: "command", Type: "oi.invoke", MessageID: "message-" + id, CreatedAt: time.Now().UTC(), RoutingKey: "channel:windows-local", Deadline: &deadline, Payload: json.RawMessage(`{"instance_ref":"` + testRef("windows-local", "filesystem") + `","action":"read_file","expected_source":{"channel":"windows-local","app":"filesystem","action":"read_file"},"arguments":{"path":"README.md"}}`)}
		if err := sender.Send(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	receive := func(n int) {
		t.Helper()
		req := readTestFrame(t, conn)
		if req.App != "filesystem" || req.Action != "read_file" || req.Input["path"] != "README.md" {
			t.Fatalf("wrong target: %+v", req)
		}
		if err := conn.WriteJSON(protocol.ResultFrame(req.CallID, map[string]any{"text": "data"})); err != nil {
			t.Fatal(err)
		}
		select {
		case r := <-replies:
			if r.RequestID != fmt.Sprintf("read-%d", n) || r.Status != "succeeded" {
				t.Fatalf("incorrect reply %s %s", r.Status, r.Payload)
			}
		case <-ctx.Done():
			t.Fatal("missing receipt")
		}
	}
	issue(1)
	receive(1)
	r := c.must("GET", "/api/v1/channels/windows-local", "secret-admin", nil, 200)
	if r.data["online"] != true {
		t.Fatal("remote catalog did not see B")
	}
	conn.Close()
	for b.s.native.store.Current(ctx, owner) {
		if ctx.Err() != nil {
			t.Fatal("old ownership not released")
		}
		time.Sleep(10 * time.Millisecond)
	}
	issue(2) // accepted while offline; a different owner must claim it
	conn = c.connectWithApps("windows-local", apps)
	receive(2)
	c.s.mu.RLock()
	next := c.s.live["windows-local"].ownership
	c.s.mu.RUnlock()
	if next.Generation <= owner.Generation || next.Instance == owner.Instance || b.s.native.store.Renew(ctx, owner, time.Second) == nil {
		t.Fatal("old generation still active")
	}
	issue(3)
	receive(3)

	// Start, approve and exchange on different replicas. The raw consumer
	// credential must not be copied into the relay job or SQL catalog.
	pair := b.must("POST", "/api/v1/consumer/pairings", "", nil, 201).data
	c.must("POST", pair["verification_path"].(string)+"/approve", "secret-admin", map[string]any{"user_code": pair["user_code"], "instances": []string{testRef("windows-local", "filesystem")}}, 200)
	grant := b.must("POST", "/api/v1/consumer/pairings/"+pair["id"].(string)+"/token", "", map[string]any{"device_code": pair["device_code"]}, 200).data
	for _, token := range []string{"secret-consumer", grant["access_token"].(string)} {
		httpCall := make(chan reply, 1)
		go func() {
			httpCall <- b.request("POST", "/api/v1/exec", token, map[string]any{"instance_ref": testRef("windows-local", "filesystem"), "action": "read_file", "expected_source": Source{Channel: "windows-local", App: "filesystem", Action: "read_file"}, "arguments": map[string]string{"path": "via-b"}}, nil)
		}()
		request := readTestFrame(t, conn)
		if request.Input["path"] != "via-b" {
			t.Fatalf("invalid relay %+v", request)
		}
		if err := conn.WriteJSON(protocol.ResultFrame(request.CallID, "via-c")); err != nil {
			t.Fatal(err)
		}
		result := awaitReply(t, httpCall)
		if result.status != 200 || result.data["result"] != "via-c" {
			t.Fatalf("missing routed answer %d %s", result.status, result.raw)
		}
	}
	device := b.must("POST", "/api/v1/host/pairings", "", map[string]string{"host_id": "phone"}, 201).data
	path := "/api/v1/host/pairings/" + device["pairing_id"].(string)
	c.must("POST", path+"/approve", "secret-admin", map[string]any{"code": device["code"]}, 200)
	b.must("POST", path+"/exchange", "", map[string]any{"poll_token": device["poll_token"]}, 200)

	linux := c.connect("linux-151")
	sid := b.initialize()
	if list := c.mcpRequest(sid, rpc(2, "tools/list", nil)); list.status != 200 || list.data["result"] == nil {
		t.Fatalf("lost session after handover: %s", list.raw)
	}
	call := rpc(3, "tools/call", map[string]any{"name": c.mcpTool(sid, "exec_command"), "arguments": map[string]any{"cmd": "read"}})
	done := make(chan reply, 1)
	go func() { done <- b.mcpRequest(sid, call) }()
	original := readTestFrame(t, linux)
	if original.Type != "invoke" || original.Input["cmd"] != "read" {
		t.Fatalf("wrong invocation: %+v", original)
	}
	if dup := c.mcpRequest(sid, call); dup.data["error"] == nil {
		t.Fatalf("duplicate MCP request: %s", dup.raw)
	}
	if cancel := c.mcpRequest(sid, rpc(nil, "notifications/cancelled", map[string]any{"requestId": 3})); cancel.status != 202 {
		t.Fatal(cancel.raw)
	}
	if cancel := readTestFrame(t, linux); cancel.Type != "cancel" || cancel.CallID != original.CallID {
		t.Fatalf("incorrect cancellation: %+v", cancel)
	}
	if err := linux.WriteJSON(protocol.Frame{Type: "error", CallID: original.CallID, Error: protocol.Err("CANCELLED", "stopped")}); err != nil {
		t.Fatal(err)
	}
	if result := awaitReply(t, done); result.status != 204 || result.raw != "" {
		t.Fatalf("cancel: %s", result.raw)
	}
	// A tool can report CANCELLED on its own. The same MCP request ID is
	// reusable, and the prior attempt's notification must not suppress it.
	go func() { done <- b.mcpRequest(sid, call) }()
	again := readTestFrame(t, linux)
	if again.Type != "invoke" || again.CallID == original.CallID {
		t.Fatalf("reused request did not start a fresh attempt: %+v", again)
	}
	if err := linux.WriteJSON(protocol.Frame{Type: "error", CallID: again.CallID, Error: protocol.Err("CANCELLED", "tool stopped independently")}); err != nil {
		t.Fatal(err)
	}
	result := awaitReply(t, done)
	if result.status != 200 || result.data["result"].(map[string]any)["isError"] != true {
		t.Fatalf("tool outcome suppressed without a cancellation: %s", result.raw)
	}
	// Finish immediately after a remote cancellation, without waiting
	// for the ingress replica to poll the shared table.
	_, finish, err := b.s.claimMCP(ctx, sid, "n:4")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.s.changeMCP(ctx, sid, "cancel", "n:4"); err != nil {
		t.Fatal(err)
	}
	if cancelled, err := finish(); err != nil || !cancelled {
		t.Fatalf("missed cancellation at completion: %v, %v", cancelled, err)
	}
	_, finish, err = b.s.claimMCP(ctx, sid, "n:5")
	if err != nil {
		t.Fatal(err)
	}
	c.mustDeleteMCP(t, sid)
	if cancelled, err := finish(); err != nil || !cancelled {
		t.Fatalf("missed session close at completion: %v, %v", cancelled, err)
	}
	if r := b.mcpRequest(sid, rpc(4, "tools/list", nil)); r.status != 404 {
		t.Fatal("closed MCP session was reused")
	}
}

func (f *fixture) mustDeleteMCP(t *testing.T, sid string) {
	t.Helper()
	r := f.request("DELETE", "/mcp", "secret-consumer", nil, map[string]string{"MCP-Session-Id": sid})
	if r.status != 204 {
		t.Fatalf("MCP delete: %s", r.raw)
	}
}
