package workspace

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Directory records live in the manager's private state, outside every child
// root. The manager's single event loop serializes acquisition and lifecycle
// transitions. Actual storage operations run in concurrent child workers.
type directories struct {
	path   string
	leases map[string]string
}

func newDirectories(state string) *directories {
	return &directories{path: filepath.Join(state, "bindings"), leases: map[string]string{}}
}

type archive struct {
	ID          string `json:"archive_id"`
	Seal        string `json:"seal"`
	Fingerprint string `json:"fingerprint"`
	Revision    string `json:"revision"`
}
type receiptEntry struct {
	Hash   string         `json:"hash"`
	Result map[string]any `json:"result"`
}
type binding struct {
	// Key is a digest over the complete issuer, namespace, kind, subject
	// and project tuple. Raw subject IDs never appear in file names.
	Key      string                  `json:"key"`
	ID       string                  `json:"binding_id"`
	Revision string                  `json:"revision"`
	Seal     string                  `json:"seal"`
	State    string                  `json:"state"`
	Latest   string                  `json:"latest,omitempty"`
	Archives map[string]archive      `json:"archives"`
	Receipts map[string]receiptEntry `json:"receipts"`
	Issued   map[string]string       `json:"issued,omitempty"`
	Preview  *preview                `json:"preview,omitempty"`
	Resume   map[string]string       `json:"resume,omitempty"`
}
type preview struct {
	Ref, Principal, Binding, Revision, Fingerprint, Publication string
	Expires                                                     int64
}
type invocation struct {
	*directories
	*binding
	d         Definition
	f         protocol.Frame
	file      string
	principal string
	profile   WebDAVProfile
}

