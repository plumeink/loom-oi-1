package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/alicebob/miniredis/v2"
	"github.com/wyw-ai/loom-oi/internal/protocol"
	"github.com/wyw-ai/loom-oi/internal/servicecmd"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestDeviceCLI(t *testing.T) {
	cli := os.Getenv("OIC_TEST_BINARY")
	if cli == "" {
		t.Skip("set OIC_TEST_BINARY to a built OIC executable")
	}
	t.Setenv("OIC_CLI_TEST_CHANNEL", "sample-channel")
	t.Setenv("OIC_CLI_TEST_KEY", "consumer")
	t.Setenv("OIC_CLI_TEST_CACHE", "redis://"+miniredis.RunT(t).Addr())
	d, ca := testOIS(t, `core: {realm: `+protocol.ID("cli_")+`, endpoint: ois, redis_url_env: OIC_CLI_TEST_CACHE}
channels:
 local:
  expected_host_id: local
  credential_env: OIC_CLI_TEST_CHANNEL
  app_consumers:
   oic: {credential_env: OIC_CLI_TEST_KEY, services: [wechat, notes]}
services:
 wechat:
  access: {credential_env: OIC_CLI_TEST_KEY}
  events: [{name: message, source: {channel: local, app: wechat, event: incoming}}]
  actions: [{name: publish, source: {channel: local, app: wechat, action: publish}}]
 notes:
  access: {credential_env: OIC_CLI_TEST_KEY}
  actions: [{name: record, source: {channel: local, app: today-use, action: record_message}}]
`)
	dir := t.TempDir()
	write := func(name string, obj any) string {
		t.Helper()
		b, e := json.Marshal(obj)
		if e != nil {
			t.Fatal(e)
		}
		p := filepath.Join(dir, name)
		if e = os.MkdirAll(filepath.Dir(p), 0700); e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(p, b, 0600); e != nil {
			t.Fatal(e)
		}
		return p
	}
	cfg := write("oic.yaml", map[string]any{"version": 1, "host": map[string]string{"id": "local"}, "channel": map[string]string{"id": "local"}, "ois": map[string]any{"url": d.server.URL, "credential_env": "OIC_CLI_TEST_CHANNEL", "ca_file": ca, "name": "device"}})
	run := func(args ...string) map[string]any {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, cli, append([]string{"--config", cfg}, args...)...)
		cmd.Dir = dir
		b, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("oic %v: %v %s", args, e, b)
		}
		var result map[string]any
		if e = json.Unmarshal(b, &result); e != nil {
			t.Fatalf("oic %v: %s", args, b)
		}
		return result
	}
	run("version")
	run("help", "--json")
	run("start")
	defer run("stop")
	exe, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	target := filepath.Join(dir, "recorded")
	for app, action := range map[string]string{"wechat": "publish", "today-use": "record_message"} {
		field := "id"
		if app == "today-use" {
			field = "text"
		}
		spec := map[string]any{"version": 2, "app": map[string]any{"code": app}, "runtime": map[string]any{"command": []string{exe, "-test.run=^TestEventWorkerProcess$", "--", "event-worker", app, target}},
			"actions": map[string]any{action: map[string]any{"description": action, "input_schema": map[string]any{"type": "object", "properties": map[string]any{field: map[string]any{"type": "string"}}}}}}
		if app == "wechat" {
			spec["events"] = map[string]any{"incoming": map[string]any{"payload_schema": map[string]any{"type": "object"}}}
		}
		path := write(filepath.Join(app, "app.yaml"), spec)
		run("validate", path)
		run("load", path)
	}
	run("reload", "wechat")
	run("doctor")
	if rows := run("app", "logs", "wechat")["logs"].([]any); len(rows) == 0 {
		t.Fatal("missing worker logs")
	}
	if rows := run("services", "--connection", "device")["services"].([]any); len(rows) != 2 {
		t.Fatal(rows)
	}
	firstPage := run("services", "--limit", "1")
	if len(firstPage["services"].([]any)) != 1 || firstPage["next_cursor"] == nil {
		t.Fatal(firstPage)
	}
	secondPage := run("services", "--cursor", firstPage["next_cursor"].(string))
	if len(secondPage["services"].([]any)) != 1 || secondPage["next_cursor"] != nil {
		t.Fatal(secondPage)
	}
	if rows := run("search", "record")["services"].([]any); len(rows) != 1 {
		t.Fatal(rows)
	}
	if run("describe", "wechat.publish")["service"] != "wechat" {
		t.Fatal("missing published Action")
	}
	sub := write("subscription.yaml", map[string]any{"id": "write-msg", "source": map[string]any{"service": "wechat", "event": "message"}, "target": map[string]any{"service": "notes", "action": "record"}, "input_mapping": map[string]any{"text": "content"}})
	run("subscribe", sub)
	if len(run("subscriptions")["items"].([]any)) != 1 {
		t.Fatal("not persisted")
	}
	listen := func(action, ref string) map[string]any {
		t.Helper()
		obj, e := servicecmd.ManageOIC(cfg, "cli:"+action, map[string]any{"ref": ref, "connection": "device"})
		if e != nil {
			t.Fatal(action, e)
		}
		return obj
	}
	id := listen("listen", "wechat.message")["listener_id"].(string)
	listed := run("subscriptions")
	if members := listed["app_subscriptions"].([]any); len(members) != 1 || members[0].(map[string]any)["app"] != "oic" || len(listed["items"].([]any)) != 1 {
		t.Fatalf("expected both listener and persistent binding: %v", listed)
	}
	req := protocol.ID("test_")
	call := func() map[string]any {
		return run("call", "wechat.publish", "--input", `{"id":"single-message"}`, "--request-id", req)
	}
	if r := call(); r["request_id"] != req {
		t.Fatal(r)
	}
	if r := run("request", req); r["request_id"] != req {
		t.Fatal(r)
	}
	if r := run("cancel", req); r["request_id"] != req {
		t.Fatal(r)
	}
	for deadline := time.Now().Add(6 * time.Second); ; {
		obj := listen("next", id)
		if event, ok := obj["event"].(map[string]any); ok {
			if event["payload"].(map[string]any)["content"] != "817" {
				t.Fatal(event)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no temporary event")
		}
	}
	listen("close", id)
	if members := run("subscriptions")["app_subscriptions"].([]any); len(members) != 0 {
		t.Fatalf("closed listener still listed: %v", members)
	}
	for deadline := time.Now().Add(6 * time.Second); ; {
		b, e := os.ReadFile(target)
		if e == nil && string(b) == "817" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("missing delivery: %s %v", b, e)
		}
		time.Sleep(10 * time.Millisecond)
	}
	run("unsubscribe", "write-msg")
	if len(run("subscriptions")["items"].([]any)) != 0 {
		t.Fatal("subscription not removed")
	}
	if r := run("test", "today-use.record_message", "--input", fmt.Sprintf(`{"text":"%d"}`, 817)); r["local"] != true {
		t.Fatal(r)
	}
	pkg := map[string]any{"code": "sample", "version": "1"}
	manifest := map[string]any{
		"version": 2, "app": pkg,
		"runtime": map[string]any{"command": []string{exe, "-test.run=^TestEventWorkerProcess$", "--", "event-worker", "today-use", target}},
	}
	path := write("sample/app.yaml", manifest)
	run("install", path)
	run("run", "sample")
	pkg["version"] = "2"
	write("sample/app.yaml", manifest)
	if r := run("upgrade", "sample", "--dry-run"); r["dry_run"] != true || r["version"] != "2" || fmt.Sprint(r["requires_stop"]) != "[sample]" {
		t.Fatalf("upgrade preview: %v", r)
	}
	if r := run("inspect", "sample"); r["version"] != "1" || r["instances"].([]any)[0].(map[string]any)["ready"] != true {
		t.Fatalf("upgrade preview mutated a running installation: %v", r)
	}
}
