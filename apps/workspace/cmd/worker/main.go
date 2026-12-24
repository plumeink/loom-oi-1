// Workspace is an ordinary worker. It owns project records, asks its local
// Host to manage individual children, and submits explicit publication sets.
package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/wyw-ai/loom-oi/apps/workspace"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

type manager struct {
	read               *bufio.Scanner
	write              *json.Encoder
	waiting            []protocol.Frame
	name               string
	filesystemReadOnly bool
	requireAllApps     bool
	config             workspace.Config
	app                *workspace.App
	setupErr           error
	revisions          map[string]string
	generations        map[string]string
	failures           map[string]string
}

var handlers = []string{"list_workspaces", "get_workspace", "list_available_apps", "create_workspace", "update_workspace", "start_workspace", "stop_workspace", "delete_workspace"}
var directoryHandlers = []string{"directory_info", "archive_directory", "start_directory", "read_archive", "webdav_read"}

func (m *manager) receive() (protocol.Frame, error) {
	var f protocol.Frame
	if !m.read.Scan() {
		return f, io.EOF
	}
	return f, json.Unmarshal(m.read.Bytes(), &f)
}

func (m *manager) host(action string, input map[string]any, output any) error {
	id := protocol.ID("workspace_")
	if err := m.write.Encode(protocol.Frame{Type: "request", Target: "host", CallID: id, Action: action, Input: input}); err != nil {
		return err
	}
	for {
		f, err := m.receive()
		if err != nil {
			return err
		}
		switch f.Type {
		case "invoke":
			if len(m.waiting) >= 256 {
				return errors.New("too many pending workspace actions")
			}
			m.waiting = append(m.waiting, f)
			continue
		case "cancel":
			m.waiting = slices.DeleteFunc(m.waiting, func(q protocol.Frame) bool { return q.CallID == f.CallID })
			_ = m.write.Encode(protocol.Frame{Type: "error", CallID: f.CallID, Error: protocol.Err("CANCELLED", "workspace request cancelled")})
			continue
		}
		if f.CallID != id {
			return errors.New("invalid host response")
		}
		if f.Error != nil {
			return f.Error
		}
		if output == nil {
			return nil
		}
		return json.Unmarshal(f.Result, output)
	}
}
func (m *manager) Packages() ([]workspace.Package, map[string]string) {
	var available struct {
		Apps []struct {
			Name, Version string
			Actions       []string
			Contracts     struct {
				Workspace struct {
					ScopeProtocol string `json:"scope_protocol"`
					RootField     string `json:"root_field"`
					Actions       []string
				}
			}
		}
	}
	failures := map[string]string{}
	if err := m.host("list_apps", nil, &available); err != nil {
		return nil, map[string]string{"host": err.Error()}
	}
	out := []workspace.Package{}
	for _, entry := range available.Apps {
		if m.config.Packages[entry.Name] == "" {
			continue
		}
		binding := entry.Contracts.Workspace
		if entry.Name == "filesystem" && m.filesystemReadOnly {
			binding.Actions = slices.DeleteFunc(binding.Actions, func(action string) bool {
				switch action {
				case "list_directory", "find_files", "search_content", "read_file", "view_image":
					return false
				}
				return true
			})
		}
		if binding.RootField == "" || len(binding.Actions) == 0 || slices.ContainsFunc(binding.Actions, func(k string) bool { return !slices.Contains(entry.Actions, k) }) {
			failures[entry.Name] = "missing or invalid workspace declaration"
			continue
		}
		out = append(out, workspace.Package{Code: entry.Name, Version: entry.Version, Actions: binding.Actions, RootField: binding.RootField, ScopeProtocol: binding.ScopeProtocol})
	}
	return out, failures
}

func (m *manager) ValidateEnvironment(id, rel string) (string, error) {
	base := m.config.Environments[id]
	if rel == "" {
		rel = "."
	}
	deny := errors.New("unavailable directory or outside workspace environment")
	if !filepath.IsAbs(base) || !filepath.IsLocal(rel) || strings.ContainsRune(rel, 0) {
		return "", deny
	}
	base, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", deny
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return "", deny
	}
	defer root.Close()
	if root.MkdirAll(rel, 0700) != nil {
		return "", deny
	}
	st, err := root.Stat(rel)
	if err != nil || !st.IsDir() {
		return "", deny
	}
	path, err := filepath.EvalSymlinks(filepath.Join(base, rel))
	if err != nil {
		return "", deny
	}
	r, err := filepath.Rel(base, path)
	if err != nil || !filepath.IsLocal(r) {
		return "", deny
	}
	final, err := os.Stat(path)
	if err != nil || !os.SameFile(final, st) {
		return "", deny
	}
	return path, nil
}

type child struct {
	ID                       string `json:"instance_id"`
	Package, Revision, Error string
	Desired                  bool `json:"autostart"`
	Ready, Registered        bool
	Config                   map[string]any
}

