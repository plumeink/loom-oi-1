package oic

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestPrivateStateProvisionedAtStartAndRetainedAcrossUpgrades(t *testing.T) {
	type obj = map[string]any
	h, cfg := newDeviceTest(t)
	root := t.TempDir()
	manifest := filepath.Join(root, "app.yaml")
	app := fixtureDefinition(t)
	app.App.Version = "1"
	writeYAML(t, manifest, app)
	if err := os.Mkdir(filepath.Join(root, "contract"), 0700); err != nil {
		t.Fatal(err)
	}
	// Exercise the same contract discovery path for an unrelated package.
	if err := os.WriteFile(filepath.Join(root, "contract", "schemas.json"),
		[]byte(`{"$defs":{"config":{"type":"object","properties":{"state_dir":{"type":"string"}},"required":["state_dir"]}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	plan := mustLocal(t, h, "plan_install", obj{"source": manifest, "instance": obj{"name": "running"}})
	store := filepath.Join(h.StateDir(), "private-instances")
	if _, err := os.Lstat(store); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("install preview provisioned private storage", err)
	}
	mustLocal(t, h, "install_app", obj{"plan_id": plan["plan_id"]})
	read := func() string {
		t.Helper()
		f := fixtureFrame(protocol.ID("check_"), "echo")
		f.App = "running"
		worker := resultMap(t, h.Invoke(t.Context(), f))
		dir := str(worker["config"].(obj), "state_dir")
		if filepath.Dir(dir) != store {
			t.Fatal("missing or non-private state path", dir)
		}
		if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
			t.Fatal("worker got a nonexistent or linked path", dir, err)
		}
		if _, ok := h.device.Instances["running"].Config["state_dir"]; ok {
			t.Fatal("generated allocation leaked into persisted caller configuration")
		}
		return dir
	}
	before := read()
	probe := filepath.Join(before, "persist")
	if err := os.WriteFile(probe, []byte("kept"), 0600); err != nil {
		t.Fatal(err)
	}
	app.App.Version = "2"
	writeYAML(t, manifest, app)
	mustLocal(t, h, "upgrade_app", obj{"name": "fixture", "dry_run": true})
	mustLocal(t, h, "upgrade_app", obj{"name": "fixture", "restart": true})
	if read() != before {
		t.Fatal("upgrade changed private state")
	}
	h.Close(t.Context())
	h = restoredHost(t, cfg)
	if read() != before {
		t.Fatal("restart changed private state")
	}
	mustLocal(t, h, "stop_instance", obj{"instance_id": "running"})
	mustLocal(t, h, "remove_instance", obj{"instance_id": "running"})
	mustLocal(t, h, "uninstall_app", obj{"name": "fixture"})
	if got, err := os.ReadFile(probe); err != nil || string(got) != "kept" {
		t.Fatal("uninstall removed private data", err)
	}
}

func TestPrivateStateScopeAndOptIn(t *testing.T) {
	h, _ := newDeviceTest(t)
	spec := &appSpec{dir: t.TempDir()}
	original := deviceInstance{Package: "fixture", Name: "alpha", Owner: "my-agent"}
	cfg := map[string]any{}
	if h.instancePrivateDir(original, spec, cfg) != "" || len(cfg) != 0 {
		t.Fatal("changed unrelated app config")
	}
	spec.definition.Metadata = map[string]any{"state_dir": true}
	dir := h.instancePrivateDir(original, spec, cfg)
	if dir == "" || cfg["state_dir"] != dir {
		t.Fatal("metadata did not opt in")
	}
	for _, other := range []deviceInstance{
		{Package: "fixture", Name: "alpha", Owner: "another-agent"},
		{Package: "other", Name: "alpha", Owner: "my-agent"},
		{Package: "fixture", Name: "beta", Owner: "my-agent"},
	} {
		if path := h.instancePrivateDir(other, spec, map[string]any{}); path == dir || path == "" {
			t.Fatal("shared private state", other)
		}
	}
	cfg["state_dir"] = "explicit"
	if h.instancePrivateDir(original, spec, cfg) != "" || cfg["state_dir"] != "explicit" {
		t.Fatal("replaced explicit state path")
	}
	spec.definition.Metadata["state_dir"] = "../untrusted"
	if h.instancePrivateDir(original, spec, map[string]any{}) != "" {
		t.Fatal("accepted untrusted path")
	}
}

func TestPrivateStateRefusesRedirect(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "link")
	if err := os.Symlink(t.TempDir(), path); err != nil {
		t.Skip(err)
	}
	if ensurePrivateDir(path) == nil {
		t.Fatal("accepted symlink")
	}
}
