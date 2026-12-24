package oic

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Acknowledgements refer to a particular registered snapshot. A reply for an
// earlier action revision or a different instance cannot satisfy this one.
type appSnapshot struct {
	app *loadedApp
	ack *publicationAck
}
type publicationAck struct {
	version byte
}

func (h *Host) markChangedLocked(a *loadedApp) *publicationAck {
	a.registered = false
	a.publication = &publicationAck{}
	return a.publication
}

// Dynamic action registration has no App-selected reference. Only the
// confirmed registration for this peer can name its automatic instance.
// A workspace manager's projections are acknowledged separately by ID.
func (a *loadedApp) confirmedInstance(app string, refs map[string]string) bool {
	for id, owner := range refs {
		if _, project := a.publications[id]; owner == app && id != "" && !project {
			return true
		}
	}
	return false
}
func (h *Host) requestPublication(ctx context.Context, app, id string, ack *publicationAck) bool {
	h.publishRegistration()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		h.mu.RLock()
		p := origin(ctx)
		if p == nil {
			p = h.peers[h.linkConfigLocked().primary().Name]
		}
		if p == nil && len(h.peers) == 1 {
			for _, current := range h.peers {
				p = current
			}
		}
		if p == nil || h.peers[p.profile.Name] != p || !p.profile.allows(app, "") {
			h.mu.RUnlock()
			return false
		}
		a := h.apps[app]
		if a == nil || a.publication != ack {
			h.mu.RUnlock()
			return false
		}
		if snap := p.confirmed[app]; snap.app == a && snap.ack == ack {
			published := p.published[id] == app
			if id == "" {
				published = a.confirmedInstance(app, p.published)
			}
			h.mu.RUnlock()
			return published
		}
		notify := p.notify
		h.mu.RUnlock()
		select {
		case <-notify:
			continue
		case <-timer.C:
		case <-p.Done():
		case <-ctx.Done():
		}
		return false
	}
}
func (h *Host) refreshRegisteredLocked() {
	for app, a := range h.apps {
		a.registered = false
		a.publishedIDs = nil
		for _, p := range h.peers {
			if snap := p.confirmed[app]; snap.app == a && snap.ack == a.publication {
				a.registered = true
				if a.publishedIDs == nil {
					a.publishedIDs = map[string]string{}
				}
				for id, owner := range p.published {
					if owner == app {
						a.publishedIDs[id] = owner
					}
				}
			}
		}
	}
}
func ownsWorker(a *loadedApp, workers []*worker) bool {
	if a == nil || a.management || !statusOf(a).Ready || len(a.workers) != 1 || a.workers["root"] == nil {
		return false
	}
	return len(workers) == 0 || a.workers["root"] == workers[0]
}

// Workers replace the entire dynamic set. Static handlers and other workers
// cannot be shadowed. Only a declared Service can request automatic publication.
func (h *Host) handleRegisterActions(ctx context.Context, app string, f protocol.Frame, workers ...*worker) protocol.Frame {
	dynamic := map[string]protocol.ActionInfo{}
	for _, item := range f.Actions {
		if !projectID.MatchString(item.Name) || dynamic[item.Name].Name != "" || strings.TrimSpace(item.Description) == "" || strings.TrimSpace(item.Revision) == "" || len(item.Revision) > 256 || validateSchema(item.InputSchema, true) != nil || item.ResultFormat != "" && item.ResultFormat != protocol.FormatJSON {
			return workerError(f.CallID, "INVALID_ARGUMENT", "invalid or duplicate dynamic Action")
		}
		item.Ready = true
		dynamic[item.Name] = item
	}
	h.mu.Lock()
	a := h.apps[app]
	if h.closed || !ownsWorker(a, workers) || a.workspace != nil {
		h.mu.Unlock()
		return workerError(f.CallID, "ACCESS_DENIED", "worker does not own a live application")
	}
	for name, item := range dynamic {
		if _, exists := a.spec.definition.Actions[name]; exists {
			h.mu.Unlock()
			return workerError(f.CallID, "ACTION_CONFLICT", "static Actions cannot be replaced")
		}
		if old, ok := a.dynamic[name]; ok && old.Revision == item.Revision && hashValue(old) != hashValue(item) {
			h.mu.Unlock()
			return workerError(f.CallID, "REVISION_CONFLICT", "Action changed without revision change")
		}
	}
	previous := a.dynamic
	a.dynamic = dynamic
	if err := h.checkRegistrationLocked(); err != nil {
		a.dynamic = previous
		h.mu.Unlock()
		return workerError(f.CallID, "REGISTRATION_TOO_LARGE", err.Error())
	}
	ack := h.markChangedLocked(a)
	h.mu.Unlock()
	return protocol.ResultFrame(f.CallID, map[string]any{"registered": true, "published": h.requestPublication(ctx, app, "", ack)})
}

