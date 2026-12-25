package oic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/wyw-ai/loom-oi/apps/workspace"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

type AppStatus struct {
	App          string                `json:"app"`
	Package      string                `json:"package,omitempty"`
	WorkspaceID  string                `json:"workspace_id,omitempty"`
	Path         string                `json:"path"`
	Ready        bool                  `json:"ready"`
	Registered   bool                  `json:"registered"`
	Registration string                `json:"registration"`
	Error        string                `json:"error,omitempty"`
	Actions      []protocol.ActionInfo `json:"actions"`
	Events       []protocol.EventInfo  `json:"events,omitempty"`
	RuntimeCount int                   `json:"runtime_count"`
}

type Status struct {
	Running   bool   `json:"running"`
	Connected bool   `json:"connected"`
	HostID    string `json:"host_id"`
	ChannelID string `json:"channel_id"`
	AppCount  int    `json:"app_count"`
	LastError string `json:"last_error,omitempty"`
}

type loadedApp struct {
	devicePublisher string
	deviceRevision  string
	deviceBinding   string
	deviceOperator  string
	delegatedBy     string
	spec            *appSpec
	management      bool
	dynamic         map[string]protocol.ActionInfo
	publications    map[string]protocol.Publication
	publication     *publicationAck
	publishedIDs    map[string]string
	manager         *workspace.App
	instanceID      string
	workers         map[string]*worker
	workspace       *workspaceBinding
	registered      bool
	loadError       string
}
type loadRecord struct {
	App  string `json:"app"`
	Path string `json:"path"`
}
type persistedLoads struct {
	Version  int               `json:"version"`
	Apps     []loadRecord      `json:"apps"`
	Packages map[string]string `json:"packages,omitempty"`
}
type callRecord struct {
	origin      *connection
	wireID      string
	fingerprint string
	app         *loadedApp
	worker      *worker
	done        chan struct{}
	result      protocol.Frame
	finished    time.Time
	cancel      context.CancelFunc
}

type Host struct {
	config          Config
	configPath      string
	liveConfig      *Config
	reloadLinks     chan chan error
	mu              sync.RWMutex
	lifecycle       sync.Mutex
	registration    sync.Mutex
	registered      chan struct{}
	apps            map[string]*loadedApp
	records         map[string]loadRecord
	device          deviceState
	upgradeCache    map[string]upgradeArtifact // non-committable previews under lifecycle
	installed       map[string]string
	calls           map[string]*callRecord
	ctx             context.Context
	cancel          context.CancelFunc
	started, closed bool
	peers           map[string]*connection
	linkErrors      map[string]string
	lastError       string
}

func New(configPath string) (*Host, error) {
	c, abs, err := readConfig(configPath)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(c.StateDir, 0700); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &Host{reloadLinks: make(chan chan error), peers: map[string]*connection{}, linkErrors: map[string]string{}, config: c, configPath: abs, apps: map[string]*loadedApp{}, records: map[string]loadRecord{}, calls: map[string]*callRecord{}, ctx: ctx, cancel: cancel}
	h.registered = make(chan struct{})
	if err = h.openDevice(); err != nil {
		cancel()
		return nil, err
	}
	if c.WorkspaceManager != nil {
		if err = h.installManager(); err != nil {
			cancel()
			return nil, err
		}
	}
	b, err := os.ReadFile(filepath.Join(c.StateDir, "loaded.json"))
	if errors.Is(err, os.ErrNotExist) {
		return h, nil
	}
	if err != nil {
		cancel()
		return nil, err
	}
	var persisted persistedLoads
	if err = json.Unmarshal(b, &persisted); err != nil {
		cancel()
		return nil, fmt.Errorf("read loaded records: %w", err)
	}
	if persisted.Version != 1 {
		cancel()
		return nil, fmt.Errorf("unsupported loaded record version")
	}
	h.installed = persisted.Packages
	for code, path := range h.installed {
		if !projectID.MatchString(code) || reservedApp(code) || !filepath.IsAbs(path) {
			cancel()
			return nil, fmt.Errorf("invalid installed package %q", code)
		}
	}
	for _, record := range persisted.Apps {
		if h.config.WorkspaceManager != nil && reservedApp(record.App) {
			cancel()
			return nil, fmt.Errorf("saved app %q conflicts with workspace management", record.App)
		}
		if record.App == "oic" || record.App == "" || record.Path == "" || h.device.Instances[record.App].Name != "" {
			cancel()
			return nil, fmt.Errorf("invalid loaded record")
		}
		h.records[record.App] = record
	}
	return h, nil
}

