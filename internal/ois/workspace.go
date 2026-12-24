package ois

import (
	"regexp"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Only authenticated manager registrations can provide project bindings.
type WorkspaceConfig struct {
	CredentialEnv           string `yaml:"credential_env,omitempty" json:"credential_env,omitempty"`
	ManagementCredentialEnv string `yaml:"management_credential_env,omitempty" json:"management_credential_env,omitempty"`
}

type workspaceSelection struct {
	Ref      string `json:"workspace_ref"`
	Revision string `json:"revision"`
}

type workspaceProfile struct {
	workspaceSelection
	Host    string            `json:"host"`
	Channel string            `json:"channel"`
	Members map[string]string `json:"members"`
	rootID  string
}

type workspaceIssue struct {
	Host string `json:"host"`
	Code string `json:"code"`
}

var rootHash = regexp.MustCompile("^[0-9a-f]{64}$")

func (s *Server) workspaceCredential(token string) bool {
	env := s.cfg.Workspaces.CredentialEnv
	return env != "" && matchesEnv(token, env)
}

func (s *Server) managementCredential(token string) bool {
	env := s.cfg.Workspaces.ManagementCredentialEnv
	return env != "" && matchesEnv(token, env)
}

func (s *Server) hasWorkspaceAppsLocked() bool {
	for ch, c := range s.directoryLocked() {
		if _, enrolled := s.state.DeviceEnrollments[ch]; enrolled || !c.registered {
			continue
		}
		for _, app := range s.snapshots[ch].Apps {
			if app.Workspace != nil {
				return true
			}
		}
	}
	return false
}

// Invited channels may publish only through their named App. Legacy
// workspace roles would implicitly add independent publication rights.
func (s *Server) workspaceChannelLocked(ch string, conn *connection) bool {
	if _, enrolled := s.state.DeviceEnrollments[ch]; enrolled {
		return false
	}
	binding := s.state.Channels[ch]
	return conn.registered && (binding.CredentialEnv != "" || s.state.HostTokens[ch] != "") && binding.ExpectedHostID == conn.hostID
}

func hostAlias(host string) string {
	if len(host) <= 40 && !strings.Contains(host, ".") {
		return host
	}
	// Keep the model function prefix short, deterministic, and provider-safe.
	return strings.ReplaceAll(host[:min(len(host), 27)], ".", "_") + "-" + secretDigest(host)[:12]
}

func (s *Server) workspaceChangedLocked() {
	// Registration and non-workspace calls stay available even on a disk fault.
	// Invalidate the previous routes on failure; a catalog refresh retries the write.
	s.workspaceDirty = true
	_ = s.reconcileWorkspacesLocked()
}

func (s *Server) reconcileWorkspacesLocked() error {
	s.workspaces = nil
	s.workspaceManagers = nil
	s.workspaceIssues = nil
	profiles := make(map[string][]workspaceProfile)
	next, managers, issues := s.projectBindingsLocked(profiles)
	if next != nil {
		if err := validateState(*next, s.cfg.Server); err != nil {
			return err
		}
		if err := s.saveLocked(*next); err != nil {
			return err
		}
		s.state = *next
	}
	s.workspaces = profiles
	s.workspaceManagers = managers
	s.workspaceIssues = issues
	s.workspaceDirty = false
	return nil
}

func (s *Server) workspaceIdentityLocked(id, name, identity string, source Source, expected *Source, revision string) (string, *protocol.Error) {
	if s.isManagerLocked(id) {
		if expected == nil || revision != "" {
			return "", protocol.Err("INVALID_REQUEST", "workspace management requires expected_source and no execution binding")
		}
		if !s.workspaceManagers[id] {
			return "", protocol.Err("BINDING_CHANGED", "workspace manager is not currently registered")
		}
		return "workspace-manager:" + identity, nil
	}
	if s.state.WorkspaceHosts[id] == "" {
		if s.sourceAppLocked(source).Workspace != nil || s.state.WorkspaceSources[instanceKey(source)] != "" {
			return "", protocol.Err("FORBIDDEN", "project member requires its own binding")
		}
		return identity, nil
	}
	if expected == nil || revision == "" {
		return "", protocol.Err("INVALID_REQUEST", "managed calls require workspace and expected_source")
	}
	for _, p := range s.workspaces[id] {
		if revision == p.Revision && expected.Channel == p.Channel && p.Members[expected.Action] == name &&
			s.state.Channels[p.Channel].ExpectedHostID == s.state.WorkspaceHosts[id] {
			return "workspace:" + p.rootID + ":" + identity, nil
		}
	}
	return "", protocol.Err("BINDING_CHANGED", "workspace is unavailable or its binding changed")
}
