package oic

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/apps/workspace"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func managerFixture(t *testing.T, initial *workspace.Selection) (*Host, string, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "projects"), 0700); err != nil {
		t.Fatal(err)
	}
	def := fixtureDefinition(t)
	def.Workspace = &WorkspacePackage{RootField: "project", Actions: []string{"echo"}, Version: "1"}
	writeYAML(t, filepath.Join(dir, "fixture.yaml"), def)
	def.App.Code = "broken"
	def.Runtime["command"] = []any{"./missing-executable"}
	writeYAML(t, filepath.Join(dir, "broken.yaml"), def)
	var cfg Config
	cfg.Version = 1
	cfg.Host.ID = "host"
	cfg.Channel.ID = "channel"
	cfg.OIS.URL = "https://127.0.0.1:1"
	cfg.WorkspaceManager = &workspace.Config{
		Environments: map[string]string{"local": "projects"},
		Packages:     map[string]string{"fixture": "fixture.yaml", "broken": "broken.yaml", "missing": "absent.yaml"},
		Default:      initial,
	}
	if initial != nil {
		cfg.WorkspaceManager.LegacyProject = "default"
	}
	config := filepath.Join(dir, "oic.yaml")
	writeYAML(t, config, cfg)
	return restoredHost(t, config), config, filepath.Join(dir, "projects")
}

