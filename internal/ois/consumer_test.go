package ois

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestContainerBridgeForHostOnlyLoopbackPort(t *testing.T) {
	f := testFixture(t, nil)
	probe := func(target, peer string, headers map[string]string) int {
		req := httptest.NewRequest("POST", target, nil)
		req.RemoteAddr = peer
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		f.s.Handler().ServeHTTP(w, req)
		return w.Code
	}
	local := "http://127.0.0.1:25100/api/v1/consumer/pairings"
	peer := "172.18.0.1:3000"
	if got := probe(local, peer, nil); got != 403 {
		t.Fatalf("default bridge = %d", got)
	}
	f.s.cfg.Server.HostLoopbackPeer = "172.18.0.1"
	if got := probe(local, peer, nil); got != 201 {
		t.Fatalf("trusted host bridge = %d", got)
	}
	if got := probe(local, "172.18.0.2:3000", map[string]string{"X-Forwarded-For": "172.18.0.1"}); got != 403 {
		t.Fatalf("other peer = %d", got)
	}
	if got := probe("http://public.example/api/v1/consumer/pairings", peer, map[string]string{"X-Forwarded-Host": "localhost"}); got != 403 {
		t.Fatalf("remote Host = %d", got)
	}
	if got := probe(local, peer, map[string]string{"Origin": "http://other.example"}); got != 403 {
		t.Fatalf("foreign origin = %d", got)
	}
	if got := probe("http://127.0.0.1:25100/pair/fake/approve", peer, nil); got != 401 {
		t.Fatalf("bridge bypassed admin = %d", got)
	}
}

func TestConsumerPairingDiscoveryApprovalAndExecution(t *testing.T) {
	f := testFixture(t, func(c *Config) {
		c.Services = map[string]Service{"public": {Actions: []ServiceAction{}}, "private-other": {Actions: []ServiceAction{}, Access: Access{CredentialEnv: "OIS_TEST_CONSUMER"}}}
	})
	manifest := f.must("GET", "/.well-known/loom-oi", "", nil, 200).data
	if manifest["product"] != "loom-oi" || manifest["protocol"] != "loom-oi-connect.v1" || manifest["instance_id"] == "" {
		t.Fatal(manifest)
	}
	path := "/api/v1/consumer/services"
	unauth := f.must("GET", path, "", nil, 200)
	if unauth.data["requires_pairing"] != true || strings.Contains(unauth.raw, "private-other") || !strings.Contains(unauth.raw, "public") {
		t.Fatal(unauth.raw)
	}
	p := f.must("POST", "/api/v1/consumer/pairings", "", map[string]any{}, 201).data
	verify := p["verification_path"].(string)
	tokenPath := "/api/v1/consumer/pairings/" + p["id"].(string) + "/token"
	exchange := map[string]any{"device_code": p["device_code"]}
	if got := f.must("GET", verify, "", nil, 200); !strings.Contains(got.header.Get("Content-Type"), "text/html") || strings.Contains(got.raw, p["device_code"].(string)) || strings.Contains(got.raw, p["user_code"].(string)) {
		t.Fatal("bad verification form")
	}
	f.must("GET", verify+"/services", "", nil, 401)
	f.must("POST", tokenPath, "", exchange, 202)
	f.must("POST", tokenPath, "", map[string]any{"device_code": "wrong"}, 401)
	approval := map[string]any{"user_code": "wrong", "services": []string{"workbench"}}
	f.must("POST", verify+"/approve", "secret-admin", approval, 400)
	approval["user_code"] = p["user_code"]
	otherOrigin := f.request("POST", verify+"/approve", "secret-admin", approval, map[string]string{"Origin": "https://not-oi.example"})
	if otherOrigin.status != 403 {
		t.Fatal(otherOrigin.raw)
	}
	f.must("POST", verify+"/approve", "secret-consumer", approval, 401)
	g := f.must("POST", verify+"/approve", "secret-admin", approval, 200).data
	f.must("POST", verify+"/approve", "secret-admin", approval, 409)
	bearer := f.must("POST", tokenPath, "", exchange, 200).data["access_token"].(string)
	if f.must("POST", tokenPath, "", exchange, 200).data["access_token"] != bearer {
		t.Fatal("exchange retry issued a second grant")
	}
	granted := f.must("GET", path, bearer, nil, 200)
	if granted.data["requires_pairing"] != false || len(granted.data["services"].([]any)) != 2 || !strings.Contains(granted.raw, "public") || strings.Contains(granted.raw, "private-other") || !strings.Contains(granted.raw, "inputSchema") || strings.Contains(granted.raw, "OIS_TEST_") {
		t.Fatal(granted.raw)
	}
	f.must("GET", "/api/v1/services", bearer, nil, 403)
	_, publicIdentity, accessErr := f.s.accessedServiceLocked("public", bearer, false, false)
	if publicIdentity != "anonymous:public" || accessErr != nil {
		t.Fatal("paired public invocation lost anonymous identity", publicIdentity, accessErr)
	}
	init := f.request("POST", "/mcp/workbench", bearer, rpc(1, "initialize", map[string]any{"protocolVersion": protocol.MCPVersion, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "consumer", "version": "1"}}), map[string]string{"Accept": "application/json, text/event-stream"})
	if init.status != 200 || init.header.Get("Mcp-Session-Id") == "" {
		t.Fatal(init.raw)
	}
	req := map[string]any{"service": "private-other", "action": "none", "arguments": map[string]any{}}
	f.must("POST", "/api/v1/exec", bearer, req, 403)
	req["service"] = "workbench"
	req["action"] = "linux_exec_command"
	req["expected_source"] = Source{Channel: "other", App: "shell", Action: "exec_command"}
	if r := f.must("POST", "/api/v1/exec", bearer, req, 409); r.data["call_id"] != nil {
		t.Fatal(r.raw)
	}
	delete(req, "expected_source")
	if r := f.request("POST", "/api/v1/exec", bearer, req, map[string]string{"Loom-Expected-Instance": "old"}); r.status != 409 {
		t.Fatal(r.raw)
	}
	ch := f.connect("linux-151")
	defer ch.Close()
	done := make(chan reply, 1)
	go func() { done <- f.request("POST", "/api/v1/exec", bearer, req, nil) }()
	frame := readTestFrame(t, ch)
	if frame.App != "bash" || frame.Action != "exec_command" || !strings.HasPrefix(frame.Context.AccessIdentity, "paired:") {
		t.Fatal(frame)
	}
	if err := ch.WriteJSON(protocol.ResultFrame(frame.CallID, map[string]any{"ok": true})); err != nil {
		t.Fatal(err)
	}
	if r := awaitReply(t, done); r.status != 200 || r.data["call_id"] != frame.CallID {
		t.Fatal(r.raw)
	}

	disk, err := os.ReadFile(f.s.cfg.Server.DataFile)
	if err != nil || strings.Contains(string(disk), bearer) || strings.Contains(string(disk), p["device_code"].(string)) {
		t.Fatal("plaintext credential persisted")
	}
	next, err := New(f.config)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if next.state.InstanceID != manifest["instance_id"] || !next.state.ConsumerGrants[secretDigest(bearer)].permits("workbench", Access{CredentialEnv: "OIS_TEST_CONSUMER"}) {
		t.Fatal("lost identity/grant at restart")
	}
	f.must("DELETE", "/api/v1/consumer/grants/"+g["grant_id"].(string), "secret-admin", nil, 204)
	f.must("GET", path, bearer, nil, 401)
	f.must("POST", "/api/v1/exec", bearer, map[string]any{"service": "public", "action": "none", "arguments": map[string]any{}}, 401)
	f.must("POST", tokenPath, "", exchange, 410)
}

