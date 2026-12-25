package oic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func ValidateManifest(config, path string) (map[string]any, error) {
	var local map[string]map[string]any
	if _, err := os.Stat(config); !errors.Is(err, os.ErrNotExist) {
		cfg, _, err := readConfig(config)
		if err != nil {
			return nil, err
		}
		local = cfg.AppConfig
	}
	spec, e := readInstalled(path, local)
	if e != nil {
		return nil, e
	}
	return map[string]any{"app": spec.definition.App.Code, "actions": len(spec.definition.Actions), "events": len(spec.definition.Events), "instance_ref": spec.definition.Exports, "runtime_count": len(spec.runtimes), "valid": true}, nil
}

// Reload only developer-loaded manifests. Keep the current worker and its
// saved registration intact if parsing or starting the replacement fails.
func (h *Host) reload(id string) (map[string]any, error) {
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	h.mu.RLock()
	record, ok := h.records[id]
	old := h.apps[id]
	h.mu.RUnlock()
	if !ok || old == nil || old.instanceID != "" || old.management || old.manager != nil {
		return nil, errors.New("reload requires a development instance")
	}
	spec, e := readApp(record.Path, h.config.AppConfig)
	if e != nil {
		return nil, e
	}
	if spec.definition.App.Code != id {
		return nil, errors.New("cannot change the application identity during reload")
	}
	next, e := h.startApp(h.ctx, spec, h.config.AppConfig[id])
	if e != nil {
		return nil, e
	}
	next.workspace = bindWorkspace(h.config, next)
	status, e := h.commitLoad(next, old)
	if e != nil {
		return nil, e
	}
	if e = stopApp(old); e != nil {
		return nil, fmt.Errorf("new worker ready but old worker cleanup failed: %w", e)
	}
	return map[string]any{"instance": status}, nil
}

func (h *Host) localTest(ctx context.Context, ref string, in map[string]any) (map[string]any, error) {
	var selected protocol.Frame
	for _, app := range h.Apps() {
		if app.App == "oic" {
			continue
		}
		for _, action := range app.Actions {
			if ref != app.App+"."+action.Name && ref != app.App+"/"+action.Name {
				continue
			}
			if selected.App != "" {
				return nil, errors.New("ambiguous reference, use instance/action")
			}
			selected = protocol.Frame{Type: "invoke", App: app.App, Action: action.Name, CallID: protocol.ID("local_"), Input: in, Context: protocol.Context{AccessIdentity: "local", InstanceRef: "local", ActionRevision: action.Revision}}
		}
	}
	if selected.App == "" {
		return nil, errors.New("instance Action is not loaded")
	}
	result := h.Invoke(ctx, selected)
	if result.Error != nil {
		return nil, result.Error
	}
	return map[string]any{"local": true, "instance": selected.App, "action": selected.Action, "result": result.Result}, nil
}

// Scope log reads to files created by this host. Never accept a path from
// a caller, follow symlinks or return the entire history in one response.
func (h *Host) logs(instance string) (map[string]any, error) {
	type file struct {
		path      string
		timestamp int64
	}
	var files []file
	add := func(path string) {
		s, e := os.Lstat(path)
		if e == nil && s.Mode().IsRegular() {
			files = append(files, file{path, s.ModTime().UnixNano()})
		}
	}
	if instance == "" {
		add(filepath.Join(h.StateDir(), "oic.log"))
	}
	dir := filepath.Join(h.StateDir(), "logs")
	entries, e := os.ReadDir(dir)
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		return nil, e
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "worker-") && strings.HasSuffix(name, ".log") {
			add(filepath.Join(dir, name))
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].timestamp > files[j].timestamp })
	logs := []map[string]any{}
	for _, item := range files {
		f, e := os.Open(item.path)
		if e != nil {
			continue
		}
		if instance != "" {
			header := make([]byte, 512)
			n, _ := f.Read(header)
			if !bytes.HasPrefix(header[:n], []byte("app="+instance+" runtime=")) {
				f.Close()
				continue
			}
		}
		end, e := f.Seek(0, io.SeekEnd)
		if e != nil {
			f.Close()
			continue
		}
		start := max(int64(0), end-16*1024)
		data, err := io.ReadAll(io.NewSectionReader(f, start, end-start))
		f.Close()
		if err == nil {
			logs = append(logs, map[string]any{"name": filepath.Base(item.path), "tail": string(data), "truncated": start > 0})
		}
		if len(logs) >= 8 {
			break
		}
	}
	return map[string]any{"logs": logs}, nil
}
func (h *Host) inspectInstance(id string) (map[string]any, error) {
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	if i, ok := h.device.Instances[id]; ok {
		v := h.instanceView(i)
		v["version"] = h.device.Packages[i.Package].Version
		for _, s := range h.Apps() {
			if s.App == id {
				v["actions"], v["events"] = s.Actions, s.Events
				break
			}
		}
		return v, nil
	}
	for _, s := range h.Apps() {
		if s.App == id {
			return map[string]any{"name": id, "instance": s}, nil
		}
	}
	return nil, errors.New("instance not found")
}