func restoredHost(t *testing.T, config string) *Host {
	h, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	h.restore()
	return h
}
func managementFrame(action, key string, input map[string]any) protocol.Frame {
	return protocol.Frame{Type: "invoke", CallID: protocol.ID("test-"), App: "workspace", Action: action, Input: input,
		Context: protocol.Context{InstanceRef: "mgr", AccessIdentity: "workspace-manager:paired:grant:mgr", IdempotencyKey: key}}
}
func manage(t *testing.T, h *Host, action, key string, input map[string]any) map[string]any {
	t.Helper()
	f := h.Invoke(context.Background(), managementFrame(action, key, input))
	if f.Error != nil {
		t.Fatal(action, f.Error)
	}
	return resultMap(t, f)
}
func createArgs(name string) map[string]any {
	return map[string]any{"name": name, "environment": "local", "directory": name, "apps": []any{"fixture"}}
}
func registeredApps(h *Host) map[string]protocol.AppInfo {
	h.mu.RLock()
	defer h.mu.RUnlock()
	m := map[string]protocol.AppInfo{}
	for _, a := range h.registrationLocked([]string{protocol.FormatJSON}).Apps {
		m[a.App] = a
	}
	return m
}
func instanceID(view map[string]any) string {
	return view["instances"].([]any)[0].(map[string]any)["instance_id"].(string)
}
func TestManagedLifecycleAndIsolation(t *testing.T) {
	h, config, dir := managerFixture(t, nil)
	apps := registeredApps(h)
	if len(apps) != 1 || apps["workspace"].Package != "workspace" || apps["workspace"].Workspace.Role != "manager" || len(apps["workspace"].Actions) != 8 {
		t.Fatal("bad empty registration", apps)
	}
	if len(manage(t, h, "list_workspaces", "", nil)["workspaces"].([]any)) != 0 {
		t.Fatal("expected empty manager")
	}
	available := manage(t, h, "list_available_apps", "", nil)
	if len(available["apps"].([]any)) != 2 || len(available["errors"].(map[string]any)) != 1 {
		t.Fatal(available)
	}
	one := manage(t, h, "create_workspace", "create-one", createArgs("one"))
	two := manage(t, h, "create_workspace", "create-two", createArgs("two"))
	replay := manage(t, h, "create_workspace", "create-one", createArgs("one"))
	if one["workspace_id"] != replay["workspace_id"] || one["workspace_id"] == two["workspace_id"] || one["status"] != "ready" || two["status"] != "ready" {
		t.Fatal(one, two, replay)
	}
	a, b := instanceID(one), instanceID(two)
	apps = registeredApps(h)
	if len(apps) != 3 || a == b || apps[a].Package != "fixture" || apps[b].Package != "fixture" || len(apps[a].Actions) != 1 || apps[a].Workspace.RootID == apps[b].Workspace.RootID {
		t.Fatal(apps)
	}
	if wire, _ := json.Marshal(apps); strings.Contains(string(wire), t.Name()) {
		t.Fatal("registration disclosed execution path")
	}
	invoke := func(host *Host, id, root string) protocol.Frame {
		f := fixtureFrame(protocol.ID("call-"), "echo")
		f.App = id
		f.Context.AccessIdentity = "workspace:" + root + ":paired:user:workbench"
		return host.Invoke(context.Background(), f)
	}
	first := resultMap(t, invoke(h, a, apps[a].Workspace.RootID))
	second := resultMap(t, invoke(h, b, apps[b].Workspace.RootID))
	for project, res := range map[string]map[string]any{"one": first, "two": second} {
		path, _ := filepath.EvalSymlinks(filepath.Join(dir, project))
		if res["config"].(map[string]any)["project"] != path {
			t.Fatalf("bad instance root %s %v", path, res)
		}
	}
	if first["pid"] == second["pid"] {
		t.Fatal("same worker")
	}
	if err := invoke(h, b, apps[a].Workspace.RootID).Error; err == nil || err.Code != "WORKSPACE_MISMATCH" {
		t.Fatal(err)
	}
	page := manage(t, h, "list_workspaces", "", map[string]any{"limit": 1})
	next := manage(t, h, "list_workspaces", "", map[string]any{"cursor": page["next_cursor"]})
	if len(next["workspaces"].([]any)) != 1 || next["next_cursor"] != nil {
		t.Fatal(next)
	}
	id := map[string]any{"workspace_id": one["workspace_id"]}
	rename := map[string]any{"workspace_id": one["workspace_id"], "revision": one["revision"], "changes": map[string]any{"name": "renamed"}}
	updated := manage(t, h, "update_workspace", "rename", rename)
	if updated["alias"] != "one" || updated["binding_revision"] != one["binding_revision"] || updated["revision"] == one["revision"] || resultMap(t, invoke(h, a, apps[a].Workspace.RootID))["pid"] != first["pid"] {
		t.Fatal(updated)
	}
	if err := h.Invoke(context.Background(), managementFrame("update_workspace", "stale", rename)).Error; err == nil || err.Code != "REVISION_CONFLICT" {
		t.Fatal(err)
	}
	updated = manage(t, h, "update_workspace", "extend", map[string]any{"workspace_id": one["workspace_id"], "revision": updated["revision"], "changes": map[string]any{"apps": []any{"fixture", "broken"}}})
	if updated["status"] != "partial" || updated["error"] == nil || updated["binding_revision"] == one["binding_revision"] {
		t.Fatal(updated)
	}
	if resultMap(t, invoke(h, a, registeredApps(h)[a].Workspace.RootID))["pid"] != first["pid"] {
		t.Fatal("unaffected worker restarted")
	}
	if err := invoke(h, a, apps[a].Workspace.RootID).Error; err == nil {
		t.Fatal("old binding accepted")
	}
	if err := h.Unload(a); err == nil {
		t.Fatal("bypassed workspace lifecycle")
	}
	if stopped := manage(t, h, "stop_workspace", "stop", id); stopped["status"] != "stopped" || len(registeredApps(h)) != 2 {
		t.Fatal(stopped)
	}
	if err := h.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	h = restoredHost(t, config)
	if len(registeredApps(h)) != 2 || registeredApps(h)[b].Workspace == nil {
		t.Fatal("wrong restore set")
	}
	if v := manage(t, h, "start_workspace", "start", id); v["status"] != "partial" || instanceID(v) != a {
		t.Fatal(v)
	}
	if v := manage(t, h, "create_workspace", "create-one", createArgs("one")); v["workspace_id"] != one["workspace_id"] {
		t.Fatal(v)
	}
	manage(t, h, "delete_workspace", "delete", id)
	if _, err := os.Stat(filepath.Join(dir, "one")); err != nil {
		t.Fatal(err)
	}
	replacement := manage(t, h, "create_workspace", "new-one", createArgs("one"))
	if replacement["workspace_id"] == one["workspace_id"] || instanceID(replacement) == a {
		t.Fatal("identity reused")
	}
	if replay := manage(t, h, "delete_workspace", "delete", id); replay["status"] != "deleted" || len(registeredApps(h)) != 3 {
		t.Fatal(replay)
	}
}

