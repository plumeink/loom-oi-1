package ois

import (
	"encoding/json"
	"reflect"
	"regexp"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

const (
	managerCapability = "loom.workspace.manager.v1"
	projectCapability = "loom.workspace.v1"
)

// The persisted association reserves an endpoint across disconnects. Only the
// current authenticated registration can supply an executable routing table.
type workspacePublication struct {
	Channel        string    `json:"channel"`
	WorkspaceID    string    `json:"workspace_id,omitempty"`
	Name           string    `json:"name,omitempty"`
	Alias          string    `json:"alias,omitempty"`
	Revision       string    `json:"revision,omitempty"`
	LegacyService  string    `json:"legacy_service,omitempty"`
	LegacyRef      string    `json:"legacy_workspace_ref,omitempty"`
	LegacyRootID   string    `json:"legacy_root_id,omitempty"`
	LegacyInactive bool      `json:"legacy_inactive,omitempty"`
	Withdrawn      bool      `json:"withdrawn,omitempty"`
	UpdatedAt      time.Time `json:"updated_at"`
}

func (p workspacePublication) describe(row map[string]any, host string) {
	kind := managerCapability
	row["host"], row["channel"], row["updated_at"] = host, p.Channel, p.UpdatedAt
	if p.WorkspaceID != "" {
		kind = projectCapability
		row["workspace_id"], row["name"], row["alias"] = p.WorkspaceID, p.Name, p.Alias
		row["manager_service"], row["revision"] = managerID(host), p.Revision
		if p.LegacyRef != "" && !p.LegacyInactive {
			row["legacy_service"], row["legacy_workspace_ref"] = p.LegacyService, p.LegacyRef
		}
	}
	row["metadata"] = map[string]any{"capabilities": []string{kind}}
}

func managerID(host string) string { return "workspace-manager-" + hostAlias(host) }
func projectID(id string) string {
	if len(id) > 100 {
		return "workspace-" + secretDigest(id)
	}
	return "workspace-" + id
}

func (s *Server) isManagerLocked(id string) bool {
	p, exists := s.state.WorkspacePublications[id]
	return exists && p.WorkspaceID == ""
}

var validWorkspaceAlias = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,40}$`)

// A manager is a privileged surface. A newly added or unrelated Action
// registered by a Host must not become callable with a management credential.
func managementAction(name string) bool {
	switch name {
	case "list_workspaces", "get_workspace", "list_available_apps", "create_workspace",
		"update_workspace", "start_workspace", "stop_workspace", "delete_workspace":
		return true
	}
	return false
}

// projectServicesLocked builds the new and legacy views in one transaction.
// Grouping uses the declared ID, never a directory, display name or App code.
func (s *Server) projectServicesLocked(profiles map[string][]workspaceProfile) (*persisted, map[string]bool, []workspaceIssue) {
	var next *persisted
	mutate := func() *persisted {
		if next == nil {
			copy := cloneState(s.state)
			next = &copy
			if next.WorkspaceHosts == nil {
				next.WorkspaceHosts = map[string]string{}
			}
			if next.WorkspacePublications == nil {
				next.WorkspacePublications = map[string]workspacePublication{}
			}
		}
		return next
	}
	managers := map[string]bool{}
	issues := []workspaceIssue{}
	issue := func(host, code string) { issues = append(issues, workspaceIssue{host, code}) }

	publish := func(host, id string, pub workspacePublication, actions []ServiceAction) bool {
		state := &s.state
		if next != nil {
			state = next
		}
		old, known := state.WorkspacePublications[id]
		if _, occupied := state.Services[id]; occupied && (!known || state.WorkspaceHosts[id] != host || old.WorkspaceID != pub.WorkspaceID) {
			issue(host, "SERVICE_ID_CONFLICT")
			return false
		}
		// A stopped instance may still be referenced by a manual Service
		// with a cached schema. Never let it become an ordinary unbound App
		// or a member of a different project when its registration changes.
		for _, action := range actions {
			key := instanceKey(action.Source)
			if owner := state.WorkspaceSources[key]; owner != "" && owner != id {
				issue(host, "WORKSPACE_INSTANCE_CONFLICT")
				return false
			}
		}
		if pub.WorkspaceID != "" && known && old.LegacyRef != "" && pub.LegacyRef == "" {
			// Losing the bootstrap binding retires the alias permanently. Keep
			// the reservation so no new directory can claim the old reference.
			pub.LegacyService, pub.LegacyRef, pub.LegacyRootID = old.LegacyService, old.LegacyRef, old.LegacyRootID
			pub.LegacyInactive = true
		}
		env := s.cfg.Workspaces.CredentialEnv
		if pub.WorkspaceID == "" {
			env = s.cfg.Workspaces.ManagementCredentialEnv
		}
		if env == "" {
			env = "LOOM_OI_PAIRING_ONLY"
		}
		svc := Service{Actions: actions, Access: Access{CredentialEnv: env}}
		pub.UpdatedAt = old.UpdatedAt
		if known && old == pub && reflect.DeepEqual(state.Services[id], svc) {
			return true
		}
		mutate()
		pub.UpdatedAt = time.Now().UTC()
		next.Services[id] = svc
		next.WorkspaceHosts[id] = host
		next.WorkspacePublications[id] = pub
		if next.WorkspaceSources == nil {
			next.WorkspaceSources = map[string]string{}
		}
		for _, action := range actions {
			next.WorkspaceSources[instanceKey(action.Source)] = id
		}
		return true
	}

	channels := map[string][]string{}
	for _, ch := range keys(s.directoryLocked()) {
		conn := s.registeredLocked(ch)
		if !s.workspaceChannelLocked(ch, conn) {
			continue
		}
		for _, app := range s.snapshots[ch].Apps {
			if app.Workspace != nil && app.Workspace.Role == "manager" {
				channels[conn.hostID] = append(channels[conn.hostID], ch)
			}
		}
	}
	for _, host := range keys(channels) {
		if len(channels[host]) != 1 {
			issue(host, "AMBIGUOUS_WORKSPACE_MANAGER")
			continue
		}
		ch := channels[host][0]
		groups := map[string][]protocol.AppInfo{}
		var management []ServiceAction
		for _, app := range s.snapshots[ch].Apps {
			role := app.Workspace
			if role == nil {
				continue
			}
			switch role.Role {
			case "manager":
				if !app.Ready || app.Package != "workspace" || role.WorkspaceID != "" {
					continue
				}
				for _, action := range app.Actions {
					if action.Ready && managementAction(action.Name) {
						management = append(management, ServiceAction{Name: action.Name, Source: Source{Channel: ch, App: app.App, Action: action.Name}})
					}
				}
			case "member":
				if !validID(role.WorkspaceID) {
					issue(host, "INVALID_WORKSPACE_ID")
					continue
				}
				groups[role.WorkspaceID] = append(groups[role.WorkspaceID], app)
			}
		}
		mid := managerID(host)
		if len(management) == 0 {
			issue(host, "WORKSPACE_MANAGER_UNAVAILABLE")
			continue
		}
		if !publish(host, mid, workspacePublication{Channel: ch}, management) {
			continue
		}
		managers[mid] = true

		for _, wid := range keys(groups) {
			group := groups[wid]
			role := *group[0].Workspace
			invalid := !rootHash.MatchString(role.RootID) || role.Revision == "" || !validWorkspaceAlias.MatchString(role.Alias)
			unique := map[string]Source{}
			for _, app := range group {
				if !validID(app.Package) || app.Package == "workspace" || *app.Workspace != role {
					invalid = true
					break
				}
				if !app.Ready {
					continue
				}
				for _, action := range app.Actions {
					if !action.Ready {
						continue
					}
					if _, exists := unique[action.Name]; exists {
						unique[action.Name] = Source{}
						issue(host, "WORKSPACE_ACTION_CONFLICT")
						continue
					}
					unique[action.Name] = Source{Channel: ch, App: app.App, Action: action.Name}
				}
			}
			if invalid {
				issue(host, "WORKSPACE_BINDING_CONFLICT")
				continue
			}
			var actions, contracts []ServiceAction
			p := workspaceProfile{workspaceSelection: workspaceSelection{Ref: wid}, Host: host, Channel: ch, Members: map[string]string{}, rootID: role.RootID}
			for _, name := range keys(unique) {
				if unique[name].App == "" {
					continue
				}
				member := ServiceAction{Name: name, Source: unique[name]}
				p.Members[name] = name
				actions = append(actions, member)
				contracts = append(contracts, s.resolveMemberLocked(member))
			}
			if len(actions) == 0 {
				continue
			}
			id := projectID(wid)
			data, _ := json.Marshal([]any{s.state.InstanceID, host, ch, wid, role.RootID, role.Revision, contracts})
			p.Revision = secretDigest(string(data))
			pub := workspacePublication{Channel: ch, WorkspaceID: wid, Name: role.Name, Alias: role.Alias, Revision: p.Revision}
			if role.LegacyProject != "" || role.LegacyRootID != "" {
				state := &s.state
				if next != nil {
					state = next
				}
				if !s.associateLegacyLocked(state, host, &pub, role) {
					issue(host, "LEGACY_WORKSPACE_UNVERIFIED")
				}
			}
			if publish(host, id, pub, actions) {
				profiles[id] = []workspaceProfile{p}
			}
		}
	}
	// A live manager's complete registration withdraws any removed or stopped
	// project. Preserve only a reservation so later disconnects and restarts
	// cannot resurrect the old execution endpoint as an offline project.
	for id, old := range s.state.WorkspacePublications {
		if old.WorkspaceID == "" || old.Withdrawn || len(profiles[id]) != 0 || !managers[managerID(s.state.WorkspaceHosts[id])] {
			continue
		}
		state := mutate()
		old.Withdrawn = true
		old.UpdatedAt = time.Now().UTC()
		old.Name, old.Alias, old.Revision = "", "", ""
		state.WorkspacePublications[id] = old
		service := state.Services[id]
		service.Actions = []ServiceAction{}
		state.Services[id] = service
	}
	return next, managers, issues
}

func instanceKey(src Source) string { return src.Channel + "/" + src.App }

func (s *Server) sourceAppLocked(src Source) protocol.AppInfo {
	for _, app := range s.snapshots[src.Channel].Apps {
		if app.App == src.App {
			return app
		}
	}
	return protocol.AppInfo{}
}

func (s *Server) publishedSourceLocked(id string, src Source) bool {
	if len(s.workspaces[id]) == 0 {
		return false
	}
	for _, member := range s.state.Services[id].Actions {
		if member.Source == src {
			return true
		}
	}
	return false
}

// Supply a comparison key without disclosing credential references or local
// paths. Scope equivalence applies only inside the same authorized catalog.
func (s *Server) actionDescriptionLocked(id string, member ServiceAction, workspaceAccess bool, grantID string) (map[string]any, bool) {
	src := member.Source
	app := s.sourceAppLocked(src)
	if owner := s.state.WorkspaceSources[instanceKey(src)]; owner != "" && id != owner && (app.Workspace == nil || app.Workspace.Role != "member") {
		return nil, false
	}
	host := s.state.Channels[src.Channel].ExpectedHostID
	info := map[string]any{"host": host}
	if app.Package != "" {
		info["package"] = app.Package
	}
	access := s.state.Services[id].Access
	scope := src.Channel
	if role := app.Workspace; role != nil {
		switch role.Role {
		case "manager":
			if !s.workspaceManagers[id] {
				return nil, false
			}
		case "member":
			pid := projectID(role.WorkspaceID)
			if !workspaceAccess || !s.publishedSourceLocked(pid, src) {
				return nil, false
			}
			pub := s.state.WorkspacePublications[pid]
			info["workspace_id"], info["revision"] = pub.WorkspaceID, pub.Revision
			scope = role.RootID
			// A public alias of an instance still enforces the underlying
			// execution credential. Account separately for tighter policies.
			if access.CredentialEnv == "" {
				access.CredentialEnv = s.state.Services[pid].Access.CredentialEnv
			}
		default:
			scope = role.RootID
		}
	}
	info["execution_scope"] = secretDigest(scope)
	policy, _ := json.Marshal([]any{s.state.InstanceID, grantID, access})
	info["access_scope"] = secretDigest(string(policy))
	return info, true
}