// A delegation is issued locally and tied to a specific installed package. The
// app manifest and request cannot choose or extend the grant.
type InstanceManagerGrant struct {
	Roots    []string                  `yaml:"roots" json:"roots,omitempty"`
	Fields   map[string]string         `yaml:"directory_fields" json:"directory_fields,omitempty"`
	Settings map[string]map[string]any `yaml:"settings,omitempty" json:"settings,omitempty"`
	Package  string                    `yaml:"package" json:"package"`
	SHA256   string                    `yaml:"sha256" json:"sha256"`
	Packages []string                  `yaml:"packages" json:"packages"`
	Publish  bool                      `yaml:"publish" json:"publish"`
}

func (g InstanceManagerGrant) permitted(pkg string, raw any) bool {
	if _, conflict := g.Settings[pkg][g.Fields[pkg]]; conflict {
		return false
	}
	if len(g.Roots) == 0 {
		return len(g.Fields) == 0
	}
	values, _ := raw.(map[string]any)
	if len(values) != 1 || g.Fields[pkg] == "" {
		return false
	}
	dir := str(values, g.Fields[pkg])
	if !filepath.IsAbs(dir) {
		return false
	}
	actual, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	for _, root := range g.Roots {
		canonical, err := filepath.EvalSymlinks(root)
		if err != nil {
			continue
		}
		relative, err := filepath.Rel(canonical, actual)
		if err == nil && filepath.IsLocal(relative) {
			return true
		}
	}
	return false
}

func delegatedOwner(instance deviceInstance) string {
	return "manager:" + hashValue([]string{instance.Name, instance.Owner, instance.Package, instance.Bundle})
}
func (h *Host) managerGrant(parent deviceInstance) InstanceManagerGrant {
	if parent.Delegation != nil {
		return *parent.Delegation
	}
	return h.config.Management.InstanceManagers[parent.Name]
}
func (h *Host) handleHostRequest(ctx context.Context, app string, f protocol.Frame, workers ...*worker) protocol.Frame {
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	parent := h.device.Instances[app]
	grant := h.managerGrant(parent)
	h.mu.RLock()
	a := h.apps[app]
	allowed := !h.closed && ownsWorker(a, workers)
	h.mu.RUnlock()
	if !allowed || parent.Name == "" || grant.Package != parent.Package || !validDigest(grant.SHA256) || !strings.EqualFold(grant.SHA256, h.device.Packages[parent.Package].SHA256) || ctx.Err() != nil {
		return workerError(f.CallID, "ACCESS_DENIED", "no local instance-management delegation")
	}
	owner := delegatedOwner(parent)
	allowedPackage := func(name string) bool { return name != parent.Package && slices.Contains(grant.Packages, name) }
	deny := func() protocol.Frame {
		return workerError(f.CallID, "ACCESS_DENIED", "outside delegated instance scope")
	}
	switch f.Action {
	case "list_apps":
		out := []map[string]any{}
		for _, pkg := range grant.Packages {
			if p, ok := h.device.Packages[pkg]; ok && allowedPackage(pkg) {
				out = append(out, map[string]any{"name": p.Name, "actions": p.Actions, "version": p.Version, "contracts": p.Contracts})
			}
		}
		return protocol.ResultFrame(f.CallID, map[string]any{"apps": out})
	case "list_instances":
		out := []map[string]any{}
		for _, id := range slices.Sorted(maps.Keys(h.device.Instances)) {
			i := h.device.Instances[id]
			if i.Owner == owner && allowedPackage(i.Package) {
				view := h.instanceView(i)
				view["config"] = i.Config
				out = append(out, view)
			}
		}
		return protocol.ResultFrame(f.CallID, map[string]any{"instances": out})
	case "apply_publication", "withdraw_publication":
		if !grant.Publish {
			return deny()
		}
		return h.updatePublication(ctx, a, app, owner, allowedPackage, f)
	case "create_instance":
		if !allowedPackage(str(f.Input, "package")) || !grant.permitted(str(f.Input, "package"), f.Input["config"]) {
			return deny()
		}
	case "update_instance", "start_instance", "stop_instance", "remove_instance":
		i := h.device.Instances[str(f.Input, "instance_id")]
		if i.Owner != owner || !allowedPackage(i.Package) {
			return deny()
		}
		if f.Action == "update_instance" && !grant.permitted(i.Package, f.Input["patch"]) {
			return deny()
		}
		if f.Action == "start_instance" && !grant.permitted(i.Package, i.Config) {
			return deny()
		}
		if f.Action == "remove_instance" {
			h.mu.RLock()
			referenced := false
			for _, pub := range a.publications {
				for _, m := range pub.Members {
					if m.App == i.Name {
						referenced = true
					}
				}
			}
			h.mu.RUnlock()
			if referenced {
				return workerError(f.CallID, "IN_USE", "withdraw the publication first")
			}
		}
	default:
		return deny()
	}
	input, err := BindInput(f.Input, managementActions()[f.Action])
	if err != nil {
		return workerError(f.CallID, "INVALID_ARGUMENT", err.Error())
	}
	value, err := h.instanceAction(ctx, owner, f.Action, input)
	if err != nil {
		var pe *protocol.Error
		if errors.As(err, &pe) {
			return protocol.Frame{Type: "error", CallID: f.CallID, Error: pe}
		}
		return workerError(f.CallID, "INSTANCE_ERROR", err.Error())
	}
	return protocol.ResultFrame(f.CallID, value)
}

