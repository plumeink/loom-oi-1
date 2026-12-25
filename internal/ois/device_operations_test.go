package ois

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/gorilla/websocket"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

const enrolledDevicesPath = "/api/v1/host/devices"

func TestDeviceOperator(t *testing.T) {
	f := invitationFixture(t, false)
	testDeviceOperator(t, f, f)
}

func TestDeviceOperatorAcrossReplicas(t *testing.T) {
	t.Setenv("OIS_JOIN_TEST", inviteIssuer)
	t.Setenv("OIS_ACCESS_TEST", inviteConsumer)
	t.Setenv("OPERATOR_REDIS", "redis://"+miniredis.RunT(t).Addr())
	db := replicaDatabase(t)
	if os.Getenv("LOOM_TEST_POSTGRES_URL") == "" {
		db += "&_txlock=immediate"
	}
	t.Setenv("OPERATOR_DB", db)
	realm := protocol.ID("devices_")
	cfg := func(c *Config) {
		c.DeviceInvites = &DeviceInviteConfig{
			IssuerEnv: "OIS_JOIN_TEST", ConsumerEnv: "OIS_ACCESS_TEST",
			ManagedApp: "workspace-manager", Capability: projectCapability,
		}
		c.Core = &CoreConfig{Realm: realm, Endpoint: "ois", RedisURLEnv: "OPERATOR_REDIS", DatabaseEnv: "OPERATOR_DB"}
		c.Server.RequestTimeoutMS = 5000
	}
	owner, ingress := testFixture(t, cfg), testFixture(t, cfg)
	testDeviceOperator(t, owner, ingress)
}

