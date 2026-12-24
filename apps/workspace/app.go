// Package workspace implements the official workspace OIApp. It owns project
// definitions, never process handles or OIS credentials. The standalone worker
// and the legacy embedded adapter implement the same runtime interface.
package workspace

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

//go:embed legacy.yaml
var Manifest []byte

type Selection struct {
	Policy      DirectoryPolicy `json:"directory_policy" yaml:"directory_policy"`
	WebDAV      *WebDAV         `json:"webdav,omitempty" yaml:"webdav,omitempty"`
	Name        string          `json:"name" yaml:"name"`
	Alias       string          `json:"alias" yaml:"alias"`
	Environment string          `json:"environment" yaml:"environment"`
	Directory   string          `json:"directory" yaml:"directory"`
	Apps        []string        `json:"apps" yaml:"apps"`
}
type Config struct {
	Profiles      map[string]WebDAVProfile `json:"webdav_profiles,omitempty" yaml:"webdav_profiles,omitempty"`
	Environments  map[string]string        `yaml:"environments" json:"environments"`
	Packages      map[string]string        `yaml:"packages" json:"packages"`
	Default       *Selection               `yaml:"default" json:"default,omitempty"`
	LegacyProject string                   `yaml:"legacy_project" json:"legacy_project,omitempty"`
}
type Definition struct {
	Selection
	Root          string            `json:"protected_root,omitempty"`
	Seal          string            `json:"seal,omitempty"`
	ID            string            `json:"workspace_id"`
	Revision      string            `json:"revision"`
	Desired       string            `json:"desired_state"`
	InstanceIDs   map[string]string `json:"instance_ids"`
	Generation    string            `json:"generation"`
	LegacyProject string            `json:"legacy_project,omitempty"`
	LegacyRootID  string            `json:"legacy_root_id,omitempty"`
}
type Package struct {
	ScopeProtocol  string   `json:"scope_protocol,omitempty"`
	DirectoryModes []string `json:"directory_modes,omitempty"`
	Code           string   `json:"code"`
	Version        string   `json:"version"`
	Actions        []string `json:"actions"`
	RootField      string   `json:"root_field"`
}
type Instance struct {
	App        string   `json:"app"`
	ID         string   `json:"instance_id"`
	Actions    []string `json:"actions"`
	Ready      bool     `json:"ready"`
	Registered bool     `json:"registered"`
	Error      string   `json:"error,omitempty"`
}
type View struct {
	Selection
	ID              string     `json:"workspace_id"`
	Revision        string     `json:"revision"`
	BindingRevision string     `json:"binding_revision,omitempty"`
	Desired         string     `json:"desired_state"`
	Status          string     `json:"status"`
	Instances       []Instance `json:"instances"`
	Error           string     `json:"error,omitempty"`
}

type Runtime interface {
	Packages() ([]Package, map[string]string)
	ValidateEnvironment(environment, directory string) (string, error)
	Reconcile(context.Context, Definition) error
	Instances(Definition) ([]Instance, string)
}

type receipt struct {
	Fingerprint string `json:"fingerprint"`
	ID          string `json:"workspace_id"`
}
type state struct {
	Protected   map[string]string     `json:"protected_roots,omitempty"`
	Version     int                   `json:"version"`
	Initialized bool                  `json:"initialized"`
	Projects    map[string]Definition `json:"projects"`
	Requests    map[string]receipt    `json:"requests"`
}

// The Host serializes lifecycle operations, including App calls and recovery.
// Each mutating call commits its intent and request identity before reconciling.
type App struct {
	directories *directories
	runtime     Runtime
	config      Config
	path        string
	state       state
	failures    map[string]string
}

