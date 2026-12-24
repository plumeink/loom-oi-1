package oic

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func (p ConnectionConfig) deviceRegistry(r *protocol.DeviceRegistry) *protocol.DeviceRegistry {
	if !r.Valid() || p.InstanceID != "" && r.InstanceID != p.InstanceID || p.CredentialEnv == "" && p.CredentialFile == "" {
		return nil
	}
	if base := p.baseURL(); !strings.HasPrefix(base, "https://") || validEndpoint(base) != nil {
		return nil
	}
	return r
}

// Keep automatic sources on their authenticated links. They cannot outlive a
// disconnect, replace a manual source or borrow its credentials.
type registrySource struct {
	name, endpoint, instance string
	binding                  registryBinding
	peer                     *connection
}

func (h *Host) registrySources(ctx context.Context) map[string]registrySource {
	sources := make(map[string]registrySource)
	for key, ep := range h.device.Registries {
		sources[key] = registrySource{key, ep, h.device.RegistryIDs[key], h.device.RegistryBindings[key], nil}
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for key, peer := range h.peers {
		if _, manual := sources[key]; manual || peer.registry == nil || origin(ctx) != nil && origin(ctx) != peer {
			continue
		}
		r := peer.registry
		binding := registryBinding{Channel: peer.profile.ChannelID, SourceHost: r.SourceHost, InstanceRef: r.InstanceRef, Sources: r.Sources}
		sources[key] = registrySource{key, peer.profile.baseURL(), r.InstanceID, binding, peer}
	}
	return sources
}

func (h *Host) selectRegistry(ctx context.Context, key string) registrySource {
	sources := h.registrySources(ctx)
	if key = h.registryName(key); key == "" && len(sources) == 1 {
		for _, src := range sources {
			return src
		}
	}
	return sources[key]
}

func (h *Host) registryMatches(r *RegistryOrigin) bool {
	s := h.registrySources(context.Background())[r.Name]
	return s.matches(r) && (s.peer != nil || h.registryRefAllowed(r.Name, r.InstanceRef))
}

func (s registrySource) matches(r *RegistryOrigin) bool {
	return s.name != "" && s.name == r.Name && s.endpoint == r.Endpoint && s.instance == r.Instance &&
		s.binding.InstanceRef == r.InstanceRef && r.Binding == hashValue(s.binding)
}

func (h *Host) listRegistries(ctx context.Context) map[string]any {
	endpoints := make(map[string]string)
	automatic := make(map[string]any)
	for name, s := range h.registrySources(ctx) {
		endpoints[name] = s.endpoint
		if s.peer != nil {
			automatic[name] = map[string]string{"connection": name, "instance_id": s.instance, "instance_ref": s.binding.InstanceRef}
		}
	}
	return map[string]any{"registries": endpoints, "automatic": automatic, "default": str(h.device.Settings, "default_registry")}
}

func (s registrySource) callDevice(ctx context.Context, action string, input map[string]any) (map[string]any, error) {
	source, ok := s.binding.Sources[action]
	if !ok {
		return nil, errors.New("Registry action is not available on this connection")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	response, err := s.peer.Request(ctx, protocol.Frame{
		Type: "request", Target: "registry", App: "oic", InstanceRef: s.binding.InstanceRef,
		Action: action, ExpectedSource: &source, Input: input,
	})
	if err != nil {
		return nil, err
	}
	var result map[string]any
	if json.Unmarshal(response.Result, &result) != nil || result == nil {
		return nil, errors.New("missing Registry result")
	}
	s.pinArtifactEndpoint(result)
	return result, nil
}

// OIS advertises its public URL, while a server-side OIC may reach that same
// instance via its internal TLS listener. A device artifact is addressed by
// digest at the paired origin only. Never forward a credential to a returned host.
func (s registrySource) pinArtifactEndpoint(result map[string]any) {
	sha, _ := result["sha256"].(string)
	raw, _ := result["url"].(string)
	if s.peer == nil || !validDigest(sha) {
		return
	}
	u, err := url.Parse(raw)
	path := "/api/v1/registry/artifacts/" + sha + ".zip"
	if err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && raw == "https://"+u.Host+path {
		result["url"] = s.endpoint + path
	}
}

// The only URL eligible for device authentication is the exact digest route
// on the WSS peer which resolved this package. Raw URL installs, third parties
// and manually configured Registries never receive the device credential.
func (h *Host) downloadClient(req *http.Request, digest string, r RegistryOrigin) (*http.Client, error) {
	if r.Name == "" || !validDigest(digest) || req.URL.String() != r.Endpoint+"/api/v1/registry/artifacts/"+digest+".zip" {
		return h.issuerClient()
	}
	s := h.registrySources(req.Context())[r.Name]
	if !s.matches(&r) {
		return nil, errors.New("Registry connection changed before download")
	}
	if s.peer == nil {
		return h.issuerClient()
	}
	p := s.peer.profile
	token, err := h.transport(p).Credential(req.Context())
	if err != nil {
		return nil, err
	}
	client, err := pairHTTPClient(p.CAFile)
	if err != nil {
		return nil, err
	}
	client.Timeout = 3 * time.Minute
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Loom-Expected-Instance", r.Instance)
	req.Header.Set("Loom-Channel-ID", p.ChannelID)
	req.Header.Set("Loom-Host-ID", h.config.Host.ID)
	return client, nil
}