func (m *manager) children() (map[string]child, error) {
	var out struct{ Instances []child }
	if err := m.host("list_instances", nil, &out); err != nil {
		return nil, err
	}
	res := map[string]child{}
	for _, i := range out.Instances {
		res[i.ID] = i
	}
	return res, nil
}
func (m *manager) cleanup() error {
	children, err := m.children()
	if err != nil {
		return err
	}
	keep := m.app.OwnedInstances()
	for id, i := range children {
		if keep[id] {
			continue
		}
		in := map[string]any{"instance_id": id}
		if i.Desired || i.Ready {
			if err := m.host("stop_instance", in, nil); err != nil {
				return err
			}
		}
		if err := m.host("remove_instance", in, nil); err != nil {
			return err
		}
	}
	return nil
}
func (m *manager) Instances(d workspace.Definition) ([]workspace.Instance, string) {
	rows := []workspace.Instance{}
	children, err := m.children()
	packages, _ := m.Packages()
	for _, code := range d.Apps {
		id := d.InstanceIDs[code]
		i := children[id]
		v := workspace.Instance{ID: id, App: code, Ready: i.Ready, Registered: i.Registered, Error: i.Error}
		if err != nil {
			v.Error = err.Error()
		}
		if message := m.failures[id]; message != "" {
			v.Error = message
		}
		for _, p := range packages {
			if p.Code == code && i.Ready {
				v.Actions = p.Actions
			}
		}
		rows = append(rows, v)
	}
	return rows, m.revisions[d.ID]
}
func (m *manager) reconcileChild(ctx context.Context, i child, id, path string, p workspace.Package) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	desired := map[string]any{p.RootField: path}
	in := map[string]any{"instance_id": id}
	if i.ID == "" {
		if err := m.host("create_instance", map[string]any{"package": p.Code, "name": id, "config": desired}, &i); err != nil {
			return err
		}
	} else if i.Package != p.Code {
		return errors.New("conflicting child ownership")
	} else if i.Config[p.RootField] != path {
		if i.Desired || i.Ready {
			if err := m.host("stop_instance", in, &i); err != nil {
				return err
			}
		}
		if err := m.host("update_instance", map[string]any{"instance_id": id, "expected_revision": i.Revision, "patch": desired}, &i); err != nil {
			return err
		}
	}
	if !i.Ready {
		if err := m.host("start_instance", in, &i); err != nil {
			return err
		}
		if !i.Ready {
			return errors.New("worker not ready")
		}
	}
	return nil
}
func (m *manager) Reconcile(ctx context.Context, d workspace.Definition) error {
	service := m.name + "-" + d.ID
	// A display-only edit must not briefly withdraw the execution Service:
	// withdrawal revokes existing consumer grants. Binding changes still fence
	// the old revision before any instance is stopped or reconfigured.
	if m.revisions[d.ID] != "" && (m.generations[d.ID] != d.Generation || d.Desired != "running") {
		if err := m.host("withdraw_publication", map[string]any{"id": service}, nil); err != nil {
			return err
		}
		delete(m.revisions, d.ID)
		delete(m.generations, d.ID)
	}
	if err := m.cleanup(); err != nil {
		return err
	}
	children, err := m.children()
	if err != nil {
		return err
	}
	if d.Desired != "running" {
		for _, id := range d.InstanceIDs {
			delete(m.failures, id)
			if i := children[id]; i.Desired || i.Ready {
				if err := m.host("stop_instance", map[string]any{"instance_id": id}, nil); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if d.Private() {
		if err := m.app.CheckRoot(d, d.Root); err != nil {
			return err
		}
	}
	path, err := m.ValidateEnvironment(d.Environment, d.Directory)
	if err != nil {
		return err
	}
	if err := m.app.CheckRoot(d, path); err != nil {
		return err
	}
	pkg, failures := m.Packages()
	var members []protocol.PublishedMember
	for _, code := range d.Apps {
		id := d.InstanceIDs[code]
		delete(m.failures, id)
		n := slices.IndexFunc(pkg, func(p workspace.Package) bool { return p.Code == code })
		if n < 0 {
			m.failures[id] = "package unavailable: " + failures[code]
			continue
		}
		if d.Private() && pkg[n].ScopeProtocol != workspace.ScopeProtocol {
			m.failures[id] = "package does not support the directory policy"
			continue
		}
		if err := m.reconcileChild(ctx, children[id], id, path, pkg[n]); err != nil {
			m.failures[id] = err.Error()
			continue
		}
		for _, action := range pkg[n].Actions {
			member := protocol.PublishedMember{Name: action, App: id, Action: action}
			if d.Private() {
				member.ScopeProtocol = workspace.ScopeProtocol
			}
			members = append(members, member)
		}
	}
	// A consumer can be bound to the first publication. Avoid permanently
	// binding a subset when one of the locally selected workers failed.
	if len(members) == 0 || m.requireAllApps && slices.ContainsFunc(d.Apps, func(code string) bool {
		return m.failures[d.InstanceIDs[code]] != ""
	}) {
		return nil
	}
	for _, name := range directoryHandlers {
		if name != "directory_info" && !d.Private() || name == "webdav_read" && d.WebDAV == nil {
			continue
		}
		members = append(members, protocol.PublishedMember{Name: name, App: m.name, Action: name})
	}
	revision, metadata := m.publicationMetadata(d, path, members)
	input := map[string]any{"id": service, "name": d.Name, "revision": revision, "members": members, "metadata": metadata}
	if err := m.host("apply_publication", input, nil); err != nil {
		return err
	}
	m.revisions[d.ID] = revision
	m.generations[d.ID] = d.Generation
	return nil
}

// Discovery is a projection of the binding, never an inspection of the
// selected directory. The host path participates only in the revision.
func (m *manager) publicationMetadata(d workspace.Definition, path string, members []protocol.PublishedMember) (string, map[string]any) {
	data, _ := json.Marshal([]any{d.Generation, path, members})
	revision := fmt.Sprintf("%x", sha256.Sum256(data))
	metadata := map[string]any{
		"capabilities":     []string{"loom.workspace.v1"},
		"workspace_id":     d.ID,
		"manager_ref":      m.name,
		"alias":            d.Alias,
		"name":             d.Name,
		"binding_revision": revision,
		"directory_policy": d.Policy,
	}
	if d.Private() {
		metadata["subject_kind"] = d.Policy.SubjectKind
	}
	return revision, metadata
}

func (m *manager) start() error {
	f, err := m.receive()
	if err != nil || f.Type != "start" || f.Protocol != protocol.Version {
		return errors.New("invalid start request")
	}
	var params struct {
		Host struct {
			Name  string
			State string `json:"state_dir"`
		} `json:"oic_instance"`
		Environments       map[string]string                  `json:"environments"`
		Available          []string                           `json:"available_apps"`
		FilesystemReadOnly bool                               `json:"filesystem_read_only"`
		RequireAllApps     bool                               `json:"require_all_apps"`
		Profiles           map[string]workspace.WebDAVProfile `json:"webdav_profiles"`
		Default            *workspace.Selection               `json:"default_workspace"`
	}
	data, _ := json.Marshal(f.Config)
	if json.Unmarshal(data, &params) != nil || !filepath.IsAbs(params.Host.State) || params.Host.Name == "" {
		return errors.New("missing local instance delegation")
	}
	m.name = params.Host.Name
	m.filesystemReadOnly = params.FilesystemReadOnly
	m.requireAllApps = params.RequireAllApps
	m.config = workspace.Config{Default: params.Default, Environments: params.Environments, Packages: map[string]string{}, Profiles: params.Profiles}
	for _, dir := range params.Environments {
		if !filepath.IsAbs(dir) || os.MkdirAll(dir, 0700) != nil {
			return errors.New("invalid configured root")
		}
	}
	for _, name := range params.Available {
		m.config.Packages[name] = name
	}
	m.app, err = workspace.Open(params.Host.State, m.config, m)
	if err != nil {
		return err
	}
	all := slices.Concat(handlers, directoryHandlers, []string{"acquire_scope", "release_scope"})
	if err = m.write.Encode(protocol.Frame{Type: "ready", Protocol: protocol.Version, Handlers: all}); err != nil {
		return err
	}
	if err = m.app.Restore(context.Background()); err != nil {
		m.setupErr = err
	}
	return m.cleanup()
}
func run() error {
	m := &manager{read: bufio.NewScanner(os.Stdin), write: json.NewEncoder(os.Stdout), revisions: map[string]string{}, generations: map[string]string{}, failures: map[string]string{}}
	m.read.Buffer(nil, protocol.MaxFrameBytes)
	if err := m.start(); err != nil {
		return err
	}
	for {
		var f protocol.Frame
		if len(m.waiting) > 0 {
			f = m.waiting[0]
			m.waiting = m.waiting[1:]
		} else {
			var err error
			f, err = m.receive()
			if err != nil {
				return err
			}
		}
		if f.Type != "invoke" {
			continue
		}
		f.Action = f.Handler
		var value any
		var err error
		if slices.Contains(handlers, f.Handler) {
			value, err = m.app.Call(context.Background(), f)
		} else {
			id, _ := strings.CutPrefix(f.Context.InstanceRef, m.name+"-")
			value, err = m.app.Directory(id, m.revisions[id], f)
		}
		if m.setupErr != nil && f.Action == "list_workspaces" && err == nil {
			value.(map[string]any)["initialization_error"] = m.setupErr.Error()
		}
		var reply protocol.Frame
		if err != nil {
			var e *protocol.Error
			if !errors.As(err, &e) {
				e = protocol.Err("WORKSPACE_ERROR", err.Error())
			}
			reply = protocol.Frame{Type: "error", CallID: f.CallID, Error: e}
		} else {
			reply = protocol.ResultFrame(f.CallID, value)
		}
		if err = m.write.Encode(reply); err != nil {
			return err
		}
	}
}
func main() {
	if err := run(); err != nil && !errors.Is(err, io.EOF) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
