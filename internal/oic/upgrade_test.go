package oic

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestBundleUpgradeRequiresLocalReviewForAddedSettings(t *testing.T) {
	type obj = map[string]any
	h, cfg := newDeviceTest(t)
	dir, root := t.TempDir(), t.TempDir()
	for _, pkg := range []string{"manager", "files"} {
		check := filepath.Join(dir, pkg)
		if err := os.Mkdir(check, 0700); err != nil {
			t.Fatal(err)
		}
		spec := fixtureDefinition(t)
		spec.App.Code = pkg
		writeYAML(t, filepath.Join(check, "app.yaml"), spec)
	}
	source := filepath.Join(dir, "bundle.yaml")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(source, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const old = `version: 1
bundle: {code: project, version: "1"}
inputs:
  root: {type: directory, required: true}
packages: [{path: manager/app.yaml}, {path: files/app.yaml}]
instances:
- id: host
  package: manager
  delegation:
    packages: [files]
    directory_fields: {files: root}
    roots: ["${inputs.root}"]
    publish: true
  config:
    label: original
    directory: "${inputs.root}"
`
	write(old)
	plan := mustLocal(t, h, "plan_install", obj{"source": source, "inputs": obj{"root": root}})
	mustLocal(t, h, "install_app", obj{"plan_id": plan["plan_id"]})
	mustLocal(t, h, "update_instance", obj{"instance_id": "host", "expected_revision": h.device.Instances["host"].Revision, "patch": obj{"label": "edited"}})
	mustLocal(t, h, "start_instance", obj{"instance_id": "host"})
	owner := delegatedOwner(h.device.Instances["host"])
	if _, err := h.instanceAction(t.Context(), owner, "create_instance", obj{"package": "files", "name": "child", "config": obj{"root": root}}); err != nil {
		t.Fatal(err)
	}
	// Only the Bundle changes. Running workers must still be restarted.
	next := strings.NewReplacer(
		`version: "1"`, `version: "2"`,
		"inputs:", "inputs:\n  apps: {type: string_list}\n  read_only: {type: boolean}",
		"packages: [files]", `packages: "${inputs.apps}"
    settings: {files: {read_only: "${inputs.read_only}"}}`,
		"label: original", `label: replacement
    file_read_only: "${inputs.read_only}"`,
	).Replace(old)
	write(next)
	const name = "bundle:project"
	inputs := obj{"apps": "files", "read_only": "true"}
	review := obj{"name": name, "dry_run": true, "inputs": inputs}
	before, active := hashValue(h.device), h.apps["host"]
	reject := func(in obj, reason string) {
		t.Helper()
		if _, err := h.LocalManage(t.Context(), "upgrade_app", in); err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("expected %s, got %v", reason, err)
		}
		if hashValue(h.device) != before || h.apps["host"] != active {
			t.Fatal("review or rejection mutated the original installation")
		}
	}
	for _, key := range []string{"inputs", "approve_delegation"} {
		if r := invokeDevice(h, "upgrade_app", obj{"name": name, key: inputs}); r.Error == nil || r.Error.Code != "INVALID_ARGUMENT" {
			t.Fatalf("remote review accepted: %+v", r)
		}
	}
	reject(obj{"name": name, "inputs": obj{"root": t.TempDir()}, "dry_run": true}, "cannot replace existing")
	write(strings.Replace(next, "publish: true", "publish: false", 1))
	reject(review, "delegated scope changed")
	write(next)
	h.config.AppConfig = map[string]obj{"files": {"read_only": false}}
	reject(review, "cannot add delegated setting")
	h.config.AppConfig = nil
	p := mustLocal(t, h, "upgrade_app", review)
	changes := p["delegation_changes"].(obj)["host"].(obj)
	if !validDigest(str(p, "delegation_approval")) || fmt.Sprint(p["requires_stop"]) != "[host]" || len(p["instances"].([]any)) != 1 ||
		changes["added_config"].(obj)["file_read_only"] != true || changes["added_settings"].(obj)["files"].(obj)["read_only"] != true ||
		strings.Contains(fmt.Sprint(p), "edited") || hashValue(h.device) != before {
		t.Fatal(p)
	}
	commit := obj{"name": name, "restart": true, "inputs": inputs, "approve_delegation": p["delegation_approval"]}
	reject(commit, "--sha256")
	commit["sha256"] = p["sha256"]
	for _, change := range []obj{
		{"approve_delegation": ""}, {"approve_delegation": strings.Repeat("0", 64)},
		{"inputs": obj{"apps": "files", "read_only": "false"}}, {"sha256": strings.Repeat("1", 64)},
	} {
		request := maps.Clone(commit)
		maps.Copy(request, change)
		reject(request, "")
	}
	if got := mustLocal(t, h, "upgrade_app", commit); fmt.Sprint(got["restarted"]) != "[host]" {
		t.Fatal(got)
	}
	h.Close(t.Context())
	h = restoredHost(t, cfg)
	i := h.device.Instances["host"]
	childSettings, _, manager := h.instanceSettings(h.device.Instances["child"])
	if i.Config["label"] != "edited" || i.Config["file_read_only"] != true || i.Config["directory"] != root ||
		delegatedOwner(i) != owner || manager != "host" || childSettings["root"] != root || childSettings["read_only"] != true {
		t.Fatal(i, childSettings)
	}
	mustLocal(t, h, "upgrade_app", obj{"name": name, "dry_run": true})
}

