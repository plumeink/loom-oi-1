package ois

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/wyw-ai/loom-core/transport"
	"github.com/wyw-ai/loom-core/wire"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestNativeExec(t *testing.T) {
	url := os.Getenv("LOOM_TEST_REDIS_URL")
	if url == "" {
		url = "redis://" + miniredis.RunT(t).Addr()
	}
	t.Setenv("TEST_OIS_REDIS", url)
	t.Setenv("TEST_OIS_KEY", "test-key-not-a-credential")
	realm := protocol.ID("test_")
	f := testFixture(t, func(cfg *Config) {
		ch := cfg.Channels["windows-local"]
		ch.DelegateActions = []string{"powershell.exec_command"}
		cfg.Channels["windows-local"] = ch
		cfg.Core = &CoreConfig{Realm: realm, Endpoint: "ois", RedisURLEnv: "TEST_OIS_REDIS", Peers: map[string]CorePeer{"sender": {KeyEnv: "TEST_OIS_KEY", ConsumerTokenEnv: "OIS_TEST_CONSUMER"}}}
	})
	c := f.connect("windows-local")
	target := f.connect("linux-151")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := transport.Client(url)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	in := transport.Stream{Client: client, Route: wire.Route{Realm: realm, From: "sender", To: "ois"}, Secret: []byte(os.Getenv("TEST_OIS_KEY"))}
	out := transport.Stream{Client: client, Route: in.Route.Reverse(), Secret: in.Secret}
	inbox := make(chan transport.Delivery, 8)
	defer cancel()
	go func() {
		err := out.Receive(ctx, "reader", time.Second, func(ctx context.Context, d transport.Delivery) error { inbox <- d; return nil })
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
			t.Fatal("missing receipt")
			return wire.Envelope{}
		}
	}
	deadline := time.Now().UTC().Add(5 * time.Second)
	cmd := wire.Envelope{V: 1, Realm: realm, From: "sender", To: "ois", Kind: "command", Type: "oi.invoke", SchemaVersion: 1, MessageID: "first", RequestID: "read", CreatedAt: time.Now().UTC(), Deadline: &deadline, RoutingKey: "channel:windows-local", Payload: json.RawMessage(`{"instance_ref":"` + testRef("windows-local", "powershell") + `","action":"exec_command","arguments":{"cmd":"read"},"expected_source":{"channel":"windows-local","app":"powershell","action":"exec_command"}}`)}
	send := func() {
		t.Helper()
		if err := in.Send(ctx, cmd); err != nil {
			t.Fatal(err)
		}
	}
	var payload map[string]any
	if err := json.Unmarshal(cmd.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	payload["tools"] = []protocol.ToolDescriptor{{Name: "allowed_tool", Description: "read a file", InputSchema: map[string]any{"type": "object"}}, {Name: "local", InputSchema: map[string]any{"type": "object"}}}
	payload["local_bindings"] = map[string]localBinding{"local": {Selector: "target", Required: true, Choices: map[string]localBinding{
		"desktop": {InstanceRef: testRef("windows-local", "powershell"), Action: "exec_command", Source: Source{Channel: "windows-local", App: "powershell", Action: "exec_command"}},
		"laptop":  {InstanceRef: testRef("linux-151", "bash"), Action: "exec_command", Source: Source{Channel: "linux-151", App: "bash", Action: "exec_command"}},
	}}}
	cmd.Payload, _ = json.Marshal(payload)
	send()
	frame := readTestFrame(t, c)
	if frame.Context.Tools == nil || len(*frame.Context.Tools) != 2 || (*frame.Context.Tools)[0].Name != "allowed_tool" || frame.Input["tools"] != nil {
		t.Fatalf("delegated tool descriptors %+v", frame)
	}
	if frame.Type != "invoke" || frame.Input["cmd"] != "read" || frame.Context.AccessIdentity == "" {
		t.Fatalf("invoke %+v", frame)
	}
	child := protocol.Frame{Type: "request", CallID: "up_1", ChildID: "child1", ParentCallID: frame.CallID, App: "powershell", Target: "caller", Action: "allowed_tool", Input: map[string]any{"query": "test"}}
	forged := child
	forged.ParentCallID = "missing"
	if err := c.WriteJSON(forged); err != nil {
		t.Fatal(err)
	}
	if reply := readTestFrame(t, c); reply.Error == nil || reply.Error.Code != "FORBIDDEN" {
		t.Fatalf("unbound parent accepted: %+v", reply)
	}
	missing := child
	missing.Action = "not_selected"
	if err := c.WriteJSON(missing); err != nil {
		t.Fatal(err)
	}
	if reply := readTestFrame(t, c); reply.Error == nil || reply.Error.Code != "TOOL_NOT_IN_DIRECTORY" {
		t.Fatalf("missing tool must be distinguishable from an invalid parent: %+v", reply)
	}
	if err := c.WriteJSON(child); err != nil {
		t.Fatal(err)
	}
	delegate := receive()
	if delegate.Kind != "command" || delegate.Type != "oi.delegate" || delegate.RoutingKey != "" {
		t.Fatalf("wrong delegation %+v", delegate)
	}
	var body map[string]any
	if json.Unmarshal(delegate.Payload, &body) != nil || body["parent_request_id"] != "read" || body["child_id"] != "child1" || body["action"] != "allowed_tool" {
		t.Fatalf("bad delegate body: %s", delegate.Payload)
	}
	childPayload, _ := json.Marshal(map[string]any{"ok": true})
	if err := in.Send(ctx, nativeReply(delegate, delegate.RequestID, outcome{result: childPayload})); err != nil {
		t.Fatal(err)
	}
	if reply := readTestFrame(t, c); reply.Type != "request_result" || reply.CallID != child.CallID || string(reply.Result) != string(childPayload) {
		t.Fatalf("child response %+v", reply)
	}
	local := child
	local.ChildID, local.Action, local.CallID = "second", "local", "issuer2"
	for _, args := range []map[string]any{{}, {"target": "not-listed"}, {"target": nil}} {
		local.Input = args
		if err := c.WriteJSON(local); err != nil {
			t.Fatal(err)
		}
		if r := readTestFrame(t, c); r.Error == nil || r.Error.Code != "INVALID_TARGET" {
			t.Fatalf("bad selection: %+v", r)
		}
	}
	local.Input = map[string]any{"query": "test", "target": "laptop"}
	if err := c.WriteJSON(local); err != nil {
		t.Fatal(err)
	}
	childFrame := readTestFrame(t, target)
	if childFrame.Context.Tools != nil || childFrame.Action != "exec_command" || childFrame.Input["query"] != "test" || len(childFrame.Input) != 1 {
		t.Fatalf("local child %+v", childFrame)
	}
	if err := target.WriteJSON(protocol.ResultFrame(childFrame.CallID, map[string]any{"text": "local-answer"})); err != nil {
		t.Fatal(err)
	}
	answer := readTestFrame(t, c)
	var toolsResult struct {
		Data struct{ Text string } `json:"structuredContent"`
	}
	if err := json.Unmarshal(answer.Result, &toolsResult); err != nil || toolsResult.Data.Text != "local-answer" {
		t.Fatalf("bad local result %s", answer.Result)
	}
	if err := c.WriteJSON(local); err != nil {
		t.Fatal(err)
	}
	if duplicate := readTestFrame(t, c); string(duplicate.Result) != string(answer.Result) {
		t.Fatal("unstable local child")
	}
	local.Input = map[string]any{"query": "test", "target": "desktop"}
	if err := c.WriteJSON(local); err != nil {
		t.Fatal(err)
	}
	if conflict := readTestFrame(t, c); conflict.Error == nil || conflict.Error.Code != "REQUEST_CONFLICT" {
		t.Fatal("reused child ID accepted")
	}
	if err := c.WriteJSON(protocol.ResultFrame(frame.CallID, map[string]any{"text": "file"})); err != nil {
		t.Fatal(err)
	}
	receipt := receive()
	var audit struct {
		Calls []localReceipt `json:"local_calls"`
	}
	if err := json.Unmarshal(receipt.Payload, &audit); err != nil || len(audit.Calls) != 1 || audit.Calls[0].Call != childFrame.CallID || audit.Calls[0].Status != "succeeded" || audit.Calls[0].Arguments["target"] != "laptop" {
		t.Fatalf("local audit %s", receipt.Payload)
	}
	if err := c.WriteJSON(child); err != nil {
		t.Fatal(err)
	}
	if reply := readTestFrame(t, c); reply.Error == nil || reply.Error.Code != "FORBIDDEN" {
		t.Fatalf("expired delegation: %+v", reply)
	}
	if receipt.Status != "succeeded" || receipt.RequestID != "read" {
		t.Fatalf("receipt %s %s", receipt.Status, receipt.Payload)
	}
	cmd.MessageID = "retry"
	send()
	if r := receive(); r.MessageID != receipt.MessageID {
		t.Fatalf("duplicate changed reply %s", r.Payload)
	}
	cmd.MessageID = "conflict"
	cmd.Payload = json.RawMessage(`{"instance_ref":"` + testRef("windows-local", "powershell") + `","action":"exec_command","arguments":{}}`)
	send()
	if r := receive(); r.Status != "rejected" {
		t.Fatalf("conflict %s", r.Payload)
	}
	cmd.RequestID = "new"
	cmd.MessageID = "no-source"
	send()
	if r := receive(); r.Status != "rejected" {
		t.Fatalf("source check %s", r.Payload)
	}
	cmd.RequestID, cmd.MessageID = "long", "slow"
	cmd.Payload, _ = json.Marshal(payload)
	send()
	active := readTestFrame(t, c)
	cmd.RoutingKey, cmd.Type, cmd.RequestID, cmd.MessageID = "", "oi.cancel", "control", "cancel-msg"
	cmd.Payload = json.RawMessage(`{"request_id":"long"}`)
	send()
	if stop := readTestFrame(t, c); stop.Type != "cancel" || stop.CallID != active.CallID {
		t.Fatalf("missing cancellation %+v", stop)
	}
	ack := receive()
	if ack.RequestID != "control" || ack.Status != "succeeded" {
		t.Fatalf("bad control response %s", ack.Payload)
	}
	if err := c.WriteJSON(protocol.Frame{Type: "error", CallID: active.CallID, Error: protocol.Err("CANCELLED", "worker stopped")}); err != nil {
		t.Fatal(err)
	}
	end := receive()
	if end.Status != "cancelled" || end.RequestID != "long" {
		t.Fatalf("original receipt %s", end.Payload)
	}
	cmd.Type, cmd.RequestID, cmd.MessageID = "oi.status", "lookup", "lookup-msg"
	send()
	seen := map[string]bool{}
	for range 2 {
		r := receive()
		if r.RequestID == "long" && r.MessageID != end.MessageID {
			t.Fatal("changed final receipt")
		}
		seen[r.RequestID] = true
	}
	if !seen["long"] || !seen["lookup"] {
		t.Fatalf("bad control replies %+v", seen)
	}
}

