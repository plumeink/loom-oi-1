package oic

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func (h *Host) validateSettings(actor, pkg string, cfg map[string]any) error {
	if actor == "local" || strings.HasPrefix(actor, "manager:") {
		return nil
	}
	for key, value := range cfg {
		trusted, configured := h.config.AppConfig[pkg][key]
		if key != "oic_instance" && (slices.Contains(h.config.Management.InstanceFields[pkg], key) || configured && hashValue(trusted) == hashValue(value)) {
			continue
		}
		return fmt.Errorf("instance setting %q requires local approval", key)
	}
	return nil
}
func samePackage(a, b devicePackage) bool {
	return a.Name == b.Name && a.Version == b.Version && (a.Tree == b.Tree && a.Manifest == b.Manifest || a.Content != "" && a.Content == b.Content)
}
func (d *deviceState) dropReceipts(name, keep string) {
	for id, p := range d.Plans {
		if id != keep && p.Bundle == "" && len(p.Packages) == 1 && p.Packages[0].Name == name {
			delete(d.Plans, id)
			delete(d.Completed, id)
		}
	}
}
func (h *Host) uninstall(actor, name string) (any, error) {
	if id, isBundle := strings.CutPrefix(name, "bundle:"); isBundle {
		key := h.device.BundlePlans[id]
		if key == "" {
			return nil, errors.New("bundle not installed")
		}
		if actor != "local" && h.device.Plans[key].Actor != actor {
			return nil, errors.New("bundle belongs to another owner")
		}
		return map[string]any{"uninstalled": name, "retained_packages": h.device.Bundles[id]}, h.change(func(d *deviceState) {
			delete(d.Bundles, id)
			delete(d.BundlePlans, id)
			for key, p := range d.Plans {
				if p.Bundle == id {
					delete(d.Plans, key)
					delete(d.Completed, key)
				}
			}
		})
	}
	if refs := h.packageReferences(name); len(refs) > 0 {
		return nil, fmt.Errorf("package is still used by %s", strings.Join(refs, ", "))
	}
	p, installed := h.device.Packages[name]
	if !installed {
		return nil, errors.New("package not installed")
	}
	if actor != "local" && p.Owner != actor {
		return nil, errors.New("package belongs to another owner")
	}
	return map[string]any{"uninstalled": name}, h.change(func(d *deviceState) { delete(d.Packages, name); d.dropReceipts(name, "") })
}
func (h *Host) upgrade(ctx context.Context, actor, name string, in map[string]any) (any, error) {
	restart := in["restart"] == true
	preview := in["dry_run"] == true
	if restart && preview {
		return nil, errors.New("restart and dry_run cannot be combined")
	}
	inputs, _ := in["inputs"].(map[string]any)
	approval := str(in, "approve_delegation")
	var changes map[string]any
	if inputs != nil || approval != "" {
		if actor != "local" || !strings.HasPrefix(name, "bundle:") || len(inputs) == 0 {
			return nil, errors.New("delegation review requires a local Bundle upgrade and explicit --set inputs")
		}
		if preview && approval != "" || !preview && (!validDigest(str(in, "sha256")) || !validDigest(approval)) {
			return nil, errors.New("use --dry-run to review, then supply --sha256 and --approve-delegation")
		}
		changes = map[string]any{}
	}
	var source string
	var origin *RegistryOrigin
	if id, isBundle := strings.CutPrefix(name, "bundle:"); isBundle {
		previous, ok := h.device.Plans[h.device.BundlePlans[id]]
		if !ok {
			return nil, errors.New("bundle not installed")
		}
		if actor != "local" && previous.Actor != actor {
			return nil, errors.New("bundle belongs to another owner")
		}
		source, origin = previous.Source, previous.Registry
		in["inputs"] = previous.Inputs
		if changes != nil {
			if previous.Actor != actor {
				return nil, errors.New("only a locally owned Bundle can be reauthorized")
			}
			merged := maps.Clone(inputs)
			for key, value := range previous.Inputs {
				if _, set := merged[key]; set {
					return nil, fmt.Errorf("cannot replace existing Bundle input %s", key)
				}
				merged[key] = value
			}
			in["inputs"] = merged
		}
	} else {
		p, ok := h.device.Packages[name]
		if !ok {
			return nil, errors.New("package not installed")
		}
		if actor != "local" && p.Owner != actor {
			return nil, errors.New("package belongs to another owner")
		}
		source, origin = p.Source, p.Registry
	}
	if str(in, "source") == "" {
		if origin != nil {
			if !h.registryMatches(origin) {
				return nil, errors.New("original Registry no longer available")
			}
			source = strings.Join([]string{origin.Name, origin.Kind, origin.Publisher, origin.Package}, "/")
		}
		in["source"] = source
	}
	plan, err := h.preparePlan(ctx, actor, in, true)
	if err != nil {
		return nil, err
	}
	if err := h.retainInstances(plan, changes); err != nil {
		return nil, err
	}
	if changes != nil {
		if len(changes) == 0 {
			return nil, errors.New("no new delegated settings to approve")
		}
		// Bind consent to both the prior receipt and the proposed state,
		// including the current instance revisions, artifact and all inputs.
		expected := hashValue([]any{"approve_delegation", h.device.BundlePlans[plan.Bundle], plan})
		if preview {
			result, err := h.previewUpgrade(*plan)
			if err != nil {
				return nil, err
			}
			result["delegation_changes"] = changes
			result["delegation_approval"] = expected
			return result, nil
		}
		if approval != expected || !strings.EqualFold(str(in, "sha256"), plan.SHA256) {
			return nil, errors.New("delegation approval does not match this upgrade, preview again")
		}
	}
	if preview {
		return h.previewUpgrade(*plan)
	}
	result, err := h.commitPlan(ctx, hashValue(plan), *plan, restart)
	if err == nil && plan.Bundle == "" {
		result["instances"] = h.instanceViews(name)
	}
	return result, err
}

