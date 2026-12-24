package ois

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"os"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Only explicitly authenticated channels may use the deployment's optional
// Registry. Channel membership alone also includes anonymous installations.
func (s *Server) registryChannelLocked(channel string) bool {
	if enrollment, ok := s.state.DeviceEnrollments[channel]; ok && !enrollment.enabled(s.cfg.DeviceInvites) {
		return false
	}
	return s.state.HostTokens[channel] != "" || os.Getenv(s.state.Channels[channel].CredentialEnv) != ""
}

// The server pins a trusted source and a read-only instance grant.
// A matching package or display name alone must never confer this trust.
func (s *Server) deviceRegistryLocked(channel, host string) *protocol.DeviceRegistry {
	cfg := s.cfg.DeviceRegistry
	if cfg == nil || host == "" || s.state.Channels[channel].ExpectedHostID != host || !s.registryChannelLocked(channel) {
		return nil
	}
	id := ""
	for key, pub := range s.state.Published {
		if pub.Automatic && pub.Channel == cfg.Channel && pub.App == cfg.App {
			if id != "" {
				return nil
			}
			id = key
		}
	}
	bearer := os.Getenv(cfg.CredentialEnv)
	if id == "" || bearer == "" {
		return nil
	}
	svc, _, err := s.authorizedBindingLocked(id, bearer, true, false)
	if err != nil || svc.Access.CredentialEnv != cfg.CredentialEnv || len(svc.Events) > 0 || len(svc.Actions) > 6 {
		return nil
	}
	r := &protocol.DeviceRegistry{InstanceID: s.state.InstanceID, InstanceRef: id, Sources: make(map[string]Source)}
	for _, member := range svc.Actions {
		r.Sources[member.Name] = member.Source
	}
	source := r.Sources["resolve_package"].Channel
	r.SourceHost = s.state.Channels[source].ExpectedHostID
	if !r.Valid() || !s.registryChannelLocked(source) {
		return nil
	}
	return r
}

// Recheck at acceptance and again on the dispatching replica. This is a
// separate scope from app_consumers, with no catalog or subscription rights.
func (s *Server) registryScopeLocked(origin appOrigin, instance, action string, expected *Source) (AppConsumer, bool) {
	r := s.deviceRegistryLocked(origin.Channel, origin.Host)
	if r == nil || origin.App != "oic" || instance != r.InstanceRef || expected == nil {
		return AppConsumer{}, false
	}
	if source, ok := r.Sources[action]; !ok || source != *expected {
		return AppConsumer{}, false
	}
	return AppConsumer{Instances: []string{instance}, CredentialEnv: s.cfg.DeviceRegistry.CredentialEnv}, true
}

func (c *connection) deviceRegistryRequest(ctx context.Context, f protocol.Frame) outcome {
	if !c.secureDevice || f.Type != "request" || f.ParentCallID != "" || f.OperationID != "" || f.ChildID == "" || len(f.ChildID) > 200 {
		return appDenied()
	}
	s := c.s
	s.mu.RLock()
	scope, ok := s.registryScopeLocked(c.origin(f), f.InstanceRef, f.Action, f.ExpectedSource)
	s.mu.RUnlock()
	if !ok {
		return appDenied()
	}
	bearer := scope.token(f.InstanceRef)
	if bearer == "" {
		return appDenied()
	}
	// The upstream cursor can contain a private package name even when
	// the last row of a page was filtered. Bind it to the requesting device.
	var pages cipher.AEAD
	aad := []byte(c.channel + "\x00" + f.InstanceRef + "\x00" + f.Action)
	if s.cfg.RegistryArtifacts != nil {
		key := sha256.Sum256([]byte("loom.device-registry.cursor.v1\x00" + bearer))
		block, _ := aes.NewCipher(key[:])
		var err error
		pages, err = cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			return appDenied()
		}
		if text, _ := f.Input["cursor"].(string); text != "" {
			b, err := base64.RawURLEncoding.DecodeString(text)
			if err != nil || len(b) > 2048 {
				return appDenied()
			}
			plain, err := pages.Open(nil, nil, b, aad)
			if err != nil {
				return appDenied()
			}
			f.Input["cursor"] = string(plain)
		}
	}
	var response outcome
	if s.native != nil {
		response = c.activeCall(ctx, f, scope, bearer)
	} else {
		key := storage.Digest(c.channel, "registry", f.ChildID)
		_, response = s.invoke(ctx, f.InstanceRef, f.Action, f.Input, bearer, true, "", f.ExpectedSource, key, f.ExpectedRevision)
	}
	if response.err != nil {
		return response
	}
	var result map[string]any
	if decodeJSONNumbers(response.result, &result) != nil || result == nil {
		return outcome{err: protocol.Err("EXECUTION_ERROR", "invalid Registry response")}
	}
	if err := s.deviceRegistryResult(c.channel, result); err != nil {
		return outcome{err: protocol.Err("FORBIDDEN", "Registry result not available for this device")}
	}
	if cursor, _ := result["next_cursor"].(string); pages != nil && cursor != "" {
		result["next_cursor"] = base64.RawURLEncoding.EncodeToString(pages.Seal(nil, nil, []byte(cursor), aad))
	}
	return appReply(result)
}