func TestUpgradeRestartPreservesIntentAndRestoresFailedWorker(t *testing.T) {
	h, _ := newDeviceTest(t)
	path := filepath.Join(t.TempDir(), "app.yaml")
	app := fixtureDefinition(t)
	app.App.Version = "1"
	app.Service = &protocol.ServiceDeclaration{Name: "sample", Actions: []string{"echo"}}
	writeYAML(t, path, app)
	plan := mustLocal(t, h, "plan_install", map[string]any{
		"source": path, "instance": map[string]any{"name": "live", "config": map[string]any{"setting": "edited"}},
	})
	mustLocal(t, h, "install_app", map[string]any{"plan_id": plan["plan_id"]})
	mustLocal(t, h, "create_instance", map[string]any{"package": "fixture", "name": "stopped"})
	probe := func() any {
		t.Helper()
		f := fixtureFrame(protocol.ID("probe_"), "echo")
		f.App = "live"
		got := resultMap(t, h.Invoke(t.Context(), f))
		if got["config"].(map[string]any)["setting"] != "edited" || h.apps["stopped"] != nil {
			t.Fatal("upgrade changed settings or started a stopped instance")
		}
		return got["pid"]
	}
	state, pid := hashValue(h.device), probe()
	restart := map[string]any{"name": "fixture", "restart": true}
	if r := invokeDevice(h, "upgrade_app", restart); r.Error == nil || r.Error.Code != "INVALID_ARGUMENT" {
		t.Fatalf("remote caller could request a restart: %+v", r)
	}
	app.App.Version = "2"
	writeYAML(t, path, app)
	if _, err := h.LocalManage(t.Context(), "upgrade_app", map[string]any{
		"name": "fixture", "restart": true, "sha256": strings.Repeat("0", 64),
	}); err == nil || hashValue(h.device) != state || probe() != pid {
		t.Fatal("rejected upgrade interrupted the original worker")
	}
	// Only the new worker's handshake can reveal a missing runtime handler.
	app.Actions["missing"] = app.Actions["echo"]
	writeYAML(t, path, app)
	if _, err := h.LocalManage(t.Context(), "upgrade_app", restart); err == nil || !strings.Contains(err.Error(), "previous installation restored") {
		t.Fatalf("expected worker failure and recovery, got %v", err)
	}
	if hashValue(h.device) != state || probe() == nil {
		t.Fatal("failed upgrade did not restore package, receipts and worker")
	}
	delete(app.Actions, "missing")
	writeYAML(t, path, app)
	instances := hashValue(h.device.Instances)
	result := mustLocal(t, h, "upgrade_app", restart)
	if result["version"] != "2" || fmt.Sprint(result["restarted"]) != "[live]" ||
		hashValue(h.device.Instances) != instances || h.device.Packages["fixture"].Version != "2" {
		t.Fatal(result)
	}
	pid = probe()
	mustLocal(t, h, "upgrade_app", restart)
	if probe() != pid {
		t.Fatal("repeated upgrade interrupted the new worker")
	}
}

func TestUpgradeDryRunKeepsInstalledInstanceServing(t *testing.T) {
	h, _ := newDeviceTest(t)
	path := filepath.Join(t.TempDir(), "app.yaml")
	app := fixtureDefinition(t)
	app.App.Version = "1"
	app.Service = &protocol.ServiceDeclaration{Name: "sample", Actions: []string{"echo"}}
	writeYAML(t, path, app)
	p := mustLocal(t, h, "plan_install", map[string]any{
		"source": path, "instance": map[string]any{"name": "live", "config": map[string]any{"setting": "private-value"}},
	})
	mustLocal(t, h, "install_app", map[string]any{"plan_id": p["plan_id"]})
	probe := func() any {
		t.Helper()
		call := fixtureFrame(protocol.ID("probe_"), "echo")
		call.App = "live"
		return resultMap(t, h.Invoke(t.Context(), call))["pid"]
	}
	state, pid := hashValue(h.device), probe()
	upgrade := map[string]any{"name": "fixture", "dry_run": true}
	app.App.Version = "2"
	writeYAML(t, path, app)
	preview := mustLocal(t, h, "upgrade_app", upgrade)
	body, _ := json.Marshal(preview)
	if preview["version"] != "2" || !validDigest(str(preview, "sha256")) || preview["plan_id"] != nil ||
		preview["service_compatible"] != true || preview["config_check"] != "host_validated" || preview["worker_started"] != false ||
		len(preview["requires_stop"].([]any)) != 1 || preview["requires_stop"].([]any)[0] != "live" || strings.Contains(string(body), "private-value") {
		t.Fatalf("unexpected preview: %s", body)
	}
	reject := func(in map[string]any, reason string) {
		t.Helper()
		if _, err := h.LocalManage(t.Context(), "upgrade_app", in); err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("expected %q, got %v", reason, err)
		}
		if hashValue(h.device) != state || probe() != pid {
			t.Fatal("preview or rejected upgrade changed the installed state or running worker")
		}
	}
	reject(map[string]any{"name": "fixture"}, "stop or release")
	h.config.AppConfig = map[string]map[string]any{"fixture": {"oversized": strings.Repeat("x", protocol.MaxFrameBytes)}}
	reject(upgrade, "invalid startup configuration")
	h.config.AppConfig = nil
	app.Service.Actions = []string{"wait"}
	writeYAML(t, path, app)
	reject(upgrade, "current Service")
	reject(map[string]any{"name": "fixture", "sha256": preview["sha256"], "dry_run": true}, "SHA-256 mismatch")
	app.Service.Actions = []string{"echo"}
	writeYAML(t, path, app)
	instance := map[string]any{"instance_id": "live"}
	mustLocal(t, h, "stop_instance", instance)
	mustLocal(t, h, "upgrade_app", map[string]any{"name": "fixture", "sha256": preview["sha256"]})
	mustLocal(t, h, "start_instance", instance)
	if h.device.Packages["fixture"].Version != "2" || probe() == nil {
		t.Fatal("verified upgrade did not start")
	}
}