// The lifecycle lock covers validation, replacement and restoration. Retire
// workers without clearing their persisted startup intent. A manager restores
// its own children once it can make host requests again.
func (h *Host) restartUpgrade(ctx context.Context, key string, plan installPlan, names []string) (map[string]any, error) {
	before := h.device // change uses copy-on-write maps
	var err error
	for index, name := range names {
		if err = h.retireDevice(before.Instances[name]); err != nil {
			names = names[:index+1]
			break
		}
	}
	if err == nil {
		var result map[string]any
		result, err = h.applyPlan(ctx, key, plan, names)
		if err == nil {
			result["restarted"] = names
			return result, nil
		}
		for _, name := range names {
			err = errors.Join(err, h.retireDevice(h.device.Instances[name]))
		}
		if restore := h.change(func(d *deviceState) { *d = before }); restore != nil {
			return nil, errors.Join(err, fmt.Errorf("restore previous installation: %w", restore))
		}
	}
	// A cancelled upgrade request must not cancel recovery of the old workers.
	var restore error
	for _, name := range names {
		if _, e := h.startDevice(h.ctx, before.Instances[name]); e != nil {
			restore = errors.Join(restore, fmt.Errorf("restore instance %s: %w", name, e))
		}
	}
	if restore != nil {
		return nil, errors.Join(err, restore)
	}
	return nil, fmt.Errorf("upgrade failed, previous installation restored: %w", err)
}