func TestCallerChoicePreservesOriginalBusinessInput(t *testing.T) {
	leaf := localBinding{InstanceRef: "web", Action: "click", Source: Source{Channel: "desktop", App: "browser", Action: "click"}}
	selector := localBinding{Selector: "target", Wrapped: true, Choices: map[string]localBinding{"lab/browser": leaf}}
	if !leaf.valid() || !selector.valid() {
		t.Fatal("valid binding rejected")
	}
	for _, args := range []map[string]any{{"arguments": map[string]any{"target": "link"}}, {"target": "lab/browser", "arguments": map[string]any{"target": "link"}}} {
		picked, input, ok := selector.selectInput(args)
		if !ok || picked.InstanceRef != "web" || input["target"] != "link" || len(input) != 1 {
			t.Fatalf("lost app input %+v", input)
		}
	}
	if _, _, ok := selector.selectInput(map[string]any{"target": "lab/browser", "extra": "x", "arguments": map[string]any{}}); ok {
		t.Fatal("mixed argument shapes")
	}
	selector.Choices["other"] = leaf
	if selector.valid() {
		t.Fatal("multiple choices cannot be implicit")
	}
}

func TestLocalBindingMixedDestinations(t *testing.T) {
	b := localBinding{Selector: "target", Required: true, Choices: map[string]localBinding{
		"near": {InstanceRef: "docs", Action: "read", Source: Source{Channel: "local", App: "files", Action: "read"}},
	}, Forward: []string{"far"}}
	if !b.valid() || !b.forward(map[string]any{"target": "far"}) || b.forward(map[string]any{"target": "near"}) || b.forward(map[string]any{"target": "unknown"}) || b.forward(nil) {
		t.Fatal("mixed binding must only forward explicitly listed destinations")
	}
	for _, bad := range [][]string{{"near"}, {"far", "far"}, {""}} {
		b.Forward = bad
		if b.valid() {
			t.Fatal("invalid forwarding table")
		}
	}
}
