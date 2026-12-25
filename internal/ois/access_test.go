package ois

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

func anonymousConfig(c *Config) {
	c.Admin.TokenEnv = ""
	for id, ch := range c.Channels {
		ch.CredentialEnv = ""
		c.Channels[id] = ch
	}
	c.InstanceGrants = nil
}
func TestAnonymousChannelsNeverGrantInstanceAccess(t *testing.T) {
	f := testFixture(t, anonymousConfig)
	c := f.dial("linux-151", "linux-151", "")
	if readTestFrame(t, c).Type != "bound" {
		t.Fatal("not bound")
	}
	updateApps(t, c, fakeApps("bash"))
	for _, bearer := range []string{"", "arbitrary"} {
		f.must("POST", "/api/v1/exec", bearer, testExec("linux_exec_command", map[string]any{}), 404)
		f.must("GET", "/mcp", bearer, nil, 401)
	}
}

func TestConfiguredMissingTokensNeverBecomeAnonymous(t *testing.T) {
	t.Setenv("OIS_TEST_UNSET", "")
	f := testFixture(t, func(c *Config) {
		c.InstanceGrants = []InstanceGrant{testGrant("linux-151", "bash")}
		c.InstanceGrants[0].Access.CredentialEnv = "OIS_TEST_UNSET"
		ch := c.Channels["linux-151"]
		ch.CredentialEnv = "OIS_TEST_UNSET"
		c.Channels["linux-151"] = ch
		// An anonymous channel allows upgrading; the first frame must still
		// enforce the selected protected channel's own credential setting.
		ch = c.Channels["windows-local"]
		ch.CredentialEnv = ""
		c.Channels["windows-local"] = ch
	})
	for _, bearer := range []string{"", "arbitrary"} {
		f.must("POST", "/api/v1/exec", bearer, testExec("linux_exec_command", map[string]any{}), 404)
		f.must("GET", "/mcp", bearer, nil, 401)
		c := f.dial("linux-151", "linux-151", bearer)
		if frame := readTestFrame(t, c); frame.Error == nil || frame.Error.Code != "FORBIDDEN" {
			t.Fatal("missing channel token became anonymous")
		}
		c.Close()
	}
	t.Setenv("OIS_TEST_ADMIN", "")
	f.must("GET", "/api/v1/status", "", nil, 401)
	f.must("GET", "/api/v1/status", "secret-admin", nil, 401)
	if s, err := New(f.config); err == nil {
		s.Close()
		t.Fatal("configured missing admin credential accepted during startup")
	}
}

func tlsRequest(t *testing.T, server *httptest.Server, method, path, bearer string, body any, headers map[string]string) reply {
	t.Helper()
	b, _ := json.Marshal(body)
	req, err := http.NewRequest(method, server.URL+path, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	_ = json.Unmarshal(data, &value)
	return reply{status: res.StatusCode, data: value, header: res.Header, raw: string(data)}
}

func writeTestConfig(t *testing.T, cfg Config) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ois.yaml")
	b, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTransportConfigDefaultsLegacyAndValidation(t *testing.T) {
	path := writeTestConfig(t, Config{Version: 1})
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Listen != ":25100" || cfg.Server.PublicURL != "http://localhost:25100" || cfg.Server.HTTPS != nil || cfg.Admin.TokenEnv != "" {
		t.Fatalf("unexpected default: %+v", cfg)
	}
	legacy := Config{Version: 1, Server: ServerConfig{Listen: ":25100", TLSCert: "tls/cert.pem", TLSKey: "tls/key.pem"}}
	cfg, err = loadConfig(writeTestConfig(t, legacy))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.PublicURL != "https://localhost:25100" || cfg.Server.httpsURL() != cfg.Server.PublicURL || !filepath.IsAbs(cfg.Server.TLSCert) || !filepath.IsAbs(cfg.Server.TLSKey) {
		t.Fatalf("legacy TLS changed: %+v", cfg.Server)
	}
	dual := Config{Version: 1, Server: ServerConfig{HTTPS: &HTTPSConfig{CertFile: "tls/cert.pem", KeyFile: "tls/key.pem"}}}
	cfg, err = loadConfig(writeTestConfig(t, dual))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.HTTPS.Listen != ":25101" || cfg.Server.HTTPS.PublicURL != "https://localhost:25101" || !filepath.IsAbs(cfg.Server.HTTPS.CertFile) || !filepath.IsAbs(cfg.Server.HTTPS.KeyFile) {
		t.Fatalf("HTTPS defaults not resolved: %+v", cfg.Server.HTTPS)
	}
	for name, server := range map[string]ServerConfig{
		"mixed":              {TLSCert: "cert", TLSKey: "key", HTTPS: &HTTPSConfig{CertFile: "cert", KeyFile: "key"}},
		"half_legacy":        {TLSCert: "cert"},
		"missing_https_key":  {HTTPS: &HTTPSConfig{CertFile: "cert"}},
		"same_listener":      {Listen: ":25100", HTTPS: &HTTPSConfig{Listen: ":25100", CertFile: "cert", KeyFile: "key"}},
		"wrong_plain_scheme": {PublicURL: "https://example.com"},
		"wrong_tls_scheme":   {HTTPS: &HTTPSConfig{PublicURL: "http://example.com", CertFile: "cert", KeyFile: "key"}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := loadConfig(writeTestConfig(t, Config{Version: 1, Server: server})); err == nil {
				t.Fatal("invalid transport configuration accepted")
			}
		})
	}
}

func TestInstanceHTTPSRequired(t *testing.T) {
	f := testFixture(t, func(c *Config) {
		c.Server.HTTPS = &HTTPSConfig{CertFile: "cert", KeyFile: "key"}
		c.InstanceGrants[0].Access.RequireHTTPS = true
	})
	f.connect("linux-151")
	f.must("POST", "/api/v1/exec", "secret-consumer", testExec("linux_exec_command", map[string]any{}), 403)
	srv := httptest.NewTLSServer(f.s.Handler())
	defer srv.Close()
	if got := tlsRequest(t, srv, "GET", workspaceCatalogPath, "secret-consumer", nil, nil); got.status != 200 {
		t.Fatal(got.raw)
	}
	cfg := f.s.Config()
	cfg.Server.HTTPS = nil
	if _, e := loadConfig(writeTestConfig(t, cfg)); e == nil {
		t.Fatal("grant downgraded to HTTP")
	}
}