// A preview never creates a committable plan. Do not expose instance settings
// in the response. Static checks cannot predict the worker's own startup checks.
func (h *Host) previewUpgrade(plan installPlan) (map[string]any, error) {
	stopRequired := map[string]bool{}
	if err := h.checkPlan(plan, stopRequired); err != nil {
		return nil, fmt.Errorf("upgrade %s (%s): %w", plan.Version, plan.SHA256, err)
	}
	instances := []map[string]any{}
	for _, pkg := range plan.Packages {
		if old, ok := h.device.Packages[pkg.Name]; ok && !samePackage(old, pkg) {
			instances = append(instances, h.instanceViews(pkg.Name)...)
		}
	}
	result := h.installResult("", plan, false)
	delete(result, "plan_id")
	result["dry_run"] = true
	stops := slices.AppendSeq([]string{}, maps.Keys(stopRequired))
	slices.Sort(stops)
	for _, name := range stops {
		if !slices.ContainsFunc(instances, func(v map[string]any) bool { return v["name"] == name }) {
			instances = append(instances, h.instanceView(h.device.Instances[name]))
		}
	}
	result["instances"] = instances
	result["requires_stop"] = stops
	result["service_compatible"] = true
	result["config_check"] = "host_validated"
	result["worker_started"] = false
	h.cacheUpgrade(plan)
	return result, nil
}

// Installation is initialization, not reconciliation. Upgrades may refresh
// approved binaries, but cannot recreate deleted instances or reset settings.
func (h *Host) retainInstances(p *installPlan, changes map[string]any) error {
	if p.Bundle == "" {
		return nil
	}
	prior := h.device.Plans[h.device.BundlePlans[p.Bundle]]
	retained := []deviceInstance{}
	for _, old := range prior.Instances {
		i, found := h.device.Instances[old.Name]
		if !found {
			continue
		}
		if i.Owner != old.Owner || i.Package != old.Package || i.Bundle != p.Bundle {
			return errors.New("instance ownership changed")
		}
		next := slices.IndexFunc(p.Instances, func(next deviceInstance) bool { return next.Name == i.Name && next.Package == i.Package })
		if next < 0 {
			return fmt.Errorf("release instance %s before removing its definition", i.Name)
		}
		proposed := p.Instances[next]
		if hashValue(proposed.Service) != hashValue(i.Service) || (i.Delegation == nil) != (proposed.Delegation == nil) {
			return errors.New("upgrade would change Service or delegation")
		}
		if i.Delegation != nil {
			grant := *i.Delegation
			grant.SHA256 = proposed.Delegation.SHA256
			if hashValue(grant) != hashValue(proposed.Delegation) {
				if changes == nil || i.Owner != "local" {
					return errors.New("delegated scope changed, review new inputs locally with --dry-run --set")
				}
				if err := h.extendDelegation(&i, old, proposed, changes); err != nil {
					return err
				}
			} else {
				i.Delegation = &grant
			}
		}
		retained = append(retained, i)
	}
	p.Instances = retained
	return nil
}

// A local review may add fixed settings to an existing delegation. It cannot
// grant another package, redirect a directory, change publishing authority,
// or overwrite an administrator's per-package or per-instance settings.
func (h *Host) extendDelegation(i *deviceInstance, old, proposed deviceInstance, changes map[string]any) error {
	before, after := *i.Delegation, *proposed.Delegation
	before.SHA256, before.Settings = after.SHA256, after.Settings
	if hashValue(before) != hashValue(after) {
		return errors.New("delegated scope changed: preserve the same packages, roots, directory fields and publication permission")
	}
	for pkg, fields := range i.Delegation.Settings {
		for key, value := range fields {
			if next, ok := after.Settings[pkg][key]; !ok || hashValue(value) != hashValue(next) {
				return fmt.Errorf("cannot replace delegated setting %s.%s", pkg, key)
			}
		}
	}
	added := map[string]map[string]any{}
	for pkg, fields := range after.Settings {
		for key, value := range fields {
			if _, present := i.Delegation.Settings[pkg][key]; present {
				continue
			}
			if _, configured := h.config.AppConfig[pkg][key]; configured || key == "oic_instance" || key == after.Fields[pkg] || !slices.Contains(after.Packages, pkg) {
				return fmt.Errorf("cannot add delegated setting %s.%s", pkg, key)
			}
			owner := delegatedOwner(*i)
			for _, child := range h.device.Instances {
				if child.Owner == owner && child.Package == pkg {
					if _, set := child.Config[key]; set {
						return fmt.Errorf("cannot override %s setting %s", child.Name, key)
					}
				}
			}
			if added[pkg] == nil {
				added[pkg] = map[string]any{}
			}
			added[pkg][key] = value
		}
	}
	if len(added) == 0 {
		return errors.New("no additive delegation change")
	}
	config := map[string]any{}
	for key, value := range proposed.Config {
		if _, initialized := old.Config[key]; initialized {
			continue
		}
		_, existing := i.Config[key]
		_, configured := h.config.AppConfig[i.Package][key]
		if existing || configured || key == "oic_instance" {
			return fmt.Errorf("cannot override %s setting %s", i.Name, key)
		}
		config[key] = value
	}
	changes[i.Name] = map[string]any{"packages": after.Packages, "added_settings": added, "added_config": config}
	i.Config = maps.Clone(i.Config)
	if i.Config == nil {
		i.Config = map[string]any{}
	}
	maps.Copy(i.Config, config)
	i.Delegation = &after
	i.Revision = hashValue(*i)
	return nil
}

