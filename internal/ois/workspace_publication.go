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
	Channel     string    `json:"channel"`
	WorkspaceID string    `json:"workspace_id,omitempty"`
	Name        string    `json:"name,omitempty"`
	Alias       string    `json:"alias,omitempty"`
	Revision    string    `json:"revision,omitempty"`
	Withdrawn   bool      `json:"withdrawn,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (p workspacePublication) describe(row map[string]any, host string) {
	row["host"], row["host_id"], row["channel"], row["updated_at"] = host, host, p.Channel, p.UpdatedAt
	row["app"], row["package"] = "workspace-manager", "workspace"
	m := map[string]any{"capabilities": []string{managerCapability}}
	if p.WorkspaceID != "" {
		row["name"], row["revision"] = p.Name, p.Revision
		m = map[string]any{"capabilities": []string{projectCapability}, "workspace_id": p.WorkspaceID, "name": p.Name, "alias": p.Alias, "manager_ref": managerID(host), "binding_revision": p.Revision}
	}
	row["metadata"] = m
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

// projectBindingsLocked builds one binding per project in one transaction.
// Grouping uses the declared ID, never a directory, display name or App code.
func (s *Server) projectBindingsLocked(profiles map[string][]workspaceProfile) (*persisted, map[string]bool, []workspaceIssue) {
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

	publish := func(host, id string, pub workspacePublication, actions []BoundAction) bool {
		state := &s.state
		if next != nil {
			state = next
		}
		old, known := state.WorkspacePublications[id]
		if _, occupied := state.Bindings[id]; occupied && (!known || state.WorkspaceHosts[id] != host || old.WorkspaceID != pub.WorkspaceID) {
			issue(host, "INSTANCE_REF_CONFLICT")
			return false
		}
		// A stopped project can still have pinned callers.
		// Never let its members become ordinary unbound Apps
		// or a member of a different project when its registration changes.
		for _, action := range actions {
			key := instanceKey(action.Source)
			if owner := state.WorkspaceSources[key]; owner != "" && owner != id {
				issue(host, "WORKSPACE_INSTANCE_CONFLICT")
				return false
			}
		}
		env := s.cfg.Workspaces.CredentialEnv
		if pub.WorkspaceID == "" {
			env = s.cfg.Workspaces.ManagementCredentialEnv
		}
		if env == "" {
			env = "LOOM_OI_PAIRING_ONLY"
		}
		svc := instanceBinding{Actions: actions, Access: Access{CredentialEnv: env}}
		pub.UpdatedAt = old.UpdatedAt
		if known && old == pub && reflect.DeepEqual(state.Bindings[id], svc) {
			return true
		}
		mutate()
		pub.UpdatedAt = time.Now().UTC()
		next.Bindings[id] = svc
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
		var management []BoundAction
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
						management = append(management, BoundAction{Name: action.Name, Source: Source{Channel: ch, App: app.App, Action: action.Name}})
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
			var actions, contracts []BoundAction
			p := workspaceProfile{workspaceSelection: workspaceSelection{Ref: wid}, Host: host, Channel: ch, Members: map[string]string{}, rootID: role.RootID}
			for _, name := range keys(unique) {
				if unique[name].App == "" {
					continue
				}
				member := BoundAction{Name: name, Source: unique[name]}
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
		binding := state.Bindings[id]
		binding.Actions = []BoundAction{}
		state.Bindings[id] = binding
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
	for _, member := range s.state.Bindings[id].Actions {
		if member.Source == src {
			return true
		}
	}
	return false
}

// Supply a comparison key without disclosing credential references or local
// paths. Scope equivalence applies only inside the same authorized catalog.
func (s *Server) actionDescriptionLocked(id string, member BoundAction, workspaceAccess bool, grantID string) (map[string]any, bool) {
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
	access := s.state.Bindings[id].Access
	scope := src.Channel
	if role := app.Workspace; role != nil {
		switch role.Role {
		case "manager":
			if !s.workspaceManagers[id] {
				return nil, false
			}
		case "member":
			pid := projectID(role.WorkspaceID)
			if !workspaceAccess || pid != id || !s.publishedSourceLocked(pid, src) {
				return nil, false
			}
			pub := s.state.WorkspacePublications[pid]
			info["workspace_id"], info["revision"] = pub.WorkspaceID, pub.Revision
			scope = role.RootID
		default:
			scope = role.RootID
		}
	}
	info["execution_scope"] = secretDigest(scope)
	policy, _ := json.Marshal([]any{s.state.InstanceID, grantID, access})
	info["access_scope"] = secretDigest(string(policy))
	return info, true
}