func (a *App) Directory(id, revision string, f protocol.Frame) (any, error) {
	if f.Handler == "release_scope" {
		lease, _ := f.Input["lease"].(string)
		delete(a.directories.leases, lease)
		return map[string]bool{"released": true}, nil
	}
	d, ok := a.state.Projects[id]
	if !ok || d.Desired != "running" || revision == "" || f.Context.BindingRevision != revision || !strings.HasPrefix(f.Context.AccessIdentity, "managed:") {
		return nil, protocol.Err("BINDING_CHANGED", "project is no longer available; refresh its tools")
	}
	if !d.Private() {
		if f.Handler == "directory_info" {
			return map[string]any{"workspace": d.Name, "state": "active", "scope": "shared", "relative_root": ".", "webdav": map[string]string{"state": "disabled"}}, nil
		}
		return nil, protocol.Err("SHARED_DIRECTORY", "shared directories cannot be archived")
	}
	action := f.Handler
	switch action {
	case "directory_info", "start_directory":
		if len(f.Input) != 0 {
			return nil, invalid("directory action accepts no arguments")
		}
	case "archive_directory":
		for k := range f.Input {
			if k != "preview_ref" && k != "confirm" {
				return nil, invalid("unexpected archive argument")
			}
		}
	}
	if action == "acquire_scope" {
		app, _ := f.Input["app"].(string)
		action, _ = f.Input["action"].(string)
		if app == "" || !slices.Contains(slices.Collect(maps.Values(d.InstanceIDs)), app) {
			return nil, changed()
		}
	}
	s := f.Context.Subject
	if s == nil || s.Kind != d.Policy.SubjectKind || s.ID == "" || s.Issuer == "" || s.Namespace == "" || s.Principal == "" || s.InstanceRef == "" || s.Host == "" ||
		!slices.Contains(s.Actions, action) || s.Expires <= time.Now().UnixMilli() {
		return nil, protocol.Err("SUBJECT_REQUIRED", "return through the approved session before accessing this directory")
	}
	if !d.verified() {
		return nil, changed()
	}
	key := digest([]string{s.Host, id, s.Issuer, s.Namespace, s.Kind, s.ID})
	q := invocation{directories: a.directories, d: d, f: f, principal: s.Principal,
		file:    filepath.Join(a.directories.path, key+".json"),
		binding: &binding{Key: key, State: "unallocated", Archives: map[string]archive{}, Receipts: map[string]receiptEntry{}}}
	if d.WebDAV != nil {
		q.profile = a.config.Profiles[d.WebDAV.Profile]
	}
	data, err := os.ReadFile(q.file)
	if err == nil {
		var b binding
		if json.Unmarshal(data, &b) != nil || b.Key != key || b.Archives == nil || b.Receipts == nil ||
			!opaque(b.ID, "dir_") || b.Revision == "" || b.Seal == "" || (b.State != "archiving" && b.State != "archived" && b.State != "active") {
			return nil, changed()
		}
		q.binding = &b
		if b.State == "archiving" {
			if err = q.finishArchive(); err != nil {
				return nil, err
			}
		}
		if b.State == "active" && directoryID(filepath.Join(d.Root, b.ID)) != b.Seal {
			return nil, changed()
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, changed()
	}

	switch f.Handler {
	case "acquire_scope":
		return q.acquire(action)
	case "directory_info":
		return q.info()
	case "archive_directory":
		return q.archiveDirectory()
	case "start_directory":
		return q.start()
	case "read_archive":
		return q.readArchive()
	case "webdav_read":
		return q.webDAVRead()
	}
	return nil, invalid("unknown directory action")
}

func opaque(id, prefix string) bool {
	if len(id) != len(prefix)+32 || !strings.HasPrefix(id, prefix) {
		return false
	}
	_, err := hex.DecodeString(id[len(prefix):])
	return err == nil
}
func (q *invocation) persist() error {
	if os.MkdirAll(q.path, 0700) != nil || saveJSON(q.file, q.binding) != nil {
		return protocol.Err("DIRECTORY_UNCERTAIN", "directory record not confirmed; check directory_info before retrying")
	}
	return nil
}
func (q *invocation) allocate() error {
	id := protocol.ID("dir_")
	path := filepath.Join(q.d.Root, id)
	if os.Mkdir(path, 0700) != nil {
		return changed()
	}
	seal := directoryID(path)
	if seal == "" {
		return changed()
	}
	q.ID, q.Seal, q.State, q.Revision = id, seal, "active", protocol.ID("rev_")
	q.Preview = nil
	q.Resume = nil
	return nil
}
func (q *invocation) acquire(action string) (any, error) {
	dirty := false
	switch q.State {
	case "archived":
		return nil, protocol.Err("DIRECTORY_ARCHIVED", "original files were archived; check directory_info and explicitly start an empty directory to continue")
	case "unallocated":
		if err := q.allocate(); err != nil {
			return nil, err
		}
		dirty = true
	}
	if request := q.f.Context.IdempotencyKey; request != "" {
		key := digest([]string{q.principal, action, request})
		if q.Issued == nil {
			q.Issued = map[string]string{}
		}
		if original := q.Issued[key]; original != "" {
			if original != q.ID {
				return nil, protocol.Err("DIRECTORY_CHANGED", "previous request belongs to an earlier directory")
			}
			if action == "write_file" || action == "edit_file" {
				return nil, protocol.Err("CALL_RESULT_UNKNOWN", "check the original file operation before issuing another write")
			}
		} else {
			q.Issued[key] = q.ID
			dirty = true
		}
	}
	if action == "write_file" || action == "edit_file" {
		// Invalidate prior previews before handing out a write handle, even
		// if the operation later fails or its final result is lost.
		q.Revision = protocol.ID("rev_")
		q.Preview = nil
		dirty = true
	}
	if dirty {
		if err := q.persist(); err != nil {
			return nil, err
		}
	}
	q.leases[q.f.CallID] = q.Key
	return map[string]string{"directory": q.ID, "binding": digest([]string{q.Key, q.ID})}, nil
}
func (q *invocation) allowed(action string) bool {
	return slices.Contains(q.f.Context.Subject.Actions, action)
}
func (q *invocation) info() (any, error) {
	result := map[string]any{"workspace": q.d.Name, "scope": q.d.Policy.SubjectKind, "state": q.State, "webdav": q.webDAVInfo()}
	if q.Latest != "" && q.allowed("read_archive") {
		result["last_archive"] = q.Latest
	}
	switch q.State {
	case "unallocated":
		result["next"] = "直接使用相对路径调用文件工具即可。"
	case "active":
		result["next"] = "直接使用相对路径读写文件。"
		result["relative_root"] = "."
	case "archived":
		result["next"] = "原目录已归档，请联系获授权者继续工作。"
		if q.allowed("start_directory") {
			result["next"] = "如需继续工作，请明确选择开启新空目录。"
			if q.Resume[q.principal] != q.Revision {
				if q.Resume == nil {
					q.Resume = map[string]string{}
				}
				q.Resume[q.principal] = q.Revision
				if err := q.persist(); err != nil {
					return nil, err
				}
			}
		}
	}
	return result, nil
}
func (q *invocation) replay() (string, any, error) {
	key := q.f.Context.IdempotencyKey
	if key == "" {
		return "", nil, invalid("a trusted idempotency key is required")
	}
	key = digest([]string{q.principal, q.f.Handler, key})
	r, ok := q.Receipts[key]
	if !ok {
		return key, nil, nil
	}
	if r.Hash != digest(q.f.Input) {
		return "", nil, protocol.Err("IDEMPOTENCY_CONFLICT", "request key was bound to different arguments")
	}
	return "", r.Result, nil
}
func (q *invocation) start() (any, error) {
	key, prior, err := q.replay()
	if err != nil || prior != nil {
		return prior, err
	}
	if q.State != "archived" || q.Resume[q.principal] != q.Revision {
		return nil, protocol.Err("DIRECTORY_CHANGED", "check directory_info for the most recent archive before opening a new directory")
	}
	if err = q.allocate(); err != nil {
		return nil, err
	}
	result := map[string]any{"state": "active", "operation_id": protocol.ID("open_"), "relative_root": "."}
	q.Receipts[key] = receiptEntry{digest(q.f.Input), result}
	return result, q.persist()
}
func (q *invocation) busy() int {
	n := 0
	for _, key := range q.leases {
		if key == q.Key {
			n++
		}
	}
	return n
}

// Keep confirmation bounded and reject links and special files. Filesystem
// workers cannot modify anything during a quiescent preview or rename.
func snapshot(path string) (string, error) {
	r, err := os.OpenRoot(path)
	if err != nil {
		return "", changed()
	}
	defer r.Close()
	h := sha256.New()
	budget := int64(256 << 20)
	entries := 0
	err = fs.WalkDir(r.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		entries++
		if err != nil || entries > 50000 {
			return changed()
		}
		info, e := entry.Info()
		if e != nil || !info.IsDir() && !info.Mode().IsRegular() {
			return changed()
		}
		io.WriteString(h, digest([]any{name, info.Mode(), info.Size()}))
		if info.IsDir() {
			return nil
		}
		if info.Size() > budget {
			return protocol.Err("ARCHIVE_LIMIT", "archive exceeds the online verification budget; contact the Host operator")
		}
		f, e := r.Open(name)
		if e != nil {
			return changed()
		}
		defer f.Close()
		n, e := io.Copy(h, io.LimitReader(f, budget+1))
		if e != nil || n != info.Size() {
			return changed()
		}
		budget -= n
		return nil
	})
	return hex.EncodeToString(h.Sum(nil)), err
}

