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
	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-oi/internal/oic"
	"github.com/wyw-ai/loom-oi/internal/ois"
	"github.com/wyw-ai/loom-oi/internal/protocol"
	"gopkg.in/yaml.v3"
)

type obj = map[string]any

// OIC Load registers an unpacked app without a package or named device instance.
// Precompute the fixture's published ID so the initial grants can name that instance.
func ref(app string) string {
	return "inst-" + storage.Digest("host", "host", app, "")[:30]
}

func operator(app, credential string) string {
	return "consumer:" + ref(app) + ":" + credential
}

func startRules(t *testing.T, root, binary, chatRoot string, question obj) func(string, string, obj) obj {
	t.Helper()
	t.Setenv("RULE_TOKEN", "trial")
	t.Setenv("CHAT_READ", "reader")
	t.Setenv("RULE_CHECK", "judge")
	t.Setenv("RULE_ATTENTION", "delivery")
	t.Setenv("RULE_HOST", "host-secret")
	if binary == "" {
		t.Setenv("RULE_REDIS", "redis://"+miniredis.RunT(t).Addr())
	} else {
		t.Setenv("RULE_REDIS", os.Getenv("LOOM_REDIS_URL"))
	}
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
	grant := func(app, credential string, actions ...string) obj {
		return obj{"channel": "host", "app": app, "actions": actions, "access": obj{"credential_env": credential}}
	}
	chat := grant("loom-chat", "CHAT_READ", "get_message", "read_history")
	chat["events"] = []string{"message_received"}
	checker, inbox, notices := ref("code-mode"), ref("loom-chat"), ref("one-attention")
	config := obj{"version": 1, "server": obj{"listen": "127.0.0.1:0", "request_timeout_ms": 8000},
		"core": obj{"realm": protocol.ID("rules_"), "endpoint": "ois", "redis_url_env": "RULE_REDIS"},
		"channels": obj{"host": obj{"credential_env": "RULE_HOST", "expected_host_id": "host",
			"app_consumers": obj{"rule-engine": obj{"credential_env": "RULE_CHECK", "instances": []string{checker, inbox, notices},
				"credentials": obj{inbox: "CHAT_READ", notices: "RULE_ATTENTION"}}}}},
		"instance_grants": []obj{chat,
			grant("one-attention", "RULE_ATTENTION", "call_agent", "get_attention", "revoke_attention"),
			grant("code-mode", "RULE_TOKEN", "save_program", "publish_program"),
			grant("code-mode", "RULE_CHECK", "api-reply-check"),
			grant("rule-engine", "RULE_TOKEN", "apply_rule", "get_rule", "list_rules", "preview_rule", "list_decisions", "remove_rule")}}
	s, err := ois.New(write("ois.yaml", config))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	server := httptest.NewServer(s.Handler())
	t.Cleanup(server.Close)
	rules := obj{"operator": operator("rule-engine", "RULE_TOKEN"), "db": filepath.Join(root, "rules.sqlite"),
		"sources": []obj{{"instance_ref": inbox, "event": "message_received", "view_id": "view", "scope_id": question["scope_id"],
			"channel": "host", "app": "loom-chat"}},
		"handlers": []obj{{"instance_ref": checker, "action": "api-reply-check", "channel": "host", "app": "code-mode"}},
		"targets":  []obj{{"instance_ref": notices, "action": "call_agent", "channel": "host", "app": "one-attention"}}}
	if group, ok := question["group"].(obj); ok {
		rules["sources"] = append(rules["sources"].([]obj), obj{
			"instance_ref": inbox, "event": "message_received", "view_id": "view", "scope_id": group["scope_id"],
			"channel": "host", "app": "loom-chat", "receiver": obj{"issuer": "chat.local", "subject": "alice"},
		})
	}
	host, err := oic.New(write("oic.yaml", obj{"version": 1, "host": obj{"id": "host"}, "channel": obj{"id": "host"},
		"ois": obj{"url": server.URL, "credential_env": "RULE_HOST"},
		"app_config": obj{"rule-engine": rules, "code-mode": obj{"state_dir": filepath.Join(root, "lua")},
			"one-attention": obj{"operator": operator("one-attention", "RULE_ATTENTION"), "token_file": filepath.Join(root, "attention.token"), "port": question["one_port"]},
			"loom-chat": obj{"operator": operator("loom-chat", "CHAT_READ"), "token_file": filepath.Join(root, "chat.token"), "port": question["chat_port"],
				"deployment": "test", "view_id": "view", "actor": obj{"issuer": "chat.local", "subject": "alice"}, "reconcile_ms": 500,
				"database_url_file": filepath.Join(root, "chat.pg")}}}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { host.Close(context.Background()) })
	manifests := []string{"../app.yaml"}
	if binary != "" {
		raw, err := os.ReadFile("../../code-mode/app.yaml")
		if err != nil {
			t.Fatal(err)
		}
		var cm obj
		if err = yaml.Unmarshal(raw, &cm); err != nil {
			t.Fatal(err)
		}
		cm["runtime"] = obj{"command": []string{binary}}
		manifests = append([]string{filepath.Join(chatRoot, "oiapp", "app.yaml"), "../attention/app.yaml", write("lua/app.yaml", cm)}, manifests...)
	}
	for _, cfg := range manifests {
		if _, err = host.Load(cfg); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan error, 1)
	go func() { finished <- host.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-finished })
	return func(app, method string, args obj) obj {
		t.Helper()
		b, _ := json.Marshal(obj{"instance_ref": ref(app), "action": method, "arguments": args,
			"expected_source": obj{"channel": "host", "app": app, "action": method}})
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
			if attempts < 74 && (method == "save_program" || method == "list_rules") && (res.StatusCode == http.StatusNotFound || res.StatusCode >= 500) {
				time.Sleep(80 * time.Millisecond)
				continue
			}
			t.Fatalf("%s status=%d: %+v", method, res.StatusCode, out)
		}
		return nil
	}
}

