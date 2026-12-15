package oic

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/protocol"
	"gopkg.in/yaml.v3"
)

func newDeviceTest(t *testing.T) (*Host, string) {
	t.Helper()
	dir := t.TempDir()
	var c Config
	c.Version = 1
	c.Host.ID = "windows-a"
	c.Channel.ID = "channel-a"
	c.Management.InstanceFields = map[string][]string{"fixture": {"setting"}}
	c.OIS.URL = "http://127.0.0.1:1"
	for action := range managementActions() {
		c.Management.Actions = append(c.Management.Actions, action)
	}
	path := filepath.Join(dir, "oic.yaml")
	writeYAML(t, path, c)
	return restoredHost(t, path), path
}

func invokeDevice(h *Host, action string, input map[string]any) protocol.Frame {
	return h.Invoke(context.Background(), protocol.Frame{App: "oic", Action: action, Input: input, CallID: protocol.ID("device-"), Context: protocol.Context{AccessIdentity: "oic-manager:paired:client:host", VMCPID: "host"}})
}

func mustDevice(t *testing.T, h *Host, action string, input map[string]any) map[string]any {
	t.Helper()
	frame := invokeDevice(h, action, input)
	if frame.Error != nil {
		t.Fatal(action, frame.Error)
	}
	return resultMap(t, frame)
}
func mustLocal(t *testing.T, h *Host, action string, input map[string]any) map[string]any {
	t.Helper()
	result, err := h.LocalManage(context.Background(), action, input)
	if err != nil {
		t.Fatal(action, err)
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
func packageZip(t *testing.T, files map[string][]byte) ([]byte, string) {
	var data bytes.Buffer
	z := zip.NewWriter(&data)
	for name, c := range files {
		w, e := z.Create(name)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = w.Write(c); e != nil {
			t.Fatal(e)
		}
	}
	if e := z.Close(); e != nil {
		t.Fatal(e)
	}
	digest := sha256.Sum256(data.Bytes())
	return data.Bytes(), hex.EncodeToString(digest[:])
}
func TestDeviceRemoteInstallRestartAndReceipt(t *testing.T) {
	h, cfg := newDeviceTest(t)
	app := fixtureDefinition(t)
	app.Service = &protocol.ServiceDeclaration{Name: "sample", Actions: []string{"echo"}}
	app.App.Version = "1.0"
	raw, e := yaml.Marshal(app)
	if e != nil {
		t.Fatal(e)
	}
	archive, digest := packageZip(t, map[string][]byte{"release/app.yaml": raw})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(archive) }))
	defer srv.Close()
	source := srv.URL + "/fixture.zip"
	f := fixtureFrame("forged", "list_apps")
	f.App = "oic"
	if r := h.Invoke(context.Background(), f); r.Error == nil || r.Error.Code != "ACCESS_DENIED" {
		t.Fatal("ordinary consumer reached management", r)
	}
	if len(registeredApps(h)["oic"].Actions) != 19 || !registeredApps(h)["oic"].Service.AutoPublish {
		t.Fatal("missing management actions")
	}
	input := map[string]any{"source": source, "sha256": digest, "instance": map[string]any{"name": "instance-a", "config": map[string]any{"setting": "a"}}}
	if r := invokeDevice(h, "plan_install", input); r.Error == nil {
		t.Fatal("accepted client-selected download")
	}
	mustLocal(t, h, "trust", map[string]any{"source": source, "sha256": digest})
	if r := invokeDevice(h, "plan_install", map[string]any{"source": source, "instance": map[string]any{"config": map[string]any{"root": "outside"}}}); r.Error == nil {
		t.Fatal("no approval for arbitrary remote root")
	}
	p := mustDevice(t, h, "plan_install", input)
	if len(h.Apps()) != 1 || len(h.device.Packages) != 0 {
		t.Fatal("preview started or installed the app")
	}
	commit := map[string]any{"plan_id": p["plan_id"]}
	h.Close(context.Background())
	h = restoredHost(t, cfg)
	result := mustDevice(t, h, "install_app", commit)
	if result["installed"] != true || result["channel"] != "channel-a" || result["instances"].([]any)[0].(map[string]any)["ready"] != true {
		t.Fatal(result)
	}
	registered := registeredApps(h)["instance-a"]
	if registered.Package != "fixture" || registered.Service == nil || registered.Service.Name != "sample" || len(registered.Service.Actions) != 1 {
		t.Fatal(registered)
	}
	request := func() map[string]any {
		f := fixtureFrame(protocol.ID("call-"), "echo")
		f.App = "instance-a"
		return resultMap(t, h.Invoke(context.Background(), f))
	}
	one := request()
	if one["config"].(map[string]any)["setting"] != "a" {
		t.Fatal(one)
	}
	mustDevice(t, h, "install_app", commit)
	if request()["pid"] != one["pid"] {
		t.Fatal("replayed installation started another worker")
	}
	srv.Close()
	h.Close(context.Background())
	h = restoredHost(t, cfg)
	if request()["config"].(map[string]any)["setting"] != "a" {
		t.Fatal("instance not restored")
	}
	if r := invokeDevice(h, "uninstall_app", map[string]any{"name": "fixture"}); r.Error == nil {
		t.Fatal("referenced package removed")
	}
	if e := h.Unload("instance-a"); e == nil {
		t.Fatal("managed instance unloaded via legacy API")
	}
	instance := map[string]any{"instance_id": "instance-a"}
	stopped := mustDevice(t, h, "stop_instance", instance)
	if stopped["ready"] != false {
		t.Fatal(stopped)
	}
	mustDevice(t, h, "install_app", commit)
	if _, ok := registeredApps(h)["instance-a"]; ok {
		t.Fatal("replay resurrected stopped instance")
	}
	mustDevice(t, h, "update_instance", map[string]any{"instance_id": "instance-a", "expected_revision": stopped["revision"], "patch": map[string]any{"setting": "b"}})
	mustDevice(t, h, "start_instance", instance)
	if request()["config"].(map[string]any)["setting"] != "b" {
		t.Fatal("settings were not applied")
	}
	mustDevice(t, h, "stop_instance", instance)
	mustDevice(t, h, "remove_instance", instance)
	mustDevice(t, h, "uninstall_app", map[string]any{"name": "fixture"})
}

