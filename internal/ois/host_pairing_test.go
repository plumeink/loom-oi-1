package ois

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestHostPairingPollRevocation(t *testing.T) {
	f := testFixture(t, nil)
	const base = "/api/v1/host/pairings"
	p := f.must("POST", base, "", map[string]string{"host_id": "revoked"}, 201).data
	path := base + "/" + p["pairing_id"].(string)
	poll := map[string]any{"poll_token": p["poll_token"]}
	f.must("POST", path+"/approve", "secret-admin", map[string]any{"code": p["code"]}, 200)
	f.must("POST", path+"/exchange", "", poll, 200)
	f.must("DELETE", "/api/v1/channels/revoked", "secret-admin", nil, 204)
	f.must("POST", path+"/exchange", "", poll, 410)
}

func TestHostPairingAndPublication(t *testing.T) {
	f := testFixture(t, nil)
	const root = "/api/v1/host/pairings"
	p := f.must("POST", root, "", map[string]string{"host_id": "dev-machine", "name": "Test"}, 201).data
	path := root + "/" + p["pairing_id"].(string)
	exchange := map[string]any{"poll_token": p["poll_token"]}
	f.must("POST", path+"/exchange", "", exchange, 202)
	choice := map[string]any{"code": p["code"], "management_actions": []string{"get_host"}}
	f.must("POST", path+"/approve", "secret-consumer", choice, 401)
	f.must("POST", path+"/approve", "secret-admin", choice, 200)
	device := f.must("POST", path+"/exchange", "", exchange, 200).data
	if f.must("POST", path+"/exchange", "", exchange, 200).data["token"] != device["token"] {
		t.Fatal("lost response changed device identity")
	}
	token := device["token"].(string)
	c := f.dial("dev-machine", "dev-machine", token)
	if r := readTestFrame(t, c); r.Type != "bound" {
		t.Fatalf("bind %+v", r)
	}
	app := func(id string, actions ...string) protocol.AppInfo {
		a := protocol.AppInfo{App: id, Ready: true, Exports: &protocol.AppExports{Name: id, Actions: actions}}
		for _, action := range actions {
			a.Actions = append(a.Actions, protocol.ActionInfo{Name: action, Ready: true, InputSchema: map[string]any{"type": "object"}})
		}
		return a
	}
	browser := app("browser", "open")
	browser.Metadata = map[string]any{"capabilities": []string{"loom.oic.v1"}}
	apps := []protocol.AppInfo{app("oic", "get_host", "uninstall_app"), browser, app("unapproved", "foo")}
	register := func() {
		t.Helper()
		if err := c.WriteJSON(protocol.Frame{Type: "register", Apps: apps}); err != nil {
			t.Fatal(err)
		}
		if r := readTestFrame(t, c); r.Type != "registered" {
			t.Fatalf("registration %+v", r)
		}
	}
	register()
	const list = "/api/v1/consumer/instances"
	r := f.must("GET", list, "", nil, 200)
	if strings.Contains(r.raw, "oic-dev-machine") || strings.Contains(r.raw, "browser") {
		t.Fatal("leaked protected services")
	}
	mgmt := f.must("GET", "/api/v1/instances/oic-dev-machine", "secret-admin", nil, 200)
	if !strings.Contains(mgmt.raw, "loom.oic.v1") || strings.Contains(mgmt.raw, "uninstall_app") {
		t.Fatal(mgmt.raw)
	}
	if strings.Contains(f.must("GET", "/api/v1/instances/"+testRef("dev-machine", "browser"), "secret-admin", nil, 200).raw, "loom.oic.v1") {
		t.Fatal("spoofed capability")
	}
	f.must("GET", "/api/v1/instances/"+testRef("dev-machine", "unapproved"), "secret-admin", nil, 200)
	cp := f.must("POST", "/api/v1/consumer/pairings", "", nil, 201).data
	f.must("POST", "/pair/"+cp["id"].(string)+"/approve", "secret-admin", map[string]any{"user_code": cp["user_code"], "instances": []string{"oic-dev-machine"}}, 200)
	grant := f.must("POST", "/api/v1/consumer/pairings/"+cp["id"].(string)+"/token", "", map[string]any{"device_code": cp["device_code"]}, 200).data
	creds := grant["access_token"].(string)
	if r := f.must("GET", list, creds, nil, 200); !strings.Contains(r.raw, "oic-dev-machine") || strings.Contains(r.raw, "browser") {
		t.Fatalf("bad grant %s", r.raw)
	}
	body := map[string]any{"instance_ref": "oic-dev-machine", "action": "get_host", "arguments": map[string]any{}, "expected_source": Source{Channel: "dev-machine", App: "oic", Action: "get_host"}}
	responses := make(chan reply, 1)
	go func() { responses <- f.request("POST", "/api/v1/exec", creds, body, nil) }()
	frame := readTestFrame(t, c)
	if !strings.HasPrefix(frame.Context.AccessIdentity, "oic-manager:paired:") {
		t.Fatal("missing management identity")
	}
	c.WriteJSON(protocol.Frame{Type: "result", CallID: frame.CallID, Result: json.RawMessage(`{"id":"dev-machine"}`)})
	if r := <-responses; r.status != 200 {
		t.Fatalf("exec %s", r.raw)
	}
	apps = apps[1:]
	register()
	f.must("POST", "/api/v1/exec", creds, body, 404)
}