func (h *Host) linkConfigLocked() Config {
	if h.liveConfig != nil {
		return *h.liveConfig
	}
	return h.config
}
func (h *Host) Config() Config {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.linkConfigLocked()
}
func (h *Host) StateDir() string { return h.config.StateDir }

func (h *Host) Status() Status {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return Status{Running: h.started && !h.closed, Connected: len(h.peers) != 0, HostID: h.config.Host.ID, ChannelID: h.linkConfigLocked().Channel.ID, AppCount: len(h.apps), LastError: h.lastError}
}

func (h *Host) Apps() []AppStatus {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]AppStatus, 0, len(h.apps))
	for _, app := range h.apps {
		out = append(out, statusOf(app))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].App < out[j].App })
	return out
}

func statusOf(a *loadedApp) AppStatus {
	s := AppStatus{App: a.spec.definition.App.Code, Path: a.spec.path, Ready: a.loadError == "", Registered: a.registered, Registration: "pending", Error: a.loadError, RuntimeCount: len(a.workers), Actions: []protocol.ActionInfo{}}
	if a.instanceID != "" {
		s.Package, s.App = s.App, a.instanceID
		if a.workspace != nil {
			s.WorkspaceID = a.workspace.role.WorkspaceID
		}
	}
	if s.Registered {
		s.Registration = "registered"
	}
	for _, w := range a.workers {
		if !w.alive.Load() {
			s.Ready = false
			if s.Error == "" {
				s.Error = "worker is unavailable"
			}
		}
	}
	for name, action := range a.spec.definition.Actions {
		w := a.workers[a.spec.actionRuntime[name]]
		ready := a.management || a.manager != nil || (w != nil && w.alive.Load())
		if !ready {
			s.Ready = false
			if s.Error == "" {
				s.Error = "worker is unavailable"
			}
		}
		s.Actions = append(s.Actions, protocol.ActionInfo{Name: name, Description: action.Description, InputSchema: action.InputSchema, Ready: ready, ResultFormat: action.ResultFormat})
	}
	for _, item := range a.dynamic {
		item.Ready = s.Ready
		s.Actions = append(s.Actions, item)
	}
	for name, e := range a.spec.definition.Events {
		s.Events = append(s.Events, protocol.EventInfo{Name: name, Schema: e.Schema, Description: e.Description})
	}
	sort.Slice(s.Events, func(i, j int) bool { return s.Events[i].Name < s.Events[j].Name })
	sort.Slice(s.Actions, func(i, j int) bool { return s.Actions[i].Name < s.Actions[j].Name })
	return s
}

func (h *Host) Load(path string) (AppStatus, error) {
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	spec, err := readApp(path, h.config.AppConfig)
	if err != nil {
		return AppStatus{}, err
	}
	if h.device.Instances[spec.definition.App.Code].Name != "" {
		return AppStatus{}, protocol.Err("ACCESS_DENIED", "instance is managed through the instance lifecycle")
	}
	if h.config.WorkspaceManager != nil && reservedApp(spec.definition.App.Code) {
		return AppStatus{}, protocol.Err("ACCESS_DENIED", "reserved workspace instance identity")
	}
	h.mu.RLock()
	existing := h.apps[spec.definition.App.Code]
	closed := h.closed
	h.mu.RUnlock()
	if closed {
		return AppStatus{}, protocol.Err("HOST_STOPPED", "OIC is stopping")
	}
	if existing != nil && existing.loadError == "" {
		if existing.spec.hash != spec.hash {
			return AppStatus{}, protocol.Err("APP_ALREADY_LOADED", "definition changed; unload the App before loading it again")
		}
		h.mu.RLock()
		status := statusOf(existing)
		h.mu.RUnlock()
		return status, nil
	}
	a, err := h.startApp(h.ctx, spec, h.config.AppConfig[spec.definition.App.Code])
	if err != nil {
		return AppStatus{}, err
	}
	a.workspace = bindWorkspace(h.config, a)
	return h.commitLoad(a, existing)
}

