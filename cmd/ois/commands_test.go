package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/ois"
)

func TestInitAdminAndInvitation(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "ois.yaml")
	run := func(args ...string) (string, error) {
		o, err := parseCLI(append([]string{"--config", config, "--json"}, args...))
		if err != nil {
			return "", err
		}
		var out bytes.Buffer
		err = o.run(&out)
		return out.String(), err
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := run(args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if !json.Valid([]byte(out)) {
			t.Fatalf("%v: expected JSON", args)
		}
		return out
	}
	if !strings.Contains(must("init"), `"created":true`) {
		t.Fatal("not initialized")
	}
	cfg, err := ois.ReadConfig(config)
	if err != nil || cfg.Server.Listen != "127.0.0.1:25100" || cfg.Core == nil || !cfg.Core.Local {
		t.Fatal("invalid loopback defaults", err)
	}
	key, err := os.ReadFile(cfg.Admin.TokenFile)
	if err != nil || len(key) < 32 {
		t.Fatal("missing admin key", err)
	}
	private := func(file string) {
		info, err := os.Stat(file)
		if err != nil || runtime.GOOS != "windows" && info.Mode().Perm()&077 != 0 {
			t.Fatal("insecure secret file", err)
		}
	}
	private(cfg.Admin.TokenFile)
	if !strings.Contains(must("init"), `"created":false`) {
		t.Fatal("init overwrote deployment")
	}
	key2, err := os.ReadFile(cfg.Admin.TokenFile)
	if err != nil || !bytes.Equal(key, key2) {
		t.Fatal("key rotated on init")
	}
	server, err := ois.New(config)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	api := httptest.NewServer(server.Handler())
	defer api.Close()
	// Send CLI requests to the actual management handler on an ephemeral port.
	body, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	revised := strings.Replace(string(body), "server:\n", "server:\n  public_url: "+api.URL+"\n", 1)
	if err = os.WriteFile(config, []byte(revised), 0600); err != nil {
		t.Fatal(err)
	}
	unprivileged := apiClient{base: api.URL}
	if _, err := unprivileged.request("GET", "/api/v1/channels", nil); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatal("missing management authentication", err)
	}
	if d := must("doctor"); !strings.Contains(d, `"redis":false`) || strings.Contains(d, strings.TrimSpace(string(key))) {
		t.Fatal("invalid diagnostics")
	}
	must("get", "instances")
	must("get", "app-subscriptions", "--limit", "1", "--cursor", "sub_example")
	if _, err := run("delete", "app-subscriptions", "sub_example", "--dry-run"); !errors.Is(err, errNotFound) {
		t.Fatalf("expected missing runtime subscription: %v", err)
	}
	if _, err := run("get", "instances", "--cursor", "sub_example"); err == nil {
		t.Fatal("accepted cursor on collection without pagination")
	}
	spec := filepath.Join(root, "host.yaml")
	if err = os.WriteFile(spec, []byte("kind: channels\nid: trial\nspec: {expected_host_id: test}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	must("apply", "-f", spec, "--dry-run")
	if _, err := run("describe", "channels", "trial"); !errors.Is(err, errNotFound) {
		t.Fatal("dry-run persisted", err)
	}
	must("apply", "-f", spec)
	must("delete", "channels", "trial", "--dry-run")
	must("describe", "channels", "trial")
	must("delete", "channels", "trial")
	if _, err := run("describe", "channels", "trial"); !errors.Is(err, errNotFound) {
		t.Fatal("channel was not removed", err)
	}
	file := filepath.Join(root, "invite.json")
	invite := []string{"invite", "--input", `{"host_id":"invited","management_actions":["get_host"]}`, "--output", file}
	displayed := must(invite...)
	private(file)
	data, err := os.ReadFile(file)
	var invitation map[string]string
	if err != nil || json.Unmarshal(data, &invitation) != nil || invitation["poll_token"] == "" || invitation["url"] != api.URL {
		t.Fatal("invalid invitation", err)
	}
	if _, err := run(invite...); err == nil {
		t.Fatal("overwrote invite")
	}
	if strings.Contains(displayed+must("get", "pairings"), invitation["poll_token"]) {
		t.Fatal("poll token disclosed in management output")
	}
	exchange := "/api/v1/host/pairings/" + invitation["pairing_id"] + "/exchange"
	reply, err := unprivileged.request("POST", exchange, map[string]string{"poll_token": invitation["poll_token"]})
	if err != nil || reply.(map[string]any)["token"] == nil {
		t.Fatal("invitation exchange failed", err)
	}
}

func TestInitializationDoesNotReplaceState(t *testing.T) {
	root := t.TempDir()
	cfg := filepath.Join(root, "ois.yaml")
	if _, err := ois.Initialize(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := ois.Initialize(cfg); err == nil {
		t.Fatal("missing config was silently replaced")
	}
	if err := os.WriteFile(cfg, []byte("invalid: ["), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ois.Initialize(cfg); err == nil {
		t.Fatal("invalid config was silently replaced")
	}
	if got, err := os.ReadFile(cfg); err != nil || string(got) != "invalid: [" {
		t.Fatal("unexpected write")
	}
}
