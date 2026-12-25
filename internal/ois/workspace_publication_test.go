package ois

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func workspaceManagerApp() protocol.AppInfo {
	app := protocol.AppInfo{App: "workspace", Package: "workspace", Ready: true, Workspace: &protocol.WorkspaceRole{Role: "manager"}}
	for _, name := range []string{"list_workspaces", "get_workspace", "list_available_apps", "create_workspace", "update_workspace", "start_workspace", "stop_workspace", "delete_workspace", "unrelated_action"} {
		app.Actions = append(app.Actions, protocol.ActionInfo{Name: name, Ready: true, InputSchema: map[string]any{"type": "object"}})
	}
	return app
}

func workspaceMemberApp(wid, code string, names ...string) protocol.AppInfo {
	app := protocol.AppInfo{App: "wi_" + wid + "_" + code, Package: code, Ready: true,
		Workspace: &protocol.WorkspaceRole{Role: "member", WorkspaceID: wid, Name: "Test project", Alias: wid, RootID: secretDigest("root-" + wid), Revision: "gen-1"}}
	for _, name := range names {
		app.Actions = append(app.Actions, protocol.ActionInfo{Name: name, Ready: true, InputSchema: map[string]any{"type": "object"}})
	}
	return app
}

func catalogByID(t *testing.T, f *fixture, bearer string) map[string]map[string]any {
	t.Helper()
	rows := f.must("GET", workspaceCatalogPath, bearer, nil, 200).data["instances"].([]any)
	out := map[string]map[string]any{}
	for _, raw := range rows {
		row := raw.(map[string]any)
		id := row["id"].(string)
		if out[id] != nil {
			t.Fatalf("duplicate service %q", id)
		}
		out[id] = row
	}
	return out
}

func executeProjectCall(t *testing.T, f *fixture, ch *websocket.Conn, bearer string, request map[string]any) protocol.Frame {
	t.Helper()
	done := make(chan reply, 1)
	go func() { done <- f.request("POST", "/api/v1/exec", bearer, request, nil) }()
	frame := readTestFrame(t, ch)
	if frame.Type != "invoke" || frame.Context.InstanceRef != request["instance_ref"] {
		t.Fatal(frame)
	}
	if err := ch.WriteJSON(protocol.ResultFrame(frame.CallID, map[string]bool{"ok": true})); err != nil {
		t.Fatal(err)
	}
	if got := awaitReply(t, done); got.status != 200 || got.data["call_id"] != frame.CallID {
		t.Fatal(got)
	}
	return frame
}

func TestManagerGrantIsOptInAndScopedToOneHost(t *testing.T) {
	f := testFixture(t, nil)
	host := "linux-151"
	mid := managerID(host)
	manager := workspaceManagerApp()
	ch := f.connectWithApps(host, []protocol.AppInfo{manager})
	if public := f.must("GET", workspaceCatalogPath, "", nil, 200); strings.Contains(public.raw, mid) || public.data["workspace_pairing"] != true {
		t.Fatal(public.raw)
	}
	pair := f.must("POST", "/api/v1/consumer/pairings", "", nil, 201).data
	path := pair["verification_path"].(string)
	scopes := f.must("GET", path+"/instances", "secret-admin", nil, 200).data
	if managers := scopes["workspace_managers"].([]any); len(managers) != 1 || managers[0] != mid {
		t.Fatal(scopes)
	}
	approval := map[string]any{"user_code": pair["user_code"], "instances": []string{mid}}
	f.must("POST", path+"/approve", "secret-admin", approval, 400)
	delete(approval, "instances")
	approval["workspace_managers"] = []string{managerID("windows-local")}
	f.must("POST", path+"/approve", "secret-admin", approval, 400)
	approval["workspace_managers"] = []string{mid}
	g := f.must("POST", path+"/approve", "secret-admin", approval, 200).data
	bearer := f.must("POST", "/api/v1/consumer/pairings/"+pair["id"].(string)+"/token", "", map[string]any{"device_code": pair["device_code"]}, 200).data["access_token"].(string)
	f.connectWithApps("windows-local", []protocol.AppInfo{manager})
	rows := catalogByID(t, f, bearer)
	row := rows[mid]
	if len(rows) != 1 || row["host"] != host || row["ready"] != true || row["metadata"].(map[string]any)["capabilities"].([]any)[0] != managerCapability || len(row["actions"].([]any)) != 8 {
		t.Fatal(rows)
	}
	req := map[string]any{"instance_ref": mid, "action": "list_workspaces", "arguments": map[string]any{}, "idempotency_key": "request-1"}
	f.must("POST", "/api/v1/exec", bearer, req, 400)
	req["expected_source"] = Source{Channel: host, App: manager.App, Action: "list_workspaces"}
	frame := executeProjectCall(t, f, ch, bearer, req)
	if !strings.HasPrefix(frame.Context.AccessIdentity, "workspace-manager:paired:") || frame.Context.IdempotencyKey != "request-1" {
		t.Fatal(frame)
	}
	updateApps(t, ch, []protocol.AppInfo{manager, workspaceMemberApp("ws_a", "filesystem", "read_file")})
	if rows := catalogByID(t, f, bearer); len(rows) != 1 || rows[mid] == nil {
		t.Fatal(rows)
	}
	req["instance_ref"] = managerID("windows-local")
	f.must("POST", "/api/v1/exec", bearer, req, 403)
	f.must("DELETE", "/api/v1/instances/workbench", "secret-admin", nil, 404)
	if rows := catalogByID(t, f, bearer); len(rows) != 1 {
		t.Fatal("attempt to delete a binding revoked manager grant")
	}
	f.must("DELETE", "/api/v1/consumer/grants/"+g["grant_id"].(string), "secret-admin", nil, 204)
	f.must("GET", workspaceCatalogPath, bearer, nil, 401)
}

