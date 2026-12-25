package oic

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/wyw-ai/loom-oi/apps/workspace"
	"github.com/wyw-ai/loom-oi/internal/protocol"
	"gopkg.in/yaml.v3"
)

// Only this adapter can access package paths and worker configuration. A
// remote management request selects package/environment IDs, never commands.
type workspaceRuntime struct {
	h        *Host
	config   *workspace.Config
	failures map[string]string
}

func reservedApp(code string) bool { return code == "workspace" || strings.HasPrefix(code, "wi_") }

func (h *Host) installManager() error {
	var manifest AppDefinition
	if err := yaml.Unmarshal(workspace.Manifest, &manifest); err != nil {
		return err
	}
	for _, action := range manifest.Actions {
		if err := validateSchema(action.InputSchema, true); err != nil {
			return err
		}
	}
	runtime := &workspaceRuntime{h: h, config: h.config.WorkspaceManager, failures: map[string]string{}}
	mgr, err := workspace.Open(h.config.StateDir, *runtime.config, runtime)
	if err != nil {
		return fmt.Errorf("workspace manager: %w", err)
	}
	h.apps["workspace"] = &loadedApp{
		manager: mgr, instanceID: "workspace", spec: &appSpec{definition: manifest, path: "builtin:workspace"},
		workspace: &workspaceBinding{role: protocol.WorkspaceRole{Role: "manager"}},
	}
	return nil
}

func (h *Host) restoreWorkspaces() {
	if h.config.WorkspaceManager == nil {
		return
	}
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	h.mu.RLock()
	app := h.apps["workspace"]
	h.mu.RUnlock()
	if app != nil {
		if err := app.manager.Restore(h.ctx); err != nil {
			h.mu.Lock()
			h.lastError = fmt.Sprintf("restore workspaces: %v", err)
			h.mu.Unlock()
		}
	}
}

func (h *Host) callManager(ctx context.Context, m *workspace.App, f protocol.Frame) protocol.Frame {
	caller, ok := strings.CutPrefix(f.Context.AccessIdentity, "workspace-manager:")
	if !ok || !isWorkspaceCaller(caller, f.Context.InstanceRef) {
		return workerError(f.CallID, "ACCESS_DENIED", "separate workspace management grant required")
	}
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	if ctx.Err() != nil {
		return workerError(f.CallID, "CALL_CANCELLED", "workspace action cancelled")
	}
	result, err := m.Call(ctx, f)
	if err != nil {
		var pe *protocol.Error
		if !errors.As(err, &pe) {
			pe = protocol.Err("EXECUTION_ERROR", "workspace operation failed")
		}
		return protocol.Frame{Type: "error", CallID: f.CallID, Error: pe}
	}
	return protocol.ResultFrame(f.CallID, result)
}

func (r *workspaceRuntime) packageSpec(code string) (*appSpec, error) {
	path := r.config.Packages[code]
	if path == "" {
		path = r.h.installed[code]
	}
	if path == "" {
		return nil, errors.New("package is not enabled for workspaces")
	}
	spec, err := readApp(path, r.h.config.AppConfig)
	if err != nil {
		return nil, fmt.Errorf("read installed package: %w", err)
	}
	return r.checkPackage(code, spec)
}

func (r *workspaceRuntime) checkPackage(code string, spec *appSpec) (*appSpec, error) {
	if !projectID.MatchString(code) || reservedApp(code) || r.h.config.WorkspaceRoles[code].Disabled {
		return nil, errors.New("package is not enabled for workspaces")
	}
	eligibility := spec.definition.Workspace
	if spec.definition.App.Code != code || eligibility == nil || !projectID.MatchString(eligibility.RootField) || len(eligibility.Actions) == 0 {
		return nil, errors.New("package does not declare a valid workspace binding")
	}
	if role := eligibility.Role; role != "" && rootFields[role] != eligibility.RootField {
		return nil, errors.New("workspace role and root setting differ")
	}
	if eligibility.Role == "skills" {
		cfg := r.h.config.AppConfig[code]
		_, readers := cfg["allowed_callers"]
		grant, specified := cfg["allow_managed_workspaces"]
		if (specified && grant != true) || (!specified && readers) {
			return nil, errors.New("managed Skill access is disabled")
		}
	}
	actions := map[string]ActionDefinition{}
	used := map[string]bool{}
	for _, key := range eligibility.Actions {
		action, exists := spec.definition.Actions[key]
		if !exists || actions[key].Handler != "" {
			return nil, errors.New("invalid workspace action declaration")
		}
		actions[key] = action
		used[spec.actionRuntime[key]] = true
	}
	spec.definition.Actions = actions
	for key := range spec.runtimes {
		if !used[key] {
			delete(spec.runtimes, key)
		}
	}
	return spec, nil
}