func TestConsumerPairingExpiryLocalApprovalAndCatalogReadiness(t *testing.T) {
	f := testFixture(t, func(c *Config) {
		c.Admin.TokenEnv = ""
		c.Services = map[string]Service{"offline": {Actions: []ServiceAction{{Name: "read", Source: Source{Channel: "windows-local", App: "unknown", Action: "read"}}}}}
	})
	r := f.must("GET", "/api/v1/consumer/services", "", nil, 200)
	if !strings.Contains(r.raw, `"ready":false`) || !strings.Contains(r.raw, `"actions":[]`) {
		t.Fatal(r.raw)
	}
	p := f.must("POST", "/api/v1/consumer/pairings", "", nil, 201).data
	page := p["verification_path"].(string)
	f.must("GET", page+"/services", "", nil, 401)
	key, err := os.ReadFile(f.s.cfg.Server.DataFile + ".pairing-key")
	if err != nil {
		t.Fatal(err)
	}
	f.must("GET", page+"/services", strings.TrimSpace(string(key)), nil, 200)
	// A remote HTTP peer cannot redeem a device code, including one spoofing a proxy header.
	req := httptest.NewRequest("POST", "http://ois.example/api/v1/consumer/pairings", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	w := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	f.s.mu.Lock()
	f.s.pairings[p["id"].(string)].expires = time.Now().Add(-time.Second)
	f.s.mu.Unlock()
	f.must("GET", page, "", nil, 410)
	f.must("POST", "/api/v1/consumer/pairings/"+p["id"].(string)+"/token", "", map[string]any{"device_code": p["device_code"]}, 410)

	// An already-persisted v2 data file gains an ID once on upgrade.
	saved, err := os.ReadFile(f.s.cfg.Server.DataFile)
	if err != nil {
		t.Fatal(err)
	}
	var legacy map[string]any
	if err = json.Unmarshal(saved, &legacy); err != nil {
		t.Fatal(err)
	}
	delete(legacy, "instance_id")
	saved, err = json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(f.s.cfg.Server.DataFile, saved, 0600); err != nil {
		t.Fatal(err)
	}
	restored, err := New(f.config)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	again, err := New(f.config)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if restored.state.InstanceID == "" || restored.state.InstanceID != again.state.InstanceID {
		t.Fatal("instance id not stable")
	}
}

func TestConsumerHostLabelsOnlyOnProtectedActions(t *testing.T) {
	f := testFixture(t, func(c *Config) {
		c.VMCPS["public"] = VMCP{Tools: []string{"linux_exec_command"}}
	})
	f.connect("linux-151")
	f.connect("windows-local")
	path := "/api/v1/consumer/services"
	anonymous := f.must("GET", path, "", nil, 200)
	if strings.Contains(anonymous.raw, "host_name") || strings.Contains(anonymous.raw, "host_os") {
		t.Fatal("anonymous discovery included device display metadata")
	}
	discovery := f.must("GET", path, "secret-consumer", nil, 200)
	count := 0
	for _, item := range discovery.data["services"].([]any) {
		service := item.(map[string]any)
		for _, member := range service["actions"].([]any) {
			action := member.(map[string]any)
			if service["id"] == "public" {
				if action["host_name"] != nil || action["host_os"] != nil {
					t.Fatal("public action exposed private host fields")
				}
				continue
			}
			if action["host_name"] != action["host"] || action["host_os"] == nil {
				t.Fatal("wrong action label", action["name"])
			}
			count++
		}
	}
	if count != 4 {
		t.Fatal("expected labels for four authorized actions", count)
	}
}