func TestProjectPublicationAndFixedInstanceDispatch(t *testing.T) {
	t.Setenv("MANAGE_TEST_PROJECTS", "management-secret")
	t.Setenv("EXEC_TEST_PROJECTS", "exec-secret")
	f := testFixture(t, func(c *Config) {
		c.Workspaces = WorkspaceConfig{CredentialEnv: "EXEC_TEST_PROJECTS", ManagementCredentialEnv: "MANAGE_TEST_PROJECTS"}
	})
	const host = "linux-151"
	manager := workspaceManagerApp()
	a, b := workspaceMemberApp("ws_a", "reader", "read"), workspaceMemberApp("ws_b", "reader", "read")
	ext := workspaceMemberApp("ws_a", "extension", "inspect")
	ch := f.connectWithApps(host, []protocol.AppInfo{manager})
	if rows := catalogByID(t, f, "exec-secret"); len(rows) != 0 {
		t.Fatal(rows)
	}
	directory := f.must("GET", workspaceCatalogPath, "exec-secret", nil, 200)
	live := directory.data["workspace_hosts"].([]any)[0].(map[string]any)
	if live["host"] != host || live["channel"] != host || live["ready"] != true || strings.Contains(directory.raw, managerID(host)) {
		t.Fatal(directory.raw)
	}
	if got := f.must("GET", workspaceCatalogPath, "", nil, 200); got.data["workspace_hosts"] != nil {
		t.Fatal(got.raw)
	}
	updateApps(t, ch, []protocol.AppInfo{manager, a, b, ext})
	aid, bid := projectID("ws_a"), projectID("ws_b")
	rows := catalogByID(t, f, "exec-secret")
	if len(rows) != 2 || len(rows[aid]["actions"].([]any)) != 2 || len(rows[bid]["actions"].([]any)) != 1 {
		t.Fatal(rows)
	}
	if row := rows[aid]; row["metadata"].(map[string]any)["workspace_id"] != "ws_a" || row["metadata"].(map[string]any)["manager_ref"] != managerID(host) || row["metadata"].(map[string]any)["capabilities"].([]any)[0] != projectCapability {
		t.Fatal(row)
	}
	if mgmt := catalogByID(t, f, "management-secret"); len(mgmt) != 1 || mgmt[managerID(host)] == nil {
		t.Fatal(mgmt)
	}
	f.must("DELETE", "/api/v1/instances/"+aid, "secret-admin", nil, 404)
	f.must("DELETE", "/api/v1/instances/"+managerID(host), "secret-admin", nil, 404)
	selection := workspaceSelection{Ref: "ws_a", Revision: rows[aid]["revision"].(string)}
	req := map[string]any{"instance_ref": aid, "action": "read", "arguments": map[string]any{}, "expected_revision": selection.Revision, "expected_source": Source{Channel: host, App: b.App, Action: "read"}}
	f.must("POST", "/api/v1/exec", "exec-secret", req, 409)
	req["expected_source"] = Source{Channel: host, App: a.App, Action: "read"}
	f.must("POST", "/api/v1/exec", "management-secret", req, 401)
	frame := executeProjectCall(t, f, ch, "exec-secret", req)
	if frame.App != a.App || !strings.HasPrefix(frame.Context.AccessIdentity, "workspace:"+a.Workspace.RootID+":consumer:") {
		t.Fatal(frame)
	}
	a.Workspace.Name = "New title"
	ext.Workspace.Name = "New title"
	updateApps(t, ch, []protocol.AppInfo{manager, a, b, ext})
	if got := catalogByID(t, f, "exec-secret")[aid]; got["revision"] != selection.Revision || got["name"] != "New title" {
		t.Fatal(got)
	}
	broken := workspaceMemberApp("ws_a", "extra", "read")
	broken.Workspace.Name = "New title"
	updateApps(t, ch, []protocol.AppInfo{manager, a, b, ext, broken})
	if got := catalogByID(t, f, "exec-secret")[aid]["actions"].([]any); len(got) != 1 || got[0].(map[string]any)["name"] != "inspect" {
		t.Fatal(got)
	}
	updateApps(t, ch, []protocol.AppInfo{manager, a, b})
	f.must("POST", "/api/v1/exec", "exec-secret", req, 409)
	updateApps(t, ch, []protocol.AppInfo{manager, b})
	if got := catalogByID(t, f, "exec-secret"); len(got) != 1 || got[bid] == nil {
		t.Fatal(got)
	}
	f.must("POST", "/api/v1/exec", "exec-secret", req, 404)
	updateApps(t, ch, []protocol.AppInfo{manager, a, b, ext})
	ch.Close()
	awaitCondition(t, func() bool { return catalogByID(t, f, "exec-secret")[aid]["ready"] == false })
	restarted, err := New(f.config)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	resumed := &fixture{t: t, s: restarted, http: httptest.NewServer(restarted.Handler()), config: f.config}
	defer resumed.http.Close()
	if got := catalogByID(t, resumed, "exec-secret")[aid]; got["ready"] != false || len(got["actions"].([]any)) != 0 {
		t.Fatal(got)
	}
	resumed.must("POST", "/api/v1/exec", "exec-secret", req, 409)
	resumed.connectWithApps(host, []protocol.AppInfo{manager, a, b, ext})
	if got := catalogByID(t, resumed, "exec-secret"); len(got) != 2 || got[aid]["revision"] != selection.Revision {
		t.Fatal(got)
	}
}