func (r *workspaceRuntime) Packages() ([]workspace.Package, map[string]string) {
	packages := []workspace.Package{}
	failures := map[string]string{}
	all := map[string]string{}
	maps.Copy(all, r.h.installed)
	maps.Copy(all, r.config.Packages)
	for _, code := range slices.Sorted(maps.Keys(all)) {
		spec, err := r.packageSpec(code)
		if err != nil {
			failures[code] = err.Error()
			continue
		}
		packages = append(packages, packageInfo(spec))
	}
	return packages, failures
}

func (r *workspaceRuntime) ValidateEnvironment(env, dir string) (string, error) {
	path, _, err := r.resolve(env, dir)
	return legacyRootID(r.h.config, path), err
}

// OpenRoot keeps directory creation anchored even if a component is a symlink.
// Verify the final object again before handing an absolute path to a worker.
func (r *workspaceRuntime) resolve(env, dir string) (string, os.FileInfo, error) {
	deny := errors.New("workspace requires an allowed environment and a local directory beneath it")
	root, ok := r.config.Environments[env]
	if !ok || root == "" {
		return "", nil, deny
	}
	if dir == "" {
		dir = "."
	}
	if !filepath.IsLocal(dir) || strings.ContainsRune(dir, 0) {
		return "", nil, deny
	}
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", nil, errors.New("environment root is not available")
	}
	anchored, err := os.OpenRoot(canonical)
	if err != nil {
		return "", nil, deny
	}
	defer anchored.Close()
	if err = anchored.MkdirAll(dir, 0700); err != nil {
		return "", nil, deny
	}
	actual, err := anchored.Stat(dir)
	if err != nil || !actual.IsDir() {
		return "", nil, deny
	}
	path, err := filepath.EvalSymlinks(filepath.Join(canonical, dir))
	if err != nil {
		return "", nil, deny
	}
	relative, err := filepath.Rel(canonical, path)
	if err != nil || !filepath.IsLocal(relative) {
		return "", nil, deny
	}
	current, err := os.Stat(path)
	if err != nil || !os.SameFile(current, actual) {
		return "", nil, deny
	}
	return path, actual, nil
}

func (r *workspaceRuntime) Instances(d workspace.Definition) ([]workspace.Instance, string) {
	r.h.mu.RLock()
	defer r.h.mu.RUnlock()
	out := []workspace.Instance{}
	revision := ""
	for _, code := range d.Apps {
		id := d.InstanceIDs[code]
		instance := workspace.Instance{App: code, ID: id, Actions: []string{}, Error: r.failures[id]}
		if a := r.h.apps[id]; a != nil {
			s := statusOf(a)
			instance.Registered, instance.Ready, instance.Error = s.Registered, s.Ready, s.Error
			revision = a.workspace.role.Revision
			for _, action := range s.Actions {
				if action.Ready {
					instance.Actions = append(instance.Actions, action.Name)
				}
			}
		}
		out = append(out, instance)
	}
	return out, revision
}

func (r *workspaceRuntime) launch(ctx context.Context, spec *appSpec, code, path string) (*loadedApp, error) {
	settings := maps.Clone(r.h.config.AppConfig[code])
	if settings == nil {
		settings = map[string]any{}
	}
	pkg := spec.definition.Workspace
	settings[pkg.RootField] = path
	a, err := r.h.startApp(ctx, spec, settings)
	if err != nil {
		return nil, err
	}
	rootWorker := a.workers["root"]
	if pkg.Role != "" && (len(a.workers) != 1 || rootWorker == nil || rootWorker.workspaceRole != pkg.Role) {
		_ = stopApp(a)
		return nil, errors.New("worker did not confirm its declared workspace role")
	}
	return a, nil
}

