package ois

import (
	"context"
	"crypto/hmac"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Approval lives on OIS. An untrusted Host cannot mint a grant by attaching
// metadata, guessing a instance name, or simply declaring a new instance.
// Only the issuer can return a sealed preview to the install endpoint.
const devicePlanPrefix = "dev1."

func deviceInstanceScope(host, pkg, instance, publisher string, svc *protocol.AppExports) string {
	if !validID(pkg) || !validID(publisher) || !validID(instance) || instance == "oic" || pkg == "oic" || svc == nil ||
		svc.Name != protocol.DeviceInstanceRef(host, instance) || len(svc.Actions) == 0 {
		return ""
	}
	seen := map[string]bool{}
	for _, action := range svc.Actions {
		if !validID(action) || seen[action] {
			return ""
		}
		seen[action] = true
	}
	data, _ := json.Marshal([]any{host, pkg, instance, publisher, svc.Name, svc.Actions})
	return secretDigest(string(data))
}

func (s *Server) devicePlanMAC(channel, recipient, plan, scope string) []byte {
	data, _ := json.Marshal([]string{channel, recipient, plan, scope})
	return s.catalogMAC("device-instance-plan/v1\x00", data)
}

func (s *Server) sealDevicePlan(channel, recipient string, args map[string]any, out outcome) outcome {
	deny := outcome{err: protocol.Err("INVALID_RESULT", "device did not return the requested publication preview")}
	var p struct {
		Plan     string `json:"plan_id"`
		Host     string
		Channel  string
		SHA256   string
		Version  string
		Packages []struct {
			Name     string
			Actions  []string
			Registry struct{ Publisher, Kind, Package string }
		}
		Instances []struct {
			ID      string `json:"instance_id"`
			Package string
			Exports *protocol.AppExports `json:"exports"`
		}
	}
	if json.Unmarshal(out.result, &p) != nil || p.Host != channel || p.Channel != channel || len(p.Plan) != 64 ||
		p.Version != args["version"] || p.SHA256 != args["sha256"] || len(p.Packages) != 1 || len(p.Instances) != 1 {
		return deny
	}
	instance, pkg := p.Instances[0], p.Packages[0]
	expected, _ := args["instance"].(map[string]any)
	name, _ := expected["name"].(string)
	if name == "" {
		name = pkg.Name
	}
	if name != instance.ID || !validID(p.Plan) || pkg.Name != instance.Package || pkg.Registry.Kind != "app" ||
		pkg.Registry.Package != pkg.Name || args["source"] != "app/"+pkg.Registry.Publisher+"/"+pkg.Name {
		return deny
	}
	scope := deviceInstanceScope(channel, pkg.Name, instance.ID, pkg.Registry.Publisher, instance.Exports)
	if scope == "" || slices.ContainsFunc(instance.Exports.Actions, func(action string) bool { return !slices.Contains(pkg.Actions, action) }) {
		return deny
	}
	// Use the replicated catalog signing key so any replica can accept the
	// install. Never pass the sealed value back to the Host.
	mac := hex.EncodeToString(s.devicePlanMAC(channel, recipient, p.Plan, scope))
	var reply map[string]json.RawMessage
	if json.Unmarshal(out.result, &reply) != nil {
		return deny
	}
	reply["plan_id"], _ = json.Marshal(devicePlanPrefix + p.Plan + "." + scope + "." + mac)
	out.result, _ = json.Marshal(reply)
	return out
}

func (s *Server) openDevicePlan(channel, recipient, id string) (string, string) {
	parts := strings.Split(strings.TrimPrefix(id, devicePlanPrefix), ".")
	if len(parts) != 3 || len(parts[0]) != 64 || len(parts[1]) != 64 {
		return "", ""
	}
	mac, err := hex.DecodeString(parts[2])
	if err != nil || !hmac.Equal(mac, s.devicePlanMAC(channel, recipient, parts[0], parts[1])) {
		return "", ""
	}
	return parts[0], parts[1]
}

func (s *Server) devicePublicationLocked(channel string, enrollment deviceEnrollment, operator, app protocol.AppInfo) (string, hostPublication, instanceBinding, string) {
	cfg := s.state.Channels[channel]
	c := s.live[channel]
	none := func() (string, hostPublication, instanceBinding, string) {
		return "", hostPublication{}, instanceBinding{}, ""
	}
	if c == nil || !c.secureDevice || !enrollment.enabled(s.cfg.DeviceInvites) || enrollment.Subject == "" ||
		cfg.ExpectedHostID != channel || s.state.HostTokens[channel] == "" || len(cfg.ManagementActions) != 0 ||
		!app.Ready || app.Workspace != nil || app.App == enrollment.Policy.ManagedApp || slices.Contains(cfg.ManagedApps, app.App) ||
		!operator.Ready || operator.Exports == nil || operator.Exports.Name != "oic" ||
		!slices.Contains(operator.Exports.Actions, "install_app") || !slices.ContainsFunc(operator.Actions, func(a protocol.ActionInfo) bool { return a.Name == "install_app" && a.Ready }) {
		return none()
	}
	scope := deviceInstanceScope(channel, app.Package, app.App, app.DevicePublisher, app.Exports)
	if scope == "" {
		return none()
	}
	approved := enrollment.Apps[app.App] == scope
	if !approved {
		for _, p := range s.pending {
			if p.conn == c && p.deviceScope == scope {
				approved = true
				break
			}
		}
	}
	// Reuse fixed-source publication checks without appending any names or
	// administrative rights to the Channel itself. Never trust App metadata.
	id, pub, svc := publicationFor(channel, cfg, app)
	if id == "" || len(svc.Actions) != len(app.Exports.Actions) {
		return none()
	}
	// A registered instance remains visible to the operator. It is never
	// eligible for generic pairing, even before an explicit device grant.
	svc.Access.CredentialEnv = pairedOnly
	if approved {
		svc.Access.CredentialEnv = enrollment.Policy.ConsumerEnv
	} else {
		scope = ""
	}
	pub.DeviceApp = true
	pub.Revision = app.DeviceBindingRevision()
	if pub.Revision == "" {
		return none()
	}
	pub.EnrollmentSubject = enrollment.Subject
	pub.Metadata = map[string]any{"publisher": app.DevicePublisher}
	return id, pub, svc, scope
}

func (s *Server) forgetDeviceInstance(channel, recipient, instance string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.refreshSharedLocked(ctx); err != nil {
		return err
	}
	enrollment := s.state.DeviceEnrollments[channel]
	if enrollment.Subject != recipient || enrollment.Apps[instance] == "" {
		return nil
	}
	next := cloneState(s.state)
	delete(next.DeviceEnrollments[channel].Apps, instance)
	for id, p := range next.Published {
		if p.DeviceApp && p.Channel == channel && p.App == instance {
			withdraw(&next, id)
		}
	}
	if err := s.saveLocked(next); err != nil {
		return err
	}
	s.state = next
	return nil
}