func stopApp(a *loadedApp) error {
	var err error
	for _, w := range a.workers {
		err = errors.Join(err, w.close(context.Background()))
	}
	return err
}

func (h *Host) startApp(ctx context.Context, spec *appSpec, settings map[string]any, ids ...string) (*loadedApp, error) {
	logID := spec.definition.App.Code
	if len(ids) > 0 {
		logID = ids[0]
	}
	a := &loadedApp{spec: spec, workers: map[string]*worker{}}
	keys := make([]string, 0, len(spec.runtimes))
	for key := range spec.runtimes {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		w, err := startWorker(ctx, spec.runtimes[key], spec.dir, settings, filepath.Join(h.config.StateDir, "logs"), logID, h.config.OIS.CredentialEnv, h.workerExited, h)
		if err != nil {
			_ = stopApp(a)
			return nil, fmt.Errorf("initialize %s: %w", key, err)
		}
		a.workers[key] = w
		for name, action := range spec.definition.Actions {
			if spec.actionRuntime[name] == key && !w.handlers[action.Handler] {
				_ = stopApp(a)
				return nil, fmt.Errorf("worker %s does not expose handler %s", key, action.Handler)
			}
		}
	}
	return a, nil
}

func (h *Host) commitLoad(a, existing *loadedApp) (AppStatus, error) {
	spec := a.spec
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		_ = stopApp(a)
		return AppStatus{}, protocol.Err("HOST_STOPPED", "OIC is stopping")
	}
	oldRecord, hadRecord := h.records[spec.definition.App.Code]
	if !statusOf(a).Ready {
		h.mu.Unlock()
		_ = stopApp(a)
		return AppStatus{}, fmt.Errorf("App runtime exited during initialization")
	}
	// A complete registration must fit even when a later connection supports
	// fewer formats (JSON false is one byte longer than true). Check before
	// publishing or persisting the new App, including during offline loads.
	h.apps[spec.definition.App.Code] = a
	frameErr := h.checkRegistrationLocked()
	if existing != nil {
		for _, call := range h.calls {
			if call.app == existing && call.finished.IsZero() {
				frameErr = errors.New("instance has an active call")
				break
			}
		}
	}
	if existing == nil {
		delete(h.apps, spec.definition.App.Code)
	} else {
		h.apps[spec.definition.App.Code] = existing
	}
	if frameErr != nil {
		h.mu.Unlock()
		_ = stopApp(a)
		return AppStatus{}, fmt.Errorf("App registration: %w", frameErr)
	}
	h.records[spec.definition.App.Code] = loadRecord{App: spec.definition.App.Code, Path: spec.path}
	if err := h.persistLocked(); err != nil {
		if hadRecord {
			h.records[spec.definition.App.Code] = oldRecord
		} else {
			delete(h.records, spec.definition.App.Code)
		}
		h.mu.Unlock()
		_ = stopApp(a)
		return AppStatus{}, err
	}
	h.apps[spec.definition.App.Code] = a
	h.mu.Unlock()
	h.publishRegistration()
	h.mu.RLock()
	status := statusOf(a)
	h.mu.RUnlock()
	return status, nil
}

