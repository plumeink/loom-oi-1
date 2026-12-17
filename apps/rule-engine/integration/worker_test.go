package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/wyw-ai/loom-oi/internal/oic"
	"github.com/wyw-ai/loom-oi/internal/ois"
	"github.com/wyw-ai/loom-oi/internal/protocol"
	"gopkg.in/yaml.v3"
)

type obj = map[string]any

// The two simulated people talk to local Chat through real authenticated APIs.
// The real One service independently reads the original message before accepting it.
func TestHansion(t *testing.T) {
	binary := os.Getenv("LOOM_TEST_CODE_MODE")
	one, chatRoot := os.Getenv("LOOM_TEST_ONE"), os.Getenv("LOOM_TEST_CHAT_ROOT")
	ra := os.Getenv("LOOM_TEST_RA")
	if binary == "" || one == "" || chatRoot == "" || ra == "" {
		t.Skip("set LOOM_TEST_CODE_MODE, LOOM_TEST_ONE, LOOM_TEST_RA and LOOM_TEST_CHAT_ROOT to absolute paths")
	}
	root := t.TempDir()
	life := exec.Command("python", "-B", "-X", "utf8", "life.py", root, chatRoot, one, ra)
	out, err := life.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	next, err := life.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	life.Stderr = os.Stderr
	if err = life.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		next.Close()
		if err := life.Wait(); err != nil {
			t.Error(err)
		}
	}()
	decoder := json.NewDecoder(out)
	receive := func() obj {
		t.Helper()
		var msg obj
		if err := decoder.Decode(&msg); err != nil {
			t.Fatal(err)
		}
		return msg
	}
	question := receive()
	t.Setenv("RULE_TOKEN", "trial")
	t.Setenv("CHAT_READ", "reader")
	t.Setenv("RULE_ATTENTION", "delivery")
	t.Setenv("RULE_HOST", "host-secret")
	t.Setenv("RULE_REDIS", "redis://"+miniredis.RunT(t).Addr())
	write := func(path string, v any) string {
		b, e := json.Marshal(v)
		if e != nil {
			t.Fatal(e)
		}
		p := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	svc := func(app string, actions ...string) obj {
		members := []obj{}
		for _, name := range actions {
			members = append(members, obj{"name": name, "source": obj{"channel": "host", "app": app, "action": name}})
		}
		return obj{"actions": members, "access": obj{"credential_env": "RULE_TOKEN"}}
	}
	chat := svc("loom-chat", "get_message", "read_history")
	chat["access"] = obj{"credential_env": "CHAT_READ"}
	target := svc("one-attention", "call_agent", "get_attention", "revoke_attention")
	target["access"] = obj{"credential_env": "RULE_ATTENTION"}
	chat["events"] = []obj{{"name": "message_received", "source": obj{"channel": "host", "app": "loom-chat", "event": "message_received"}}}
	config := obj{"version": 1, "server": obj{"listen": "127.0.0.1:0", "request_timeout_ms": 8000},
		"core": obj{"realm": protocol.ID("rules_"), "endpoint": "ois", "redis_url_env": "RULE_REDIS"},
		"channels": obj{"host": obj{"credential_env": "RULE_HOST", "expected_host_id": "host",
			"app_consumers": obj{"rule-engine": obj{"credential_env": "RULE_TOKEN", "services": []string{"checks", "chat", "one"},
				"credentials": obj{"chat": "CHAT_READ", "one": "RULE_ATTENTION"}}}}},
		"services": obj{"chat": chat, "one": target,
			"author": svc("code-mode", "save_program", "publish_program"),
			"checks": svc("code-mode", "api-reply-check"),
			"rules":  svc("rule-engine", "apply_rule", "get_rule", "list_rules", "preview_rule", "list_decisions", "remove_rule")}}
	s, err := ois.New(write("ois.yaml", config))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	source := obj{"service": "chat", "event": "message_received", "view_id": "view", "scope_id": question["scope_id"]}
	rules := obj{"operator": "consumer:rules:RULE_TOKEN", "db": filepath.Join(root, "rules.sqlite"),
		"sources": []obj{{"service": "chat", "event": "message_received", "view_id": "view", "scope_id": question["scope_id"],
			"channel": "host", "app": "loom-chat", "source_event": "message_received"}},
		"handlers": []obj{{"service": "checks", "action": "api-reply-check", "channel": "host", "app": "code-mode"}},
		"targets":  []obj{{"service": "one", "action": "call_agent", "channel": "host", "app": "one-attention"}}}
	host, err := oic.New(write("oic.yaml", obj{"version": 1, "host": obj{"id": "host"}, "channel": obj{"id": "host"},
		"ois": obj{"url": server.URL, "credential_env": "RULE_HOST"},
		"app_config": obj{"rule-engine": rules, "code-mode": obj{"state_dir": filepath.Join(root, "lua")},
			"one-attention": obj{"operator": "consumer:one:RULE_ATTENTION", "token_file": filepath.Join(root, "attention.token"), "port": question["one_port"]},
			"loom-chat": obj{"operator": "consumer:chat:CHAT_READ", "token_file": filepath.Join(root, "chat.token"), "port": question["chat_port"],
				"deployment": "test", "view_id": "view", "actor": obj{"issuer": "chat.local", "subject": "alice"}, "reconcile_ms": 500,
				"db": filepath.Join(root, "coverage.sqlite")}}}))
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close(context.Background())
	raw, err := os.ReadFile("../../code-mode/app.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var cm obj
	if err = yaml.Unmarshal(raw, &cm); err != nil {
		t.Fatal(err)
	}
	cm["runtime"] = obj{"command": []string{binary}}
	for _, cfg := range []string{filepath.Join(chatRoot, "oiapp", "app.yaml"), "../attention/app.yaml", write("lua/app.yaml", cm), "../app.yaml"} {
		if _, err = host.Load(cfg); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan error, 1)
	go func() { finished <- host.Run(ctx) }()
	defer func() { cancel(); <-finished }()
	call := func(service, method string, args obj) obj {
		t.Helper()
		b, _ := json.Marshal(obj{"service": service, "action": method, "arguments": args})
		for attempts := 0; attempts < 75; attempts++ {
			req, e := http.NewRequest("POST", server.URL+"/api/v1/exec", bytes.NewReader(b))
			if e != nil {
				t.Fatal(e)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer trial")
			res, e := server.Client().Do(req)
			if e != nil {
				t.Fatal(e)
			}
			var out obj
			e = json.NewDecoder(res.Body).Decode(&out)
			res.Body.Close()
			if e != nil {
				t.Fatal(e)
			}
			if res.StatusCode == 200 {
				result, _ := out["result"].(obj)
				return result
			}
			if attempts < 74 && method == "save_program" && res.StatusCode >= 500 {
				time.Sleep(80 * time.Millisecond)
				continue
			}
			t.Fatalf("%s status=%d: %+v", method, res.StatusCode, out)
		}
		return nil
	}
	object := obj{"type": "object", "properties": obj{}, "additionalProperties": true}
	code := `if string.find(input.event.content,"next_cursor",1,true) then return {effect="call_agent", reason="field confirmed"} end return {effect="observe",reason="not enough detail"}`
	saved := call("author", "save_program", obj{"id": "api-reply-check", "code": code, "description": "Check reply",
		"schema": obj{"input": object, "output": object}})
	revision := saved["revision"]
	call("author", "publish_program", obj{"id": "api-reply-check", "revision": revision})
	author := obj{"issuer": "chat.local", "subject": "hansion"}
	spec := obj{"rule_id": "reply", "purpose_ref": "v7", "source": source, "enabled": true,
		"params":  obj{"author": author, "reply_to": question["message_id"], "review_due_ms": time.Now().UnixMilli() - 1},
		"handler": obj{"service": "checks", "action": "api-reply-check", "revision": revision},
		"target":  obj{"service": "one", "action": "call_agent"}, "effects": []string{"observe", "ignore", "wait", "call_agent"}}
	call("rules", "apply_rule", obj{"spec": spec, "request_id": "once"})
	state := call("rules", "get_rule", obj{"rule_id": "reply"})
	if state["state"] != "active" {
		t.Fatalf("not active: %+v", state)
	}
	initial := state["subscription"].(obj)["cursor"]
	sample := obj{"mock": obj{"scope_id": question["scope_id"], "message_id": "sample", "author": author, "reply_to_message_id": question["message_id"], "content": "OK"}}
	preview := call("rules", "preview_rule", obj{"rule": spec, "samples": []obj{sample}})
	if preview["items"].([]any)[0].(obj)["effect"] != "observe" {
		t.Fatal(preview)
	}
	// No new chat event. A checked tail should trigger one private review.
	deadline := time.Now().Add(28 * time.Second)
	for {
		result := call("rules", "list_decisions", obj{"rule_id": "reply"})
		items := result["items"].([]any)
		if len(items) == 1 {
			prior := items[0].(obj)
			ack, _ := prior["receipt"].(obj)
			if ack["state"] == "completed" && prior["evidence"].(obj)["message_id"] == question["message_id"] {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("review: %v %v", result, call("rules", "get_rule", obj{"rule_id": "reply"}))
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := next.Write([]byte("send\n")); err != nil {
		t.Fatal(err)
	}
	answer := receive()
	var delivered obj
	deadline = time.Now().Add(28 * time.Second)
	for {
		result := call("rules", "list_decisions", obj{"rule_id": "reply"})
		items := result["items"].([]any)
		state = call("rules", "get_rule", obj{"rule_id": "reply"})
		for _, raw := range items {
			item := raw.(obj)
			ack, _ := item["receipt"].(obj)
			if item["status"] == "delivered" && ack["state"] == "completed" && item["evidence"].(obj)["message_id"] == answer["message_id"] {
				delivered = item
			}
		}
		sub, _ := state["subscription"].(obj)
		if delivered != nil && sub != nil && sub["cursor"] != initial && len(items) >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("last state=%v decisions=%v", state, result)
		}
		time.Sleep(40 * time.Millisecond)
	}
	if _, err := next.Write([]byte("check\n")); err != nil {
		t.Fatal(err)
	}
	receipt := receive()
	if delivered["decision_id"] != receipt["decision_id"] || delivered["receipt"].(obj)["delivery_id"] != receipt["delivery_id"] {
		t.Fatal("receipt mismatch")
	}
	ack := delivered["receipt"].(obj)
	tools := ack["tools"].([]any)
	if ack["ra"].(obj)["run_id"] != receipt["run_id"] || len(tools) != 1 || tools[0].(obj)["call_id"] != receipt["call_id"] || tools[0].(obj)["tool"] != "time.query" {
		t.Fatalf("RA or host receipt mismatch: %v", ack)
	}
	if res := call("rules", "list_rules", obj{}); len(res["items"].([]any)) != 1 {
		t.Fatal(res)
	}
	call("rules", "remove_rule", obj{"rule_id": "reply", "expected_revision": 1, "request_id": "remove"})
}
