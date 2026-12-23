package ois

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Workspace services are opt-in via a paired scope or a deployment credential.
// The persistent record owns the Service ID; only live registrations can supply
// routes. A cached Service alone can never authorize dispatch after a restart.
type WorkspaceConfig struct {
	CredentialEnv           string            `yaml:"credential_env,omitempty" json:"credential_env,omitempty"`
	ManagementCredentialEnv string            `yaml:"management_credential_env,omitempty" json:"management_credential_env,omitempty"`
	ServiceIDs              map[string]string `yaml:"service_ids,omitempty" json:"service_ids,omitempty"`
	HostProjects            map[string]string `yaml:"host_projects,omitempty" json:"host_projects,omitempty"`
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

type workspaceCandidate struct {
	profile  workspaceProfile
	apps     map[string][]protocol.AppInfo
	project  string
	conflict bool
}

var workspaceActions = map[string][]string{
	"files":    {"list_directory", "find_files", "search_content", "read_file", "write_file", "edit_file", "view_image"},
	"terminal": {"exec_command", "write_stdin"},
	"skills":   {"list_skills", "read_skill"},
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

func (s *Server) workspaceEnabledLocked() bool {
	if s.cfg.Workspaces.CredentialEnv != "" {
		return true
	}
	for _, grant := range s.state.ConsumerGrants {
		if grant.Workspaces {
			return true
		}
	}
	return false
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

func (s *Server) workspaceServiceID(host string) string {
	for id, owner := range s.state.WorkspaceHosts {
		if _, managed := s.state.WorkspacePublications[id]; !managed && owner == host {
			return id
		}
	}
	if id := s.cfg.Workspaces.ServiceIDs[host]; id != "" {
		return id
	}
	return "ra-workspace-" + hostAlias(host)
}

// Never pair by the App's name or the presence of a single known action.
// Both mandatory roles must be complete on one authenticated channel and root.
func (c workspaceCandidate) roleMembers(role string) []ServiceAction {
	if len(c.apps[role]) != 1 {
		return nil
	}
	app := c.apps[role][0]
	if !app.Ready {
		return nil
	}
	var out []ServiceAction
	for _, name := range workspaceActions[role] {
		for _, action := range app.Actions {
			if action.Name == name && action.Ready && action.InputSchema != nil {
				// Adding a second project must not rename the first one's members.
				out = append(out, ServiceAction{Name: name + "__" + c.profile.rootID[:12],
					Source: Source{Channel: c.profile.Channel, App: app.App, Action: name}})
				break
			}
		}
	}
	if len(out) != len(workspaceActions[role]) {
		return nil
	}
	return out
}

func (s *Server) workspaceCandidatesLocked() map[string][]*workspaceCandidate {
	hosts := map[string][]*workspaceCandidate{}
	for _, ch := range keys(s.directoryLocked()) {
		conn := s.registeredLocked(ch)
		if !s.workspaceChannelLocked(ch, conn) {
			continue
		}
		grouped := map[string]*workspaceCandidate{}
		for _, app := range s.snapshots[ch].Apps {
			role := app.Workspace
			if role == nil || !rootHash.MatchString(role.RootID) || workspaceActions[role.Role] == nil ||
				(role.Project != "" && (!validID(role.Project) || len(role.Project) > 64)) {
				continue
			}
			key := role.RootID
			c := grouped[key]
			if c == nil {
				alias := hostAlias(conn.hostID)
				c = &workspaceCandidate{
					profile: workspaceProfile{Host: alias, Channel: ch, rootID: role.RootID, Members: map[string]string{}},
					apps:    map[string][]protocol.AppInfo{},
				}
				grouped[key] = c
			}
			// The required roles own the project label. Installing Skills later
			// must never rename or disable the original file/terminal workspace.
			if role.Role != "skills" && role.Project != "" {
				if c.project != "" && c.project != role.Project {
					c.conflict = true
				}
				c.project = role.Project
			}
			c.apps[role.Role] = append(c.apps[role.Role], app)
		}
		for _, key := range keys(grouped) {
			c := grouped[key]
			if skills := c.apps["skills"]; len(skills) == 1 {
				label := skills[0].Workspace.Project
				if label != "" && c.project != "" && label != c.project {
					delete(c.apps, "skills")
				}
			}
			if c.project == "" {
				c.project = key[:12]
			}
			c.profile.Ref = c.profile.Host + "." + c.project
			if s.cfg.Workspaces.HostProjects[conn.hostID] == c.project {
				c.profile.Ref = c.profile.Host
			}
			hosts[conn.hostID] = append(hosts[conn.hostID], c)
		}
	}
	return hosts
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
	next, managers, issues := s.projectServicesLocked(profiles)
	var hosts map[string][]*workspaceCandidate
	if s.workspaceEnabledLocked() {
		hosts = s.workspaceCandidatesLocked()
	}
	for _, host := range keys(hosts) {
		id := s.workspaceServiceID(host)
		state := &s.state
		if next != nil {
			state = next
		}
		_, reserved := state.WorkspacePublications[id]
		if _, occupied := state.Services[id]; reserved || (occupied && state.WorkspaceHosts[id] != host) {
			issues = append(issues, workspaceIssue{host, "SERVICE_ID_CONFLICT"})
			continue
		}
		env := s.cfg.Workspaces.CredentialEnv
		if env == "" {
			env = "LOOM_OI_PAIRING_ONLY"
		}
		svc := Service{Actions: []ServiceAction{}, Access: Access{CredentialEnv: env}}
		bindings := map[string]legacyWorkspaceBinding{}
		refs, roots := map[string]int{}, map[string]int{}
		for _, c := range hosts[host] {
			refs[c.profile.Ref]++
			roots[c.profile.rootID[:12]]++
		}
		for _, c := range hosts[host] {
			p := c.profile
			// During rolling upgrades old static apps can remain loaded beside
			// the new project instances. Never advertise a confirmed pair twice.
			if state.migratedWorkspace(id, p.Ref) {
				continue
			}
			if c.conflict || refs[p.Ref] > 1 || roots[p.rootID[:12]] > 1 {
				issues = append(issues, workspaceIssue{host, "AMBIGUOUS_WORKSPACE"})
				continue
			}
			files, terminal := c.roleMembers("files"), c.roleMembers("terminal")
			if len(files) == 0 || len(terminal) == 0 {
				issues = append(issues, workspaceIssue{host, "FILES_OR_TERMINAL_UNAVAILABLE"})
				continue
			}
			skills := c.roleMembers("skills")
			if len(skills) == 0 {
				issues = append(issues, workspaceIssue{host, "SKILLS_UNAVAILABLE"})
			}
			members := append(append(files, terminal...), skills...)
			for _, m := range members {
				p.Members[m.Source.Action] = m.Name
			}
			// Include validated sources and contracts, not just names. A replaced
			// App or changed workspace cannot reuse the previous Run's revision.
			contracts := make([]ServiceAction, 0, len(members))
			for _, m := range members {
				contracts = append(contracts, s.resolveMemberLocked(m))
			}
			data, _ := json.Marshal([]any{s.state.InstanceID, host, id, p.Ref, p.rootID, contracts})
			p.Revision = secretDigest(string(data))
			svc.Actions = append(svc.Actions, members...)
			profiles[id] = append(profiles[id], p)
			bindings[id+"/"+p.Ref] = legacyWorkspaceBinding{Channel: p.Channel, RootID: p.rootID}
		}
		changed := !reflect.DeepEqual(s.state.Services[id], svc)
		for key, binding := range bindings {
			if state.LegacyBindings[key] != binding {
				changed = true
			}
		}
		if len(svc.Actions) == 0 || !changed {
			continue
		}
		if next == nil {
			copy := cloneState(s.state)
			next = &copy
			if next.WorkspaceHosts == nil {
				next.WorkspaceHosts = map[string]string{}
			}
		}
		next.Services[id] = svc
		next.WorkspaceHosts[id] = host
		if next.LegacyBindings == nil {
			next.LegacyBindings = map[string]legacyWorkspaceBinding{}
		}
		for key, binding := range bindings {
			next.LegacyBindings[key] = binding
		}
	}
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

func (s *Server) workspaceIdentityLocked(id, name, identity string, source Source, expected *Source, selected *workspaceSelection, bearer string, secure bool, grantDigest string) (string, *protocol.Error) {
	if s.isManagerLocked(id) {
		if expected == nil || selected != nil {
			return "", protocol.Err("INVALID_REQUEST", "workspace management requires expected_source and no execution binding")
		}
		if !s.workspaceManagers[id] {
			return "", protocol.Err("BINDING_CHANGED", "workspace manager is not currently registered")
		}
		return "workspace-manager:" + identity, nil
	}
	// An ordinary Service may publish an alias of an instance member. Require
	// both grants and check against the exact same live execution binding.
	if s.state.WorkspaceHosts[id] == "" {
		app := s.sourceAppLocked(source)
		if s.state.WorkspaceSources[instanceKey(source)] != "" && (app.Workspace == nil || app.Workspace.Role != "member") {
			return "", protocol.Err("FORBIDDEN", "workspace source requires its dedicated service")
		}
		if role := app.Workspace; role != nil {
			switch role.Role {
			case "manager":
				return "", protocol.Err("FORBIDDEN", "workspace management requires its dedicated service")
			case "member":
				id = projectID(role.WorkspaceID)
				if !s.publishedSourceLocked(id, source) {
					return "", protocol.Err("BINDING_CHANGED", "workspace instance is unavailable")
				}
				_, canonicalIdentity, err := s.accessedServiceForGrantLocked(id, bearer, secure, false, grantDigest)
				if err != nil {
					return "", err
				}
				identity = canonicalIdentity
				name = source.Action
			}
		}
	}
	if s.state.WorkspaceHosts[id] == "" {
		if selected != nil {
			return "", protocol.Err("BINDING_CHANGED", "service is not a managed workspace")
		}
		return identity, nil
	}
	if expected == nil || selected == nil {
		return "", protocol.Err("INVALID_REQUEST", "managed calls require workspace and expected_source")
	}
	for _, p := range s.workspaces[id] {
		if *selected == p.workspaceSelection && expected.Channel == p.Channel && p.Members[expected.Action] == name &&
			s.state.Channels[p.Channel].ExpectedHostID == s.state.WorkspaceHosts[id] {
			return "workspace:" + p.rootID + ":" + identity, nil
		}
	}
	return "", protocol.Err("BINDING_CHANGED", "workspace is unavailable or its binding changed")
}