func TestRuleEngineInstance(t *testing.T) {
	if _, err := exec.LookPath("python"); err != nil {
		t.Skip("Python is required to launch rule-engine")
	}
	call := startRules(t, t.TempDir(), "", "", obj{"scope_id": "offline"})
	if items := call("rule-engine", "list_rules", obj{})["items"].([]any); len(items) != 0 {
		t.Fatal(items)
	}
	source := obj{"instance_ref": ref("loom-chat"), "event": "message_received", "view_id": "view", "scope_id": "offline"}
	spec := obj{"rule_id": "pending", "purpose_ref": "p", "source": source, "enabled": true,
		"params":  obj{"author": obj{"issuer": "chat.local", "subject": "hansion"}, "reply_to": "q"},
		"handler": obj{"builtin": "reply", "revision": "1"}, "effects": []string{"observe", "ignore", "wait"}}
	call("rule-engine", "apply_rule", obj{"spec": spec, "request_id": "offline"})
	state := call("rule-engine", "get_rule", obj{"rule_id": "pending"})
	deadline := time.Now().Add(5 * time.Second)
	for state["state"] == "saved" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		state = call("rule-engine", "get_rule", obj{"rule_id": "pending"})
	}
	if state["state"] != "blocked" || state["gap"] != "instance unavailable" {
		t.Fatalf("offline source not blocked: %+v", state)
	}
}

