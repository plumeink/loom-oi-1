package ois

import (
	"crypto/subtle"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// This sentinel is handled before ordinary environment authentication.
const pairedOnly = "@pairing"

type hostPublication struct {
	Automatic         bool   `json:"automatic,omitempty"`
	DeviceApp         bool   `json:"device_app,omitempty"`
	EnrollmentSubject string `json:"enrollment_subject,omitempty"`
	// DeclaredID is present only when an authorized manager's local name
	// differs from its deployment-wide instance ID.
	DeclaredID string         `json:"declared_id,omitempty"`
	Revision   string         `json:"revision,omitempty"`
	Name       string         `json:"name,omitempty"`
	Aggregate  bool           `json:"aggregate,omitempty"`
	Channel    string         `json:"channel"`
	Host       string         `json:"host"`
	App        string         `json:"app"`
	Package    string         `json:"package,omitempty"`
	Management bool           `json:"management,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty"`
}

func (p hostPublication) localID(id string) string {
	if p.DeclaredID != "" {
		return p.DeclaredID
	}
	return id
}

func (p hostPublication) sameSource(other hostPublication) bool {
	return p.Channel == other.Channel && p.Host == other.Host && p.App == other.App &&
		p.Package == other.Package && p.Management == other.Management && p.Aggregate == other.Aggregate && p.DeviceApp == other.DeviceApp
}

// Only an approved manager's own declaration and its delegated publications
// may be disambiguated. Name-scoped publish_services grants remain literal.
// Prefer the persisted assignment even when the original name becomes free.
func managedInstanceRef(st persisted, cfg Channel, seen map[string]bool, name string, pub hostPublication) string {
	if !slices.Contains(cfg.ManagedApps, pub.App) || pub.Management ||
		!(name == pub.App && !pub.Aggregate || pub.Aggregate && strings.HasPrefix(name, pub.App+"-")) {
		return name
	}
	if b := st.DeviceEnrollments[pub.Channel].Binding; b != nil && pub.Aggregate && b.DeclaredID == name {
		return b.InstanceRef
	}
	for id, previous := range st.Published {
		if previous.sameSource(pub) && previous.localID(id) == name {
			return id
		}
	}
	free := func(id string) bool {
		if _, exists := st.Bindings[id]; exists || seen[id] {
			return false
		}
		// A temporary withdrawal must not let a second device take the
		// enrolled instance's public name while the first one is stopped.
		for _, enrollment := range st.DeviceEnrollments {
			if b := enrollment.Binding; b != nil && b.InstanceRef == id {
				return false
			}
		}
		return true
	}
	if free(name) {
		return name
	}
	if alias := name + "--" + hostAlias(pub.Host); validID(alias) && free(alias) {
		return alias
	}
	digest := storage.Digest(pub.Channel, pub.Host, pub.App, pub.Package, name)
	if alias := name[:min(106, len(name))] + "--" + digest[:20]; free(alias) {
		return alias
	}
	return ""
}

func (p hostPublication) describe(row map[string]any) {
	row["host_id"] = p.Host
	row["channel"] = p.Channel
	if p.Revision != "" {
		row["revision"] = p.Revision
	}
	if p.Name != "" {
		row["name"] = p.Name
	}
	if p.Management {
		row["metadata"] = map[string]any{"capabilities": []string{"loom.oic.v1"}}
	} else if p.Metadata != nil {
		// The reserved field may also occur in a pre-upgrade catalog.
		// Only the server's independent enrollment record can supply it.
		metadata := maps.Clone(p.Metadata)
		maps.DeleteFunc(metadata, func(k string, _ any) bool {
			return strings.EqualFold(k, "enrollment_subject") || strings.EqualFold(k, "device_app")
		})
		if p.DeviceApp {
			metadata["device_app"] = true
			metadata["instance"] = p.App
			metadata["package"] = p.Package
		}
		if p.EnrollmentSubject != "" {
			metadata["enrollment_subject"] = p.EnrollmentSubject
		}
		row["metadata"] = metadata
	}
}
func (s *Server) hostMatchesLocked(id, t string) bool {
	cfg, ok := s.state.Channels[id]
	if !ok {
		return false
	}
	if want := s.state.HostTokens[id]; want != "" {
		return t != "" && subtle.ConstantTimeCompare([]byte(secretDigest(t)), []byte(want)) == 1
	}
	if cfg.CredentialEnv == "" && (len(cfg.ManagementActions) > 0 || len(cfg.ManagedApps) > 0 || len(cfg.AppConsumers) > 0 || len(cfg.DelegateActions) > 0) {
		return false
	}
	return matchesEnv(t, cfg.CredentialEnv)
}
func withdraw(st *persisted, id string) {
	delete(st.Published, id)
	delete(st.Bindings, id)
	for digest, g := range st.ConsumerGrants {
		if _, ok := g.Instances[id]; !ok {
			continue
		}
		delete(g.Instances, id)
		delete(g.Subjects, id)
		if len(g.Instances) == 0 && !g.Workspaces && len(g.WorkspaceManagers) == 0 {
			delete(st.ConsumerGrants, digest)
		}
	}
}
func publicationFor(channel string, cfg Channel, app protocol.AppInfo) (string, hostPublication, instanceBinding) {
	p := hostPublication{Channel: channel, Host: cfg.ExpectedHostID, App: app.App, Package: app.Package}
	if app.Exports == nil || !validID(app.Exports.Name) || app.Workspace != nil {
		return "", p, instanceBinding{}
	}
	name := app.Exports.Name
	env := ""
	if app.App == "oic" {
		if name != "oic" || len(cfg.ManagementActions) == 0 {
			return "", p, instanceBinding{}
		}
		p.Management = true
		name = "oic-" + cfg.ExpectedHostID
		env = cfg.ManagementCredentialEnv
	} else {
		managed := slices.Contains(cfg.ManagedApps, app.App) && name == app.App
		if managed && cfg.ManagementCredentialEnv != "" {
			env = cfg.ManagementCredentialEnv
		}
		if !managed && app.DevicePublisher == "" {
			return "", p, instanceBinding{}
		}
		// Platform capabilities are minted by the server, not by arbitrary
		// metadata on a package claiming to be a trusted management app.
		p.Metadata = publicationMetadata(app.Metadata, managed)
	}
	if env == "" {
		env = pairedOnly
	}
	svc := instanceBinding{Access: Access{CredentialEnv: env}}
	requested := map[string]bool{}
	for _, member := range app.Exports.Actions {
		if requested[member] || !validID(member) {
			return "", p, instanceBinding{}
		}
		requested[member] = true
	}
	for _, a := range app.Actions {
		if !requested[a.Name] || (p.Management && !slices.Contains(cfg.ManagementActions, a.Name)) {
			continue
		}
		svc.Actions = append(svc.Actions, BoundAction{Name: a.Name, Source: Source{Channel: channel, App: app.App, Action: a.Name}})
	}
	if !validID(name) || len(svc.Actions) == 0 {
		return "", p, instanceBinding{}
	}
	return name, p, svc
}

func publicationMetadata(m map[string]any, managed bool) map[string]any {
	var safe map[string]any
	for k, v := range m {
		if strings.EqualFold(k, "enrollment_subject") || strings.EqualFold(k, "device_app") {
			continue
		}
		if k == "capabilities" {
			if !managed {
				continue
			}
			var capabilities []string
			switch list := v.(type) {
			case []any:
				for _, i := range list {
					if name, ok := i.(string); ok {
						capabilities = append(capabilities, name)
					}
				}
			case []string:
				capabilities = slices.Clone(list)
			}
			v = slices.DeleteFunc(capabilities, func(x string) bool { return x == "loom.oic.v1" })
		}
		if safe == nil {
			safe = map[string]any{}
		}
		safe[k] = v
	}
	return safe
}

// A composed publication cannot synthesize sources on other channels,
// bypass the host management instance, or expose a workspace component.
func aggregatePublication(channel string, cfg Channel, a protocol.AppInfo, p protocol.Publication, apps map[string]protocol.AppInfo) (string, hostPublication, instanceBinding) {
	var h hostPublication
	var svc instanceBinding
	managed := slices.Contains(cfg.ManagedApps, a.App) && strings.HasPrefix(p.ID, a.App+"-")
	if !validID(p.ID) || len(p.Members) == 0 || p.Metadata["workspace_id"] == nil || !managed || a.App == "oic" || p.Revision == "" {
		return "", h, svc
	}
	seen := map[string]bool{}
	for _, m := range p.Members {
		source, ok := apps[m.App]
		if !ok || m.App == "oic" || source.Workspace != nil || !validID(m.Name) || seen[m.Name] || !slices.ContainsFunc(source.Actions, func(x protocol.ActionInfo) bool { return x.Name == m.Action }) {
			return "", h, instanceBinding{}
		}
		seen[m.Name] = true
		svc.Actions = append(svc.Actions, BoundAction{Name: m.Name, Source: Source{Channel: channel, App: m.App, Action: m.Action}})
	}
	svc.Access.CredentialEnv = cfg.ProjectCredentialEnv
	if svc.Access.CredentialEnv == "" {
		svc.Access.CredentialEnv = pairedOnly
	}
	h = hostPublication{Channel: channel, Host: cfg.ExpectedHostID, App: a.App, Package: a.Package, Aggregate: true, Name: p.Name, Revision: p.Revision, Metadata: publicationMetadata(p.Metadata, managed)}
	return p.ID, h, svc
}

func workerInApp(app protocol.AppInfo, id string) bool {
	return app.App != "" && (app.WorkerIDs == nil || slices.Contains(app.WorkerIDs, id))
}

func (s *Server) workerRegisteredLocked(channel, app, id string) bool {
	// CLI listeners belong to the connection even if the management App
	// isn't published. Their lifetime ends at the next fresh connection.
	if app == "oic" {
		return true
	}
	for _, a := range s.snapshots[channel].Apps {
		if a.App == app {
			return workerInApp(a, id)
		}
	}
	return false
}

// A registration can maintain only its own explicitly approved names.
// Interrupted links keep the definition, a complete withdrawal removes it.
func (s *Server) publishAppsLocked(channel string, host protocol.HostInfo, apps []protocol.AppInfo, owner storage.Ownership) error {
	cfg := s.state.Channels[channel]
	var next *persisted
	edit := func() *persisted {
		if next == nil {
			x := cloneState(s.state)
			next = &x
		}
		return next
	}
	seen := map[string]bool{}
	enrollment, invited := s.state.DeviceEnrollments[channel]
	consider := func(declared string, p hostPublication, svc instanceBinding, app protocol.AppInfo, members []protocol.PublishedMember) string {
		if declared == "" {
			return ""
		}
		name := managedInstanceRef(s.state, cfg, seen, declared, p)
		if name == "" || seen[name] {
			return ""
		}
		if name != declared {
			p.DeclaredID = declared
		}
		prev, managed := s.state.Published[name]
		old, exists := s.state.Bindings[name]
		if exists && (!managed || !prev.sameSource(p) || prev.localID(name) != declared) {
			return ""
		}
		if invited && enrollment.enabled(s.cfg.DeviceInvites) && enrollment.authorize(name, app, p, members) {
			if s.state.DeviceEnrollments[channel].Binding == nil {
				edit().DeviceEnrollments[channel] = enrollment
			}
			p.EnrollmentSubject = enrollment.Subject
			svc.Access.CredentialEnv = enrollment.Policy.ConsumerEnv
		}
		if exists {
			seen[name] = true
			if reflect.DeepEqual(old, svc) && reflect.DeepEqual(prev, p) {
				return name
			}
			if !reflect.DeepEqual(old, svc) {
				withdraw(edit(), name)
			}
		}
		seen[name] = true
		edit().Bindings[name] = svc
		next.Published[name] = p
		return name
	}
	index := make(map[string]protocol.AppInfo, len(apps))
	for _, a := range apps {
		index[a.App] = a
	}
	// Commit withdrawals together with the new catalog. A link outage
	// alone says nothing about the lifetime of an App's workers.
	if c := s.live[channel]; c != nil {
		for id, sub := range s.state.AppSubscriptions {
			if sub.Channel != channel {
				continue
			}
			active := workerInApp(index[sub.App], sub.Worker)
			if sub.App == "oic" {
				active = c.registered
			}
			if !active {
				delete(edit().AppSubscriptions, id)
			}
		}
	}
	for _, a := range apps {
		if a.DevicePublisher != "" {
			if id, pub, svc, scope := s.devicePublicationLocked(channel, enrollment, index["oic"], a); id != "" && consider(id, pub, svc, a, nil) != "" && scope != "" && enrollment.Apps[a.App] != scope {
				enrollment.Apps = maps.Clone(enrollment.Apps)
				if enrollment.Apps == nil {
					enrollment.Apps = map[string]string{}
				}
				enrollment.Apps[a.App] = scope
				edit().DeviceEnrollments[channel] = enrollment
			}
			continue
		}
		id, pub, svc := publicationFor(channel, cfg, a)
		if a.App != "oic" && !slices.Contains(cfg.ManagedApps, a.App) && a.Workspace == nil && !invited {
			id, pub, svc = s.instanceFor(channel, cfg, a, index)
		}
		manager := consider(id, pub, svc, a, nil)
		for _, p := range a.Publications {
			id, pub, svc := aggregatePublication(channel, cfg, a, p, index)
			if manager != "" && manager != a.App && pub.Metadata["manager_ref"] == a.App {
				pub.Metadata["manager_ref"] = manager
			}
			consider(id, pub, svc, a, p.Members)
		}
	}
	for id, p := range s.state.Published {
		if p.Channel == channel && !seen[id] {
			withdraw(edit(), id)
		}
	}
	if s.native != nil {
		reg := registration{Snapshot: snapshot{Host: host, Apps: apps}, Owner: owner}
		if c := s.live[channel]; invited && c != nil {
			reg.SecureDevice = c.secureDevice
		}
		if !reflect.DeepEqual(s.state.Registrations[channel], reg) {
			n := edit()
			if n.Registrations == nil {
				n.Registrations = map[string]registration{}
			}
			n.Registrations[channel] = reg
		}
	}
	if next == nil {
		return nil
	}
	if err := validateState(*next, s.cfg.Server); err != nil {
		return err
	}
	if err := s.saveLocked(*next); err != nil {
		return err
	}
	s.state = *next
	return nil
}
