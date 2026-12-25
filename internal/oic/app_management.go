package oic

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
)

// AppManagementGrant is set by the owner of this device, never by the peer
// during pairing. Only this profile's device operator may use it.
type AppManagementGrant struct {
	Publisher     string   `yaml:"publisher"`
	Delegate      []string `yaml:"delegate,omitempty"`
	WorkspaceRoot string   `yaml:"workspace_root,omitempty"`
}

func (p ConnectionConfig) managementActions() []string {
	if p.AppManagement == nil {
		return p.Management
	}
	return []string{"get_host", "list_apps", "list_instances", "list_registries", "search_packages",
		"plan_install", "install_app", "upgrade_app", "uninstall_app",
		"start_instance", "stop_instance", "remove_instance"}
}

func (p ConnectionConfig) validateAppManagement(host string) error {
	g := p.AppManagement
	if g == nil {
		return nil
	}
	if p.InstanceID == "" || p.ChannelID != host || p.CredentialFile == "" || !strings.HasPrefix(p.baseURL(), "https://") || len(p.Management) != 0 {
		return errors.New("application management requires a paired HTTPS device without other management grants")
	}
	if !projectID.MatchString(g.Publisher) {
		return errors.New("specify the trusted Registry publisher with --publisher")
	}
	seen := map[string]bool{}
	for _, name := range g.Delegate {
		if !projectID.MatchString(strings.TrimPrefix(name, "bundle:")) || seen[name] {
			return errors.New("delegate must name distinct packages or bundle:<id>")
		}
		seen[name] = true
	}
	if g.WorkspaceRoot != "" && !filepath.IsAbs(g.WorkspaceRoot) {
		return errors.New("workspace root must be absolute")
	}
	return nil
}

func AppManagementTarget(path, connection string) (string, ConnectionConfig, error) {
	c, _, err := readConfig(path)
	if err != nil {
		return "", ConnectionConfig{}, err
	}
	p, err := c.profile(connection)
	return c.Host.ID, p, err
}

// Re-read the on-disk profile immediately before saving the reviewed grant.
func SetAppManagement(config, host string, target ConnectionConfig, g *AppManagementGrant) error {
	c, path, err := readConfig(config)
	if err != nil {
		return err
	}
	p, ok := c.profiles()[target.Name]
	if !ok || c.Host.ID != host || p.InstanceID != target.InstanceID || p.ChannelID != target.ChannelID || p.URL != target.URL {
		return errors.New("device or OIS identity changed")
	}
	p.AppManagement = g
	if err := p.validateAppManagement(host); err != nil {
		return err
	}
	if _, extra := c.Connections[p.Name]; extra {
		c.Connections[p.Name] = p
	} else {
		c.OIS.AppManagement = g
	}
	return writeConnection(path, c)
}

func (p ConnectionConfig) operator(id, vmcp string) bool {
	return p.AppManagement != nil && id == "device:"+p.ChannelID && vmcp == "oic-"+p.ChannelID
}

func deviceGrantFor(ctx context.Context) *AppManagementGrant {
	if peer := origin(ctx); peer != nil {
		return peer.profile.AppManagement
	}
	return nil
}

// Check the current link, not merely a previously advertised Registry name.
// Neither manual sources nor a different authenticated OIS inherit this grant.
func (h *Host) operatorSource(ctx context.Context) (registrySource, error) {
	peer := origin(ctx)
	if peer != nil && peer.profile.AppManagement != nil {
		src := h.registrySources(ctx)[peer.profile.Name]
		if src.peer == peer {
			return src, nil
		}
	}
	return registrySource{}, errors.New("automatic Registry unavailable on this connection")
}

func (h *Host) operatorArtifact(ctx context.Context, r *RegistryOrigin, source, digest string) bool {
	g := deviceGrantFor(ctx)
	if g == nil || r == nil || r.Publisher != g.Publisher || r.Deprecated || !validDigest(digest) {
		return false
	}
	src, err := h.operatorSource(ctx)
	return err == nil && src.matches(r) && source == src.endpoint+"/api/v1/registry/artifacts/"+digest+".zip"
}

