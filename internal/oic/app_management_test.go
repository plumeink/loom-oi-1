package oic

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/wyw-ai/loom-oi/internal/protocol"
	"gopkg.in/yaml.v3"
)

// Use the real pinned WSS connection, Registry request/response, authenticated
// download route, package store, worker processes and connection reload.
func TestAppManagementLifecycle(t *testing.T) {
	type obj = map[string]any
	releases := map[string]obj{}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const descriptor = `version: 1
bundle: {code: workspace, version: "VERSION"}
inputs:
  root: {type: directory, required: true}
  read_only: {type: boolean, default: true}
packages: [{path: manager/app.yaml}, {path: files/app.yaml}]
instances:
- id: workspace-manager
  package: workspace
  autostart: true
  delegation:
    packages: [filesystem]
    directory_fields: {filesystem: root}
    roots: ["${inputs.root}"]
    settings: {filesystem: {read_only: "${inputs.read_only}"}}
    publish: true
  config:
    filesystem_read_only: "${inputs.read_only}"
    directory: "${inputs.root}"
`
	zips := map[string][]byte{}
	for _, v := range []string{"1.0.0", "1.1.0"} {
		app := fixtureDefinition(t)
		app.App.Version = v
		raw, err := yaml.Marshal(app)
		if err != nil {
			t.Fatal(err)
		}
		archive, digest := packageZip(t, map[string][]byte{"app.yaml": raw})
		path := "/api/v1/registry/artifacts/" + digest + ".zip"
		zips[path] = archive
		releases[v] = obj{"kind": "app", "publisher": "site", "name": "fixture", "version": v, "arch": runtime.GOARCH, "platform": runtime.GOOS, "size_bytes": len(archive), "sha256": digest, "url": "https://public.invalid" + path}
		app.App.Code = "workspace"
		mgr, err := yaml.Marshal(app)
		if err != nil {
			t.Fatal(err)
		}
		app.App.Code = "filesystem"
		files, err := yaml.Marshal(app)
		if err != nil {
			t.Fatal(err)
		}
		archive, digest = packageZip(t, map[string][]byte{"bundle.yaml": []byte(strings.ReplaceAll(descriptor, "VERSION", v)), "manager/app.yaml": mgr, "files/app.yaml": files})
		path = "/api/v1/registry/artifacts/" + digest + ".zip"
		zips[path] = archive
		releases["workspace-"+v] = obj{"kind": "bundle", "publisher": "site", "name": "workspace", "version": v, "arch": runtime.GOARCH, "platform": runtime.GOOS, "size_bytes": len(archive), "sha256": digest, "url": "https://public.invalid" + path}
	}
	const key = "test-device"
	var downloads, resolutions atomic.Int32
	var observedRevision atomic.Value
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/loom-oi" {
			json.NewEncoder(w).Encode(obj{"instance_id": "site", "product": "loom-oi"})
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+key {
			http.Error(w, "no device", 401)
			return
		}
		if data, ok := zips[r.URL.Path]; ok {
			downloads.Add(1)
			if r.Header.Get("Loom-Channel-ID") != "device" {
				http.Error(w, "no channel", 403)
				return
			}
			w.Write(data)
			return
		}
		up := websocket.Upgrader{}
		ws, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		for {
			var f protocol.Frame
			if ws.ReadJSON(&f) != nil {
				return
			}
			var reply protocol.Frame
			switch f.Type {
			case "bind":
				reply.Type = "bound"
			case "ping":
				reply.Type = "pong"
			case "register":
				reply.Type = "registered"
				reply.DeviceRegistry = deviceRegistryPeer("site").registry
				for _, app := range f.Apps {
					if app.App == "active" {
						if app.DevicePublisher != "site" || app.Exports == nil || app.Exports.Name != protocol.DeviceInstanceRef("device", "active") ||
							len(app.Exports.Actions) != 4 {
							t.Errorf("unexpected device publication: %+v", app)
							return
						}
						reply.PublishedApps = map[string]string{app.Exports.Name: app.App}
						observedRevision.Store(app.DeviceBindingRevision())
					}
				}
			case "request":
				resolutions.Add(1)
				if f.Target != "registry" || f.Input["publisher"] != "site" || f.Input["name"] != "fixture" && f.Input["name"] != "workspace" || f.Action != "resolve_package" {
					t.Errorf("unexpected request: %v", f)
					return
				}
				key := str(f.Input, "version")
				if f.Input["name"] == "workspace" {
					key = "workspace-" + key
				}
				reply = protocol.ResultFrame(f.CallID, releases[key])
				reply.Type = "request_result"
			default:
				t.Errorf("unexpected frame %s", f.Type)
				return
			}
			if ws.WriteJSON(reply) != nil {
				return
			}
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	ca, secret, config := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "device.key"), filepath.Join(dir, "oic.yaml")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte(key), 0600); err != nil {
		t.Fatal(err)
	}
	var c Config
	c.Version = 1
	c.Host.ID = "device"
	c.Channel.ID = "device"
	c.OIS = ConnectionConfig{URL: server.URL, CAFile: ca, InstanceID: "site", CredentialFile: secret}
	writeYAML(t, config, c)
	host, profile, err := AppManagementTarget(config, "default")
	if err != nil {
		t.Fatal(err)
	}
	if err = SetAppManagement(config, host, profile, &AppManagementGrant{Publisher: "site", WorkspaceRoot: root}); err != nil {
		t.Fatal(err)
	}
	h, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	defer func() { cancel(); <-done }()
	var peer *connection
	eventually(t, func() bool {
		h.mu.RLock()
		defer h.mu.RUnlock()
		peer = h.peers["default"]
		return peer != nil && peer.registry != nil
	})
	request := func(action string, args obj) protocol.Frame {
		return h.receiveInvoke(ctx, peer, protocol.Frame{Type: "invoke", App: "oic", Action: action, Input: args, CallID: protocol.ID("call_"), Context: protocol.Context{InstanceRef: "oic-device", AccessIdentity: "oic-manager:device:device"}})
	}
	call := func(action string, args obj) obj {
		t.Helper()
		f := request(action, args)
		if f.Error != nil {
			t.Fatalf("%s: %v", action, f.Error)
		}
		return resultMap(t, f)
	}
	if r := invokeDevice(h, "list_apps", obj{}); r.Error == nil {
		t.Fatal("agent inherited operator access")
	}
	for _, src := range []string{"https://public.invalid/file.zip", "other/app/site/fixture", "app/another/fixture"} {
		if request("plan_install", obj{"source": src}).Error == nil {
			t.Fatal("accepted outside publisher", src)
		}
	}
	// The WebUI first requests a package-only preview. Opting into startup
	// must recheck the Registry but should not download the same release.
	call("plan_install", obj{"source": "app/site/fixture", "version": "1.0.0", "sha256": releases["1.0.0"]["sha256"]})
	plan := call("plan_install", obj{"source": "app/site/fixture", "version": "1.0.0", "sha256": releases["1.0.0"]["sha256"], "instance": obj{"name": "active"}})
	if plan["version"] != "1.0.0" || plan["instances"].([]any)[0].(obj)["config"] != nil || plan["packages"].([]any)[0].(obj)["source"] != nil {
		t.Fatal(plan)
	}
	svc := plan["instances"].([]any)[0].(obj)["exports"].(obj)
	if svc["instance_ref"] != protocol.DeviceInstanceRef("device", "active") || len(svc["actions"].([]any)) != 4 {
		t.Fatal("incomplete publication preview")
	}
	installed := call("install_app", obj{"plan_id": plan["plan_id"]})
	if installed["instances"].([]any)[0].(obj)["published"] != true {
		t.Fatal("installation did not wait for publication")
	}
	invokePublished := func(service, revision string) protocol.Frame {
		return h.receiveInvoke(ctx, peer, protocol.Frame{Type: "invoke", App: "active", Action: "echo", Input: obj{}, CallID: protocol.ID("call_"), Context: protocol.Context{InstanceRef: service, BindingRevision: revision, AccessIdentity: "operator-test"}})
	}
	before := observedRevision.Load().(string)
	if before == "" {
		t.Fatal("empty binding revision")
	}
	for _, service := range []string{"another", svc["instance_ref"].(string)} {
		f := invokePublished(service, before)
		if (f.Error == nil) != (service == svc["instance_ref"]) {
			t.Fatalf("wrong service routing: %s: %v", service, f.Error)
		}
	}
	if downloads.Load() != 1 || resolutions.Load() != 3 {
		t.Fatalf("install: downloads=%d resolutions=%d", downloads.Load(), resolutions.Load())
	}
	if row := call("list_apps", obj{})["apps"].([]any)[0].(obj); row["manageable"] != true || row["version"] != "1.0.0" {
		t.Fatal(row)
	}
	if row := call("list_instances", obj{})["instances"].([]any)[0].(obj); row["manageable"] != true || row["ready"] != true {
		t.Fatal(row)
	}
	preview := call("upgrade_app", obj{"name": "fixture", "version": "1.1.0", "dry_run": true})
	if preview["requires_stop"].([]any)[0] != "active" {
		t.Fatal(preview)
	}
	if request("upgrade_app", obj{"name": "fixture", "version": "1.1.0", "restart": true}).Error == nil {
		t.Fatal("unpinned restart")
	}
	result := call("upgrade_app", obj{"name": "fixture", "version": "1.1.0", "sha256": preview["sha256"], "restart": true})
	if downloads.Load() != 2 || resolutions.Load() != 5 {
		t.Fatalf("upgrade: downloads=%d resolutions=%d", downloads.Load(), resolutions.Load())
	}
	if result["version"] != "1.1.0" || result["restarted"].([]any)[0] != "active" || result["instances"].([]any)[0].(obj)["published"] != true {
		t.Fatal(result)
	}
	after := observedRevision.Load().(string)
	if after == "" || after == before {
		t.Fatal("unchanged publication revision after upgrade")
	}
	if f := invokePublished(svc["instance_ref"].(string), before); f.Error == nil || f.Error.Code != "BINDING_CHANGED" {
		t.Fatal("stale binding still callable")
	}
	if f := invokePublished(svc["instance_ref"].(string), after); f.Error != nil {
		t.Fatal(f.Error)
	}
	if request("uninstall_app", obj{"name": "fixture"}).Error == nil {
		t.Fatal("uninstalled a running package")
	}
	call("stop_instance", obj{"instance_id": "active"})
	call("start_instance", obj{"instance_id": "active"})
	if observedRevision.Load() != after {
		t.Fatal("restart changed binding revision")
	}
	call("stop_instance", obj{"instance_id": "active"})
	call("remove_instance", obj{"instance_id": "active"})
	call("uninstall_app", obj{"name": "fixture"})
	checkArtifactCount(t, h, 0)
	if len(call("list_apps", obj{})["apps"].([]any)) != 0 {
		t.Fatal("still installed")
	}
	workspace := func(path string, readonly bool) obj {
		return obj{"source": "bundle/site/workspace", "version": "1.0.0", "inputs": obj{"root": path, "read_only": readonly}}
	}
	for _, bad := range []obj{workspace(t.TempDir(), true), workspace(root, false)} {
		if request("plan_install", bad).Error == nil {
			t.Fatal("accepted unapproved workspace")
		}
	}
	wp := call("plan_install", workspace(root, true))
	if wp["instances"].([]any)[0].(obj)["config"] != nil {
		t.Fatal("exposed workspace root")
	}
	call("install_app", obj{"plan_id": wp["plan_id"]})
	if request("uninstall_app", obj{"name": "bundle:workspace"}).Error == nil {
		t.Fatal("removed active Bundle")
	}
	wp = call("upgrade_app", obj{"name": "bundle:workspace", "version": "1.1.0", "dry_run": true})
	checkArtifactCount(t, h, 2)
	if wp["requires_stop"].([]any)[0] != "workspace-manager" {
		t.Fatal(wp)
	}
	call("upgrade_app", obj{"name": "bundle:workspace", "version": "1.1.0", "restart": true, "sha256": wp["sha256"]})
	checkArtifactCount(t, h, 1)
	if row := call("list_apps", obj{})["bundles"].([]any)[0].(obj); row["manageable"] != true || row["version"] != "1.1.0" {
		t.Fatal(row)
	}
	call("stop_instance", obj{"instance_id": "workspace-manager"})
	call("remove_instance", obj{"instance_id": "workspace-manager"})
	call("uninstall_app", obj{"name": "bundle:workspace"})
	checkArtifactCount(t, h, 1)
	rows := call("list_apps", obj{})["apps"].([]any)
	if len(rows) != 2 {
		t.Fatal("Bundle uninstall removed its member packages")
	}
	for idx, row := range rows {
		pkg := row.(obj)
		if pkg["manageable"] != true {
			t.Fatal("operator cannot remove retained package")
		}
		call("uninstall_app", obj{"name": pkg["name"]})
		checkArtifactCount(t, h, 1-idx)
	}

	// Reinstall the same workspace locally. Its prior remote release must
	// not make it manageable until the device owner delegates it explicitly.
	local := workspace(root, true)
	local["source"] = "default/bundle/site/workspace"
	wp = mustLocal(t, h, "plan_install", local)
	mustLocal(t, h, "install_app", obj{"plan_id": wp["plan_id"]})
	if request("stop_instance", obj{"instance_id": "workspace-manager"}).Error == nil {
		t.Fatal("stopped local workspace")
	}
	if err := SetAppManagement(config, host, profile, &AppManagementGrant{Publisher: "site", Delegate: []string{"bundle:workspace"}}); err != nil {
		t.Fatal(err)
	}
	mustLocal(t, h, "reload_connections", nil)
	eventually(t, func() bool {
		h.mu.RLock()
		defer h.mu.RUnlock()
		peer = h.peers["default"]
		return peer != nil && peer.registry != nil
	})
	call("upgrade_app", obj{"name": "bundle:workspace", "version": "1.1.0", "restart": true, "sha256": releases["workspace-1.1.0"]["sha256"]})
	if row := mustLocal(t, h, "list_instances", obj{})["instances"].([]any)[0].(obj); row["owner"] != "local" || row["ready"] != true {
		t.Fatal("local ownership or readiness changed", row)
	}
	if err := SetAppManagement(config, host, profile, nil); err != nil {
		t.Fatal(err)
	}
	mustLocal(t, h, "reload_connections", nil)
	if request("list_apps", obj{}).Error == nil {
		t.Fatal("revoked peer still allowed")
	}
}

