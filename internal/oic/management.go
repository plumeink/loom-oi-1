package oic

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// ManagementConfig is local host policy. The remote App may only narrow it.
// In particular, installing a package is never permission to trust a new URL.
type ManagementConfig struct {
	InstanceFields      map[string][]string             `yaml:"instance_fields,omitempty" json:"-"`
	InstanceManagers    map[string]InstanceManagerGrant `yaml:"instance_managers,omitempty" json:"-"`
	Actions             []string                        `yaml:"actions,omitempty" json:"actions,omitempty"`
	TrustedPackages     map[string]string               `yaml:"trusted_packages,omitempty" json:"-"`
	RegistryCredentials map[string]string               `yaml:"registry_credentials,omitempty" json:"-"`
	RegistryServices    map[string]string               `yaml:"registry_services,omitempty" json:"-"`
	Registries          map[string]string               `yaml:"registries,omitempty" json:"-"`
}

type deviceState struct {
	BundlePlans      map[string]string          `json:"bundle_plans"`
	RegistryBindings map[string]registryBinding `json:"registry_bindings,omitempty"`
	RegistryIDs      map[string]string          `json:"registry_ids"`
	Version          int                        `json:"version"`
	Settings         map[string]any             `json:"settings"`
	Registries       map[string]string          `json:"registries"`
	Trusted          map[string]string          `json:"trusted"`
	Packages         map[string]devicePackage   `json:"packages"`
	Plans            map[string]installPlan     `json:"plans"`
	Instances        map[string]deviceInstance  `json:"instances"`
	Completed        map[string]string          `json:"completed"`
	Bundles          map[string][]string        `json:"bundles"`
}

func newDeviceState() deviceState {
	return deviceState{Version: 1, BundlePlans: map[string]string{}, RegistryBindings: map[string]registryBinding{}, RegistryIDs: map[string]string{}, Settings: map[string]any{}, Registries: map[string]string{}, Trusted: map[string]string{},
		Packages: map[string]devicePackage{}, Plans: map[string]installPlan{}, Instances: map[string]deviceInstance{}, Completed: map[string]string{}, Bundles: map[string][]string{}}
}

func validatePublication(s *protocol.ServiceDeclaration, actions map[string]ActionDefinition) error {
	if s == nil {
		return nil
	}
	if !projectID.MatchString(s.Name) || len(s.Actions) == 0 || s.AutoPublish {
		return errors.New("service needs a name and local actions; auto_publish is reserved for builtins")
	}
	seen := map[string]bool{}
	for _, k := range s.Actions {
		if _, ok := actions[k]; !ok || seen[k] {
			return fmt.Errorf("unknown or duplicate service action %q", k)
		}
		seen[k] = true
	}
	return nil
}

func managementActions() map[string]ActionDefinition {
	actions := map[string]ActionDefinition{}
	add := func(name, description, fields string) {
		props := map[string]any{}
		required := []any{}
		for _, field := range strings.Fields(fields) {
			k, optional := strings.CutSuffix(field, "?")
			if !optional {
				required = append(required, k)
			}
			typ := "string"
			switch k {
			case "limit":
				typ = "integer"
			case "dry_run", "restart", "publish":
				typ = "boolean"
			case "instance", "inputs", "service", "patch", "config":
				typ = "object"
			}
			props[k] = map[string]any{"type": typ}
		}
		actions[name] = ActionDefinition{Description: description, Handler: name, InputSchema: map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}}
	}
	add("get_host", "Identify this OIC host, platform and architecture.", "")
	add("get_config", "Read non-secret host preferences and revision.", "section?")
	add("update_config", "Update permitted preferences at a known revision.", "patch expected_revision")
	add("list_apps", "List installed packages and versions.", "")
	add("inspect_app", "Inspect package origin, actions and instance references.", "name")
	add("plan_install", "Preview a trusted package or bundle. Optional instance: {name,config}; service: {name,actions}. An enrolled operator can request publish=true for a standalone instance. No worker is started.", "source sha256? version? inputs? instance? service? publish?")
	add("install_app", "Commit the exact approved plan, including requested startup and publication.", "plan_id")
	add("upgrade_app", "Verify a package or bundle upgrade. Set dry_run=true to preview affected instances without stopping them. With a local lifecycle grant, set restart=true to restart affected instances with the reviewed sha256.", "name source? version? sha256? dry_run? restart?")
	add("uninstall_app", "Remove a package after checking all references.", "name")
	add("list_instances", "List instance identities, readiness and registration.", "package?")
	add("create_instance", "Define an instance without starting it.", "package name config?")
	add("update_instance", "Change a stopped instance at its expected revision.", "instance_id patch expected_revision")
	add("start_instance", "Start or recover the selected instance.", "instance_id")
	add("stop_instance", "Stop the instance and withdraw its registration.", "instance_id")
	add("remove_instance", "Remove a stopped instance, retaining user files. Review owned instances before releasing their records.", "instance_id cleanup_revision?")
	add("list_registries", "List configured distribution sources.", "")
	add("add_registry", "Add a host-approved Registry service endpoint.", "name endpoint credential_ref?")
	add("remove_registry", "Remove a source without removing installed packages.", "name")
	add("search_packages", "Search a configured source for packages and bundles.", "keyword registry? limit? cursor?")
	return actions
}