func (q *invocation) archiveDirectory() (any, error) {
	ref, _ := q.f.Input["preview_ref"].(string)
	confirm, _ := q.f.Input["confirm"].(bool)
	if !confirm {
		if ref != "" || q.State != "active" {
			return nil, invalid("preview requires an active directory")
		}
		pending := q.busy()
		out := map[string]any{"scope": q.d.Policy.SubjectKind, "in_flight": pending, "retention": "kept privately on Host", "affects_other_sessions": q.d.Policy.SubjectKind != "session"}
		if pending > 0 {
			out["next"] = "wait for open operations before previewing again"
			return out, nil
		}
		fingerprint, err := snapshot(filepath.Join(q.d.Root, q.ID))
		if err != nil {
			return nil, err
		}
		p := &preview{protocol.ID("preview_"), q.principal, q.ID, q.Revision, fingerprint, q.f.Context.BindingRevision, time.Now().Add(5 * time.Minute).UnixMilli()}
		q.Preview = p
		out["preview_ref"] = p.Ref
		return out, q.persist()
	}
	key, prior, err := q.replay()
	if err != nil || prior != nil {
		return prior, err
	}
	p := q.Preview
	stale := protocol.Err("PREVIEW_EXPIRED", "directory or caller changed; obtain a fresh preview")
	if q.State != "active" || p == nil || p.Ref != ref || p.Principal != q.principal || p.Binding != q.ID || p.Revision != q.Revision ||
		p.Publication != q.f.Context.BindingRevision || time.Now().UnixMilli() >= p.Expires {
		return nil, stale
	}
	if q.busy() != 0 {
		return nil, protocol.Err("DIRECTORY_BUSY", "wait for outstanding operations")
	}
	fingerprint, err := snapshot(filepath.Join(q.d.Root, q.ID))
	if err != nil || fingerprint != p.Fingerprint {
		return nil, stale
	}
	q.Latest = protocol.ID("arc_")
	q.Revision = protocol.ID("rev_")
	q.State = "archiving"
	q.Archives[q.Latest] = archive{q.Latest, q.Seal, fingerprint, q.Revision}
	q.Resume = map[string]string{q.principal: q.Revision}
	result := map[string]any{"state": "archived", "operation_id": q.Latest}
	q.Receipts[key] = receiptEntry{digest(q.f.Input), result}
	if err = q.persist(); err != nil {
		return nil, err
	}
	return result, q.finishArchive()
}
func (q *invocation) finishArchive() error {
	ar, ok := q.Archives[q.Latest]
	if !ok || ar.ID != q.Latest || !opaque(ar.ID, "arc_") || ar.Seal != q.Seal || ar.Revision != q.Revision {
		return changed()
	}
	source, target := filepath.Join(q.d.Root, q.ID), filepath.Join(q.d.Root, ar.ID)
	_, e := os.Lstat(source)
	if e == nil {
		if directoryID(source) != q.Seal {
			return changed()
		}
		if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
			return changed()
		}
		if os.Rename(source, target) != nil {
			return protocol.Err("ARCHIVE_PENDING", "close any open handles, then check directory_info")
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return changed()
	}
	if directoryID(target) != q.Seal {
		return changed()
	}
	if fp, err := snapshot(target); err != nil || fp != ar.Fingerprint {
		return changed()
	}
	q.State = "archived"
	q.Preview = nil
	return q.persist()
}
func (q *invocation) readArchive() (any, error) {
	id, _ := q.f.Input["archive_id"].(string)
	ar, ok := q.Archives[id]
	if !ok || !opaque(id, "arc_") || ar.ID != id {
		return nil, protocol.Err("NOT_FOUND", "unknown archive for this subject")
	}
	path := filepath.Join(q.d.Root, id)
	if directoryID(path) != ar.Seal {
		return nil, changed()
	}
	if fp, e := snapshot(path); e != nil || fp != ar.Fingerprint {
		return nil, changed()
	}
	name, _ := q.f.Input["path"].(string)
	return readChunk(path, name, q.f.Input)
}