func Open(dir string, cfg Config, host Runtime) (*App, error) {
	a := &App{runtime: host, config: cfg, path: filepath.Join(dir, "workspaces.json"),
		state: state{Version: 1, Projects: map[string]Definition{}, Requests: map[string]receipt{}}, failures: map[string]string{}}
	a.directories = newDirectories(dir)
	data, err := os.ReadFile(a.path)
	if errors.Is(err, os.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(data, &a.state); err != nil {
		return nil, err
	}
	if a.state.Version != 1 || a.state.Projects == nil || a.state.Requests == nil {
		return nil, errors.New("invalid workspace state")
	}
	instances := map[string]bool{}
	for id, d := range a.state.Projects {
		if d.Policy.Mode == "" {
			d.Policy.Mode = "shared"
			a.state.Projects[id] = d
		}
		if !d.Policy.valid() || d.Private() && (d.Seal == "" || !filepath.IsAbs(d.Root) || a.state.Protected[d.Root] != id) {
			return nil, errors.New("invalid stored directory policy")
		}
		if id != d.ID || !validID.MatchString(id) || d.Revision == "" || d.Generation == "" || (d.Desired != "running" && d.Desired != "stopped") || len(d.InstanceIDs) != len(d.Apps) {
			return nil, errors.New("invalid stored workspace")
		}
		for _, pkg := range d.Apps {
			key := d.InstanceIDs[pkg]
			if !validInstance.MatchString(key) || instances[key] {
				return nil, errors.New("invalid stored instance")
			}
			instances[key] = true
		}
	}
	return a, nil
}

var (
	validID       = regexp.MustCompile("^ws_[a-f0-9]{32}$")
	validInstance = regexp.MustCompile("^wi_[a-f0-9]{32}$")
	validAlias    = regexp.MustCompile("^[a-zA-Z0-9_-]{1,40}$")
)

func (a *App) save(next state) error {
	if err := saveJSON(a.path, next); err != nil {
		return err
	}
	a.state = next
	return nil
}
func saveJSON(path string, next any) error {
	b, err := json.Marshal(next)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".workspaces-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err = file.Write(b); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func (a *App) OwnedInstances() map[string]bool {
	keep := map[string]bool{}
	for _, project := range a.state.Projects {
		for _, id := range project.InstanceIDs {
			keep[id] = true
		}
	}
	return keep
}

func (a *App) Restore(ctx context.Context) error {
	// The durable flag remains set even after an explicit stop or deletion.
	for _, d := range a.state.Projects {
		if d.Desired == "running" {
			a.reconcile(ctx, d)
		}
	}
	if a.state.Initialized || a.config.Default == nil {
		return nil
	}
	d := Definition{Selection: *a.config.Default, ID: protocol.ID("ws_"), Desired: "running"}
	if err := a.prepare(&d, Definition{}, true); err != nil {
		return err
	}
	next := a.state
	next.Initialized = true
	next.protect(d)
	next.Projects = maps.Clone(a.state.Projects)
	next.Projects[d.ID] = d
	if err := a.save(next); err != nil {
		return err
	}
	a.reconcile(ctx, d)
	return nil
}

func (a *App) reconcile(ctx context.Context, d Definition) {
	delete(a.failures, d.ID)
	if err := a.runtime.Reconcile(ctx, d); err != nil {
		a.failures[d.ID] = err.Error()
	}
}

func (a *App) inspect(d Definition) View {
	v := View{Selection: d.Selection, ID: d.ID, Revision: d.Revision, Desired: d.Desired, Error: a.failures[d.ID]}
	v.Instances, v.BindingRevision = a.runtime.Instances(d)
	ready := 0
	for _, i := range v.Instances {
		if i.Ready {
			ready++
		}
		if v.Error == "" && i.Error != "" {
			v.Error = i.App + ": " + i.Error
		}
	}
	switch {
	case v.Error != "" && ready == 0:
		v.Status = "failed"
	case d.Desired == "stopped":
		v.Status = "stopped"
	case len(d.Apps) == 0:
		v.Status = "empty"
	case ready == 0:
		v.Status = "failed"
	case ready < len(d.Apps) || v.Error != "":
		v.Status = "partial"
	default:
		v.Status = "ready"
	}
	return v
}

func invalid(message string) *protocol.Error { return protocol.Err("INVALID_ARGUMENT", message) }

func (a *App) list(in map[string]any) (any, error) {
	limit := int64(25)
	switch x := in["limit"].(type) {
	case int64:
		limit = x
	case float64:
		limit = int64(x)
	}
	if limit < 1 || limit > 100 {
		return nil, invalid("limit must be between 1 and 100")
	}
	after, _ := in["cursor"].(string)
	if after != "" && !validID.MatchString(after) {
		return nil, invalid("invalid cursor")
	}
	rows := []View{}
	out := map[string]any{}
	for _, id := range slices.Sorted(maps.Keys(a.state.Projects)) {
		if id <= after {
			continue
		}
		if int64(len(rows)) == limit {
			out["next_cursor"] = rows[len(rows)-1].ID
			break
		}
		rows = append(rows, a.inspect(a.state.Projects[id]))
	}
	out["workspaces"] = rows
	return out, nil
}

func (a *App) available(in map[string]any) (any, error) {
	env, _ := in["environment"].(string)
	if env != "" && a.config.Environments[env] == "" {
		return nil, invalid("unknown environment")
	}
	envs := []map[string]string{}
	for _, id := range slices.Sorted(maps.Keys(a.config.Environments)) {
		envs = append(envs, map[string]string{"id": id, "name": id})
	}
	packages, failures := a.runtime.Packages()
	for i, p := range packages {
		packages[i].DirectoryModes = []string{"shared"}
		if p.ScopeProtocol == ScopeProtocol {
			packages[i].DirectoryModes = append(packages[i].DirectoryModes, "per_subject")
		}
	}
	return map[string]any{"environments": envs, "apps": packages, "errors": failures, "webdav_profiles": slices.Sorted(maps.Keys(a.config.Profiles))}, nil
}

func (a *App) prepare(d *Definition, old Definition, bootstrap bool) error {
	if d.Policy.Mode == "" {
		d.Policy.Mode = "shared"
	}
	if !d.Policy.valid() {
		return invalid("choose shared or per_subject with session, agent or user")
	}
	if d.WebDAV != nil {
		profile, ok := a.config.Profiles[d.WebDAV.Profile]
		if !ok || !profile.valid() || !d.Private() {
			return invalid("a private root and approved WebDAV profile are required")
		}
	}
	if old.ID != "" && (d.Policy != old.Policy || (d.Private() && (d.Directory != old.Directory || d.Environment != old.Environment))) {
		return protocol.Err("MIGRATION_REQUIRED", "use a new empty project and explicitly migrate reviewed content")
	}
	d.Name = strings.TrimSpace(d.Name)
	if d.Name == "" || len(d.Name) > 256 {
		return invalid("workspace name is required and must fit 256 bytes")
	}
	if d.Alias == "" {
		d.Alias = d.Name
		if !validAlias.MatchString(d.Alias) {
			d.Alias = d.ID[:11]
		}
	}
	if !validAlias.MatchString(d.Alias) {
		return invalid("alias must use 1–40 ASCII letters, digits, _ or -")
	}
	for _, p := range a.state.Projects {
		if p.ID != d.ID && p.Alias == d.Alias {
			return protocol.Err("ALIAS_CONFLICT", "workspace alias is already in use")
		}
	}
	if d.Apps == nil || len(d.Apps) > 64 {
		return invalid("apps must be an array of up to 64 packages")
	}
	if d.Private() && len(d.Apps) == 0 {
		return invalid("per_subject needs a scope-aware member")
	}
	ids := map[string]string{}
	available, failures := a.runtime.Packages()
	for _, code := range d.Apps {
		if d.Private() && !slices.ContainsFunc(available, func(p Package) bool { return p.Code == code && p.ScopeProtocol == ScopeProtocol }) {
			return invalid("member does not enforce a per-invocation directory: " + code)
		}
		known := failures[code] != "" || slices.ContainsFunc(available, func(p Package) bool { return p.Code == code })
		if code == "" || ids[code] != "" || (!known && old.InstanceIDs[code] == "") {
			return invalid("unknown, disabled or duplicate package: " + code)
		}
		if !bootstrap && failures[code] != "" && old.InstanceIDs[code] == "" {
			return invalid("package unavailable: " + code)
		}
		ids[code] = old.InstanceIDs[code]
		if ids[code] == "" {
			ids[code] = protocol.ID("wi_")
		}
	}
	if err := a.checkRoots(*d); err != nil {
		return err
	}
	root, err := a.runtime.ValidateEnvironment(d.Environment, d.Directory)
	if err != nil {
		return invalid(err.Error())
	}
	if d.Private() && d.Root == "" {
		if err := reserveRoot(d, root); err != nil {
			return err
		}
	} else if d.Private() && (root != d.Root || !d.verified()) {
		return changed()
	}
	if bootstrap && a.config.LegacyProject != "" && !d.Private() {
		d.LegacyRootID, d.LegacyProject = root, a.config.LegacyProject
	} else if d.Environment != old.Environment || d.Directory != old.Directory || d.LegacyRootID != root {
		d.LegacyRootID, d.LegacyProject = "", ""
	}
	d.InstanceIDs = ids
	d.Revision = protocol.ID("r_")
	if d.Generation == "" || d.Environment != old.Environment || d.Directory != old.Directory || !maps.Equal(ids, old.InstanceIDs) || digest(d.WebDAV) != digest(old.WebDAV) {
		d.Generation = protocol.ID("b_")
	}
	return nil
}

// UsesPackage includes stopped projects. Removing a package must not silently
// invalidate a project the operator expects to be able to start again.
func (a *App) UsesPackage(code string) bool {
	for _, d := range a.state.Projects {
		if d.InstanceIDs[code] != "" {
			return true
		}
	}
	return false
}

func apply(d *Definition, settings map[string]any) error {
	for k, v := range settings {
		switch k {
		case "name":
			d.Name, _ = v.(string)
		case "alias":
			d.Alias, _ = v.(string)
		case "environment":
			d.Environment, _ = v.(string)
		case "directory":
			d.Directory, _ = v.(string)
		case "directory_policy":
			p, _ := v.(map[string]any)
			mode, _ := p["mode"].(string)
			kind, _ := p["subject_kind"].(string)
			if mode == "" || len(p) > 2 || mode == "shared" && len(p) != 1 {
				return invalid("invalid directory_policy")
			}
			d.Policy = DirectoryPolicy{Mode: mode, SubjectKind: kind}
		case "webdav":
			w, ok := v.(map[string]any)
			if !ok {
				return invalid("invalid webdav")
			}
			d.WebDAV = nil
			if len(w) > 0 {
				name, _ := w["profile"].(string)
				if name == "" || len(w) != 1 {
					return invalid("invalid webdav profile")
				}
				d.WebDAV = &WebDAV{Profile: name}
			}
		case "apps":
			items, ok := v.([]any)
			if !ok {
				return invalid("apps must be an array")
			}
			d.Apps = make([]string, len(items))
			for i, raw := range items {
				d.Apps[i], _ = raw.(string)
			}
		default:
			return invalid("unknown workspace setting: " + k)
		}
	}
	return nil
}

func digest(v any) string {
	b, _ := json.Marshal(v)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func (a *App) Call(ctx context.Context, f protocol.Frame) (any, error) {
	in := f.Input
	id, _ := in["workspace_id"].(string)
	d, exists := a.state.Projects[id]
	switch f.Action {
	case "list_workspaces":
		return a.list(in)
	case "list_available_apps":
		return a.available(in)
	case "get_workspace":
		if !exists {
			return nil, protocol.Err("NOT_FOUND", "unknown workspace")
		}
		return a.inspect(d), nil
	}
	key := f.Context.IdempotencyKey
	if key == "" {
		key = f.CallID
	}
	if key == "" || len(key) > 256 {
		return nil, invalid("invalid idempotency key")
	}
	request := digest([]string{f.Context.AccessIdentity, f.Context.InstanceRef, f.Action, key})
	fingerprint := digest(in)
	if saved, ok := a.state.Requests[request]; ok {
		if saved.Fingerprint != fingerprint {
			return nil, protocol.Err("IDEMPOTENCY_CONFLICT", "key was used for different arguments")
		}
		if current, found := a.state.Projects[saved.ID]; found {
			return a.inspect(current), nil
		}
		return map[string]any{"workspace_id": saved.ID, "status": "deleted"}, nil
	}
	if !exists && f.Action != "create_workspace" {
		return nil, protocol.Err("NOT_FOUND", "unknown workspace")
	}
	switch f.Action {
	case "create_workspace":
		d = Definition{ID: protocol.ID("ws_"), Desired: "running"}
		if err := apply(&d, in); err != nil {
			return nil, err
		}
		if err := a.prepare(&d, Definition{}, false); err != nil {
			return nil, err
		}
	case "update_workspace":
		if d.Revision != in["revision"] {
			return nil, protocol.Err("REVISION_CONFLICT", "workspace changed, read its current revision")
		}
		old := d
		changes, _ := in["changes"].(map[string]any)
		if len(changes) == 0 {
			return nil, invalid("changes cannot be empty")
		}
		if err := apply(&d, changes); err != nil {
			return nil, err
		}
		if err := a.prepare(&d, old, false); err != nil {
			return nil, err
		}
	case "start_workspace", "stop_workspace":
		desired := "running"
		if f.Action == "stop_workspace" {
			desired = "stopped"
		}
		if d.Desired != desired {
			d.Revision = protocol.ID("r_")
			d.Generation = protocol.ID("b_")
			d.Desired = desired
		}
	case "delete_workspace":
		d.Desired = "deleted"
	default:
		return nil, invalid("unknown management action")
	}
	if ctx.Err() != nil {
		return nil, protocol.Err("CALL_CANCELLED", "cancelled before saving workspace")
	}
	next := a.state
	next.Projects = maps.Clone(next.Projects)
	next.protect(d)
	next.Requests = maps.Clone(next.Requests)
	next.Requests[request] = receipt{fingerprint, d.ID}
	if d.Desired == "deleted" {
		delete(next.Projects, d.ID)
	} else {
		next.Projects[d.ID] = d
	}
	if err := a.save(next); err != nil {
		return nil, protocol.Err("STORAGE_ERROR", "unable to persist workspace state")
	}
	a.reconcile(ctx, d)
	if d.Desired == "deleted" {
		if reason := a.failures[d.ID]; reason != "" {
			return nil, protocol.Err("WORKSPACE_CLEANUP_FAILED", reason)
		}
		return map[string]any{"workspace_id": d.ID, "status": "deleted"}, nil
	}
	return a.inspect(d), nil
}