func TestAppManagementDeviceScope(t *testing.T) {
	original := ConnectionConfig{InstanceID: "alpha", ChannelID: "dev", AppManagement: &AppManagementGrant{Publisher: "site"}}
	instance := deviceInstance{Name: "active", Package: "fixture", DevicePublisher: "site",
		Exports: &protocol.AppExports{Name: protocol.DeviceInstanceRef("dev", "active"), Actions: []string{"read"}}}
	next := devicePackage{Name: "fixture", Registry: &RegistryOrigin{Kind: "app", Publisher: "site"}, Actions: []string{"read", "write"}}
	if err := instance.checkDeviceUpgrade(next); err != nil {
		t.Fatal(err)
	}
	app := loadedApp{devicePublisher: instance.DevicePublisher, deviceOperator: operatorID(original), spec: &appSpec{}}
	app.spec.definition.Exports = instance.Exports
	if !app.operatorAllows(original, "read") || app.operatorAllows(original, "write") {
		t.Fatal("added action changed approved scope")
	}
	other := original
	other.InstanceID = "beta"
	revoked := original
	revoked.AppManagement = nil
	if app.operatorAllows(other, "") || app.operatorAllows(revoked, "read") {
		t.Fatal("wrong or unapproved connection inherited device service")
	}
	next.Exports = &protocol.AppExports{Actions: []string{"write"}}
	if instance.checkDeviceUpgrade(next) == nil {
		t.Fatal("upgrade removed the reviewed action")
	}
	next.Exports = nil
	next.Registry.Publisher = "other"
	if instance.checkDeviceUpgrade(next) == nil {
		t.Fatal("upgrade changed publisher")
	}
}