func (h *Host) Unload(code string) error {
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	if code == "oic" || h.device.Instances[code].Name != "" {
		return protocol.Err("ACCESS_DENIED", "managed instances require their own lifecycle")
	}
	if h.config.WorkspaceManager != nil && reservedApp(code) {
		return protocol.Err("ACCESS_DENIED", "managed instances use the workspace lifecycle")
	}
	h.mu.Lock()
	a := h.apps[code]
	record, hasRecord := h.records[code]
	if a == nil && !hasRecord {
		h.mu.Unlock()
		return protocol.Err("NOT_FOUND", "App is not loaded")
	}
	delete(h.records, code)
	if err := h.persistLocked(); err != nil {
		if hasRecord {
			h.records[code] = record
		}
		h.mu.Unlock()
		return err
	}
	delete(h.apps, code)
	for id, r := range h.calls {
		if r.app == a {
			r.cancel()
			delete(h.calls, id)
		}
	}
	h.mu.Unlock()
	h.publishRegistration()
	var result error
	if a != nil {
		for _, w := range a.workers {
			result = errors.Join(result, w.close(context.Background()))
		}
	}
	return result
}

func (h *Host) persistLocked() error {
	p := persistedLoads{Version: 1, Apps: []loadRecord{}, Packages: h.installed}
	for _, r := range h.records {
		p.Apps = append(p.Apps, r)
	}
	sort.Slice(p.Apps, func(i, j int) bool { return p.Apps[i].App < p.Apps[j].App })
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(h.config.StateDir, ".loads-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(name, filepath.Join(h.config.StateDir, "loaded.json"))
}

func (h *Host) restore() {
	h.mu.RLock()
	records := make([]loadRecord, 0, len(h.records))
	for _, r := range h.records {
		records = append(records, r)
	}
	h.mu.RUnlock()
	for _, r := range records {
		spec, err := readApp(r.Path, h.config.AppConfig)
		if err == nil && spec.definition.App.Code != r.App {
			err = fmt.Errorf("saved App %s changed its code", r.App)
		}
		if err == nil {
			_, err = h.Load(r.Path)
		}
		if err != nil {
			h.mu.Lock()
			h.lastError = fmt.Sprintf("restore %s: %v", r.App, err)
			if _, exists := h.apps[r.App]; !exists {
				fallback := &appSpec{path: r.Path, definition: AppDefinition{Actions: map[string]ActionDefinition{}}}
				fallback.definition.App.Code = r.App
				h.apps[r.App] = &loadedApp{spec: fallback, workers: map[string]*worker{}, loadError: err.Error()}
			}
			h.mu.Unlock()
		}
	}
	h.restoreWorkspaces()
	h.restoreInstances()
}

func (h *Host) Close(ctx context.Context) error {
	h.mu.Lock()
	h.closed = true
	h.cancel()
	peers := h.peers
	h.peers = map[string]*connection{}
	h.mu.Unlock()
	for _, p := range peers {
		p.Close()
	}
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	h.mu.Lock()
	apps := h.apps
	h.apps = map[string]*loadedApp{}
	for _, r := range h.calls {
		r.cancel()
	}
	h.calls = map[string]*callRecord{}
	h.mu.Unlock()
	var result error
	var wg sync.WaitGroup
	var errMu sync.Mutex
	for _, a := range apps {
		for _, w := range a.workers {
			wg.Add(1)
			go func(w *worker) {
				defer wg.Done()
				if err := w.close(ctx); err != nil {
					errMu.Lock()
					result = errors.Join(result, err)
					errMu.Unlock()
				}
			}(w)
		}
	}
	wg.Wait()
	return result
}

func (h *Host) workerExited() { h.publishRegistration() }

func (h *Host) checkRegistrationLocked() error {
	maxRegistration := h.registrationLocked([]string{})
	for i := range maxRegistration.Apps {
		maxRegistration.Apps[i].Ready = false
	}
	_, err := protocol.MarshalFrame(maxRegistration, false)
	return err
}

func (h *Host) registrationLocked(formats []string) protocol.Frame {
	name := h.config.Host.Name
	if name == "" {
		name, _ = os.Hostname()
	}
	f := protocol.Frame{Type: "register", Host: &protocol.HostInfo{ID: h.config.Host.ID, Name: name, OS: runtime.GOOS, Arch: runtime.GOARCH}, Apps: []protocol.AppInfo{}}
	for _, a := range h.apps {
		s := statusOf(a)
		for i := range s.Actions {
			if !protocol.SupportsFormat(formats, s.Actions[i].ResultFormat) {
				s.Actions[i].Ready = false
			}
		}
		info := protocol.AppInfo{App: s.App, Package: s.Package, Ready: s.Ready, Actions: s.Actions, Exports: a.spec.definition.Exports, Metadata: a.spec.definition.Metadata}
		info.WorkerIDs = make([]string, 0, len(a.workers))
		for _, w := range a.workers {
			if w.alive.Load() {
				info.WorkerIDs = append(info.WorkerIDs, w.identity)
			}
		}
		slices.Sort(info.WorkerIDs)
		info.ProjectBound = a.delegatedBy != ""
		info.DevicePublisher = a.devicePublisher
		info.DeviceRevision = a.deviceRevision
		if info.Exports != nil {
			request := *info.Exports

			if len(a.dynamic) > 0 && a.devicePublisher == "" {
				request.Actions = append([]string{}, request.Actions...)
				for _, item := range s.Actions {
					if _, ok := a.dynamic[item.Name]; ok {
						request.Actions = append(request.Actions, item.Name)
					}
				}
			}
			info.Exports = &request
		}
		info.Events = s.Events
		info.Publications = h.livePublicationsLocked(a)
		if a.workspace != nil {
			declared := a.workspace.role
			info.Workspace = &declared
		}
		f.Apps = append(f.Apps, info)
	}
	sort.Slice(f.Apps, func(i, j int) bool { return f.Apps[i].App < f.Apps[j].App })
	return f
}

func (h *Host) publishRegistration() {
	h.registration.Lock()
	defer h.registration.Unlock()
	h.mu.RLock()
	peers := slices.Collect(maps.Values(h.peers))
	h.mu.RUnlock()
	for _, p := range peers {
		h.registerPeer(p)
	}
}
func (h *Host) registerPeer(p *connection) {
	h.mu.RLock()
	if h.peers[p.profile.Name] != p {
		h.mu.RUnlock()
		return
	}
	f := h.registrationLocked(p.Formats())
	full := f.Apps
	f.Apps = []protocol.AppInfo{}
	snapshot := map[string]appSnapshot{}
	for _, info := range full {
		if !h.apps[info.App].operatorAllows(p.profile, "") {
			continue
		}
		if filtered, ok := p.profile.filter(info); ok {
			f.Apps = append(f.Apps, filtered)
			a := h.apps[info.App]
			snapshot[info.App] = appSnapshot{a, a.publication}
		}
	}
	h.mu.RUnlock()
	if err := p.Register(*f.Host, f.Apps, func(ack protocol.Frame) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.peers[p.profile.Name] != p {
			return
		}
		p.confirmed = snapshot
		p.published = ack.PublishedApps
		p.registry = p.profile.deviceRegistry(ack.DeviceRegistry)
		h.refreshRegisteredLocked()
		close(h.registered)
		h.registered = make(chan struct{})
		close(p.notify)
		p.notify = make(chan struct{})
	}); err != nil {
		p.Close()
	}
}

