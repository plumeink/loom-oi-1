package integration

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wyw-ai/loom-oi/internal/oic"
	"github.com/wyw-ai/loom-oi/internal/ois"
	sdk "github.com/wyw-ai/loom-oi/sdk/oic"
)

func TestPairedDeviceRegistry(t *testing.T) {
	t.Run("direct", func(t *testing.T) { testPairedDeviceRegistry(t, "") })
	t.Run("core", func(t *testing.T) {
		testPairedDeviceRegistry(t, "core: {local: true, realm: distribution, endpoint: ois}\n")
	})
}

func testPairedDeviceRegistry(t *testing.T, core string) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	entry, err := z.Create("app.yaml")
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(entry, "version: 2\napp: {code: fixture, version: '1.0.1'}\nruntime: {command: [%q]}\n", exe)
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	sha := fmt.Sprintf("%x", sha256.Sum256(archive.Bytes()))
	write(sha+".zip", archive.Bytes())
	write("access.json", []byte(fmt.Sprintf(`{"%s":["laptop"]}`, sha)))
	t.Setenv("REGISTRY_ADMIN", "admin-secret")
	t.Setenv("REGISTRY_CHANNEL", "channel-secret")
	t.Setenv("REGISTRY_READ", "server-only")
	server := httptest.NewUnstartedServer(nil)
	t.Cleanup(server.Close)
	config := fmt.Sprintf(`version: 1
admin: {token_env: REGISTRY_ADMIN}
server: {listen: '%s', tls_cert: server.crt, tls_key: server.key}
device_registry: {channel: store, app: registry, credential_env: REGISTRY_READ}
registry_artifacts: {directory: %q, origin: 'http://127.0.0.1:8851'}
channels:
  store: {expected_host_id: store-host, credential_env: REGISTRY_CHANNEL}
instance_grants:
  - channel: store
    app: registry
    access: {require_https: true, credential_env: REGISTRY_READ}
    actions: [search_packages,resolve_package]
`, server.Listener.Addr(), dir)
	s, err := ois.New(write("ois.yaml", []byte(config+core)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	server.Config.Handler = s.Handler()
	server.EnableHTTP2 = true
	server.StartTLS()
	ca := write("ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	store, err := sdk.Dial(ctx, sdk.Config{URL: server.URL, CAFile: ca, ChannelID: "store", HostID: "store-host",
		Credential: func(context.Context) (string, error) { return os.Getenv("REGISTRY_CHANNEL"), nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	actions := []sdk.ActionInfo{}
	for _, name := range []string{"search_packages", "resolve_package"} {
		actions = append(actions, sdk.ActionInfo{Name: name, Ready: true, InputSchema: map[string]any{"type": "object"}})
	}
	ready := make(chan struct{})
	if err := store.Register(sdk.HostInfo{}, []sdk.AppInfo{{App: "registry", Ready: true, Actions: actions}}, func(sdk.Frame) { close(ready) }); err != nil {
		t.Fatal(err)
	}
	go store.Serve(ctx, sdk.Handlers{Invoke: func(_ context.Context, f sdk.Frame) sdk.Frame {
		ref := instanceRef("store", "store-host", "registry", "")
		if f.Context.InstanceRef != ref || f.Context.AccessIdentity != "consumer:"+ref+":REGISTRY_READ" {
			return sdk.Failure("FORBIDDEN", "wrong read grant")
		}
		if f.Action == "search_packages" {
			return sdk.Result(map[string]any{"items": []any{
				map[string]string{"name": "fixture", "version": "1.0.1", "kind": "app", "publisher": "official", "platform": runtime.GOOS, "arch": runtime.GOARCH, "sha256": sha},
				map[string]string{"name": "private", "sha256": strings.Repeat("0", 64)},
			}})
		}
		return sdk.Result(map[string]any{
			"name": "fixture", "kind": "app", "version": "1.0.1", "publisher": "official",
			"platform": runtime.GOOS, "arch": runtime.GOARCH, "sha256": sha, "size_bytes": archive.Len(),
			"url": "http://127.0.0.1:8851/" + sha + ".zip",
		})
	}})
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	// Approve only the channel, without management or consumer credentials.
	client := filepath.Join(dir, "client.yaml")
	var progress bytes.Buffer
	options := oic.PairOptions{Connection: "office", HostID: "laptop", CAFile: ca, NonInteractive: true, Progress: &progress}
	if _, err := oic.Pair(ctx, client, server.URL, options); err == nil || !strings.Contains(err.Error(), "approval") {
		t.Fatal(err)
	}
	var challenge map[string]any
	if err := json.Unmarshal(progress.Bytes(), &challenge); err != nil {
		t.Fatal(err)
	}
	d := deviceTrial{t: t, server: server}
	d.post("/api/v1/host/pairings/"+challenge["pairing_id"].(string)+"/approve", "admin-secret", map[string]any{"code": challenge["code"]})
	if changed, err := oic.Pair(ctx, client, server.URL, options); err != nil || !changed {
		t.Fatal(changed, err)
	}
	h, _ := startConnectedDevice(t, client, "office")
	manage := func(action string, input map[string]any) map[string]any {
		t.Helper()
		v, err := h.LocalManage(ctx, action, input)
		if err != nil {
			t.Fatal(action, err)
		}
		return v.(map[string]any)
	}
	list := manage("list_registries", nil)
	if list["registries"].(map[string]string)["office"] != server.URL || list["default"] != "" || strings.Contains(fmt.Sprint(list), "server-only") {
		t.Fatal(list)
	}
	search := map[string]any{"keyword": "fixture"}
	items := manage("search_packages", search)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["name"] != "fixture" {
		t.Fatal(items)
	}
	plan := manage("plan_install", map[string]any{"source": "office/app/official/fixture", "version": "latest"})
	if plan["sha256"] != sha {
		t.Fatal(plan)
	}
	if err = oic.ChangeConnection(client, "office", false); err != nil {
		t.Fatal(err)
	}
	manage("reload_connections", nil)
	if len(manage("list_registries", nil)["registries"].(map[string]string)) != 0 {
		t.Fatal("automatic Registry survived disconnect")
	}
	commit := map[string]any{"plan_id": plan["plan_id"]}
	if _, err := h.LocalManage(ctx, "install_app", commit); err == nil {
		t.Fatal("committed while disconnected")
	}
	if changed, err := oic.Pair(ctx, client, server.URL, options); err != nil || !changed {
		t.Fatal(changed, err)
	}
	manage("reload_connections", nil)
	for deadline := time.Now().Add(5 * time.Second); len(manage("list_registries", nil)["registries"].(map[string]string)) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("Registry missing on reconnect", h.Status())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if manage("install_app", commit)["installed"] != true {
		t.Fatal("failed to commit after rebinding")
	}
	if got := manage("upgrade_app", map[string]any{"name": "fixture", "version": "latest", "dry_run": true}); got["version"] != "1.0.1" || got["sha256"] != sha {
		t.Fatal("upgrade did not pin the selected release", got)
	}
	write("access.json", []byte("{}"))
	if got := manage("search_packages", search)["items"].([]any); len(got) != 0 {
		t.Fatal("revoked artifact still discoverable")
	}
	if _, err := h.LocalManage(ctx, "plan_install", map[string]any{"source": "fixture"}); err == nil {
		t.Fatal("revoked package still resolvable")
	}
}