func TestDeviceBundleUpgradeAndSharedComponents(t *testing.T) {
	h, cfg := newDeviceTest(t)
	dir := t.TempDir()
	root := filepath.Join(t.TempDir(), "project")
	if err := os.Mkdir(filepath.Join(dir, "fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	fixture := fixtureDefinition(t)
	source := filepath.Join(dir, "bundle.yaml")
	write := func(id, version string, instances bool) {
		t.Helper()
		fixture.App.Version = version
		writeYAML(t, filepath.Join(dir, "fixture", "app.yaml"), fixture)
		manifest := fmt.Sprintf(`version: 1
bundle: {code: %s, version: "%s"}
inputs:
  root: {type: directory, required: true}
packages:
  - path: ./fixture/app.yaml
`, id, version)
		if instances {
			manifest += `instances:
  - id: instance-a
    package: fixture
    autostart: true
    config: {setting: "${inputs.root}"}
  - id: instance-b
    package: fixture
    autostart: false
`
		}
		if e := os.WriteFile(source, []byte(manifest), 0600); e != nil {
			t.Fatal(e)
		}
	}
	install := func() map[string]any {
		t.Helper()
		plan := mustLocal(t, h, "plan_install", map[string]any{"source": source, "inputs": map[string]any{"root": root}})
		request := map[string]any{"plan_id": plan["plan_id"]}
		mustLocal(t, h, "install_app", request)
		return request
	}
	write("tests", "1", true)
	commit := install()
	if got := h.device.Instances["instance-a"].Config["setting"]; got != root {
		t.Fatal(got)
	}
	update := map[string]any{"name": "bundle:tests"}
	write("tests", "2", true)
	preview := mustLocal(t, h, "upgrade_app", map[string]any{"name": "bundle:tests", "dry_run": true})
	if preview["version"] != "2" || len(preview["instances"].([]any)) != 2 || fmt.Sprint(preview["requires_stop"]) != "[instance-a]" {
		t.Fatal(preview)
	}
	if _, err := h.LocalManage(context.Background(), "upgrade_app", update); err == nil {
		t.Fatal("upgraded an active App")
	}
	stopped := mustLocal(t, h, "stop_instance", map[string]any{"instance_id": "instance-a"})
	mustLocal(t, h, "update_instance", map[string]any{"instance_id": "instance-a", "expected_revision": stopped["revision"], "patch": map[string]any{"setting": "edited"}})
	mustLocal(t, h, "remove_instance", map[string]any{"instance_id": "instance-b"})
	write("extra", "1", false)
	install()
	if len(h.packageReferences("fixture")) != 3 {
		t.Fatal(h.packageReferences("fixture"))
	}
	write("tests", "2", true)
	if _, err := h.LocalManage(context.Background(), "upgrade_app", update); err == nil {
		t.Fatal("replaced shared package")
	}
	mustLocal(t, h, "uninstall_app", map[string]any{"name": "bundle:extra"})
	mustLocal(t, h, "upgrade_app", update)
	if _, err := h.LocalManage(context.Background(), "install_app", commit); err == nil {
		t.Fatal("accepted retired installation receipt")
	}
	install()
	if h.device.Packages["fixture"].Version != "2" || len(h.device.Instances) != 1 || h.device.Instances["instance-a"].Desired {
		t.Fatal("upgrade reset state")
	}
	h.Close(context.Background())
	h = restoredHost(t, cfg)
	if i := h.device.Instances["instance-a"]; i.Config["setting"] != "edited" || i.Desired || len(h.device.Instances) != 1 {
		t.Fatal(i)
	}
	mustLocal(t, h, "start_instance", map[string]any{"instance_id": "instance-a"})
	f := fixtureFrame("check-upgrade", "echo")
	f.App = "instance-a"
	if resultMap(t, h.Invoke(context.Background(), f))["config"].(map[string]any)["setting"] != "edited" {
		t.Fatal("did not preserve edited settings")
	}
	mustLocal(t, h, "uninstall_app", update)
	if _, err := h.LocalManage(context.Background(), "uninstall_app", map[string]any{"name": "fixture"}); err == nil {
		t.Fatal("orphaned a running instance")
	}
}

func TestArtifactSecurity(t *testing.T) {
	h, _ := newDeviceTest(t)
	for idx, entry := range []string{"../outside", "/absolute", "root/../../escape", "dir\\name"} {
		data, _ := packageZip(t, map[string][]byte{entry: []byte("bad")})
		path := filepath.Join(t.TempDir(), fmt.Sprint(idx)+".zip")
		if e := os.WriteFile(path, data, 0600); e != nil {
			t.Fatal(e)
		}
		if _, e := h.LocalManage(context.Background(), "plan_install", map[string]any{"source": path}); e == nil {
			t.Fatal("unsafe zip accepted", entry)
		}
	}
	dir := t.TempDir()
	f := fixtureDefinition(t)
	f.Service = &protocol.ServiceDeclaration{Name: "bad", Actions: []string{"echo"}, AutoPublish: true}
	path := filepath.Join(dir, "app.yaml")
	writeYAML(t, path, f)
	if _, e := h.Load(path); e == nil {
		t.Fatal("accepted false builtin")
	}
	f.Service = nil
	writeYAML(t, path, f)
	plan := mustLocal(t, h, "plan_install", map[string]any{"source": path})
	app := h.device.Plans[plan["plan_id"].(string)].Packages[0]
	if e := os.WriteFile(h.packagePath(app), []byte("tampered"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := h.LocalManage(context.Background(), "install_app", map[string]any{"plan_id": plan["plan_id"]}); e == nil {
		t.Fatal("tampered artifact installed")
	}
}