// Invoke is also useful for protocol conformance tests; normal consumers enter
// through an authenticated OIS channel rather than a direct local exec API.
func (h *Host) Invoke(ctx context.Context, f protocol.Frame) protocol.Frame {
	return h.invoke(ctx, f, []string{protocol.FormatJSON, protocol.FormatContent})
}

func (h *Host) invoke(ctx context.Context, f protocol.Frame, formats []string) protocol.Frame {
	if f.CallID == "" || f.Context.AccessIdentity == "" || f.Context.InstanceRef == "" {
		return workerError(f.CallID, "INVALID_ARGUMENT", "call_id and trusted access context are required")
	}
	fingerprintBytes, err := json.Marshal(struct {
		App, Action string
		Input       map[string]any
		Context     protocol.Context
	}{f.App, f.Action, f.Input, f.Context})
	if err != nil {
		return workerError(f.CallID, "INVALID_ARGUMENT", "input is not serializable")
	}
	fingerprint := string(fingerprintBytes)
	h.mu.Lock()
	a := h.apps[f.App]
	if h.closed || a == nil || !statusOf(a).Ready {
		h.mu.Unlock()
		return workerError(f.CallID, "APP_UNAVAILABLE", "App is not ready")
	}
	var guard *worker
	f.Context.Scope = nil
	if peer := origin(ctx); peer != nil && a.devicePublisher != "" && (!a.operatorAllows(peer.profile, f.Action) || a.spec.definition.Exports.Name != f.Context.InstanceRef) {
		h.mu.Unlock()
		return workerError(f.CallID, "ACCESS_DENIED", "not in the reviewed device instance")
	}
	if origin(ctx) != nil && a.devicePublisher != "" && a.deviceBinding != f.Context.BindingRevision {
		h.mu.Unlock()
		return workerError(f.CallID, "BINDING_CHANGED", "device instance changed since discovery")
	}
	if a.delegatedBy != "" || (a.spec.definition.Exports != nil && len(a.publications) > 0 && !slices.Contains(a.spec.definition.Exports.Actions, f.Action)) {
		manager := h.apps[a.delegatedBy]
		if a.delegatedBy == "" {
			manager = a
		}
		var pub protocol.Publication
		if manager != nil && statusOf(manager).Ready {
			pub = manager.publications[f.Context.InstanceRef]
		}
		index := slices.IndexFunc(pub.Members, func(m protocol.PublishedMember) bool { return m.App == f.App && m.Action == f.Action })
		if pub.ID == "" || pub.Revision != f.Context.BindingRevision || index < 0 {
			h.mu.Unlock()
			return workerError(f.CallID, "BINDING_CHANGED", "this instance requires its current managed publication")
		}
		f.Context.AccessIdentity = "managed:" + hashValue([]string{pub.ID, pub.Revision}) + ":" + f.Context.AccessIdentity
		if member := pub.Members[index]; member.ScopeProtocol != "" {
			guard = manager.workers["root"]
			if guard == nil || !guard.handlers["acquire_scope"] || !guard.handlers["release_scope"] || !h.actionReadyLocked(member) {
				h.mu.Unlock()
				return workerError(f.CallID, "BINDING_CHANGED", "managed scope unavailable")
			}
		} else if a.delegatedBy != "" {
			f.Context.BindingRevision = ""
		}
	}
	old := h.calls[f.CallID]
	if old != nil && (old.fingerprint != fingerprint || old.app != a || old.origin != nil && (origin(ctx) == nil || origin(ctx).profile.key() != old.origin.profile.key()) || old.origin == nil && origin(ctx) != nil) {
		h.mu.Unlock()
		return workerError(f.CallID, "CALL_ID_CONFLICT", "call_id belongs to another request or implementation")
	}
	action, ok := a.spec.definition.Actions[f.Action]
	workerKey := a.spec.actionRuntime[f.Action]
	if dynamic, exists := a.dynamic[f.Action]; exists {
		if f.Context.ActionRevision != dynamic.Revision {
			h.mu.Unlock()
			return workerError(f.CallID, "REVISION_CONFLICT", "dynamic Action revision changed; refresh the catalog")
		}
		action, ok = ActionDefinition{Description: dynamic.Description, Handler: dynamic.Name, InputSchema: dynamic.InputSchema, ResultFormat: dynamic.ResultFormat}, true
		workerKey = "root"
	} else if ok && f.Context.ActionRevision != "" {
		h.mu.Unlock()
		return workerError(f.CallID, "REVISION_CONFLICT", "Action revision is no longer available")
	}
	if !ok {
		h.mu.Unlock()
		return workerError(f.CallID, "ACTION_UNAVAILABLE", "Action is not loaded")
	}
	// Check on this peer before both new dispatch and cached response replay.
	if !protocol.SupportsFormat(formats, action.ResultFormat) {
		h.mu.Unlock()
		return workerError(f.CallID, "RESULT_FORMAT_UNSUPPORTED", "current connection cannot deliver this Action's result format")
	}
	if old != nil {
		h.mu.Unlock()
		select {
		case <-old.done:
			return old.result
		case <-ctx.Done():
			return workerError(f.CallID, "CALL_RESULT_UNKNOWN", "caller stopped waiting")
		}
	}
	h.trimCallsLocked()
	active := 0
	for _, r := range h.calls {
		if r.finished.IsZero() {
			active++
		}
	}
	if active >= 256 {
		h.mu.Unlock()
		return workerError(f.CallID, "CAPACITY_EXCEEDED", "too many in-flight calls")
	}
	w := a.workers[workerKey]
	if expected, ok := ctx.Value(workerPin{}).(*worker); ok && expected != w {
		h.mu.Unlock()
		return workerError(f.CallID, "FORBIDDEN", "bound worker has changed")
	}
	callCtx, cancel := context.WithTimeout(h.ctx, 60*time.Second)
	peer := origin(ctx)
	wireID, _ := ctx.Value(wireKey{}).(string)
	if peer != nil {
		callCtx = context.WithValue(callCtx, originKey{}, peer)
	}
	r := &callRecord{origin: peer, wireID: wireID, fingerprint: fingerprint, app: a, worker: w, done: make(chan struct{}), cancel: cancel}
	h.calls[f.CallID] = r
	h.mu.Unlock()
	stopCancel := context.AfterFunc(ctx, cancel)
	defer stopCancel()
	// Preserve the original input and first bound frame for duplicate requests.
	bound, err := BindInput(f.Input, action)
	if err != nil {
		var pe *protocol.Error
		if !errors.As(err, &pe) {
			pe = protocol.Err("INVALID_ARGUMENT", err.Error())
		}
		r.result = protocol.Frame{Type: "error", CallID: f.CallID, Error: pe}
	} else if ctx.Err() != nil || callCtx.Err() != nil {
		r.result = workerError(f.CallID, "CALL_CANCELLED", "call cancelled before dispatch")
	} else if a.management {
		r.result = h.invokeManagement(callCtx, f, bound)
	} else if a.manager != nil {
		f.Input = bound
		r.result = h.callManager(callCtx, a.manager, f)
	} else if !acceptWorkspace(a.workspace, f.Context) {
		r.result = workerError(f.CallID, "WORKSPACE_MISMATCH", "workspace binding no longer matches the loaded App")
	} else {
		request := protocol.Frame{Type: "invoke", CallID: f.CallID, Handler: action.Handler, Input: bound, Context: f.Context}
		if guard != nil {
			r.result = scopedCall(callCtx, guard, w, request, f.App, f.Action)
		} else {
			r.result = w.call(callCtx, request)
		}
		if r.result.Type == "result" {
			if err := protocol.ValidateResult(action.ResultFormat, r.result); err != nil {
				var pe *protocol.Error
				if !errors.As(err, &pe) {
					pe = protocol.Err("EXECUTION_ERROR", "invalid worker result")
				}
				r.result = protocol.Frame{Type: "error", CallID: f.CallID, Error: pe}
			}
		}
	}
	cancel()
	h.mu.Lock()
	r.finished = time.Now()
	close(r.done)
	h.mu.Unlock()
	return r.result
}

func (h *Host) Cancel(callID string) {
	h.mu.RLock()
	r := h.calls[callID]
	h.mu.RUnlock()
	if r != nil {
		r.cancel()
	}
}

func (h *Host) trimCallsLocked() {
	var completed []string
	now := time.Now()
	for id, r := range h.calls {
		if !r.finished.IsZero() {
			if now.Sub(r.finished) > 10*time.Minute {
				delete(h.calls, id)
			} else {
				completed = append(completed, id)
			}
		}
	}
	sort.Slice(completed, func(i, j int) bool { return h.calls[completed[i]].finished.Before(h.calls[completed[j]].finished) })
	for len(completed) >= 128 {
		delete(h.calls, completed[0])
		completed = completed[1:]
	}
}
