package oic

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

type deviceInstance struct {
	DeviceInstallID string                       `json:"device_install_id,omitempty"`
	DevicePublisher string                       `json:"device_publisher,omitempty"`
	Delegation      *InstanceManagerGrant        `json:"delegation,omitempty"`
	Name            string                       `json:"name"`
	Package         string                       `json:"package"`
	Owner           string                       `json:"owner"`
	Bundle          string                       `json:"bundle,omitempty"`
	Desired         bool                         `json:"autostart"`
	Config          map[string]any               `json:"config,omitempty"`
	Service         *protocol.ServiceDeclaration `json:"service,omitempty"`
	Revision        string                       `json:"revision"`
}

func validInstanceName(s string) bool {
	return projectID.MatchString(s) && s != "workspace" && s != "oic"
}
func (h *Host) instanceView(i deviceInstance) map[string]any {
	out := map[string]any{"owner": i.Owner, "name": i.Name, "instance_id": i.Name, "package": i.Package, "revision": i.Revision, "autostart": i.Desired, "ready": false, "registered": false, "published": false, "service": i.Service, "device_service": i.DevicePublisher != ""}
	h.mu.RLock()
	defer h.mu.RUnlock()
	if a := h.apps[i.Name]; a != nil {
		s := statusOf(a)

		out["ready"] = s.Ready
		out["registered"] = s.Registered
		if i.Service != nil {
			out["published"] = s.Registered && a.publishedIDs[i.Service.Name] == i.Name
		}
		if s.Error != "" {
			out["error"] = s.Error
		}
	}
	return out
}
func (h *Host) instanceViews(pkg string) []map[string]any {
	out := []map[string]any{}
	for _, name := range slices.Sorted(maps.Keys(h.device.Instances)) {
		i := h.device.Instances[name]
		if pkg == "" || i.Package == pkg {
			out = append(out, h.instanceView(i))
		}
	}
	return out
}
func (h *Host) packageReferences(pkg string) []string {
	refs := []string{}
	for _, i := range h.device.Instances {
		if i.Package == pkg {
			refs = append(refs, i.Name)
		}
	}
	for id, packages := range h.device.Bundles {
		if slices.Contains(packages, pkg) {
			refs = append(refs, "bundle:"+id)
		}
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for id, a := range h.apps {
		if a.manager != nil && a.manager.UsesPackage(pkg) {
			refs = append(refs, id)
		}
	}
	slices.Sort(refs)
	return refs
}

// The lifecycle lock covers both the review and the later comparison.
// Include only direct, manager-owned records. Their autostart flag can
// remain set while the stopped manager has no live child processes.
func (h *Host) ownedInstanceReview(parent deviceInstance) ([]string, string) {
	owner := delegatedOwner(parent)
	revisions := map[string]string{}
	for id, child := range h.device.Instances {
		if child.Owner == owner {
			revisions[id] = child.Revision
		}
	}
	if len(revisions) == 0 {
		return nil, ""
	}
	return slices.Sorted(maps.Keys(revisions)), hashValue([]any{"remove-owned", owner, parent.Revision, revisions})
}

func (h *Host) canReleaseChildren(parent deviceInstance, children []string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.apps[parent.Name] != nil {
		return false
	}
	for _, id := range children {
		child := h.device.Instances[id]
		if h.apps[id] != nil || child.Delegation != nil {
			return false
		}
		if nested, _ := h.ownedInstanceReview(child); len(nested) != 0 {
			return false
		}
	}
	return true
}

func (h *Host) instanceAction(ctx context.Context, actor, action string, in map[string]any) (any, error) {
	id := str(in, "instance_id")
	if action == "create_instance" {
		id = str(in, "name")
		pkg := str(in, "package")
		p, ok := h.device.Packages[pkg]
		if !ok {
			return nil, errors.New("package is not installed")
		}
		if !validInstanceName(id) || h.records[id].App != "" || (reservedApp(id) && (!strings.HasPrefix(actor, "manager:") || h.config.WorkspaceManager != nil)) {
			return nil, errors.New("reserved or unavailable instance name")
		}
		cfg, _ := in["config"].(map[string]any)
		if actor != "local" && !strings.HasPrefix(actor, "manager:") && h.trustedDigest(p.Source) != p.SHA256 {
			return nil, errors.New("package not approved for remote instance creation")
		}
		if err := h.validateSettings(actor, pkg, cfg); err != nil {
			return nil, err
		}
		x := deviceInstance{Name: id, Package: pkg, Owner: actor, Config: cfg, Service: p.Service}
		if strings.HasPrefix(actor, "manager:") {
			x.Service = nil
		}
		x.Revision = hashValue(x)
		if old, exists := h.device.Instances[id]; exists {
			if old.Owner != actor || old.Package != pkg || hashValue(old.Config) != hashValue(x.Config) {
				return nil, errors.New("name already used by another instance")
			}
			return h.instanceView(old), nil
		}
		if err := h.change(func(d *deviceState) { d.Instances[id] = x }); err != nil {
			return nil, err
		}
		return h.instanceView(x), nil
	}
	x, ok := h.device.Instances[id]
	if !ok || (actor != x.Owner && (actor != "local" || strings.HasPrefix(x.Owner, "manager:"))) {
		return nil, protocol.Err("ACCESS_DENIED", "not managed by this caller")
	}
	switch action {
	case "update_instance":
		if x.Desired {
			return nil, errors.New("stop the instance before changing its settings")
		}
		if x.Revision != str(in, "expected_revision") {
			return nil, protocol.Err("REVISION_CONFLICT", "instance changed")
		}
		x.Config = maps.Clone(x.Config)
		if x.Config == nil {
			x.Config = map[string]any{}
		}
		patch := in["patch"].(map[string]any)
		if err := h.validateSettings(actor, x.Package, patch); err != nil {
			return nil, err
		}
		maps.Copy(x.Config, patch)
	case "start_instance":
		x.Desired = true
	case "stop_instance":
		x.Desired = false
	case "remove_instance":
		if x.Desired {
			return nil, errors.New("stop the instance first")
		}
		children, revision := h.ownedInstanceReview(x)
		if revision != str(in, "cleanup_revision") || len(children) > 0 &&
			(deviceGrantFor(ctx) == nil || x.Delegation == nil || x.Bundle == "" || !h.canReleaseChildren(x, children)) {
			return nil, errors.New("release owned instances first or review the current child instances")
		}
		if len(children) == 0 {
			return map[string]string{"removed": id}, h.change(func(d *deviceState) { delete(d.Instances, id) })
		}
		return map[string]any{"removed": id, "released_instances": children}, h.change(func(d *deviceState) {
			for _, name := range children {
				delete(d.Instances, name)
			}
			delete(d.Instances, id)
		})
	default:
		return nil, errors.New("unknown instance operation")
	}
	if old := h.device.Instances[id]; x.Desired != old.Desired || action == "update_instance" {
		x.Revision = hashValue(x)
		if err := h.change(func(d *deviceState) { d.Instances[id] = x }); err != nil {
			return nil, err
		}
	}
	if x.Desired {
		return h.startDevice(ctx, x)
	}
	if err := h.retireDevice(x); err != nil {
		return nil, err
	}
	return h.instanceView(x), nil
}

func (h *Host) retireDevice(i deviceInstance) error {
	h.mu.Lock()
	retiring := map[string]*loadedApp{}
	for name, a := range h.apps {
		if name != i.Name && a.delegatedBy != i.Name {
			continue
		}
		retiring[name] = a
		delete(h.apps, name)
		for _, r := range h.calls {
			if r.app == a && r.finished.IsZero() {
				r.cancel()
			}
		}
	}
	h.mu.Unlock()
	if len(retiring) > 0 {
		h.publishRegistration()
	}
	var result error
	for _, a := range retiring {
		result = errors.Join(result, stopApp(a))
	}
	return result
}
func (h *Host) startDevice(ctx context.Context, i deviceInstance) (any, error) {
	h.mu.RLock()
	old := h.apps[i.Name]
	ready := old != nil && statusOf(old).Ready
	h.mu.RUnlock()
	if ready {
		return h.instanceView(i), nil
	}
	if old != nil {
		if err := h.retireDevice(i); err != nil {
			return nil, err
		}
	}
	p := h.device.Packages[i.Package]
	if err := h.verifyPackage(ctx, p); err != nil {
		return nil, err
	}
	spec, err := readInstalled(h.packagePath(p), h.config.AppConfig)
	if err != nil {
		return nil, err
	}
	if spec.definition.App.Code != i.Package {
		return nil, errors.New("package identity changed")
	}
	spec.definition.Service = i.Service
	settings, stateDir, manager := h.instanceSettings(i)
	if strings.HasPrefix(i.Owner, "manager:") && manager == "" {
		return nil, errors.New("instance owner missing")
	}
	if dir := h.instancePrivateDir(i, spec, settings); dir != "" {
		// Only actual startup may provision storage. A review or dry run
		// must never create a directory or change an existing ACL.
		for _, path := range []string{filepath.Dir(dir), dir} {
			if err := ensurePrivateDir(path); err != nil {
				return nil, fmt.Errorf("prepare private instance storage: %w", err)
			}
		}
	}
	if stateDir != "" {
		if err := os.MkdirAll(stateDir, 0700); err != nil {
			return nil, err
		}
	}
	a, err := h.startApp(ctx, spec, settings, i.Name)
	if err != nil {
		return nil, err
	}
	a.instanceID = i.Name
	if i.DevicePublisher != "" {
		a.devicePublisher, a.deviceOperator = i.DevicePublisher, i.Owner
		// i.Revision also changes on a stop/start, which is not a rebind.
		a.deviceRevision = hashValue([]any{i.DeviceInstallID, i.Config, p.Version, p.SHA256, p.Tree})
		info := protocol.AppInfo{App: i.Name, Package: i.Package, DevicePublisher: i.DevicePublisher, DeviceRevision: a.deviceRevision, Service: i.Service, Actions: statusOf(a).Actions}
		a.deviceBinding = info.DeviceBindingRevision()
	}
	a.delegatedBy = manager
	var ack *publicationAck
	h.mu.Lock()
	switch {
	case h.closed || ctx.Err() != nil:
		err = errors.New("instance launch cancelled")
	case h.apps[i.Name] != nil:
		err = errors.New("instance name already in use")
	case !statusOf(a).Ready:
		err = errors.New("worker exited during initialization")
	default:
		h.apps[i.Name] = a
		if i.Service != nil {
			ack = h.markChangedLocked(a)
		}
		err = h.checkRegistrationLocked()
		if err != nil {
			delete(h.apps, i.Name)
		}
	}
	h.mu.Unlock()
	if err != nil {
		_ = stopApp(a)
		return nil, err
	}
	if ack != nil {
		h.requestPublication(ctx, i.Name, i.Service.Name, ack)
	} else {
		h.publishRegistration()
	}
	return h.instanceView(i), nil
}

// Preview can validate the same start frame without provisioning a state
// directory, starting another process, or exposing settings to the caller.
func (h *Host) instanceSettings(i deviceInstance) (settings map[string]any, stateDir, manager string) {
	settings = maps.Clone(h.config.AppConfig[i.Package])
	if settings == nil {
		settings = map[string]any{}
	}
	maps.Copy(settings, i.Config)
	// An operator-provisioned Code Mode needs independent durable state,
	// never a caller-supplied directory or a path inside an immutable package.
	if i.Package == "code-mode" && i.Owner != "local" && !strings.HasPrefix(i.Owner, "manager:") && settings["state_dir"] == nil {
		settings["state_dir"] = filepath.Join(h.StateDir(), "instances", i.Name, "code-mode-"+hashValue([]string{i.Owner, i.Name})[:16])
	}
	// Only a local grant can supply fixed child settings. The manager still
	// submits just the directory and cannot replace approved settings.
	if strings.HasPrefix(i.Owner, "manager:") {
		for _, parent := range h.device.Instances {
			if delegatedOwner(parent) != i.Owner {
				continue
			}
			manager = parent.Name
			maps.Copy(settings, h.managerGrant(parent).Settings[i.Package])
			break
		}
	}
	if i.Delegation != nil || h.config.Management.InstanceManagers[i.Name].Package != "" {
		stateDir = filepath.Join(h.StateDir(), "instances", i.Name)
		settings["oic_instance"] = map[string]any{"state_dir": stateDir, "name": i.Name}
	}
	return settings, stateDir, manager
}

func (h *Host) restoreInstances() {
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	for _, id := range slices.Sorted(maps.Keys(h.device.Instances)) {
		i := h.device.Instances[id]
		if i.Desired && !strings.HasPrefix(i.Owner, "manager:") {
			if _, err := h.startDevice(h.ctx, i); err != nil {
				h.mu.Lock()
				h.lastError = fmt.Sprintf("restore %s: %v", id, err)
				h.mu.Unlock()
			}
		}
	}
}

// Every package path on a managed host is relative to a verified artifact.
// Runtime executables resolved via PATH are required to exist at launch.
func readInstalled(path string, cfg map[string]map[string]any) (*appSpec, error) {
	spec, err := readApp(path, cfg)
	if err != nil {
		return nil, err
	}
	for _, rt := range spec.runtimes {
		executable := rt.command[0]
		if filepath.IsAbs(executable) || !strings.ContainsAny(executable, "/\\") {
			if _, e := exec.LookPath(executable); e != nil {
				return nil, fmt.Errorf("unavailable runtime %s: %w", executable, e)
			}
		} else {
			if !filepath.IsLocal(executable) {
				return nil, errors.New("runtime path escapes the package")
			}
			program := filepath.Join(spec.dir, executable)
			st, err := os.Stat(program)
			if runtime.GOOS == "windows" && errors.Is(err, os.ErrNotExist) && filepath.Ext(program) == "" {
				st, err = os.Stat(program + ".exe")
			}
			if err != nil || !st.Mode().IsRegular() {
				return nil, fmt.Errorf("missing runtime %s", executable)
			}
		}
	}
	return spec, nil
}
