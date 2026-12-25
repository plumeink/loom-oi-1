package ois

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/oic"
	"github.com/wyw-ai/loom-oi/internal/protocol"
	"gopkg.in/yaml.v3"
)

// A tiny independent worker lets this test exercise real processes, OIC,
// registration, OIS HTTP and on-disk project isolation on every platform.
func TestProjectRuntimeWorker(t *testing.T) {
	if os.Args[len(os.Args)-1] != "workspace-worker" {
		return
	}
	input := bufio.NewScanner(os.Stdin)
	send := json.NewEncoder(os.Stdout)
	var root string
	for input.Scan() {
		var msg protocol.Frame
		if err := json.Unmarshal(input.Bytes(), &msg); err != nil {
			os.Exit(2)
		}
		switch msg.Type {
		case "start":
			root, _ = msg.Config["root"].(string)
			if root == "" {
				os.Exit(3)
			}
			_ = send.Encode(protocol.Frame{Type: "ready", Protocol: 1, Handlers: []string{"probe"}})
		case "invoke":
			body, err := os.ReadFile(filepath.Join(root, "marker"))
			if err != nil {
				os.Exit(4)
			}
			_ = send.Encode(protocol.ResultFrame(msg.CallID, map[string]any{"marker": string(body), "pid": os.Getpid()}))
		}
	}
	os.Exit(0)
}

func TestWorkspaceHTTPManagedInstancesEndToEnd(t *testing.T) {
	const token = "test-local-token"
	const host = "linux-151"
	t.Setenv("OIS_TEST_COMBINED", token)
	f := testFixture(t, func(c *Config) {
		c.Workspaces = WorkspaceConfig{CredentialEnv: "OIS_TEST_COMBINED", ManagementCredentialEnv: "OIS_TEST_COMBINED"}
		c.Server.RequestTimeoutMS = 10000
	})
	dir := t.TempDir()
	write := func(filename string, value any) string {
		t.Helper()
		b, err := yaml.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, filename)
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	type obj = map[string]any
	manifest := write("app.yaml", obj{"version": 1, "app": obj{"code": "probe"}, "workspace": obj{"version": "1", "root_field": "root", "actions": []string{"probe"}},
		"runtime": obj{"command": []string{exe, "-test.run=^TestProjectRuntimeWorker$", "--", "workspace-worker"}},
		"actions": obj{"probe": obj{"description": "Read the project marker", "input_schema": obj{"type": "object"}}}})
	roots := map[string]string{"project-a": t.TempDir(), "project-b": t.TempDir()}
	for label, root := range roots {
		if err := os.WriteFile(filepath.Join(root, "marker"), []byte(label), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := write("oic.yaml", obj{"version": 1, "host": obj{"id": host}, "channel": obj{"id": host},
		"ois":       obj{"url": f.http.URL, "credential_env": "OIS_TEST_LINUX"},
		"state_dir": filepath.Join(dir, "state"), "workspace_manager": obj{"environments": roots, "packages": obj{"probe": manifest}}})
	manager := managerID(host)
	start := func() func() {
		t.Helper()
		h, err := oic.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- h.Run(ctx) }()
		stop := sync.OnceFunc(func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
		t.Cleanup(stop)
		awaitCondition(t, func() bool { return catalogByID(t, f, token)[manager]["ready"] == true })
		return stop
	}
	stop := start()
	manage := func(action, key string, args obj, status int) obj {
		t.Helper()
		request := obj{"instance_ref": manager, "action": action, "expected_source": Source{Channel: host, App: "workspace", Action: action}, "arguments": args, "idempotency_key": key}
		out := f.must("POST", "/api/v1/exec", token, request, status)
		if status != 200 {
			return out.data
		}
		return out.data["result"].(obj)
	}
	if rows := manage("list_workspaces", "", obj{}, 200)["workspaces"].([]any); len(rows) != 0 {
		t.Fatal(rows)
	}
	if packages := manage("list_available_apps", "", obj{}, 200)["apps"].([]any); len(packages) != 1 {
		t.Fatal(packages)
	}
	projects := map[string]string{}
	for _, label := range []string{"project-a", "project-b"} {
		args := obj{"name": label, "environment": label, "apps": []string{"probe"}}
		got := manage("create_workspace", label, args, 200)
		if got["status"] != "ready" {
			t.Fatal(got)
		}
		projects[label] = got["workspace_id"].(string)
		if again := manage("create_workspace", label, args, 200); again["workspace_id"] != projects[label] {
			t.Fatal(again)
		}
		args["name"] = "different"
		manage("create_workspace", label, args, 409)
	}
	if projects["project-a"] == projects["project-b"] {
		t.Fatal(projects)
	}
	if list := manage("list_workspaces", "", obj{"limit": 1}, 200); list["next_cursor"] == nil || len(list["workspaces"].([]any)) != 1 {
		t.Fatal(list)
	}
	bindings := map[string]obj{}
	probe := func(label string) float64 {
		t.Helper()
		wid := projects[label]
		sid := projectID(wid)
		awaitCondition(t, func() bool { return catalogByID(t, f, token)[sid]["ready"] == true })
		row := catalogByID(t, f, token)[sid]
		src := row["actions"].([]any)[0].(obj)["source"]
		req := obj{"instance_ref": sid, "action": "probe", "expected_source": src, "arguments": obj{}, "expected_revision": row["revision"]}
		bindings[label] = req
		result := f.must("POST", "/api/v1/exec", token, req, 200).data["result"].(obj)
		if result["marker"] != label {
			t.Fatal(result)
		}
		return result["pid"].(float64)
	}
	if probe("project-a") == probe("project-b") {
		t.Fatal("two workspaces used the same worker")
	}
	a := projects["project-a"]
	f.must("PUT", "/api/v1/instances/also", "secret-admin", bindings["project-a"], 404)
	if catalogByID(t, f, token)["also"] != nil {
		t.Fatal("manual alias published")
	}
	id := obj{"workspace_id": a}
	current := manage("get_workspace", "", id, 200)
	change := obj{"workspace_id": a, "revision": current["revision"], "changes": obj{"name": "Renamed"}}
	manage("update_workspace", "change1", change, 200)
	manage("update_workspace", "change2", change, 409)
	stop()
	awaitCondition(t, func() bool { return catalogByID(t, f, token)[manager]["ready"] == false })
	start()
	if got := manage("get_workspace", "", id, 200); got["name"] != "Renamed" {
		t.Fatal(got)
	}
	probe("project-b")
	probe("project-a")
	manage("stop_workspace", "stop", id, 200)
	awaitCondition(t, func() bool { return catalogByID(t, f, token)[projectID(a)] == nil })
	manage("start_workspace", "start", id, 200)
	awaitCondition(t, func() bool { return catalogByID(t, f, token)[projectID(a)]["ready"] == true })
	f.must("POST", "/api/v1/exec", token, bindings["project-a"], 409)
	probe("project-a")
	manage("delete_workspace", "delete", id, 200)
	awaitCondition(t, func() bool { return catalogByID(t, f, token)[projectID(a)] == nil })
	if marker, err := os.ReadFile(filepath.Join(roots["project-a"], "marker")); err != nil || string(marker) != "project-a" {
		t.Fatal("project data removed", err)
	}
	probe("project-b")
}
