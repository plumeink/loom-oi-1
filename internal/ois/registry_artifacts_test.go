package ois

import (
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRegistryArtifactIdentityAndFilter(t *testing.T) {
	t.Setenv("READ_TOKEN", "read")
	t.Setenv("STORE_TOKEN", "store")
	dir := t.TempDir()
	const origin = "http://127.0.0.1:8851"
	cfg := Config{DeviceRegistry: &RegistrySource{Channel: "store", App: "registry", CredentialEnv: "READ_TOKEN"}, Server: ServerConfig{PublicURL: "https://b.example", TLSCert: "c", TLSKey: "k"},
		RegistryArtifacts: &RegistryArtifactsConfig{Directory: dir, Origin: origin}}
	if err := cfg.RegistryArtifacts.validate(cfg); err != nil {
		t.Fatal(err)
	}
	svc := instanceBinding{Access: Access{CredentialEnv: "READ_TOKEN", RequireHTTPS: true}}
	for _, name := range []string{"search_packages", "resolve_package"} {
		svc.Actions = append(svc.Actions, BoundAction{Name: name, Source: Source{Channel: "store", App: "registry", Action: name}})
	}
	s := &Server{cfg: cfg, state: persisted{InstanceID: "b", HostTokens: map[string]string{"device": secretDigest("test")},
		Channels:  map[string]Channel{"device": {ExpectedHostID: "laptop"}, "store": {ExpectedHostID: "store", CredentialEnv: "STORE_TOKEN"}},
		Published: map[string]hostPublication{"registry": {Automatic: true, Host: "store", Channel: "store", App: "registry"}}, Bindings: map[string]instanceBinding{"registry": svc}}}
	s.cfg.Channels = s.state.Channels
	s.cfg.InstanceGrants = []InstanceGrant{{Channel: "store", App: "registry", All: true, Access: svc.Access}}
	data := "zip"
	sha := fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
	restricted := strings.Repeat("a", 64)
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("access.json", fmt.Sprintf("{%q:[\"device\"],%q:[\"other\"]}", sha, restricted))
	write(sha+".zip", data)
	list := map[string]any{"items": []any{map[string]any{"sha256": sha}, map[string]any{"sha256": restricted}}}
	if s.deviceRegistryResult("device", list) != nil || len(list["items"].([]any)) != 1 {
		t.Fatal(list)
	}
	row := map[string]any{"sha256": sha, "url": origin + "/" + sha + ".zip"}
	if s.deviceRegistryResult("device", row) != nil || row["url"] != "https://b.example"+registryDownloadPrefix+sha+".zip" {
		t.Fatal(row)
	}
	if s.deviceRegistryResult("device", row) == nil {
		t.Fatal("untrusted origin accepted")
	}
	get := func(host, instance, bearer string, want int) {
		t.Helper()
		req := httptest.NewRequest("GET", row["url"].(string), nil)
		req.SetPathValue("zip", sha+".zip")
		req.Header.Set("Loom-Host-ID", host)
		req.Header.Set("Loom-Channel-ID", "device")
		req.Header.Set("Loom-Expected-Instance", instance)
		req.Header.Set("Authorization", "Bearer "+bearer)
		w := httptest.NewRecorder()
		s.registryDownload(w, req)
		if w.Code != want || want == 200 && w.Body.String() != data {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	get("laptop", "b", "test", 200)
	get("laptop", "a", "test", 403)
	get("laptop", "b", "read", 403)
	get("other", "b", "test", 403)
	write(sha+".zip", "bad")
	get("laptop", "b", "test", 404)
	write(sha+".zip", data)
	write("access.json", "{}")
	get("laptop", "b", "test", 404)
}