func TestAppManagementDelegation(t *testing.T) {
	peer := deviceRegistryPeer("office")
	grant := &AppManagementGrant{Publisher: "site", Delegate: []string{"code-mode", "bundle:workspace"}}
	peer.profile.AppManagement = grant
	ctx := context.WithValue(t.Context(), originKey{}, peer)
	h := &Host{device: newDeviceState(), peers: map[string]*connection{"office": peer}}
	src, _ := h.operatorSource(ctx)
	r := RegistryOrigin{Name: src.name, Instance: src.instance, InstanceRef: src.binding.InstanceRef, Binding: hashValue(src.binding), Endpoint: src.endpoint, Kind: "app", Package: "code-mode", Publisher: "site"}
	h.device.Packages["code-mode"] = devicePackage{Owner: "local", Registry: &r, Name: "code-mode"}
	if ok, local := h.operatorPackage(ctx, "operator", "code-mode"); !ok || !local {
		t.Fatal("missing local delegated grant")
	}
	for _, owner := range []string{"manager:workspace", "foreign"} {
		if ok, _ := h.operatorInstance(ctx, "operator", deviceInstance{Package: "code-mode", Owner: owner}); ok {
			t.Fatal("allowed another owner's instance")
		}
	}
	r.Publisher = "other"
	if ok, _ := h.operatorPackage(ctx, "operator", "code-mode"); ok {
		t.Fatal("accepted same name from another publisher")
	}
	r.Publisher = "site"
	r.Binding = strings.Repeat("0", 64)
	if ok, _ := h.operatorPackage(ctx, "operator", "code-mode"); ok {
		t.Fatal("accepted replaced Registry")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := installPlan{Bundle: "workspace", Inputs: map[string]any{"root": root}}
	i := deviceInstance{Name: "workspace-manager", Package: "workspace", Config: map[string]any{"filesystem_read_only": true}, Delegation: &InstanceManagerGrant{Roots: []string{root}, Packages: []string{"filesystem"}, Fields: map[string]string{"filesystem": "root"}, Settings: map[string]map[string]any{"filesystem": {"read_only": true}}}}
	if grant.workspaceScope(&p, i) {
		t.Fatal("inferred folder permission")
	}
	grant.WorkspaceRoot = root
	if !grant.workspaceScope(&p, i) {
		t.Fatal("explicit read-only root not allowed")
	}
	i.Delegation.Packages = append(i.Delegation.Packages, "shell")
	if grant.workspaceScope(&p, i) {
		t.Fatal("shell access through read-only approval")
	}
}

func TestAppManagementChildReview(t *testing.T) {
	peer := deviceRegistryPeer("desk")
	peer.profile.AppManagement = &AppManagementGrant{Publisher: "site"}
	ctx := context.WithValue(t.Context(), originKey{}, peer)
	h := &Host{ctx: t.Context(), config: Config{StateDir: t.TempDir()}, device: newDeviceState(), apps: map[string]*loadedApp{}}
	parent := deviceInstance{Name: "workspace-manager", Owner: "operator", Bundle: "workspace", Package: "workspace", Revision: "m", Delegation: &InstanceManagerGrant{}}
	child := deviceInstance{Name: "child", Owner: delegatedOwner(parent), Desired: true, Revision: "a"}
	other := deviceInstance{Name: "independent", Owner: "local"}
	for _, i := range []deviceInstance{parent, child, other} {
		h.device.Instances[i.Name] = i
	}
	_, revision := h.ownedInstanceReview(parent)
	remove := func(c context.Context, rev string) error {
		_, err := h.instanceAction(c, parent.Owner, "remove_instance", map[string]any{"instance_id": parent.Name, "cleanup_revision": rev})
		return err
	}
	if revision == "" || remove(ctx, "") == nil || remove(t.Context(), revision) == nil {
		t.Fatal("requires both the management grant and exact review")
	}
	child.Revision = "b"
	h.device.Instances[child.Name] = child
	if remove(ctx, revision) == nil {
		t.Fatal("stale review accepted")
	}
	_, revision = h.ownedInstanceReview(parent)
	h.apps[child.Name] = &loadedApp{}
	if remove(ctx, revision) == nil {
		t.Fatal("running child removed")
	}
	delete(h.apps, child.Name)
	if err := remove(ctx, revision); err != nil {
		t.Fatal(err)
	}
	if len(h.device.Instances) != 1 || h.device.Instances[other.Name].Owner != "local" {
		t.Fatal("cleanup did not preserve the independent instance")
	}
}
