package oic

import (
	"context"
	"github.com/wyw-ai/loom-oi/internal/protocol"
	"os"
	"path/filepath"
	"testing"
)

func TestV2PublisherAndDynamicRegistration(t *testing.T) {
	h, path, _ := newFixture(t, nil)
	h.config.LocalOnly = true
	app := fixtureDefinition(t)
	app.Version = 2
	app.Actions = nil
	app.Events = map[string]EventDefinition{"received": {Schema: map[string]any{"type": "object", "properties": map[string]any{"message": map[string]any{"type": "string"}}, "required": []any{"message"}}}}
	writeYAML(t, path, app)
	if _, err := h.Load(path); err != nil {
		t.Fatal(err)
	}
	info := registeredApps(h)["fixture"]
	if !info.Ready || len(info.Events) != 1 || info.Events[0].Name != "received" || len(info.Actions) != 0 {
		t.Fatal(info)
	}
	w := h.apps["fixture"].workers["root"]
	request := func(f protocol.Frame) protocol.Frame {
		f.CallID = protocol.ID("req_")
		return w.queueRequest(f)()
	}
	publish := protocol.Frame{Type: "publish", Event: "received", Payload: map[string]any{"message": 3}}
	if r := request(publish); r.Error == nil || r.Error.Code != "INVALID_ARGUMENT" {
		t.Fatal(r)
	}
	publish.Payload["message"] = "hi"
	if r := request(publish); r.Error == nil || r.Error.Code != "CHANNEL_UNAVAILABLE" {
		t.Fatal(r)
	}
	snapshot := protocol.Frame{Type: "register_actions", Actions: []protocol.ActionInfo{{Name: "echo", Description: "test", Revision: "a", InputSchema: map[string]any{"type": "object"}}}}
	r := resultMap(t, request(snapshot))
	if r["registered"] != true || r["published"] != false {
		t.Fatal(r)
	}
	f := fixtureFrame("before", "echo")
	if r := h.Invoke(context.Background(), f); r.Error == nil || r.Error.Code != "REVISION_CONFLICT" {
		t.Fatal(r)
	}
	f.Context.ActionRevision = "a"
	f.CallID = "ok"
	if out := resultMap(t, h.Invoke(context.Background(), f)); out["pid"] == nil {
		t.Fatal(out)
	}
	snapshot.Actions[0].Description = "edited"
	if r := request(snapshot); r.Error == nil || r.Error.Code != "REVISION_CONFLICT" {
		t.Fatal(r)
	}
	snapshot.Actions[0].Revision = "b"
	resultMap(t, request(snapshot))
	f.CallID = "after"
	if r := h.Invoke(context.Background(), f); r.Error == nil || r.Error.Code != "REVISION_CONFLICT" {
		t.Fatal(r)
	}
	snapshot.Actions = nil
	resultMap(t, request(snapshot))
	if registeredApps(h)["fixture"].Actions == nil || len(registeredApps(h)["fixture"].Actions) > 0 {
		t.Fatal("snapshot failed to withdraw action")
	}
}

func TestDelegatedInstancesAndPublications(t *testing.T) {
	h, _ := newDeviceTest(t)
	for _, name := range []string{"parent", "child", "third"} {
		root := t.TempDir()
		app := fixtureDefinition(t)
		app.App.Code = name
		path := filepath.Join(root, "app.yaml")
		writeYAML(t, path, app)
		p := mustLocal(t, h, "plan_install", map[string]any{"source": path})
		mustLocal(t, h, "install_app", map[string]any{"plan_id": p["plan_id"]})
		if e := os.Remove(path); e != nil {
			t.Fatal(e)
		}
	}
	mustLocal(t, h, "create_instance", map[string]any{"package": "parent", "name": "manager"})
	mustLocal(t, h, "start_instance", map[string]any{"instance_id": "manager"})
	w := h.apps["manager"].workers["root"]
	request := func(action string, in map[string]any) protocol.Frame {
		return w.queueRequest(protocol.Frame{Type: "request", CallID: protocol.ID("app_"), Action: action, Input: in, Target: "host", App: "forged"})()
	}
	if r := request("list_apps", nil); r.Error == nil || r.Error.Code != "ACCESS_DENIED" {
		t.Fatal(r)
	}
	h.config.Management.InstanceManagers = map[string]InstanceManagerGrant{"manager": {Package: "parent", SHA256: h.device.Packages["parent"].SHA256, Packages: []string{"child"}, Publish: true}}
	if r := request("create_instance", map[string]any{"package": "third", "name": "evil"}); r.Error == nil {
		t.Fatal(r)
	}
	if r := request("install_app", nil); r.Error == nil {
		t.Fatal(r)
	}
	resultMap(t, request("create_instance", map[string]any{"package": "child", "name": "one"}))
	in := map[string]any{"instance_id": "one"}
	resultMap(t, request("start_instance", in))
	if _, err := h.LocalManage(context.Background(), "stop_instance", in); err == nil {
		t.Fatal("delegated instance taken over")
	}
	publication := map[string]any{"id": "instance_ref", "name": "example", "revision": "1", "members": []any{map[string]any{"name": "hello", "app": "one", "action": "echo"}}}
	resultMap(t, request("apply_publication", publication))
	if pubs := registeredApps(h)["manager"].Publications; len(pubs) != 1 || pubs[0].Members[0].App != "one" {
		t.Fatal(pubs)
	}
	publication["revision"] = "2"
	publication["members"] = []any{map[string]any{"name": "attack", "app": "oic", "action": "get_host"}}
	if r := request("apply_publication", publication); r.Error == nil {
		t.Fatal(r)
	}
	resultMap(t, request("stop_instance", in))
	if len(registeredApps(h)["manager"].Publications) != 0 {
		t.Fatal("orphan publication")
	}
	resultMap(t, request("withdraw_publication", map[string]any{"id": "instance_ref"}))
	resultMap(t, request("remove_instance", in))
}

func TestPublicationAckSeparatesInstanceFromProjection(t *testing.T) {
	app := &loadedApp{publications: map[string]protocol.Publication{"project": {ID: "project"}}}
	published := map[string]string{"project": "manager", "inst-a": "another"}
	if app.confirmedInstance("manager", published) {
		t.Fatal("a project or another instance was mistaken for the manager")
	}
	published["inst-b"] = "manager"
	if !app.confirmedInstance("manager", published) {
		t.Fatal("missing instance acknowledgment")
	}
}
