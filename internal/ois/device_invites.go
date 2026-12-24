package ois

import (
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// DeviceInviteConfig lets the issuer enroll fresh devices for a recipient.
// After separate local consent it may operate the device's package manager.
// Neither grants ordinary instance or administrative access.
type DeviceInviteConfig struct {
	IssuerEnv   string `yaml:"issuer_env" json:"issuer_env"`
	ConsumerEnv string `yaml:"consumer_env" json:"consumer_env"`
	ManagedApp  string `yaml:"managed_app" json:"managed_app"`
	Capability  string `yaml:"capability" json:"capability"`
}

func (c DeviceInviteConfig) validate(admin AdminConfig) error {
	if !validID(c.ManagedApp) || c.ManagedApp == "oic" || !validID(c.Capability) || c.Capability == "loom.oic.v1" {
		return fmt.Errorf("device_invites requires a valid managed_app and aggregate capability")
	}
	issuer, consumer := os.Getenv(c.IssuerEnv), os.Getenv(c.ConsumerEnv)
	for _, value := range []string{issuer, consumer} {
		if len(strings.Fields(value)) != 1 || strings.TrimSpace(value) != value || strings.HasPrefix(value, pairedPrefix) {
			return fmt.Errorf("device_invites.issuer_env and consumer_env must name nonempty bearer credentials")
		}
	}
	if adminToken := admin.token(); issuer == consumer || issuer == adminToken || consumer == adminToken {
		return fmt.Errorf("device_invites requires separate issuer, consumer and administrator credentials")
	}
	return nil
}

// A withdrawal can remove the instance, but may never reset the channel's
// first-publication grant. Keep its binding separate from the live catalog.
type deviceEnrollment struct {
	// Reviewed scopes outlive a temporary stop. Removal releases the instance.
	Apps    map[string]string  `json:"device_apps,omitempty"`
	Policy  DeviceInviteConfig `json:"policy"`
	Subject string             `json:"subject"`
	Binding *deviceBinding     `json:"binding,omitempty"`
}

type deviceBinding struct {
	WorkspaceID string                     `json:"workspace_id,omitempty"`
	InstanceRef string                     `json:"instance_ref"`
	DeclaredID  string                     `json:"declared_id"`
	Package     string                     `json:"package"`
	Revision    string                     `json:"revision"`
	Members     []protocol.PublishedMember `json:"members"`
}

func (d deviceEnrollment) enabled(cfg *DeviceInviteConfig) bool {
	return cfg != nil && *cfg == d.Policy
}

func (s *Server) inviteDevice(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.DeviceInvites
	if cfg == nil {
		writeError(w, 404, "", protocol.Err("NOT_FOUND", "device invitations are disabled"))
		return
	}
	if !s.pairingTransport(w, r) {
		return
	}
	if !matchesEnv(token(r), cfg.IssuerEnv) {
		writeError(w, 401, "", protocol.Err("UNAUTHENTICATED", "device invitation credential required"))
		return
	}
	var req struct {
		Subject string `json:"subject"`
	}
	if readJSON(w, r, &req) != nil || !subjectPart(req.Subject) {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "valid invitation subject required"))
		return
	}
	p := &hostPairing{
		HostID: protocol.ID("host-"), Approved: true, ManagedApps: []string{cfg.ManagedApp},
		Invitation: &deviceEnrollment{Policy: *cfg, Subject: req.Subject},
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id, poll := s.reserveHostLocked(w, p)
	if id == "" {
		return
	}
	writeJSON(w, 201, map[string]any{
		"host_id": p.HostID, "pairing_id": id, "poll_token": poll,
		"expires_at": p.Expires, "instance_id": s.state.InstanceID,
	})
}

// Match only a managed aggregate. The manager may supply execution helpers
// itself, but its own administrative instance members remain out of scope.
func (d *deviceEnrollment) authorize(id string, app protocol.AppInfo, pub hostPublication, members []protocol.PublishedMember) bool {
	caps, _ := pub.Metadata["capabilities"].([]string)
	if !pub.Aggregate || app.App != d.Policy.ManagedApp || !slices.Contains(caps, d.Policy.Capability) {
		return false
	}
	for _, m := range members {
		if m.App == app.App && (app.Exports == nil || slices.Contains(app.Exports.Actions, m.Action)) {
			return false
		}
	}
	if b := d.Binding; b != nil {
		if b.WorkspaceID != "" && (pub.Metadata["workspace_id"] != b.WorkspaceID || pub.Metadata["binding_revision"] != b.Revision) {
			return false
		}
		return id == b.InstanceRef && pub.localID(id) == b.DeclaredID && pub.Package == b.Package &&
			pub.Revision == b.Revision && slices.Equal(members, b.Members)
	}
	d.Binding = &deviceBinding{
		InstanceRef: id, DeclaredID: pub.localID(id), Package: pub.Package,
		Revision: pub.Revision, Members: slices.Clone(members),
	}
	return true
}
