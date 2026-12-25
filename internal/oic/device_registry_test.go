package oic

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func deviceRegistryPeer(name string) *connection {
	profile := ConnectionConfig{Name: name, URL: "wss://" + name + ".example/api/v1/oic/connect", InstanceID: name, ChannelID: "device", CredentialEnv: "DEVICE_LINK"}
	r := &protocol.DeviceRegistry{InstanceID: name, InstanceRef: "packages", SourceHost: "store", Sources: map[string]protocol.Source{
		"resolve_package": {Channel: "store", App: "registry", Action: "resolve_package"},
		"search_packages": {Channel: "store", App: "registry", Action: "search_packages"},
	}}
	return &connection{profile: profile, registry: profile.deviceRegistry(r)}
}

func TestAutomaticRegistrySelection(t *testing.T) {
	ctx := t.Context()
	home, office := deviceRegistryPeer("home"), deviceRegistryPeer("office")
	h := &Host{device: newDeviceState(), peers: map[string]*connection{"home": home, "office": office}}
	if h.selectRegistry(ctx, "").name != "" || h.selectRegistry(ctx, "office").peer != office {
		t.Fatal("ambiguous automatic selection")
	}
	remote := context.WithValue(ctx, originKey{}, home)
	if h.selectRegistry(remote, "office").peer != nil || h.selectRegistry(remote, "").peer != home {
		t.Fatal("management on another OIS inherited the Registry")
	}
	h.device.Registries["office"] = "https://manual.example"
	if src := h.selectRegistry(ctx, ""); src.endpoint != h.device.Registries["office"] || src.peer != nil {
		t.Fatal("automatic source replaced a manual source")
	}
	h.device.Settings["default_registry"] = "home"
	if h.selectRegistry(ctx, "").peer != home {
		t.Fatal("ignored selected source")
	}
	delete(h.peers, "home")
	if h.selectRegistry(ctx, "").name != "" {
		t.Fatal("silently switched Registry after disconnect")
	}
	for _, update := range []func(*ConnectionConfig){
		func(p *ConnectionConfig) { p.InstanceID = "changed" },
		func(p *ConnectionConfig) { p.URL = "ws://127.0.0.1" },
		func(p *ConnectionConfig) { p.CredentialEnv = "" },
	} {
		p := home.profile
		update(&p)
		if p.deviceRegistry(home.registry) != nil {
			t.Fatal("accepted unverified Registry")
		}
	}
}

func TestRegistryUsesPairedInternalOrigin(t *testing.T) {
	s := registrySource{endpoint: "https://127.0.0.1:18910", peer: deviceRegistryPeer("internal")}
	sha := strings.Repeat("b", 64)
	path := "/api/v1/registry/artifacts/" + sha + ".zip"
	raw := "https://site.example" + path
	for _, uri := range []string{raw, raw + "?x=1", "https://site.example/other.zip", strings.Replace(raw, sha, strings.Repeat("a", 64), 1)} {
		result := map[string]any{"url": uri, "sha256": sha}
		s.pinArtifactEndpoint(result)
		expected := uri
		if uri == raw {
			expected = s.endpoint + path
		}
		if result["url"] != expected {
			t.Fatal(result)
		}
	}
}

func TestDeviceCredentialOnlyOnBoundDownload(t *testing.T) {
	t.Setenv("DEVICE_LINK", "device-token")
	h := &Host{device: newDeviceState(), peers: map[string]*connection{"office": deviceRegistryPeer("office")}}
	h.config.Host.ID = "laptop"
	src := h.selectRegistry(t.Context(), "")
	r := RegistryOrigin{Name: src.name, Endpoint: src.endpoint, InstanceRef: src.binding.InstanceRef, Instance: src.instance, Binding: hashValue(src.binding)}
	digest := strings.Repeat("a", 64)
	url := r.Endpoint + "/api/v1/registry/artifacts/" + digest + ".zip"
	check := func(raw string, origin RegistryOrigin, authorized bool) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "GET", raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		client, err := h.downloadClient(req, digest, origin)
		if err != nil {
			t.Fatal(err)
		}
		defer client.CloseIdleConnections()
		if client.CheckRedirect == nil || client.CheckRedirect(req, []*http.Request{req}) == nil {
			t.Fatal("download allows redirect")
		}
		if authorized {
			if req.Header.Get("Authorization") != "Bearer device-token" || req.Header.Get("Loom-Host-ID") != "laptop" ||
				req.Header.Get("Loom-Channel-ID") != "device" || req.Header.Get("Loom-Expected-Instance") != r.Instance {
				t.Fatal("device headers missing")
			}
		} else if len(req.Header) != 0 {
			t.Fatal("unrelated request inherited device information")
		}
	}
	check(url, r, true)
	check(url, RegistryOrigin{}, false)
	check(url+"?next=other", r, false)
	check(strings.Replace(url, digest, strings.Repeat("b", 64), 1), r, false)
	check(strings.Replace(url, r.Endpoint, r.Endpoint+".invalid", 1), r, false)
	h.peers["office"].registry.SourceHost = "replacement"
	req, _ := http.NewRequestWithContext(t.Context(), "GET", url, nil)
	if _, err := h.downloadClient(req, digest, r); err == nil || len(req.Header) != 0 {
		t.Fatal("retained device credentials after a binding change")
	}
}