func (h *Host) openDevice() error {
	h.device = newDeviceState()
	b, err := os.ReadFile(filepath.Join(h.StateDir(), "device.json"))
	if err == nil {
		d := &h.device
		if err = json.Unmarshal(b, d); err != nil || d.Version != 1 || d.Packages == nil || d.Instances == nil || d.Plans == nil || d.Completed == nil || d.RegistryIDs == nil || d.BundlePlans == nil || d.Bundles == nil || d.Settings == nil || d.Trusted == nil || d.Registries == nil {
			return errors.New("invalid OIC device state")
		}
		for id, i := range d.Instances {
			if id != i.Name || !validInstanceName(id) || d.Packages[i.Package].Name != i.Package || (reservedApp(id) && !strings.HasPrefix(i.Owner, "manager:")) {
				return fmt.Errorf("invalid managed instance %q", id)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return h.setupManagement(h.config)
}

func (h *Host) setupManagement(c Config) error {
	allowed := managementActions()
	d := AppDefinition{Version: 1, Actions: map[string]ActionDefinition{}, Service: &protocol.ServiceDeclaration{Name: "oic", AutoPublish: true}}
	d.App.Code = "oic"
	for _, p := range c.profiles() {
		seen := map[string]bool{}
		for _, name := range p.managementActions() {
			a, ok := allowed[name]
			if !ok || seen[name] {
				return fmt.Errorf("unknown or duplicate management action %q", name)
			}
			seen[name] = true
			if _, present := d.Actions[name]; !present {
				d.Actions[name] = a
				d.Service.Actions = append(d.Service.Actions, name)
			}
		}
	}
	if len(d.Actions) == 0 {
		delete(h.apps, "oic")
		return nil
	}
	slices.Sort(d.Service.Actions)
	if current := h.apps["oic"]; current != nil && current.management && slices.Equal(current.spec.definition.Service.Actions, d.Service.Actions) {
		return nil
	}
	h.apps["oic"] = &loadedApp{management: true, spec: &appSpec{definition: d, path: "builtin:oic"}}
	return nil
}

// All device changes share the host lifecycle lock. Copy map headers and replace
// entries, so a failed disk commit never changes the state used by dispatch.
func (h *Host) change(fn func(*deviceState)) error {
	if h.ctx.Err() != nil {
		return errors.New("host is stopping")
	}
	n := h.device
	n.Settings = maps.Clone(n.Settings)
	n.Registries = maps.Clone(n.Registries)
	n.RegistryIDs = maps.Clone(n.RegistryIDs)
	n.RegistryBindings = maps.Clone(n.RegistryBindings)
	if n.RegistryBindings == nil {
		n.RegistryBindings = map[string]registryBinding{}
	}
	n.Trusted = maps.Clone(n.Trusted)
	n.Packages = maps.Clone(n.Packages)
	n.Plans = maps.Clone(n.Plans)
	n.Instances = maps.Clone(n.Instances)
	n.Completed = maps.Clone(n.Completed)
	n.Bundles = maps.Clone(n.Bundles)
	n.BundlePlans = maps.Clone(n.BundlePlans)
	fn(&n)
	b, err := json.Marshal(n)
	if err != nil {
		return err
	}
	if err = atomicWrite(filepath.Join(h.StateDir(), "device.json"), b); err != nil {
		return err
	}
	h.device = n
	return nil
}

func atomicWrite(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".oic-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func hashValue(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func str(m map[string]any, key string) string { s, _ := m[key].(string); return s }

func (h *Host) invokeManagement(ctx context.Context, f protocol.Frame, input map[string]any) protocol.Frame {
	id, ok := strings.CutPrefix(f.Context.AccessIdentity, "oic-manager:")
	p := h.Config().primary()
	if peer := origin(ctx); peer != nil {
		p = peer.profile
	}
	web := strings.HasPrefix(id, "device:")
	if !ok || id == "" || !p.allows("oic", f.Action) ||
		((web || p.AppManagement != nil) && (origin(ctx) == nil || !p.operator(id, f.Context.VMCPID))) {
		return workerError(f.CallID, "ACCESS_DENIED", "separate OIC management authorization required")
	}
	result, err := h.manage(ctx, hashValue([]string{p.key(), p.ChannelID, f.Context.VMCPID, id}), f.Action, input)
	if err != nil {
		var pe *protocol.Error
		if errors.As(err, &pe) {
			return protocol.Frame{Type: "error", CallID: f.CallID, Error: pe}
		}
		return workerError(f.CallID, "MANAGEMENT_ERROR", err.Error())
	}
	if obj, ok := result.(map[string]any); ok {
		if p.AppManagement != nil {
			operatorResult(obj)
		}
		if f.Action == "get_host" {
			obj["actions"] = p.managementActions()
		}
		if obj["channel"] != nil {
			obj["channel"] = p.ChannelID
		}
		if peer := origin(ctx); peer != nil {
			h.mu.RLock()
			report := func(v map[string]any) {
				if name := str(v, "instance_id"); name != "" {
					snap := peer.confirmed[name]
					a := h.apps[name]
					registered := a != nil && snap.app == a && snap.ack == a.publication
					v["registered"] = registered
					v["published"] = registered && a.spec.definition.Service != nil && peer.published[a.spec.definition.Service.Name] == name
				}
			}
			report(obj)
			if list, ok := obj["instances"].([]map[string]any); ok {
				for _, v := range list {
					report(v)
				}
			}
			h.mu.RUnlock()
		}
	}
	return protocol.ResultFrame(f.CallID, result)
}

// LocalManage is only exposed on the authenticated loopback control listener.
func (h *Host) LocalManage(ctx context.Context, action string, input map[string]any) (any, error) {
	if h.config.WorkspaceManager != nil && action == "uninstall_app" {
		name := str(input, "name")
		h.mu.RLock()
		legacy := h.installed[name] != "" || h.config.WorkspaceManager.Packages[name] != ""
		h.mu.RUnlock()
		if legacy {
			return map[string]any{"uninstalled": name}, h.Uninstall(name)
		}
	}
	if verb, ok := strings.CutPrefix(action, "cli:"); ok {
		return h.consumer(ctx, verb, input)
	}
	switch action {
	case "inspect_instance":
		return h.inspectInstance(str(input, "instance_id"))
	case "doctor":
		return map[string]any{"status": h.Status(), "apps": h.Apps(), "connections": h.connectionStatus()["connections"]}, nil
	case "logs":
		return h.logs(str(input, "instance"))
	case "reload":
		return h.reload(str(input, "instance"))
	case "test":
		args, _ := input["arguments"].(map[string]any)
		return h.localTest(ctx, str(input, "ref"), args)
	}
	if action == "reload_connections" {
		done := make(chan error, 1)
		select {
		case h.reloadLinks <- done:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-h.ctx.Done():
			return nil, h.ctx.Err()
		}
		select {
		case e := <-done:
			return h.connectionStatus(), e
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-h.ctx.Done():
			return nil, h.ctx.Err()
		}
	}
	if action == "connections" {
		return h.connectionStatus(), nil
	}
	return h.manage(ctx, "local", action, input)
}
func (h *Host) manage(ctx context.Context, actor, action string, in map[string]any) (any, error) {
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if h.ctx.Err() != nil {
		return nil, errors.New("host is stopping")
	}
	if actor == "local" && action == "trust" {
		source, digest := str(in, "source"), str(in, "sha256")
		if !validDigest(digest) || source == "" {
			return nil, errors.New("exact source and sha256 required")
		}
		if !filepath.IsAbs(source) {
			if err := validEndpoint(source); err != nil {
				return nil, err
			}
		}
		return map[string]any{"source": source, "sha256": digest}, h.change(func(d *deviceState) { d.Trusted[source] = strings.ToLower(digest) })
	}
	a, ok := managementActions()[action]
	if !ok {
		return nil, protocol.Err("ACTION_UNAVAILABLE", "unknown management action")
	}
	if actor == "local" && action == "upgrade_app" {
		// Only the local operator may approve changed scopes.
		props := a.InputSchema["properties"].(map[string]any)
		props["inputs"] = map[string]any{"type": "object"}
		props["approve_delegation"] = map[string]any{"type": "string"}
	}
	if action == "upgrade_app" && actor != "local" && deviceGrantFor(ctx) == nil && in["restart"] != nil {
		return nil, argumentError("restart", "requires local lifecycle approval")
	}
	for key := range in {
		if _, ok := a.InputSchema["properties"].(map[string]any)[key]; !ok {
			return nil, argumentError(key, "unsupported management argument")
		}
	}
	var err error
	in, err = BindInput(in, a)
	if err != nil {
		return nil, err
	}
	actor, err = h.operatorInput(ctx, actor, action, in)
	if err != nil {
		return nil, err
	}
	name := str(in, "name")
	switch action {
	case "get_host":
		return map[string]any{"host": h.config.Host.ID, "name": h.config.Host.Name, "platform": runtime.GOOS, "arch": runtime.GOARCH, "actions": h.Config().Management.Actions}, nil
	case "get_config", "update_config":
		if section := str(in, "section"); section != "" && section != "preferences" {
			return nil, errors.New("only preferences are available")
		}
		if action == "update_config" {
			if str(in, "expected_revision") != hashValue(h.device.Settings) {
				return nil, protocol.Err("REVISION_CONFLICT", "settings changed")
			}
			patch := in["patch"].(map[string]any)
			for k, v := range patch {
				s, ok := v.(string)
				if !ok || len(s) > 100 || (k != "display_name" && k != "default_registry") {
					return nil, errors.New("only display_name and default_registry are writable")
				}
				if k == "default_registry" && s != "" && h.registrySources(ctx)[s].endpoint == "" {
					return nil, errors.New("registry not configured")
				}
			}
			if err := h.change(func(d *deviceState) { maps.Copy(d.Settings, patch) }); err != nil {
				return nil, err
			}
		}
		return map[string]any{"preferences": maps.Clone(h.device.Settings), "revision": hashValue(h.device.Settings)}, nil
	case "list_apps":
		apps := []map[string]any{}
		for _, key := range slices.Sorted(maps.Keys(h.device.Packages)) {
			view := h.device.Packages[key].info()
			if deviceGrantFor(ctx) != nil {
				view = operatorPackageInfo(view)
				view["manageable"], _ = h.operatorPackage(ctx, actor, key)
			}
			apps = append(apps, view)
		}
		bundles := []map[string]any{}
		for _, id := range slices.Sorted(maps.Keys(h.device.BundlePlans)) {
			p := h.device.Plans[h.device.BundlePlans[id]]
			view := map[string]any{"name": "bundle:" + id, "version": p.Version, "packages": h.device.Bundles[id], "registry": p.Registry, "sha256": p.SHA256}
			if deviceGrantFor(ctx) != nil {
				view = operatorPackageInfo(view)
				view["manageable"], _ = h.operatorPackage(ctx, actor, "bundle:"+id)
			}
			bundles = append(bundles, view)
		}
		if cfg := h.config.WorkspaceManager; cfg != nil && actor == "local" {
			runtime := workspaceRuntime{h: h, config: cfg}
			old, failures := runtime.Packages()
			combined := []any{}
			for _, pkg := range old {
				combined = append(combined, pkg)
			}
			for _, pkg := range apps {
				combined = append(combined, pkg)
			}
			return map[string]any{"apps": combined, "bundles": bundles, "errors": failures}, nil
		}
		return map[string]any{"apps": apps, "bundles": bundles}, nil
	case "inspect_app":
		if id, isBundle := strings.CutPrefix(name, "bundle:"); isBundle {
			key := h.device.BundlePlans[id]
			if key == "" {
				return nil, protocol.Err("NOT_FOUND", "bundle not installed")
			}
			return h.installResult(key, h.device.Plans[key], h.device.Completed[key] != ""), nil
		}
		p, ok := h.device.Packages[name]
		if !ok {
			return nil, protocol.Err("NOT_FOUND", "package not installed")
		}
		result := p.info()
		result["instances"] = h.instanceViews(name)
		result["references"] = h.packageReferences(name)
		return result, nil
	case "plan_install":
		defer h.collectArtifacts()
		return h.preview(ctx, actor, in)
	case "install_app":
		defer h.collectArtifacts()
		return h.install(ctx, actor, str(in, "plan_id"))
	case "upgrade_app":
		defer h.collectArtifacts()
		result, err := h.upgrade(ctx, actor, name, in)
		if err == nil && in["dry_run"] != true {
			h.forgetUpgrades(name)
		}
		return result, err
	case "uninstall_app":
		defer h.collectArtifacts()
		result, err := h.uninstall(actor, name)
		if err == nil {
			h.forgetUpgrades(name)
		}
		return result, err
	case "list_instances":
		rows := h.instanceViews(str(in, "package"))
		if deviceGrantFor(ctx) != nil {
			for _, row := range rows {
				i := h.device.Instances[str(row, "name")]
				row["manageable"], _ = h.operatorInstance(ctx, actor, i)
				row["bundle"] = i.Bundle
				if row["manageable"] == true && i.Delegation != nil && i.Bundle != "" {
					if children, rev := h.ownedInstanceReview(i); len(children) > 0 {
						row["owned_instances"], row["cleanup_revision"] = children, rev
					}
				}
			}
		}
		return map[string]any{"instances": rows}, nil
	case "create_instance", "start_instance", "stop_instance", "update_instance", "remove_instance":
		return h.instanceAction(ctx, actor, action, in)
	default:
		return h.registryAction(ctx, actor, action, in)
	}
}
