package integration

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
	"gopkg.in/yaml.v3"
)

// Use packaged workers and two distinct, versioned copies of their manifests.
// The CLI has no manual Registry, publisher credential or local package path.
func TestDeviceRegistryUpgrade(t *testing.T) {
	cli, reg := os.Getenv("OIC_TEST_BINARY"), os.Getenv("OIC_TEST_REGISTRY_APP")
	bundle, worker := os.Getenv("OIC_TEST_WORKSPACE_BUNDLE"), os.Getenv("OIC_TEST_CODE_MODE")
	if cli == "" || reg == "" || bundle == "" || worker == "" {
		t.Skip("set OIC_TEST_BINARY, OIC_TEST_REGISTRY_APP, OIC_TEST_WORKSPACE_BUNDLE and OIC_TEST_CODE_MODE")
	}
	type obj = map[string]any
	t.Setenv("OI_UPGRADE_PUBLISHER", "publisher-channel")
	t.Setenv("OI_UPGRADE_DEVICE", "device-channel")
	t.Setenv("OI_UPGRADE_READ", "catalog-reader")
	t.Setenv("OI_UPGRADE_AUTHOR", "local-author")
	d, ca := testOIS(t, `device_registry: {channel: publisher, app: registry, credential_env: OI_UPGRADE_READ}
channels:
  publisher: {expected_host_id: publisher, credential_env: OI_UPGRADE_PUBLISHER}
  canfuu-windows:
    expected_host_id: canfuu-windows
    credential_env: OI_UPGRADE_DEVICE
    project_credential_env: OI_UPGRADE_AUTHOR
    management_credential_env: OI_UPGRADE_AUTHOR
    managed_apps: [workspace-manager]
instance_grants:
  - {channel: publisher, app: registry, access: {credential_env: OI_UPGRADE_READ}, actions: [search_packages,resolve_package]}
  - {channel: canfuu-windows, app: code-mode, access: {credential_env: OI_UPGRADE_AUTHOR}, actions: [execute]}
`)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	config := func(channel, credential string) string {
		path := filepath.Join(t.TempDir(), "oic.yaml")
		data, err := yaml.Marshal(obj{
			"version": 1, "host": obj{"id": channel}, "channel": obj{"id": channel},
			"ois": obj{"url": d.server.URL, "name": "office", "credential_env": credential, "ca_file": ca},
		})
		check(err)
		check(os.WriteFile(path, data, 0600))
		return path
	}
	d.host, _ = startConnectedDevice(t, config("publisher", "OI_UPGRADE_PUBLISHER"), "office")
	artifacts := t.TempDir()
	issuer := httptest.NewServer(http.FileServer(http.Dir(artifacts)))
	t.Cleanup(issuer.Close)
	instance := obj{"name": "registry", "config": obj{
		"source": "office", "state_dir": t.TempDir(), "artifact_origins": []any{issuer.URL},
		"publishers": obj{"consumer:publisher:OI_PUBLISHER": "official"},
	}}
	p, err := d.host.LocalManage(t.Context(), "plan_install", obj{"source": reg, "instance": instance})
	check(err)
	_, err = d.host.LocalManage(t.Context(), "install_app", obj{"plan_id": p.(obj)["plan_id"]})
	check(err)
	d.waitFor("registry")
	publish := func(dir, name, version string, packages []any) obj {
		t.Helper()
		action, kind := "publish_package", "app"
		manifest := obj{"name": name, "platform": runtime.GOOS, "arch": runtime.GOARCH, "version": version}
		if packages != nil {
			action, kind = "publish_bundle", "bundle"
			manifest["packages"] = packages
		}
		path := filepath.Join(dir, kind+".yaml")
		data, err := os.ReadFile(path)
		check(err)
		var definition obj
		check(yaml.Unmarshal(data, &definition))
		definition[kind].(obj)["version"] = version
		if name == "code-mode" {
			definition["exports"] = obj{"actions": []string{"execute"}}
		}
		data, err = yaml.Marshal(definition)
		check(err)
		check(os.WriteFile(path, data, 0600))
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		check(z.AddFS(os.DirFS(dir)))
		check(z.Close())
		sum := fmt.Sprintf("%x", sha256.Sum256(buf.Bytes()))
		check(os.WriteFile(filepath.Join(artifacts, sum+".zip"), buf.Bytes(), 0600))
		ref := obj{"store": "releases", "file_id": sum, "size_bytes": buf.Len(), "sha256": sum}
		r := d.host.Invoke(t.Context(), protocol.Frame{
			CallID: protocol.ID("release_"), App: "registry", Action: action,
			Context: protocol.Context{InstanceRef: "publisher", AccessIdentity: "consumer:publisher:OI_PUBLISHER"},
			Input:   obj{"manifest": manifest, "artifact_ref": obj{"url": issuer.URL + "/" + sum + ".zip", "file_ref": ref}},
		})
		if r.Error != nil {
			t.Fatal(r.Error)
		}
		return obj{"name": name, "version": version, "publisher": "official", "sha256": sum}
	}
	ws, code := t.TempDir(), t.TempDir()
	check(os.CopyFS(ws, os.DirFS(filepath.Dir(bundle))))
	manifest, err := os.ReadFile("../../apps/code-mode/app.yaml")
	check(err)
	check(os.WriteFile(filepath.Join(code, "app.yaml"), manifest, 0600))
	exe, err := os.ReadFile(worker)
	check(err)
	check(os.WriteFile(filepath.Join(code, "loom-code-mode"+filepath.Ext(worker)), exe, 0700))
	const initial, next = "1.9.0", "1.10.0"
	for _, version := range []string{initial, next} {
		var packages []any
		for _, name := range []string{"workspace", "filesystem", "shell", "skills"} {
			packages = append(packages, publish(filepath.Join(ws, "apps", name), name, version, nil))
		}
		publish(ws, "workspace", version, packages)
		publish(code, "code-mode", version, nil)
	}
	cfg := config("canfuu-windows", "OI_UPGRADE_DEVICE")
	run := func(args ...string) obj {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, cli, append([]string{"--config", cfg}, args...)...)
		cmd.Dir = filepath.Dir(cfg)
		raw, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("oic %v: %v %s", args, err, raw)
		}
		var value obj
		check(json.Unmarshal(raw, &value))
		return value
	}
	run("start")
	defer run("stop")
	for end := time.Now().Add(10 * time.Second); ; {
		if run("registries")["automatic"].(obj)["office"] != nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("connected device did not discover its Registry")
		}
		time.Sleep(50 * time.Millisecond)
	}
	root := t.TempDir()
	run("install", "office/bundle/official/workspace", "--version", initial, "--set", "root="+root,
		"--set", "name=original", "--set", "read_only=false", "--set", "apps=filesystem,shell,skills")
	run("install", "code-mode", "--version", initial, "--run", "--set", "state_dir="+t.TempDir())
	const manager, author = "workspace-manager", "local-author"
	project := func() obj {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); ; {
			rows := d.call(author, manager, manager, "list_workspaces", obj{})["workspaces"].([]any)
			if len(rows) == 1 && rows[0].(obj)["status"] == "ready" {
				return rows[0].(obj)
			}
			if time.Now().After(end) {
				t.Fatal(rows)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	original := project()
	projectRef := manager + "-" + original["workspace_id"].(string)
	children := map[string]string{}
	for _, child := range original["instances"].([]any) {
		view := child.(obj)
		children[view["app"].(string)] = view["instance_id"].(string)
	}
	file := func(action string, args obj) obj {
		t.Helper()
		return d.post("/api/v1/exec", author, obj{
			"instance_ref": projectRef, "action": action, "arguments": args, "expected_revision": original["binding_revision"],
			"expected_source": obj{"channel": "canfuu-windows", "app": children["filesystem"], "action": action},
		})["result"].(obj)
	}
	file("write_file", obj{"path": "upgrade.txt", "content": "persisted"})
	saved := run("test", "code-mode.save_program", "--input", `{"id":"answer","description":"test","code":"return {answer=42}","schema":{"input":{"type":"object"},"output":{"type":"object"}}}`)["result"].(obj)
	d.call(author, manager, manager, "update_workspace", obj{
		"workspace_id": original["workspace_id"], "revision": original["revision"], "changes": obj{"name": "renamed"},
	})
	for _, target := range []struct{ name, instance string }{{"bundle:workspace", manager}, {"code-mode", "code-mode"}} {
		preview := run("upgrade", target.name, "--dry-run", "--version", "latest")
		if preview["version"] != next || fmt.Sprint(preview["requires_stop"]) != "["+target.instance+"]" {
			t.Fatal(preview)
		}
		result := run("upgrade", target.name, "--restart", "--version", "latest", "--sha256", preview["sha256"].(string))
		if result["version"] != next || fmt.Sprint(result["restarted"]) != "["+target.instance+"]" {
			t.Fatal(result)
		}
		if v := run("app", "inspect", target.instance); v["version"] != next || v["ready"] != true || v["published"] != true {
			t.Fatal(v)
		}
	}
	retained := project()
	if retained["workspace_id"] != original["workspace_id"] || retained["name"] != "renamed" || retained["binding_revision"] != original["binding_revision"] {
		t.Fatal(retained)
	}
	for _, name := range []string{"filesystem", "shell", "skills"} {
		item := run("inspect", name)
		rows := item["instances"].([]any)
		if item["version"] != next || len(rows) != 1 || rows[0].(obj)["ready"] != true || rows[0].(obj)["instance_id"] != children[name] {
			t.Fatal(item)
		}
	}
	if result := file("read_file", obj{"path": "upgrade.txt"}); result["text"] != "persisted" {
		t.Fatal(result)
	}
	if got := run("test", "code-mode.get_program", "--input", `{"id":"answer"}`)["result"].(obj); got["revision"] == nil || got["revision"] != saved["revision"] {
		t.Fatal("lost saved program after upgrade", got)
	}
	if result := d.call(author, d.instance(author, "canfuu-windows", "code-mode")["id"].(string), "code-mode", "execute", obj{"code": "return {answer=6*7}"}); result["answer"] != float64(42) {
		t.Fatal(result)
	}
}