func (h *Host) operatorPackage(ctx context.Context, actor, name string) (bool, bool) {
	g := deviceGrantFor(ctx)
	var owner string
	var r *RegistryOrigin
	if id, bundle := strings.CutPrefix(name, "bundle:"); bundle {
		p := h.device.Plans[h.device.BundlePlans[id]]
		owner, r = p.Actor, p.Registry
	} else {
		p := h.device.Packages[name]
		owner, r = p.Owner, p.Registry
	}
	if g == nil {
		return actor == "local" || owner == actor, false
	}
	if r == nil || r.Publisher != g.Publisher {
		return false, false
	}
	src, err := h.operatorSource(ctx)
	if err != nil || !src.matches(r) {
		return false, false
	}
	if r.Kind == "bundle" && !strings.HasPrefix(name, "bundle:") {
		// Uninstalling a Bundle keeps its packages. The same operator can
		// remove an unreferenced member but never claim a local installation.
		return owner == actor && h.device.BundlePlans[r.Package] == "" && len(h.packageReferences(name)) == 0, false
	}
	if r.Package != strings.TrimPrefix(name, "bundle:") || (r.Kind == "bundle") != strings.HasPrefix(name, "bundle:") {
		return false, false
	}
	local := owner == "local" && slices.Contains(g.Delegate, name)
	return owner == actor || local, local
}

func (h *Host) operatorInstance(ctx context.Context, actor string, i deviceInstance) (bool, bool) {
	if deviceGrantFor(ctx) == nil {
		return actor == i.Owner || actor == "local" && !strings.HasPrefix(i.Owner, "manager:"), false
	}
	name := i.Package
	if i.Bundle != "" {
		name = "bundle:" + i.Bundle
	}
	ok, local := h.operatorPackage(ctx, actor, name)
	return ok && (i.Owner == actor || local && i.Owner == "local"), local
}

func (h *Host) operatorInput(ctx context.Context, actor, action string, in map[string]any) (string, error) {
	g := deviceGrantFor(ctx)
	if g == nil {
		return actor, nil
	}
	p := origin(ctx).profile
	name := str(in, "name")
	switch action {
	case "search_packages", "plan_install":
		if _, err := h.operatorSource(ctx); err != nil {
			return "", err
		}
		if action == "search_packages" {
			if src := str(in, "registry"); src != "" && src != p.Name {
				return "", errors.New("select the paired Registry")
			}
			in["registry"] = p.Name
			return actor, nil
		}
		parts := strings.Split(str(in, "source"), "/")
		if len(parts) != 3 || (parts[0] != "app" && parts[0] != "bundle") || parts[1] != g.Publisher || !projectID.MatchString(parts[2]) {
			return "", errors.New("select an App or Bundle from the authorized publisher")
		}
		in["source"] = p.Name + "/" + str(in, "source")
	case "upgrade_app", "uninstall_app":
		if action == "upgrade_app" && (in["source"] != nil || in["dry_run"] != true && !validDigest(str(in, "sha256"))) {
			return "", errors.New("use the original Registry and pin the reviewed upgrade SHA-256")
		}
		ok, local := h.operatorPackage(ctx, actor, name)
		if !ok {
			return "", errors.New("device owner has not delegated this package")
		}
		if pkg := h.device.Packages[name]; action == "upgrade_app" && pkg.Registry != nil && pkg.Registry.Kind == "bundle" {
			return "", errors.New("a retained Bundle member must be uninstalled before standalone installation")
		}
		if id, bundle := strings.CutPrefix(name, "bundle:"); bundle && action == "uninstall_app" {
			for _, i := range h.device.Instances {
				if i.Bundle == id {
					return "", fmt.Errorf("remove Bundle instance %s before uninstalling", i.Name)
				}
			}
		}
		// Preserve the original owner of explicitly delegated local releases.
		// validateOperatorPlan also verifies the complete member set.
		if local {
			return "local", nil
		}
	case "start_instance", "stop_instance", "remove_instance":
		ok, local := h.operatorInstance(ctx, actor, h.device.Instances[str(in, "instance_id")])
		if !ok {
			return "", errors.New("device owner has not delegated this instance")
		}
		if local {
			return "local", nil
		}
	}
	return actor, nil
}