func testDeviceOperator(t *testing.T, owner, ingress *fixture) {
	t.Helper()
	body := map[string]string{"subject": inviteSubject}
	invite := ingress.must("POST", invitePath, inviteIssuer, body, 201).data
	host := invite["host_id"].(string)
	path := enrolledDevicesPath + "/" + host + "/actions/"
	instance := invite["instance_id"].(string)
	headers := map[string]string{"Loom-Expected-Instance": instance}
	exchange := "/api/v1/host/pairings/" + invite["pairing_id"].(string) + "/exchange"
	channel := owner.must("POST", exchange, "", map[string]any{"poll_token": invite["poll_token"]}, 200).data
	deviceCredential := channel["token"].(string)

	list := func() map[string]any {
		t.Helper()
		r := ingress.request("POST", enrolledDevicesPath, inviteIssuer, body, headers)
		if r.status != 200 || r.data["instance_id"] != instance || strings.Contains(r.raw, inviteSubject) || strings.Contains(r.raw, deviceCredential) {
			t.Fatalf("invalid device listing: %d", r.status)
		}
		rows := r.data["items"].([]any)
		if len(rows) != 1 {
			t.Fatalf("device count = %d", len(rows))
		}
		return rows[0].(map[string]any)
	}
	if row := list(); row["host"] != host || row["online"] != false || row["managed"] != false {
		t.Fatal(row)
	}
	if r := ingress.request("POST", enrolledDevicesPath, inviteIssuer, map[string]string{"subject": "other"}, headers); r.status != 200 || len(r.data["items"].([]any)) != 0 {
		t.Fatal("other recipient saw device")
	}
	ingress.must("POST", enrolledDevicesPath, inviteIssuer, body, 409)
	for _, token := range []string{"", "secret-admin", deviceCredential, inviteConsumer} {
		if r := ingress.request("POST", enrolledDevicesPath, token, body, headers); r.status != 401 {
			t.Fatal("wrong issuer was accepted", r.status)
		}
	}
	call := func(recipient, action string, args map[string]any) reply {
		return ingress.request("POST", path+action, inviteIssuer, map[string]any{"subject": recipient, "arguments": args}, headers)
	}
	if r := call(inviteSubject, "list_apps", map[string]any{}); r.status != 503 {
		t.Fatal("offline device accepted", r.status)
	}

	tls := httptest.NewTLSServer(owner.s.Handler())
	t.Cleanup(tls.Close)
	dialer := websocket.Dialer{TLSClientConfig: tls.Client().Transport.(*http.Transport).TLSClientConfig}
	conn, _, err := dialer.Dial("wss"+strings.TrimPrefix(tls.URL, "https")+"/api/v1/oic/connect", http.Header{"Authorization": []string{"Bearer " + deviceCredential}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err = conn.WriteJSON(protocol.Frame{Type: "bind", Protocol: 1, HostID: host, ChannelID: host}); err != nil {
		t.Fatal(err)
	}
	if frame := readTestFrame(t, conn); frame.Type != "bound" {
		t.Fatal(frame.Type)
	}
	var extra []protocol.AppInfo
	register := func(actions ...string) {
		t.Helper()
		var apps []protocol.AppInfo
		if len(actions) > 0 {
			app := protocol.AppInfo{App: "oic", Ready: true, Exports: &protocol.AppExports{Name: "oic", Actions: actions}}
			for _, a := range actions {
				app.Actions = append(app.Actions, protocol.ActionInfo{Name: a, Ready: true, InputSchema: map[string]any{"type": "object"}})
			}
			apps = append(apps, app)
		}
		if err := conn.WriteJSON(protocol.Frame{Type: "register", Host: &protocol.HostInfo{ID: host, OS: "windows", Arch: "amd64", Name: "Desk"}, Apps: append(apps, extra...)}); err != nil {
			t.Fatal(err)
		}
		if frame := readTestFrame(t, conn); frame.Type != "registered" {
			t.Fatal(frame.Type)
		}
	}
	register()
	if row := list(); row["online"] != true || row["managed"] != false {
		t.Fatal(row)
	}
	if r := call(inviteSubject, "list_apps", map[string]any{}); r.status != 403 {
		t.Fatalf("unexpected grant without local consent: %d", r.status)
	}
	register("get_host", "list_apps", "plan_install", "update_config", "add_registry")
	if row := list(); row["managed"] != true || row["platform"] != "windows" || row["arch"] != "amd64" || row["name"] != "Desk" || len(row["actions"].([]any)) != 3 {
		t.Fatal(row)
	}
	// Device management must not become a published Service that can be
	// selected by a workspace, agent, or unrelated paired consumer.
	ingress.must("GET", "/api/v1/instances/oic-"+host, "secret-admin", nil, 404)
	ingress.must("POST", "/api/v1/exec", inviteIssuer, body, 403)
	if r := call("another", "list_apps", map[string]any{}); r.status != 404 {
		t.Fatal("wrong recipient could dispatch", r.status)
	}
	if r := call(inviteSubject, "install_app", map[string]any{"plan_id": "gone"}); r.status != 403 {
		t.Fatal("unoffered action exposed", r.status)
	}
	for action, args := range map[string]map[string]any{
		"update_config": {}, "add_registry": {}, "plan_install": {"source": "https://host/app.zip"},
		"search_packages": {"registry": "alternate"}, "upgrade_app": {"name": "fixture", "approve_delegation": "skip"},
	} {
		if r := call(inviteSubject, action, args); r.status != 400 {
			t.Fatalf("unsafe %s accepted: %d", action, r.status)
		}
	}

	replies := make(chan reply, 1)
	go func() {
		replies <- call(inviteSubject, "plan_install", map[string]any{"source": "app/lab/fixture", "version": "1.0.0"})
	}()
	frame := readTestFrame(t, conn)
	if frame.Type != "invoke" || frame.App != "oic" || frame.Action != "plan_install" || frame.Input["source"] != "app/lab/fixture" ||
		frame.Context.AccessIdentity != "oic-manager:device:"+host || frame.Context.InstanceRef != "oic-"+host {
		t.Fatalf("invalid operator dispatch: %+v", frame)
	}
	if err := conn.WriteJSON(protocol.ResultFrame(frame.CallID, map[string]any{"plan_id": "p1"})); err != nil {
		t.Fatal(err)
	}
	if r := awaitReply(t, replies); r.status != 200 || r.data["instance_id"] != instance || r.data["result"].(map[string]any)["plan_id"] != "p1" {
		t.Fatalf("invalid operator response: %d %s", r.status, r.raw)
	}
	// Authorization is an issuer decision, not a property of the package,
	// registration metadata, or the remote Host's own claims.
	type obj = map[string]any
	instanceRef := protocol.DeviceInstanceRef(host, "active")
	app := fakeApps("active")[0]
	app.Package = "fixture"
	app.DevicePublisher = "lab"
	app.DeviceRevision = "release-a"
	app.Exports = &protocol.AppExports{Name: instanceRef, Actions: []string{"exec_command"}}
	app.Metadata = obj{"enrollment_subject": "forged", "device_app": true, "capabilities": []string{"loom.oic.v1"}}
	show := func(apps ...protocol.AppInfo) {
		extra = apps
		register("plan_install", "install_app", "remove_instance")
	}
	check := func(want bool) {
		t.Helper()
		reply := ingress.must("GET", "/api/v1/consumer/instances", inviteConsumer, nil, 200)
		rows := reply.data["instances"].([]any)
		if !want {
			if len(rows) != 0 {
				t.Fatal("unexpected service", rows)
			}
			return
		}
		if len(rows) != 1 {
			t.Fatal("missing consumer service", rows)
		}
		row := rows[0].(obj)
		meta := row["metadata"].(obj)
		if row["revision"] != app.DeviceBindingRevision() || row["revision"] == "" {
			t.Fatal("missing or outdated device revision", row)
		}
		if row["id"] != instanceRef || row["ready"] != true || row["channel"] != host || row["host_id"] != host || meta["enrollment_subject"] != inviteSubject || meta["device_app"] != true || meta["instance"] != "active" || meta["publisher"] != "lab" || meta["package"] != "fixture" || meta["capabilities"] != nil || len(row["actions"].([]any)) != 1 {
			t.Fatal(row)
		}
	}
	show(app)
	check(false)
	raw := strings.Repeat("a", 64)
	digest := strings.Repeat("b", 64)
	go func() {
		replies <- call(inviteSubject, "plan_install", obj{"source": "app/lab/fixture", "instance": obj{"name": "active"}, "version": "1", "sha256": digest})
	}()
	frame = readTestFrame(t, conn)
	payload := obj{"plan_id": raw, "host": host, "channel": host, "sha256": digest, "version": "1",
		"packages":  []obj{{"name": "fixture", "registry": obj{"publisher": "lab", "kind": "app", "package": "fixture"}, "actions": []string{"exec_command", "write_stdin"}}},
		"instances": []obj{{"instance_id": "active", "package": "fixture", "exports": app.Exports}}}
	if err := conn.WriteJSON(protocol.ResultFrame(frame.CallID, payload)); err != nil {
		t.Fatal(err)
	}
	// Starting the instance alone does not give the enrollment consumer access.
	if first := awaitReply(t, replies); first.status != 200 || first.data["result"].(obj)["plan_id"] != raw {
		t.Fatalf("unexpected grant without consent: %s", first.raw)
	}
	go func() { replies <- call(inviteSubject, "install_app", obj{"plan_id": raw}) }()
	frame = readTestFrame(t, conn)
	show(app)
	if err := conn.WriteJSON(protocol.ResultFrame(frame.CallID, obj{"installed": true})); err != nil {
		t.Fatal(err)
	}
	if r := awaitReply(t, replies); r.status != 200 {
		t.Fatal(r.raw)
	}
	owner.s.mu.RLock()
	registered := owner.s.state.Published[instanceRef].DeviceApp
	owner.s.mu.RUnlock()
	if !registered {
		t.Fatal("ready instance missing from operator catalog")
	}
	check(false)
	go func() {
		replies <- call(inviteSubject, "plan_install", obj{"source": "app/lab/fixture", "instance": obj{"name": "active"}, "version": "1", "sha256": digest, "grant": true})
	}()
	frame = readTestFrame(t, conn)
	if _, forwarded := frame.Input["grant"]; forwarded {
		t.Fatal("grant reached device")
	}
	if err := conn.WriteJSON(protocol.ResultFrame(frame.CallID, payload)); err != nil {
		t.Fatal(err)
	}
	preview := awaitReply(t, replies)
	if preview.status != 200 {
		t.Fatal(preview.raw)
	}
	key := preview.data["result"].(obj)["plan_id"].(string)
	if !strings.HasPrefix(key, devicePlanPrefix) {
		t.Fatal("not sealed")
	}
	check(false)
	if r := call(inviteSubject, "install_app", obj{"plan_id": key + "0"}); r.status != 403 {
		t.Fatal("changed plan accepted", r.status)
	}
	go func() { replies <- call(inviteSubject, "install_app", obj{"plan_id": key}) }()
	frame = readTestFrame(t, conn)
	if frame.Input["plan_id"] != raw {
		t.Fatal("incorrect plan dispatched")
	}
	broader := app
	broader.Exports = &protocol.AppExports{Name: instanceRef, Actions: []string{"exec_command", "write_stdin"}}
	show(broader)
	check(false)
	show(app)
	if err := conn.WriteJSON(protocol.ResultFrame(frame.CallID, obj{"installed": true})); err != nil {
		t.Fatal(err)
	}
	if r := awaitReply(t, replies); r.status != 200 {
		t.Fatal(r.raw)
	}
	check(true)
	execBody := obj{"expected_source": Source{Channel: host, App: "active", Action: "exec_command"}, "instance_ref": instanceRef, "action": "exec_command", "arguments": obj{}}
	ingress.must("POST", "/api/v1/exec", inviteConsumer, execBody, 409)
	execBody["expected_revision"] = app.DeviceBindingRevision()
	ingress.must("POST", "/api/v1/exec", inviteIssuer, execBody, 403)
	ingress.must("POST", "/api/v1/exec", "other", execBody, 401)
	go func() { replies <- ingress.request("POST", "/api/v1/exec", inviteConsumer, execBody, nil) }()
	frame = readTestFrame(t, conn)
	if frame.App != "active" || frame.Action != "exec_command" || frame.Context.InstanceRef != instanceRef || frame.Context.BindingRevision != app.DeviceBindingRevision() {
		t.Fatal("incorrect device invocation", frame)
	}
	if err := conn.WriteJSON(protocol.ResultFrame(frame.CallID, obj{"done": true})); err != nil {
		t.Fatal(err)
	}
	if r := awaitReply(t, replies); r.status != 200 {
		t.Fatal(r.raw)
	}
	show()
	check(false)
	show(broader)
	check(false)
	show(app)
	check(true)
	app.DeviceRevision = "release-b"
	show(app)
	check(true)
	ingress.must("POST", "/api/v1/exec", inviteConsumer, execBody, 409)
	execBody["expected_revision"] = app.DeviceBindingRevision()
	for i := range app.Actions {
		app.Actions[i].Revision = "action-v2"
	}
	show(app)
	check(true)
	ingress.must("POST", "/api/v1/exec", inviteConsumer, execBody, 409)
	show()
	go func() { replies <- call(inviteSubject, "remove_instance", obj{"instance_id": "active"}) }()
	frame = readTestFrame(t, conn)
	if err := conn.WriteJSON(protocol.ResultFrame(frame.CallID, obj{"removed": "active"})); err != nil {
		t.Fatal(err)
	}
	if r := awaitReply(t, replies); r.status != 200 {
		t.Fatal(r.raw)
	}
	show(app)
	check(false)
	register()
	if r := call(inviteSubject, "list_apps", map[string]any{}); r.status != 403 {
		t.Fatalf("revoked grant still available: %d", r.status)
	}
}