// The two simulated people talk to local Chat through real authenticated APIs.
// One independently reads the original message before accepting it.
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
	checker, inbox, notices := ref("code-mode"), ref("loom-chat"), ref("one-attention")
	source := obj{"instance_ref": inbox, "event": "message_received", "view_id": "view", "scope_id": question["scope_id"]}
	call := startRules(t, root, binary, chatRoot, question)
	object := obj{"type": "object", "properties": obj{}, "additionalProperties": true}
	code := `if string.find(input.event.content,"next_cursor",1,true) then return {effect="call_agent", reason="field confirmed"} end return {effect="observe",reason="not enough detail"}`
	saved := call("code-mode", "save_program", obj{"id": "api-reply-check", "code": code, "description": "Check reply",
		"schema": obj{"input": object, "output": object}})
	revision := saved["revision"]
	call("code-mode", "publish_program", obj{"id": "api-reply-check", "revision": revision})
	author := obj{"issuer": "chat.local", "subject": "hansion"}
	spec := obj{"rule_id": "reply", "purpose_ref": "v7", "source": source, "enabled": true,
		"params":  obj{"author": author, "reply_to": question["message_id"], "review_due_ms": time.Now().UnixMilli() - 1},
		"handler": obj{"instance_ref": checker, "action": "api-reply-check", "revision": revision},
		"target":  obj{"instance_ref": notices, "action": "call_agent"}, "effects": []string{"observe", "ignore", "wait", "call_agent"}}
	call("rule-engine", "apply_rule", obj{"spec": spec, "request_id": "once"})
	state := call("rule-engine", "get_rule", obj{"rule_id": "reply"})
	if state["state"] != "active" {
		t.Fatalf("not active: %+v", state)
	}
	initial := state["subscription"].(obj)["cursor"]
	sample := obj{"mock": obj{"scope_id": question["scope_id"], "message_id": "sample", "author": author, "reply_to_message_id": question["message_id"], "content": "OK"}}
	preview := call("rule-engine", "preview_rule", obj{"rule": spec, "samples": []obj{sample}})
	if preview["items"].([]any)[0].(obj)["effect"] != "observe" {
		t.Fatal(preview)
	}
	// No new chat event. A checked tail should trigger one private review.
	deadline := time.Now().Add(28 * time.Second)
	for {
		result := call("rule-engine", "list_decisions", obj{"rule_id": "reply"})
		items := result["items"].([]any)
		if len(items) == 1 {
			prior := items[0].(obj)
			ack, _ := prior["receipt"].(obj)
			if ack["state"] == "completed" && prior["evidence"].(obj)["message_id"] == question["message_id"] {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("review: %v %v", result, call("rule-engine", "get_rule", obj{"rule_id": "reply"}))
		}
		time.Sleep(100 * time.Millisecond)
	}
	// A separate group shares the inbox but has no tracked question or author.
	group := question["group"].(obj)
	observe := obj{"rule_id": "group", "purpose_ref": "observe", "enabled": true,
		"source":  obj{"instance_ref": inbox, "event": "message_received", "view_id": "view", "scope_id": group["scope_id"]},
		"params":  obj{"after_position": group["position"], "mention": obj{"issuer": "chat.local", "subject": "alice"}},
		"handler": obj{"builtin": "message", "revision": "1"}, "effects": []string{"ignore", "observe", "wait"}}
	call("rule-engine", "apply_rule", obj{"spec": observe, "request_id": "group-start"})
	if _, err := next.Write([]byte("send\n")); err != nil {
		t.Fatal(err)
	}
	answer := receive()
	var delivered obj
	deadline = time.Now().Add(28 * time.Second)
	for {
		result := call("rule-engine", "list_decisions", obj{"rule_id": "reply"})
		items := result["items"].([]any)
		state = call("rule-engine", "get_rule", obj{"rule_id": "reply"})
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
	for {
		result := call("rule-engine", "list_decisions", obj{"rule_id": "group"})
		items := result["items"].([]any)
		if len(items) == 3 {
			for _, raw := range items {
				item := raw.(obj)
				evidence := item["evidence"].(obj)
				want := "ignore"
				if evidence["message_id"] == answer["group"].(obj)["message_id"] {
					want = "observe"
				}
				if evidence["scope_id"] != group["scope_id"] || evidence["position"].(float64) <= group["position"].(float64) || item["effect"] != want {
					t.Fatalf("group filter: %v", item)
				}
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("group coverage: %v", result)
		}
		time.Sleep(50 * time.Millisecond)
	}
	call("rule-engine", "remove_rule", obj{"rule_id": "group", "expected_revision": 1, "request_id": "group-stop"})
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
	if res := call("rule-engine", "list_rules", obj{}); len(res["items"].([]any)) != 1 {
		t.Fatal(res)
	}
	call("rule-engine", "remove_rule", obj{"rule_id": "reply", "expected_revision": 1, "request_id": "remove"})
}
