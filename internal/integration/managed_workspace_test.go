package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func (d deviceTrial) catalog(token string) []map[string]any {
	d.t.Helper()
	req, e := http.NewRequest("GET", d.server.URL+"/api/v1/consumer/instances", nil)
	if e != nil {
		d.t.Fatal(e)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, e := d.server.Client().Do(req)
	if e != nil {
		d.t.Fatal(e)
	}
	defer res.Body.Close()
	var out struct{ Instances []map[string]any }
	if e = json.NewDecoder(res.Body).Decode(&out); e != nil || res.StatusCode != 200 {
		d.t.Fatal(e, res.StatusCode)
	}
	return out.Instances
}

func TestDeviceWorkspaceBundle(t *testing.T) {
	bundle := os.Getenv("OIC_TEST_WORKSPACE_BUNDLE")
	if bundle == "" {
		t.Skip("set OIC_TEST_WORKSPACE_BUNDLE to a release bundle.yaml")
	}
	root := filepath.Join(t.TempDir(), "projects")
	d := pairDeviceTrial(t)
	manage := func(action string, input map[string]any) map[string]any {
		t.Helper()
		x, e := d.host.LocalManage(context.Background(), action, input)
		if e != nil {
			t.Fatal(action, e)
		}
		return x.(map[string]any)
	}
	preview := manage("plan_install", map[string]any{"source": bundle, "inputs": map[string]any{"name": "project-a", "root": root, "apps": "filesystem,shell,skills", "read_only": false}})
	commit := map[string]any{"plan_id": preview["plan_id"]}
	manage("install_app", commit)
	const manager = "workspace-manager"
	d.waitFor(manager)
	key := d.grant(manager)
	query := func(action string, args map[string]any) map[string]any {
		if args == nil {
			args = map[string]any{}
		}
		return d.call(key, manager, manager, action, args)
	}
	list := query("list_workspaces", nil)
	all := list["workspaces"].([]any)
	if len(all) != 1 {
		t.Fatal(list)
	}
	a := all[0].(map[string]any)
	b := query("create_workspace", map[string]any{"name": "project-b", "environment": "projects", "directory": "b", "apps": []any{"filesystem", "shell", "skills"}})
	for _, item := range []map[string]any{a, b} {
		if item["status"] != "ready" || item["binding_revision"] == "" {
			t.Fatal(item)
		}
	}
	sid := func(w map[string]any) string { return manager + "-" + w["workspace_id"].(string) }
	first, second := sid(a), sid(b)
	token := d.grant(first, second)
	renamed := query("update_workspace", map[string]any{"workspace_id": b["workspace_id"], "revision": b["revision"], "changes": map[string]any{"name": "renamed-project-b"}})
	if renamed["binding_revision"] != b["binding_revision"] || renamed["name"] != "renamed-project-b" {
		t.Fatalf("rename changed the binding or failed: %v", renamed)
	}
	rows := d.catalog(token)
	if len(rows) != 2 {
		t.Fatal(rows)
	}
	run := func(instance, action string, input map[string]any) map[string]any {
		t.Helper()
		for _, row := range rows {
			if row["id"] != instance {
				continue
			}
			if row["ready"] != true || len(row["actions"].([]any)) != 12 || row["revision"] == nil || row["metadata"].(map[string]any)["manager_ref"] != manager {
				t.Fatal(row)
			}
			for _, item := range row["actions"].([]any) {
				member := item.(map[string]any)
				if member["name"] != action {
					continue
				}
				result := d.post("/api/v1/exec", token, map[string]any{"instance_ref": instance, "action": action, "arguments": input, "expected_source": member["source"], "expected_revision": row["revision"]})
				value, ok := result["result"].(map[string]any)
				if !ok {
					t.Fatal(result["error"])
				}
				return value
			}
		}
		t.Fatal("instance or member missing", instance, action)
		return nil
	}
	for index, svc := range []string{first, second} {
		cmd := fmt.Sprintf("echo test%d > shared.txt", index)
		if runtime.GOOS == "windows" {
			cmd = fmt.Sprintf("Set-Content -Path shared.txt -Value test%d", index)
		}
		t.Log(run(svc, "exec_command", map[string]any{"cmd": cmd, "yield_time_ms": 3000}))
		run(svc, "list_skills", map[string]any{})
	}
	for index, svc := range []string{first, second} {
		text := run(svc, "read_file", map[string]any{"path": "shared.txt"})
		if !strings.Contains(fmt.Sprint(text), fmt.Sprintf("test%d", index)) {
			t.Fatal(text)
		}
	}
	// Mutations are reconciled against the app's own project state.
	query("delete_workspace", map[string]any{"workspace_id": a["workspace_id"], "revision": a["revision"]})
	manage("install_app", commit)
	in := map[string]any{"instance_id": manager}
	manage("stop_instance", in)
	manage("start_instance", in)
	d.waitFor(manager)
	key = d.grant(manager)
	deadline := time.Now().Add(10 * time.Second)
	for {
		left := query("list_workspaces", nil)["workspaces"].([]any)
		if len(left) != 1 || left[0].(map[string]any)["workspace_id"] != b["workspace_id"] {
			t.Fatal(left)
		}
		if left[0].(map[string]any)["status"] == "ready" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("retained project not ready", left)
		}
		time.Sleep(80 * time.Millisecond)
	}
	if _, e := os.Stat(filepath.Join(root, "shared.txt")); e != nil {
		t.Fatal("project files should survive deletion", e)
	}
}
