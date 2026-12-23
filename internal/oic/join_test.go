package oic

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkspaceInvitationIdentityAndScope(t *testing.T) {
	var exchanges atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/loom-oi":
			_ = json.NewEncoder(w).Encode(map[string]string{"product": "loom-oi", "instance_id": "expected"})
		case "/api/v1/host/pairings/pair-1/exchange":
			exchanges.Add(1)
			_ = json.NewEncoder(w).Encode(deviceGrant{HostID: "device", Instance: "expected", Channel: "device", Token: "channel-key", Actions: []string{"get_host"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	file := filepath.Join(t.TempDir(), "invite.json")
	config := filepath.Join(t.TempDir(), "oic.yaml")
	write := func(pin string) *HostInvitation {
		t.Helper()
		data, _ := json.Marshal(map[string]any{"url": server.URL, "host_id": "device", "instance_id": pin, "pairing_id": "pair-1", "poll_token": "private", "expires_at": time.Now().Add(time.Hour)})
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
		invite, err := ReadInvitation(file)
		if err != nil {
			t.Fatal(err)
		}
		return invite
	}
	bad := write("other")
	approved := write("expected")
	if _, err := bad.Join(t.Context(), config, "local", ""); err == nil || exchanges.Load() != 0 {
		t.Fatal("exchanged against the wrong OIS", err)
	}
	if _, err := approved.Join(t.Context(), config, "local", ""); err == nil || !strings.Contains(err.Error(), "management") || exchanges.Load() != 1 {
		t.Fatal("accepted unconfirmed host administration", err)
	}
	cfg, _, err := readConfig(config)
	if err != nil || !cfg.LocalOnly || len(cfg.profiles()) != 0 {
		t.Fatal("failed join enabled a connection", err)
	}
}

func TestBundlePermissionInputs(t *testing.T) {
	for _, input := range []any{"false", false} {
		v, ok := bundleInput("boolean", input)
		if !ok || v != false {
			t.Fatal(input, v, ok)
		}
	}
	for _, input := range []any{"filesystem,skills", []any{"filesystem", "skills"}} {
		v, ok := bundleInput("string_list", input)
		if !ok || !slices.Equal(v.([]string), []string{"filesystem", "skills"}) {
			t.Fatal(input, v, ok)
		}
	}
	for _, input := range []any{"1", "False", "no", "", 0, []string{}} {
		if _, ok := bundleInput("boolean", input); ok {
			t.Fatal("ambiguous boolean accepted", input)
		}
	}
	for _, input := range []any{"filesystem,filesystem", "filesystem,", []any{}, []any{true}} {
		if _, ok := bundleInput("string_list", input); ok {
			t.Fatal("invalid list accepted", input)
		}
	}
}

func TestWorkspaceBundleLimitsChildSettings(t *testing.T) {
	h, _ := newDeviceTest(t)
	bundle := t.TempDir()
	data, err := os.ReadFile(filepath.Join("..", "..", "scripts", "workspace", "bundle.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(bundle, "bundle.yaml")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"workspace", "filesystem", "skills", "shell"} {
		dir := filepath.Join(bundle, "apps", code)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		app := fixtureDefinition(t)
		app.App.Code = code
		writeYAML(t, filepath.Join(dir, "app.yaml"), app)
	}
	root := t.TempDir()
	plan := func(inputs map[string]any) deviceInstance {
		t.Helper()
		inputs["root"] = root
		p := mustLocal(t, h, "plan_install", map[string]any{"source": path, "inputs": inputs})
		return h.device.Plans[p["plan_id"].(string)].Instances[0]
	}
	for _, write := range []bool{false, true} {
		inputs := map[string]any{}
		want := []string{"filesystem"}
		if write {
			inputs["apps"] = "filesystem,skills"
			inputs["read_only"] = "false"
			want = append(want, "skills")
		}
		manager := plan(inputs)
		grant := manager.Delegation
		if !slices.Equal(grant.Packages, want) || !slices.Equal(grant.Roots, []string{root}) || manager.Config["filesystem_read_only"] != !write {
			t.Fatal(manager)
		}
		h.device.Instances[manager.Name] = manager
		h.config.AppConfig = map[string]map[string]any{"filesystem": {"read_only": write}}
		child := deviceInstance{Package: "filesystem", Owner: delegatedOwner(manager), Config: map[string]any{"root": root}}
		if !grant.permitted("filesystem", child.Config) || grant.permitted("filesystem", map[string]any{"root": root, "read_only": false}) || grant.permitted("filesystem", map[string]any{"root": filepath.Dir(root)}) {
			t.Fatal("delegated directory or settings changed")
		}
		settings, _, owner := h.instanceSettings(child)
		if settings["root"] != root || settings["read_only"] != !write || owner != manager.Name {
			t.Fatal("incorrect worker settings", settings)
		}
		delete(h.device.Instances, manager.Name)
	}
}
