package oic

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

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