func (h *Host) canReplace(plan installPlan, old, next devicePackage, stopRequired map[string]bool) error {
	if plan.Actor != "local" && old.Owner != plan.Actor {
		return errors.New("package belongs to another owner")
	}
	spec, err := readInstalled(h.packagePath(next), h.config.AppConfig)
	if err != nil {
		return err
	}
	for _, ref := range h.packageReferences(old.Name) {
		if plan.Bundle != "" && ref == "bundle:"+plan.Bundle {
			continue
		}
		x, ok := h.device.Instances[ref]
		if !ok || x.Bundle != plan.Bundle && !strings.HasPrefix(x.Owner, "manager:") {
			return fmt.Errorf("package is still used by %s", ref)
		}
		owner := x
		if idx := slices.IndexFunc(plan.Instances, func(i deviceInstance) bool { return i.Name == ref }); idx >= 0 {
			x = plan.Instances[idx]
		}
		if strings.HasPrefix(x.Owner, "manager:") {
			idx := slices.IndexFunc(plan.Instances, func(a deviceInstance) bool { return delegatedOwner(a) == x.Owner })
			if plan.Bundle == "" || idx < 0 {
				return fmt.Errorf("stop the owning manager before replacing %s", ref)
			}
			owner = plan.Instances[idx]
		} else if plan.Actor != "local" && x.Owner != plan.Actor {
			return fmt.Errorf("stop or release %s before replacing package", ref)
		}
		if owner.Desired {
			if stopRequired == nil {
				return fmt.Errorf("stop or release %s before replacing package", owner.Name)
			}
			stopRequired[owner.Name] = true
		}
		if err := h.validateSettings(x.Owner, x.Package, x.Config); err != nil && !(plan.OperatorWorkspace && x.Delegation != nil) {
			return fmt.Errorf("instance %s: %w", ref, err)
		}
		settings, _, _ := h.instanceSettings(x)
		if strings.HasPrefix(x.Owner, "manager:") {
			maps.Copy(settings, h.managerGrant(owner).Settings[x.Package])
		}
		h.instancePrivateDir(x, spec, settings)
		for _, rt := range spec.runtimes {
			if _, err := protocol.MarshalFrame(workerStartFrame(rt, settings), true); err != nil {
				return fmt.Errorf("instance %s has invalid startup configuration: %w", ref, err)
			}
		}
		if x.DevicePublisher != "" {
			if err := x.checkDeviceUpgrade(next); err != nil {
				return err
			}
		} else if x.Service != nil && (next.Service == nil || x.Service.Name != next.Service.Name || slices.ContainsFunc(x.Service.Actions, func(a string) bool { return !slices.Contains(next.Service.Actions, a) })) {
			return errors.New("new package does not implement current Service")
		}
	}
	return nil
}