func (h *Host) validateOperatorPlan(ctx context.Context, p *installPlan) error {
	g := deviceGrantFor(ctx)
	if g == nil {
		return nil
	}
	if !h.operatorArtifact(ctx, p.Registry, p.Source, p.SHA256) {
		return errors.New("unapproved Registry artifact")
	}
	if p.Upgrade && p.Bundle != "" {
		members := h.device.Bundles[p.Bundle]
		if len(members) != len(p.Packages) {
			return errors.New("review changed Bundle members locally")
		}
		for _, pkg := range p.Packages {
			old := h.device.Packages[pkg.Name]
			if !slices.Contains(members, pkg.Name) || old.Owner != p.Actor || old.Registry == nil ||
				old.Registry.Kind != "bundle" || old.Registry.Package != p.Bundle ||
				old.Registry.Publisher != g.Publisher || old.Registry.Binding != p.Registry.Binding {
				return errors.New("review changes to shared or external packages locally")
			}
		}
	}
	if p.Upgrade {
		for _, i := range h.device.Instances {
			if !strings.HasPrefix(i.Owner, "manager:") && i.Owner != p.Actor && slices.ContainsFunc(p.Packages, func(pkg devicePackage) bool { return pkg.Name == i.Package }) {
				return errors.New("package also used by another owner")
			}
		}
		return nil
	}
	for _, pkg := range p.Packages {
		if old, exists := h.device.Packages[pkg.Name]; exists && old.Owner != p.Actor {
			return fmt.Errorf("package %s belongs to another owner", pkg.Name)
		}
	}
	for _, i := range p.Instances {
		if i.Delegation != nil && !g.workspaceScope(p, i) {
			return errors.New("workspace installation requires local read-only directory approval")
		}
	}
	return nil
}

// An approval can be pending across a policy change. Re-resolve the exact
// original release on the same authenticated source, without re-downloading it.
func (h *Host) recheckOperatorInstall(ctx context.Context, p *installPlan) error {
	if err := h.validateOperatorPlan(ctx, p); err != nil {
		return err
	}
	if p.Upgrade {
		return nil
	} // upgrades already resolved in this same request
	r := p.Registry
	in := map[string]any{"source": strings.Join([]string{r.Name, r.Kind, r.Publisher, r.Package}, "/"), "version": r.Version, "sha256": p.SHA256}
	var resolved RegistryOrigin
	src, digest, err := h.resolveSource(ctx, p.Actor, in, &resolved)
	if err != nil || src != p.Source || digest != p.SHA256 || resolved != *r {
		return errors.New("Registry release or permission changed since preview")
	}
	return nil
}

func (g *AppManagementGrant) workspaceScope(p *installPlan, i deviceInstance) bool {
	if g == nil || p.Bundle != "workspace" || i.Name != "workspace-manager" || i.Package != "workspace" || i.Delegation == nil || g.WorkspaceRoot == "" {
		return false
	}
	root, err := filepath.EvalSymlinks(g.WorkspaceRoot)
	if err != nil || root != g.WorkspaceRoot || p.Inputs["root"] != root {
		return false
	}
	grant := i.Delegation
	return slices.Equal(grant.Roots, []string{root}) && slices.Equal(grant.Packages, []string{"filesystem"}) &&
		grant.Fields["filesystem"] == "root" && grant.Settings["filesystem"]["read_only"] == true && i.Config["filesystem_read_only"] == true
}

func (h *Host) operatorRegistries(ctx context.Context) map[string]any {
	registries := map[string]string{}
	automatic := map[string]any{}
	name := ""
	if src, err := h.operatorSource(ctx); err == nil {
		name = src.name
		registries[name] = src.endpoint
		automatic[name] = map[string]string{"connection": name, "instance_id": src.instance, "instance_ref": src.binding.InstanceRef, "publisher": deviceGrantFor(ctx).Publisher}
	}
	return map[string]any{"registries": registries, "automatic": automatic, "default": name}
}

// Never return a device credential, a local directory, raw settings or the
// full endpoint of a different distribution source through operator views.
func operatorPackageInfo(info map[string]any) map[string]any {
	out := maps.Clone(info)
	delete(out, "source")
	if r, _ := out["registry"].(*RegistryOrigin); r != nil {
		out["registry"] = map[string]any{"publisher": r.Publisher, "kind": r.Kind, "package": r.Package, "version": r.Version}
	}
	return out
}

func operatorResult(out map[string]any) {
	if packages, ok := out["packages"].([]map[string]any); ok {
		for i, v := range packages {
			packages[i] = operatorPackageInfo(v)
		}
	}
	if instances, ok := out["instances"].([]deviceInstance); ok {
		rows := []map[string]any{}
		for _, v := range instances {
			rows = append(rows, map[string]any{"name": v.Name, "instance_id": v.Name, "package": v.Package, "autostart": v.Desired, "exports": v.Exports})
		}
		out["instances"] = rows
	}
	if instances, ok := out["instances"].([]map[string]any); ok {
		for _, v := range instances {
			delete(v, "owner")
			delete(v, "error")
		}
	}
	delete(out, "owner")
	delete(out, "error")
}
