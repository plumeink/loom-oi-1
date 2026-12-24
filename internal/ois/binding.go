package ois

import (
	"fmt"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

type BoundAction struct {
	Name        string         `yaml:"name,omitempty" json:"name"`
	Source      Source         `yaml:"source" json:"source"`
	Description string         `yaml:"description,omitempty" json:"description,omitempty"`
	InputSchema map[string]any `yaml:"input_schema,omitempty" json:"input_schema"`
}

type instanceBinding struct {
	Events  []BoundEvent  `yaml:"events,omitempty" json:"events,omitempty"`
	Actions []BoundAction `yaml:"actions" json:"actions"`
	Access  Access        `yaml:"access" json:"access"`
}

func validateBinding(id string, svc instanceBinding, channels map[string]Channel, server ServerConfig) error {
	if !validID(id) || (svc.Actions == nil && len(svc.Events) == 0) {
		return fmt.Errorf("instance requires a valid ID and actions array")
	}
	if svc.Access.RequireHTTPS && server.httpsURL() == "" {
		return fmt.Errorf("instance %s requires HTTPS but no HTTPS listener is configured", id)
	}
	seen := make(map[string]bool)
	for _, m := range svc.Events {
		if _, ok := channels[m.Source.Channel]; !ok || !validID(m.Name) || !validID(m.Source.App) || !validID(m.Source.Event) || seen[m.Name] {
			return fmt.Errorf("instance %s needs unique events with fixed sources", id)
		}
		seen[m.Name] = true
	}
	for _, member := range svc.Actions {
		if !validID(member.Name) || seen[member.Name] {
			return fmt.Errorf("instance %s requires distinct valid member names", id)
		}
		if _, ok := channels[member.Source.Channel]; !ok || !validID(member.Source.App) || !validID(member.Source.Action) {
			return fmt.Errorf("instance %s member %s requires a known channel and valid app/action", id, member.Name)
		}
		seen[member.Name] = true
	}
	return nil
}

func (s *Server) resolveMemberLocked(member BoundAction) BoundAction {
	if member.InputSchema == nil {
		action, _ := s.catalogActionLocked(member.Source)
		member.InputSchema = action.InputSchema
		if member.Description == "" {
			member.Description = action.Description
		}
	}
	return member
}

func (s *Server) bindingViewLocked(id string, svc instanceBinding) map[string]any {
	actions := make([]BoundAction, 0, len(svc.Actions))
	for _, member := range svc.Actions {
		actions = append(actions, s.resolveMemberLocked(member))
	}
	view := map[string]any{"id": id, "actions": actions, "access": svc.Access}
	if len(svc.Events) > 0 {
		view["events"] = svc.Events
	}
	if p, ok := s.state.Published[id]; ok {
		p.describe(view)
	}
	if owner := s.state.WorkspaceHosts[id]; owner != "" {
		view["workspace_host"] = owner

		if pub, ok := s.state.WorkspacePublications[id]; ok {
			pub.describe(view, owner)
			view["ready"] = s.workspaceManagers[id] || len(s.workspaces[id]) != 0
		}
	}
	return view
}

func (s *Server) authorizedBindingLocked(id, bearer string, secure, mcp bool) (instanceBinding, string, *protocol.Error) {
	return s.authorizedBindingForGrantLocked(id, bearer, secure, mcp, "")
}

func (s *Server) authorizedBindingForGrantLocked(id, bearer string, secure, mcp bool, relayDigest string) (instanceBinding, string, *protocol.Error) {
	svc, ok := s.state.Bindings[id]
	if !ok {
		return instanceBinding{}, "", protocol.Err("NOT_FOUND", "instance does not exist at this endpoint")
	}
	digest := secretDigest(bearer)
	if relayDigest != "" {
		digest = relayDigest
	}
	if grant, ok := s.state.ConsumerGrants[digest]; ok {
		if s.state.Published[id].DeviceApp {
			return instanceBinding{}, "", protocol.Err("FORBIDDEN", "enrolled device instances require the enrollment consumer")
		}
		if svc.Access.RequireHTTPS && !secure {
			return instanceBinding{}, "", protocol.Err("HTTPS_REQUIRED", "this instance requires an HTTPS connection")
		}
		if s.isManagerLocked(id) {
			if !grant.WorkspaceManagers[id] {
				return instanceBinding{}, "", protocol.Err("FORBIDDEN", "workspace management is outside this pairing grant")
			}
			return svc, "paired:" + grant.ID + ":" + id, nil
		}
		if s.state.WorkspaceHosts[id] != "" {
			if !grant.Workspaces {
				return instanceBinding{}, "", protocol.Err("FORBIDDEN", "workspace scope is outside this pairing grant")
			}
			return svc, "paired:" + grant.ID + ":" + id, nil
		}
		if svc.Access.CredentialEnv == "" {
			return svc, "anonymous:" + id, nil
		}
		if !grant.permits(id, svc.Access) {
			return instanceBinding{}, "", protocol.Err("FORBIDDEN", "instance is outside this pairing grant")
		}
		return svc, "paired:" + grant.ID + ":" + id, nil
	}
	if relayDigest != "" || strings.HasPrefix(bearer, pairedPrefix) {
		return instanceBinding{}, "", protocol.Err("UNAUTHENTICATED", "pairing grant is no longer valid")
	}
	if p := s.state.Published[id]; p.Automatic {
		svc = s.instanceScopeLocked(p, svc, bearer)
	}
	if svc.Access.CredentialEnv == pairedOnly {
		return instanceBinding{}, "", protocol.Err("UNAUTHENTICATED", "requires an approved instance pairing")
	}
	if p := s.state.Published[id]; p.EnrollmentSubject != "" && !s.state.DeviceEnrollments[p.Channel].enabled(s.cfg.DeviceInvites) {
		return instanceBinding{}, "", protocol.Err("UNAUTHENTICATED", "device enrollment policy is no longer active")
	}
	if s.isManagerLocked(id) {
		if !s.managementCredential(bearer) {
			return instanceBinding{}, "", protocol.Err("UNAUTHENTICATED", "workspace management credentials required")
		}
		return svc, "consumer:" + id + ":" + s.cfg.Workspaces.ManagementCredentialEnv, nil
	}
	if s.state.WorkspaceHosts[id] != "" {
		if !s.workspaceCredential(bearer) {
			return instanceBinding{}, "", protocol.Err("UNAUTHENTICATED", "workspace consumer credentials required")
		}
		return svc, "consumer:" + id + ":" + s.cfg.Workspaces.CredentialEnv, nil
	}
	identity, err := authorizeAccess(id, svc.Access, bearer, secure)
	return svc, identity, err
}
