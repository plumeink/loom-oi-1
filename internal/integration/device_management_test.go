package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wyw-ai/loom-oi/internal/oic"
	"github.com/wyw-ai/loom-oi/internal/ois"
	"gopkg.in/yaml.v3"
)

type deviceTrial struct {
	t      *testing.T
	server *httptest.Server
	host   *oic.Host
}

func (d deviceTrial) post(path, token string, in any) map[string]any {
	d.t.Helper()
	data, err := json.Marshal(in)
	if err != nil {
		d.t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, d.server.URL+path, bytes.NewReader(data))
	if err != nil {
		d.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := d.server.Client().Do(req)
	if err != nil {
		d.t.Fatal(err)
	}
	defer res.Body.Close()
	var v map[string]any
	if e := json.NewDecoder(res.Body).Decode(&v); e != nil || res.StatusCode >= 400 {
		d.t.Fatalf("%s: HTTP %d error %v (%v)", path, res.StatusCode, v["error"], e)
	}
	return v
}
func (d deviceTrial) grant(instances ...string) string {
	d.t.Helper()
	p := d.post("/api/v1/consumer/pairings", "", map[string]any{})
	d.post(p["verification_path"].(string)+"/approve", "admin-secret", map[string]any{"user_code": p["user_code"], "instances": instances})
	return d.post("/api/v1/consumer/pairings/"+p["id"].(string)+"/token", "", map[string]any{"device_code": p["device_code"]})["access_token"].(string)
}
func (d deviceTrial) call(token, svc, app, action string, args map[string]any) map[string]any {
	d.t.Helper()
	row := d.instance(token, "canfuu-windows", app)
	if row["id"] != svc {
		d.t.Fatalf("unexpected instance for %s: %v, want %s", app, row["id"], svc)
	}
	v := d.post("/api/v1/exec", token, boundInput(row, action, args))
	r, ok := v["result"].(map[string]any)
	if !ok {
		d.t.Fatalf("no %s result: %v", action, v["error"])
	}
	return r
}
func (d deviceTrial) waitFor(app string) {
	d.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, a := range d.host.Apps() {
			if a.App == app && a.Registered && a.Ready {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	d.t.Fatalf("no registration for %s: %+v", app, d.host.Status())
}
func pairDeviceTrial(t *testing.T) deviceTrial {
	return pairConfiguredDevice(t, nil)
}
func pairConfiguredDevice(t *testing.T, settings map[string]map[string]any) deviceTrial {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "ois.yaml")
	t.Setenv("OI_TRIAL_ADMIN", "admin-secret")
	if e := os.WriteFile(cfg, []byte("version: 1\nadmin: {token_env: OI_TRIAL_ADMIN}\nserver: {listen: '127.0.0.1:25100', request_timeout_ms: 60000}\n"), 0600); e != nil {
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
	c := filepath.Join(dir, "oic.yaml")
	var progress bytes.Buffer
	options := oic.PairOptions{HostID: "canfuu-windows", CAFile: ca, Progress: &progress, NonInteractive: true}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if _, err := oic.Pair(ctx, c, server.URL, options); err == nil || !strings.Contains(err.Error(), "approval") {
		t.Fatal(err)
	}
	var p map[string]any
	if e = json.Unmarshal(progress.Bytes(), &p); e != nil || p["poll_token"] != nil {
		t.Fatal(e)
	}
	d := deviceTrial{t: t, server: server}
	d.post("/api/v1/host/pairings/"+p["pairing_id"].(string)+"/approve", "admin-secret", map[string]any{"code": p["code"], "management_actions": []string{"get_host", "list_apps", "plan_install", "install_app", "list_instances"}, "managed_apps": []string{"workspace-manager"}})
	if changed, e := oic.Pair(ctx, c, server.URL, options); e != nil || !changed {
		t.Fatal(e)
	}
	if changed, e := oic.Pair(ctx, c, server.URL, options); e != nil || changed {
		t.Fatal("duplicate pairing", e)
	}
	b, e := os.ReadFile(c)
	if e != nil || bytes.Contains(b, []byte("oi_host_")) {
		t.Fatal("channel token in config", e)
	}
	if state := os.Getenv("OIC_TEST_BROWSER_STATE"); state != "" || settings != nil {
		var config oic.Config
		if err := yaml.Unmarshal(b, &config); err != nil {
			t.Fatal(err)
		}
		config.AppConfig = settings
		if settings == nil {
			config.AppConfig = map[string]map[string]any{"browser": {"state_dir": state}}
		}
		raw, err := yaml.Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(c, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	d.host, e = oic.New(c)
	if e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() { done <- d.host.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	d.waitFor("oic")
	return d
}
func TestDevicePairAndManage(t *testing.T) {
	d := pairDeviceTrial(t)
	key := d.grant("oic-canfuu-windows")
	host := d.call(key, "oic-canfuu-windows", "oic", "get_host", map[string]any{})
	if host["host"] != "canfuu-windows" || len(host["actions"].([]any)) != 5 {
		t.Fatal(host)
	}
}

func TestDeviceInstallManagedBrowser(t *testing.T) {
	archive := os.Getenv("OIC_TEST_BROWSER_ARCHIVE")
	state := os.Getenv("OIC_TEST_BROWSER_STATE")
	if archive == "" || state == "" {
		t.Skip("set OIC_TEST_BROWSER_ARCHIVE and a dedicated, private OIC_TEST_BROWSER_STATE")
	}
	d := pairDeviceTrial(t)
	file, e := os.Open(archive)
	if e != nil {
		t.Fatal(e)
	}
	sum := sha256.New()
	if _, e = io.Copy(sum, file); e != nil {
		t.Fatal(e)
	}
	file.Close()
	digest := hex.EncodeToString(sum.Sum(nil))
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, archive) }))
	defer srv.Close()
	source := srv.URL + "/browser.zip"
	if _, e := d.host.LocalManage(context.Background(), "trust", map[string]any{"source": source, "sha256": digest}); e != nil {
		t.Fatal(e)
	}
	const svc = "oic-canfuu-windows"
	token := d.grant(svc)
	plan := d.call(token, svc, "oic", "plan_install", map[string]any{"source": source, "sha256": digest, "instance": map[string]any{"name": "browser-a", "config": map[string]any{"state_dir": state}}})
	result := d.call(token, svc, "oic", "install_app", map[string]any{"plan_id": plan["plan_id"]})
	if result["installed"] != true || result["instances"].([]any)[0].(map[string]any)["published"] != true {
		t.Fatalf("installation did not complete: %v", result)
	}
	d.waitFor("browser-a")
	ref := instanceRef("canfuu-windows", "canfuu-windows", "browser-a", "browser")
	grant := d.grant(ref)
	session := d.call(grant, ref, "browser-a", "create_session", map[string]any{})
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<title>Installed browser</title>"))
	}))
	defer site.Close()
	page := d.call(grant, ref, "browser-a", "open_tab", map[string]any{"session_id": session["session_id"], "url": site.URL + "/"})
	data, _ := json.Marshal(page)
	navigation, _ := page["result"].(map[string]any)
	if page["status"] != "completed" || page["tab_id"] == nil || page["session_id"] != session["session_id"] || navigation["committed"] != true || navigation["actual_url"] != site.URL+"/" || navigation["http_status"] != float64(200) {
		t.Fatalf("unexpected response %s", data)
	}
	d.call(grant, ref, "browser-a", "close_session", map[string]any{"session_id": session["session_id"]})
	t.Logf("verified managed browser package SHA-256 %s, host canfuu-windows, app browser-a, page %s", digest, data)
}