func digestWorkspace(values ...any) string {
	b, _ := json.Marshal(values)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

// Reconcile is serialized with legacy load/unload. First retire stale bindings
// under the dispatch lock, then close workers without blocking other projects.
// Unchanged workers are reused, including on display-only changes.
func (r *workspaceRuntime) Reconcile(ctx context.Context, d workspace.Definition) error {
	h := r.h
	specs := map[string]*appSpec{}
	hashes := map[string]string{}
	path := ""
	var dir os.FileInfo
	var err error
	for _, id := range d.InstanceIDs {
		delete(r.failures, id)
	}
	if d.Desired == "running" {
		path, dir, err = r.resolve(d.Environment, d.Directory)
		if err == nil {
			for _, code := range d.Apps {
				spec, e := r.packageSpec(code)
				if e != nil {
					r.failures[d.InstanceIDs[code]] = e.Error()
					continue
				}
				specs[code] = spec
				hashes[code] = spec.hash
			}
		}
	}
	root := digestWorkspace("workspace", h.config.Host.ID, h.config.Channel.ID, d.ID, d.Generation, path, hashes)
	identity := protocol.WorkspaceRole{Role: "member", WorkspaceID: d.ID, Name: d.Name, Alias: d.Alias, RootID: root, Revision: digestWorkspace(root, d.InstanceIDs)}
	if d.LegacyProject != "" && d.LegacyProject == r.config.LegacyProject && d.LegacyRootID == legacyRootID(h.config, path) {
		identity.LegacyProject, identity.LegacyRootID = d.LegacyProject, d.LegacyRootID
	}
	binding := &workspaceBinding{role: identity, path: path, dir: dir}
	retire := map[string]*loadedApp{}
	reusable := map[string]*loadedApp{}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return errors.New("Host is stopping")
	}
	for id, old := range h.apps {
		if old.workspace == nil || old.workspace.role.WorkspaceID != d.ID {
			continue
		}
		code := old.spec.definition.App.Code
		spec := specs[code]
		if spec != nil && d.InstanceIDs[code] == id && spec.hash == old.spec.hash &&
			old.workspace.path == path && os.SameFile(old.workspace.dir, dir) && statusOf(old).Ready {
			retained := *old
			retained.workspace = binding
			reusable[id] = &retained
			continue
		}
		delete(h.apps, id)
		if d.InstanceIDs[code] != id {
			delete(r.failures, id)
		}
		retire[id] = old
		for _, call := range h.calls {
			if call.app.instanceID == id && call.finished.IsZero() {
				call.cancel()
			}
		}
	}
	h.mu.Unlock()
	if len(retire) > 0 {
		h.publishRegistration()
	}
	for _, a := range retire {
		err = errors.Join(err, stopApp(a))
	}
	if err != nil {
		return err
	}
	if d.Desired != "running" {
		return nil
	}
	started := map[string]*loadedApp{}
	for _, code := range d.Apps {
		id := d.InstanceIDs[code]
		if reusable[id] != nil || specs[code] == nil {
			continue
		}
		if ctx.Err() != nil {
			r.failures[id] = "cancelled before worker startup"
			continue
		}
		a, e := r.launch(ctx, specs[code], code, path)
		if e != nil {
			r.failures[id] = e.Error()
			continue
		}
		a.instanceID = id
		a.workspace = binding
		started[id] = a
	}
	current, e := os.Stat(path)
	if e != nil || !os.SameFile(current, dir) {
		err = errors.New("workspace root changed during startup")
	}
	h.mu.Lock()
	if h.closed {
		err = errors.New("Host is stopping")
	}
	if err == nil {
		for id, a := range reusable {
			h.apps[id] = a
		}
		err = h.checkRegistrationLocked()
	}
	if err != nil {
		// A changed root must immediately become unreachable, even if there
		// were unchanged members whose workers we intended to retain.
		for id := range reusable {
			delete(h.apps, id)
		}
	} else {
		// A newly added package can be too large for the registration frame.
		// Keep existing members usable with their new binding in that case.
		reusable = nil
		for id, a := range started {
			h.apps[id] = a
		}
		if err = h.checkRegistrationLocked(); err != nil {
			for id := range started {
				delete(h.apps, id)
				r.failures[id] = "registration failed: " + err.Error()
			}
		}
	}
	h.mu.Unlock()
	if err != nil {
		for _, a := range started {
			_ = stopApp(a)
		}
		for _, a := range reusable {
			_ = stopApp(a)
		}
	}
	h.publishRegistration()
	return err
}