func (h *Host) updatePublication(ctx context.Context, a *loadedApp, app, owner string, allowed func(string) bool, f protocol.Frame) protocol.Frame {
	var pub protocol.Publication
	if parseObject(f.Input, &pub) != nil || !projectID.MatchString(pub.ID) {
		return workerError(f.CallID, "INVALID_ARGUMENT", "valid publication id required")
	}
	remove := f.Action == "withdraw_publication"
	h.mu.Lock()
	old := a.publications
	next := maps.Clone(old)
	if next == nil {
		next = map[string]protocol.Publication{}
	}
	if remove {
		delete(next, pub.ID)
	} else {
		if pub.Name == "" || pub.Revision == "" || len(pub.Members) == 0 {
			h.mu.Unlock()
			return workerError(f.CallID, "INVALID_ARGUMENT", "publication requires name, revision and members")
		}
		if prev, exists := old[pub.ID]; exists && prev.Revision == pub.Revision && !slices.Equal(prev.Members, pub.Members) {
			h.mu.Unlock()
			return workerError(f.CallID, "REVISION_CONFLICT", "publication members changed without revision change")
		}
		names := map[string]bool{}
		for _, m := range pub.Members {
			child := h.device.Instances[m.App]
			// A manager may contribute its own execution-only actions, never
			// a member of its administrative Service.
			owned := child.Owner == owner && allowed(child.Package)
			if m.App == app {
				owned = m.ScopeProtocol == "" && a.spec.definition.Exports != nil && !slices.Contains(a.spec.definition.Exports.Actions, m.Action)
			}
			if !projectID.MatchString(m.Name) || names[m.Name] || !owned || !h.actionReadyLocked(m) {
				h.mu.Unlock()
				return workerError(f.CallID, "ACCESS_DENIED", "publication requires distinct local members owned by the caller")
			}
			names[m.Name] = true
		}
		next[pub.ID] = pub
	}
	a.publications = next
	if err := h.checkRegistrationLocked(); err != nil {
		a.publications = old
		h.mu.Unlock()
		return workerError(f.CallID, "REGISTRATION_TOO_LARGE", err.Error())
	}
	ack := h.markChangedLocked(a)
	h.mu.Unlock()
	published := h.requestPublication(ctx, app, pub.ID, ack)
	return protocol.ResultFrame(f.CallID, map[string]any{"registered": !remove, "published": published})
}

func (h *Host) actionReadyLocked(m protocol.PublishedMember) bool {
	child := h.apps[m.App]
	if child == nil || child.instanceID != m.App || !statusOf(child).Ready {
		return false
	}
	if m.ScopeProtocol != "" {
		w := child.workers[child.spec.actionRuntime[m.Action]]
		if w == nil || w.scopeProtocol != m.ScopeProtocol {
			return false
		}
	}
	_, ok := child.spec.definition.Actions[m.Action]
	return ok || child.dynamic[m.Action].Name != ""
}
func (h *Host) livePublicationsLocked(a *loadedApp) []protocol.Publication {
	var out []protocol.Publication
	if len(a.publications) == 0 || !statusOf(a).Ready {
		return nil
	}
	for _, key := range slices.Sorted(maps.Keys(a.publications)) {
		pub := a.publications[key]
		if !slices.ContainsFunc(pub.Members, func(m protocol.PublishedMember) bool { return !h.actionReadyLocked(m) }) {
			out = append(out, pub)
		}
	}
	return out
}