func TestManagedGrantsRetryAndBootstrap(t *testing.T) {
	h, config, dir := managerFixture(t, &workspace.Selection{Name: "default", Environment: "local", Apps: []string{"fixture"}})
	rows := manage(t, h, "list_workspaces", "", nil)["workspaces"].([]any)
	if len(rows) != 1 {
		t.Fatalf("expected a default workspace %v %s", rows, h.Status().LastError)
	}
	project := rows[0].(map[string]any)
	claim := registeredApps(h)[instanceID(project)].Workspace
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil || claim == nil || claim.LegacyRootID != legacyRootID(h.config, canonical) || claim.LegacyProject != "default" {
		t.Fatalf("no exact legacy root claim for original bootstrap: %+v, %v", claim, err)
	}
	reject := func(f protocol.Frame, code string) {
		t.Helper()
		e := h.Invoke(context.Background(), f).Error
		if e == nil || e.Code != code {
			t.Fatalf("expected %s, got %v", code, e)
		}
	}
	f := managementFrame("list_workspaces", "", nil)
	f.Context.AccessIdentity = "paired:grant:mgr"
	reject(f, "ACCESS_DENIED")
	f = fixtureFrame("plain", "echo")
	f.App = instanceID(project)
	reject(f, "WORKSPACE_MISMATCH")
	for key, val := range map[string]any{"directory": "../outside", "environment": "other", "apps": []any{"missing"}, "alias": "x/y", "unexpected": true} {
		in := createArgs("new")
		in[key] = val
		reject(managementFrame("create_workspace", "", in), "INVALID_ARGUMENT")
	}
	if _, err := os.Stat(filepath.Join(dir, "..", "outside")); !os.IsNotExist(err) {
		t.Fatal("escaped environment")
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "junction")); err == nil {
		in := createArgs("new")
		in["directory"] = "junction/escape"
		reject(managementFrame("create_workspace", "", in), "INVALID_ARGUMENT")
	}
	created := manage(t, h, "create_workspace", "key", createArgs("new"))
	if other := registeredApps(h)[instanceID(created)].Workspace; other.LegacyRootID != "" || other.LegacyProject != "" {
		t.Fatal("new project claimed legacy identity")
	}
	move := func(directory string) {
		project = manage(t, h, "update_workspace", "", map[string]any{
			"workspace_id": project["workspace_id"], "revision": project["revision"], "changes": map[string]any{"directory": directory},
		})
		role := registeredApps(h)[instanceID(project)].Workspace
		if role.LegacyProject != "" || role.LegacyRootID != "" || role.RootID == claim.RootID {
			t.Fatal("moved project retained old binding", role)
		}
	}
	move("moved")
	move("")
	reject(managementFrame("create_workspace", "key", createArgs("other")), "IDEMPOTENCY_CONFLICT")
	reject(managementFrame("create_workspace", "other", createArgs("new")), "ALIAS_CONFLICT")
	for _, v := range []map[string]any{created, project} {
		manage(t, h, "delete_workspace", "", map[string]any{"workspace_id": v["workspace_id"]})
	}
	if err := h.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	h = restoredHost(t, config)
	if rows := manage(t, h, "list_workspaces", "", nil)["workspaces"].([]any); len(rows) != 0 {
		t.Fatal("deleted default recreated", rows)
	}
}

func TestManagedPackageInstallRecoveryAndRemoval(t *testing.T) {
	h, config, _ := managerFixture(t, nil)
	dir := filepath.Dir(config)
	def := fixtureDefinition(t)
	def.App.Code = "addon"
	manifest := filepath.Join(dir, "addon.yaml")
	writeYAML(t, manifest, def)
	if _, err := h.Install(manifest); err == nil {
		t.Fatal("allowed a package with no workspace declaration")
	}
	if _, err := h.Install(filepath.Join(dir, "fixture.yaml")); err == nil {
		t.Fatal("operator config was overridden")
	}
	def.Workspace = &WorkspacePackage{Version: "2", RootField: "directory", Actions: []string{"echo"}}
	writeYAML(t, manifest, def)
	for range 2 {
		pkg, err := h.Install(manifest)
		if err != nil || pkg.Code != "addon" || pkg.Version != "2" || len(registeredApps(h)) != 1 {
			t.Fatal("install must not load a singleton", pkg, err)
		}
	}
	if _, err := h.Packages(); err != nil {
		t.Fatal(err)
	}
	if available := manage(t, h, "list_available_apps", "", nil); len(available["apps"].([]any)) != 3 {
		t.Fatal("new package not discovered", available)
	}
	args := createArgs("project")
	args["apps"] = []any{"fixture", "addon"}
	project := manage(t, h, "create_workspace", "setup", args)
	id := map[string]any{"workspace_id": project["workspace_id"]}
	if project["status"] != "ready" || len(registeredApps(h)) != 3 {
		t.Fatal(project)
	}
	oldInstance := project["instances"].([]any)[1].(map[string]any)["instance_id"]
	if err := os.Remove(manifest); err != nil {
		t.Fatal(err)
	}
	partial := manage(t, h, "start_workspace", "missing", id)
	if partial["status"] != "partial" || partial["error"] == nil || len(registeredApps(h)) != 2 {
		t.Fatal("lost diagnostic or retained missing package", partial)
	}
	if err := h.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	h = restoredHost(t, config)
	writeYAML(t, manifest, def)
	recovered := manage(t, h, "start_workspace", "repair", id)
	if recovered["status"] != "ready" || recovered["instances"].([]any)[1].(map[string]any)["instance_id"] != oldInstance || len(registeredApps(h)) != 3 {
		t.Fatal("lost installation or instance", recovered)
	}
	manage(t, h, "stop_workspace", "stop", id)
	if err := h.Uninstall("addon"); err == nil {
		t.Fatal("uninstalled a package used by stopped workspace")
	}
	manage(t, h, "delete_workspace", "delete", id)
	if err := h.Uninstall("addon"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(manifest); err != nil {
		t.Fatal("uninstall deleted package data", err)
	}
	if available := manage(t, h, "list_available_apps", "", nil); len(available["apps"].([]any)) != 2 {
		t.Fatal("removed package still offered", available)
	}
}
