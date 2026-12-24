package ois

import (
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Two approved managers, each using its original bundle and project IDs.
// A deployment alias must not become an implicit grant or leak into the
// Host's internal publication lookup.
func TestManagedServiceAliases(t *testing.T) {
	const (
		manager = "workspace-manager"
		project = manager + "-same"
		second  = "--windows-local"
		windows = "windows-local"
		linux   = "linux-151"
	)
	f := testFixture(t, func(cfg *Config) {
		for id, ch := range cfg.Channels {
			ch.ManagedApps = []string{manager}
			ch.ManagementCredentialEnv = ch.CredentialEnv
			ch.ProjectCredentialEnv = "OIS_TEST_CONSUMER"
			cfg.Channels[id] = ch
		}
	})
	managerInfo := fakeApps(manager)[0]
	managerInfo.Exports = &protocol.AppExports{Name: manager, Actions: []string{"exec_command"}}
	managerInfo.Metadata = map[string]any{"capabilities": []string{"loom.workspace.manager.v1"}}
	managerInfo.Publications = []protocol.Publication{{
		ID: project, Revision: "v1", Metadata: map[string]any{"manager_ref": manager, "workspace_id": "same"},
		Members: []protocol.PublishedMember{{Name: "read", App: "filesystem", Action: "exec_command"}},
	}}
	ordinary := fakeApps("browser")[0]
	ordinary.Exports = &protocol.AppExports{Name: "browser", Actions: []string{"exec_command"}}
	denied := fakeApps("private")[0]
	denied.Exports = &protocol.AppExports{Name: "private", Actions: []string{"exec_command"}}
	apps := []protocol.AppInfo{managerInfo, ordinary, denied, fakeApps("filesystem")[0]}
	a := f.connectWithApps(linux, apps)
	b := f.connectWithApps(windows, apps)
	register := func(c *websocket.Conn, apps []protocol.AppInfo) protocol.Frame {
		t.Helper()
		if err := c.WriteJSON(protocol.Frame{Type: "register", Apps: apps}); err != nil {
			t.Fatal(err)
		}
		ack := readTestFrame(t, c)
		if ack.Type != "registered" {
			t.Fatal(ack)
		}
		return ack
	}
	check := func() {
		t.Helper()
		row := f.must("GET", "/api/v1/instances/"+project+second, "secret-admin", nil, 200)
		if row.data["metadata"].(map[string]any)["manager_ref"] != manager+second || row.data["host_id"] != windows {
			t.Fatal(row.raw)
		}
		catalog := f.must("GET", "/api/v1/consumer/instances", "secret-windows", nil, 200)
		if !strings.Contains(catalog.raw, `"id":"`+manager+second+`"`) || strings.Contains(catalog.raw, `"id":"`+manager+`"`) {
			t.Fatal(catalog.raw)
		}
	}
	check()
	f.must("GET", "/api/v1/instances/browser"+second, "secret-admin", nil, 404)
	f.must("GET", "/api/v1/instances/private", "secret-admin", nil, 404)
	f.must("GET", "/api/v1/instances/private"+second, "secret-admin", nil, 404)
	// Remove the first source and force a new registration while the plain
	// name is free, then bring the first source back in reverse order.
	register(a, nil)
	ack := register(b, apps)
	if ack.PublishedApps[manager] != manager || ack.PublishedApps[project] != manager {
		t.Fatal(ack)
	}
	check()
	register(a, apps)
	check()
	if r := f.must("GET", "/api/v1/instances/"+manager, "secret-admin", nil, 200); r.data["host_id"] != linux {
		t.Fatal(r.raw)
	}
	invoke := func(id, revision, token, action, app, local string) {
		t.Helper()
		req := map[string]any{"instance_ref": id, "arguments": map[string]any{}, "action": action,
			"expected_source":   Source{Channel: windows, App: app, Action: "exec_command"},
			"expected_revision": revision}
		result := make(chan reply, 1)
		go func() { result <- f.request("POST", "/api/v1/exec", token, req, nil) }()
		frame := readTestFrame(t, b)
		if frame.Type != "invoke" || frame.App != app || frame.Context.InstanceRef != local || frame.Context.BindingRevision != revision {
			t.Fatal(frame)
		}
		if err := b.WriteJSON(protocol.ResultFrame(frame.CallID, true)); err != nil {
			t.Fatal(err)
		}
		if r := awaitReply(t, result); r.status != 200 {
			t.Fatal(r.raw)
		}
	}
	invoke(manager+second, "", "secret-windows", "exec_command", manager, manager+second)
	invoke(project+second, "v1", "secret-consumer", "read", "filesystem", project)
}
