package ois

import (
	"maps"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestAdminWorkspaceConfirmation(t *testing.T) {
	for _, mode := range []string{"file", "sqlite"} {
		t.Run(mode, func(t *testing.T) {
			testAdminWorkspaceConfirmation(t, invitationFixture(t, mode == "sqlite"))
		})
	}
}

func testAdminWorkspaceConfirmation(t *testing.T, f *fixture) {
	const admin = "secret-admin"
	const manager = "workspace-manager"
	const project = manager + "-one"
	const catalog = "/api/v1/consumer/services"
	invite := f.must("POST", invitePath, inviteIssuer, map[string]string{"subject": inviteSubject}, 201).data
	host := invite["host_id"].(string)
	exchange := "/api/v1/host/pairings/" + invite["pairing_id"].(string) + "/exchange"
	device := f.must("POST", exchange, "", map[string]any{"poll_token": invite["poll_token"]}, 200).data
	key := device["token"].(string)
	path := "/api/v1/channels/" + host + "/workspace-binding"
	for _, token := range []string{"", key, inviteConsumer} {
		f.must("GET", path, token, nil, 401)
		f.must("POST", path, token, nil, 401)
	}
	f.must("GET", path, inviteIssuer, nil, 403)
	f.must("GET", path, admin, nil, 404)
	dial := func() *websocket.Conn {
		t.Helper()
		c := f.dial(host, host, key)
		if r := readTestFrame(t, c); r.Type != "bound" {
			t.Fatal("device bind failed")
		}
		return c
	}
	c := dial()
	app := fakeApps(manager)[0]
	app.Package = "workspace"
	app.Service = &protocol.ServiceDeclaration{Name: manager, Actions: []string{"exec_command"}, AutoPublish: true}
	app.Actions[1].Name = "directory_info"
	read := protocol.PublishedMember{Name: "read", App: "files-1", Action: "exec_command"}
	write := protocol.PublishedMember{Name: "write", App: "files-1", Action: "write_stdin"}
	inspect := protocol.PublishedMember{Name: "directory_info", App: manager, Action: "directory_info"}
	register := func(wid, revision string, members ...protocol.PublishedMember) {
		t.Helper()
		p := protocol.Publication{ID: project, Revision: revision, Members: members, Metadata: map[string]any{
			"workspace_id": wid, "manager_service": manager, "binding_revision": revision,
			"capabilities": []string{projectCapability},
		}}
		other := protocol.Publication{ID: manager + "-two", Revision: revision, Members: []protocol.PublishedMember{write}, Metadata: map[string]any{"capabilities": []string{projectCapability}}}
		app.Publications = []protocol.Publication{p, other}
		if err := c.WriteJSON(protocol.Frame{Type: "register", Apps: []protocol.AppInfo{app, fakeApps("files-1")[0], fakeApps("files-2")[0]}}); err != nil {
			t.Fatal(err)
		}
		if r := readTestFrame(t, c); r.Type != "registered" {
			t.Fatal("registration failed")
		}
	}
	visible := func(yes bool) {
		t.Helper()
		services := f.must("GET", catalog, inviteConsumer, nil, 200).data["services"].([]any)
		if !yes && len(services) != 0 || yes && (len(services) != 1 || services[0].(map[string]any)["id"] != project) {
			t.Fatal("unexpected Service grant", services)
		}
	}
	register("one", "r1", read, write)
	visible(true)
	register("one", "r2", read, inspect)
	visible(false)
	review := f.must("GET", path, admin, nil, 200).data
	if review["active"] != false || review["confirmable"] != true || review["old_revision"] != "r1" || review["new_revision"] != "r2" ||
		review["workspace_id"] != "one" || review["service"] != project || len(review["new_members"].([]any)) != 2 {
		t.Fatal(review)
	}
	input := map[string]any{"service": project, "old_revision": "r1", "new_revision": "r2", "review_id": review["review_id"]}
	for k := range input {
		bad := maps.Clone(input)
		delete(bad, k)
		f.must("POST", path, admin, bad, 400)
		bad[k] = "changed"
		f.must("POST", path, admin, bad, 409)
	}
	register("other", "r2", read, inspect)
	f.must("POST", path, admin, input, 409)
	register("one", "r2", read, inspect, write)
	f.must("POST", path, admin, input, 409) // same revision, different members
	register("one", "r2", read, inspect, protocol.PublishedMember{Name: "new", App: "files-2", Action: "exec_command"})
	if f.must("GET", path, admin, nil, 200).data["confirmable"] != false {
		t.Fatal("expanded child set was confirmable")
	}
	register("one", "r2", read, protocol.PublishedMember{Name: "admin", App: manager, Action: "exec_command"})
	f.must("POST", path, admin, input, 409)
	register("one", "r2", read, inspect)
	visible(false)
	f.must("POST", path, admin, input, 200)
	visible(true)
	f.must("POST", path, admin, input, 409)
	if f.must("GET", path, admin, nil, 200).data["active"] != true {
		t.Fatal("approval inactive")
	}
	register("other", "r2", read, inspect)
	visible(false)
	// A rollback cannot restore previously removed write access.
	register("one", "r1", read, write)
	visible(false)
	if f.must("GET", path, admin, nil, 200).data["confirmable"] != false {
		t.Fatal("write permission was expandable")
	}
	f.s.Close()
	f.http.Close()
	s, err := New(f.config)
	if err != nil {
		t.Fatal(err)
	}
	f = &fixture{t: t, s: s, http: httptest.NewServer(s.Handler()), config: f.config}
	t.Cleanup(func() { s.Close(); f.http.Close() })
	c = dial()
	register("one", "r2", read, inspect)
	visible(true)
}
