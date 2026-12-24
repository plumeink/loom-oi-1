package ois

import (
	"fmt"
	"slices"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// InstanceGrant only selects existing members of one real instance. There is
// no alias, target list or schema override. Each credential is independent.
type InstanceGrant struct {
	Channel string   `yaml:"channel" json:"channel"`
	App     string   `yaml:"app" json:"app"`
	Actions []string `yaml:"actions,omitempty" json:"actions,omitempty"`
	Events  []string `yaml:"events,omitempty" json:"events,omitempty"`
	All     bool     `yaml:"all,omitempty" json:"all,omitempty"`
	Access  Access   `yaml:"access" json:"access"`
}

func (c Config) validateInstanceGrants() error {
	seen := make(map[[3]string]bool)
	for _, g := range c.InstanceGrants {
		ch, ok := c.Channels[g.Channel]
		key := [3]string{g.Channel, g.App, g.Access.CredentialEnv}
		if !ok || ch.CredentialEnv == "" && (c.Core == nil || c.Core.Peers[ch.ExpectedHostID].Channel != g.Channel) || !validID(g.App) || g.App == "oic" || !validID(g.Access.CredentialEnv) || seen[key] || g.All == (len(g.Actions)+len(g.Events) > 0) {
			return fmt.Errorf("instance_grants requires one authenticated channel, instance, consumer and explicit actions/events or all")
		}
		if g.Access.RequireHTTPS && c.Server.httpsURL() == "" {
			return fmt.Errorf("instance grant requires an HTTPS listener")
		}
		seen[key] = true
		members := map[string]bool{}
		for _, name := range slices.Concat(g.Actions, g.Events) {
			if !validID(name) || members[name] {
				return fmt.Errorf("invalid or duplicate instance grant member %q", name)
			}
			members[name] = true
		}
	}
	return nil
}

func (s *Server) instanceFor(channel string, cfg Channel, app protocol.AppInfo, index map[string]protocol.AppInfo) (string, hostPublication, instanceBinding) {
	pub := hostPublication{Automatic: true, Channel: channel, Host: cfg.ExpectedHostID, App: app.App, Package: app.Package, Metadata: publicationMetadata(app.Metadata, false)}
	binding := instanceBinding{Access: Access{CredentialEnv: pairedOnly}}
	if app.ProjectBound || !app.Ready || app.Workspace != nil || cfg.CredentialEnv == "" && s.state.HostTokens[channel] == "" && s.sdkPeerLocked(channel) == "" {
		return "", pub, binding
	}
	for _, owner := range index {
		for _, resource := range owner.Publications {
			if slices.ContainsFunc(resource.Members, func(m protocol.PublishedMember) bool { return m.App == app.App && owner.App != app.App }) {
				return "", pub, binding
			}
		}
	}
	for _, action := range app.Actions {
		if !action.Ready || app.Exports != nil && !slices.Contains(app.Exports.Actions, action.Name) {
			continue
		}
		binding.Actions = append(binding.Actions, BoundAction{Name: action.Name, Source: Source{Channel: channel, App: app.App, Action: action.Name}})
	}
	for _, e := range app.Events {
		binding.Events = append(binding.Events, BoundEvent{Name: e.Name, Source: EventSource{Channel: channel, App: app.App, Event: e.Name}})
	}
	if len(binding.Events)+len(binding.Actions) == 0 {
		return "", pub, binding
	}
	return "inst-" + storage.Digest(channel, cfg.ExpectedHostID, app.App, app.Package)[:30], pub, binding
}

func (s *Server) instanceScopeLocked(pub hostPublication, svc instanceBinding, bearer string) instanceBinding {
	for _, g := range s.cfg.InstanceGrants {
		if g.Channel != pub.Channel || g.App != pub.App || s.cfg.Channels[g.Channel].ExpectedHostID != pub.Host || !matchesEnv(bearer, g.Access.CredentialEnv) {
			continue
		}
		if !g.All {
			svc.Actions = slices.DeleteFunc(slices.Clone(svc.Actions), func(a BoundAction) bool { return !slices.Contains(g.Actions, a.Name) })
			svc.Events = slices.DeleteFunc(slices.Clone(svc.Events), func(e BoundEvent) bool { return !slices.Contains(g.Events, e.Name) })
		}
		if len(svc.Actions)+len(svc.Events) > 0 {
			svc.Access = g.Access
		}
		break
	}
	return svc
}
