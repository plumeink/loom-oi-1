package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wyw-ai/loom-oi/internal/oic"
	"github.com/wyw-ai/loom-oi/internal/ois"
)

func testOIS(t *testing.T, extra string) (deviceTrial, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("OI_TRIAL_ADMIN", "admin-secret")
	cfg := filepath.Join(dir, "ois.yaml")
	if e := os.WriteFile(cfg, []byte("version: 1\nadmin: {token_env: OI_TRIAL_ADMIN}\nserver: {listen: '127.0.0.1:25100', request_timeout_ms: 60000}\n"+extra), 0600); e != nil {
		t.Fatal(e)
	}
	s, e := ois.New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = s.Close() })
	server := httptest.NewTLSServer(s.Handler())
	t.Cleanup(server.Close)
	ca := filepath.Join(dir, "ca.pem")
	if e := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); e != nil {
		t.Fatal(e)
	}
	return deviceTrial{t: t, server: server}, ca
}

func startConnectedDevice(t *testing.T, config string, names ...string) (*oic.Host, func()) {
	t.Helper()
	h, e := oic.New(config)
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = h.Run(ctx) }()
	stop := func() { cancel(); <-done }
	t.Cleanup(stop)
	want := slices.Sorted(slices.Values(names))
	var last any
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		last, e = h.LocalManage(ctx, "connections", nil)
		if e != nil {
			t.Fatal(e)
		}
		got := []string{}
		for _, r := range last.(map[string]any)["connections"].([]map[string]any) {
			if r["registered"] == true {
				got = append(got, r["name"].(string))
			}
		}
		if slices.Equal(got, want) {
			return h, stop
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected active OIS %v, got %v", want, last)
	return nil, nil
}

func TestDeviceMultipleOIS(t *testing.T) {
	config := filepath.Join(t.TempDir(), "oic.yaml")
	ctx := context.Background()
	pair := func(name string, actions []string) deviceTrial {
		d, ca := testOIS(t, "")
		var buf bytes.Buffer
		options := oic.PairOptions{HostID: "canfuu-windows", Connection: name, CAFile: ca, Progress: &buf, NonInteractive: true}
		if _, e := oic.Pair(ctx, config, d.server.URL, options); e == nil || !strings.Contains(e.Error(), "approval") {
			t.Fatal(e)
		}
		var p map[string]any
		if e := json.Unmarshal(buf.Bytes(), &p); e != nil {
			t.Fatal(e)
		}
		d.post("/api/v1/host/pairings/"+p["pairing_id"].(string)+"/approve", "admin-secret", map[string]any{"code": p["code"], "management_actions": actions})
		if changed, e := oic.Pair(ctx, config, d.server.URL, options); e != nil || !changed {
			t.Fatal(e)
		}
		return d
	}
	a := pair("home", []string{"get_host", "list_apps", "update_config"})
	b := pair("office", []string{"get_host", "get_config"})
	h, stop := startConnectedDevice(t, config, "home", "office")
	const svc = "oic-canfuu-windows"
	ta, tb := a.grant(svc), b.grant(svc)
	for _, v := range []struct {
		d     deviceTrial
		token string
		want  []any
	}{{a, ta, []any{"get_host", "list_apps", "update_config"}}, {b, tb, []any{"get_config", "get_host"}}} {
		got := v.d.call(v.token, svc, "oic", "get_host", map[string]any{})["actions"].([]any)
		if len(got) != len(v.want) {
			t.Fatal("wrong grants:", got)
		}
		for _, act := range got {
			if !slices.Contains(v.want, act) {
				t.Fatal("other OIS grant leaked:", got)
			}
		}
	}
	get := func() map[string]any { return b.call(tb, svc, "oic", "get_config", map[string]any{}) }
	a.call(ta, svc, "oic", "update_config", map[string]any{"expected_revision": get()["revision"], "patch": map[string]any{"display_name": "shared"}})
	if result := get()["preferences"].(map[string]any); result["display_name"] != "shared" {
		t.Fatal(result)
	}
	if _, e := h.LocalManage(ctx, "cli:catalog", nil); e == nil || !strings.Contains(e.Error(), "connection") {
		t.Fatalf("ambiguous target: %v", e)
	}
	syncLinks := func(count int) {
		t.Helper()
		if _, e := h.LocalManage(ctx, "reload_connections", nil); e != nil {
			t.Fatal(e)
		}
		for deadline := time.Now().Add(4 * time.Second); ; {
			raw, e := h.LocalManage(ctx, "connections", nil)
			if e != nil {
				t.Fatal(e)
			}
			active := 0
			for _, row := range raw.(map[string]any)["connections"].([]map[string]any) {
				if row["name"] == "office" && row["registered"] != true {
					t.Fatal("unaffected connection restarted")
				}
				if row["registered"] == true {
					active++
				}
			}
			if active == count {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal(raw)
			}
			time.Sleep(15 * time.Millisecond)
		}
		get()
	}
	if e := oic.ChangeConnection(config, "home", false); e != nil {
		t.Fatal(e)
	}
	syncLinks(1)
	if changed, e := oic.Pair(ctx, config, a.server.URL, oic.PairOptions{Connection: "home"}); e != nil || !changed {
		t.Fatal(e)
	}
	syncLinks(2)
	a.call(ta, svc, "oic", "list_apps", map[string]any{})
	if e := oic.ChangeConnection(config, "home", true); e != nil {
		t.Fatal(e)
	}
	syncLinks(1)
	stop()
	_, stop = startConnectedDevice(t, config, "office")
	defer stop()
	if get()["preferences"].(map[string]any)["display_name"] != "shared" {
		t.Fatal("state lost")
	}
}

func TestDeviceApprovedInvitation(t *testing.T) {
	d, ca := testOIS(t, "")
	config := filepath.Join(t.TempDir(), "oic.yaml")
	invite := filepath.Join(t.TempDir(), "invite.json")
	p := d.post("/api/v1/host/pairings", "", map[string]any{"host_id": "canfuu-windows"})
	d.post("/api/v1/host/pairings/"+p["pairing_id"].(string)+"/approve", "admin-secret", map[string]any{"code": p["code"], "management_actions": []string{"get_host"}})
	b, err := json.Marshal(map[string]any{"url": d.server.URL, "host_id": "canfuu-windows", "pairing_id": p["pairing_id"], "poll_token": p["poll_token"], "expires_at": p["expires_at"]})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(invite, b, 0600); err != nil {
		t.Fatal(err)
	}
	var progress bytes.Buffer
	options := oic.PairOptions{Connection: "by-invite", Invite: invite, CAFile: ca, NonInteractive: true, Progress: &progress}
	if changed, e := oic.Pair(context.Background(), config, "", options); e != nil || !changed || progress.Len() != 0 {
		t.Fatalf("pairing by private invitation: %v", e)
	}
	saved, e := os.ReadFile(config)
	if e != nil || bytes.Contains(saved, []byte(p["poll_token"].(string))) {
		t.Fatal("invitation copied into configuration")
	}
	_, stop := startConnectedDevice(t, config, "by-invite")
	defer stop()
	result := d.call(d.grant("oic-canfuu-windows"), "oic-canfuu-windows", "oic", "get_host", map[string]any{})
	if result["host"] != "canfuu-windows" {
		t.Fatal(result)
	}
}
