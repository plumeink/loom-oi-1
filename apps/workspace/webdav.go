package workspace

import (
	"encoding/base64"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

type WebDAV struct {
	Profile string `json:"profile" yaml:"profile"`
}
type WebDAVProfile struct {
	ReadOnly bool `json:"read_only" yaml:"read_only"`
}

func (p WebDAVProfile) valid() bool { return p.ReadOnly }

func (q *invocation) mapping() string {
	if q.d.WebDAV == nil || !q.profile.valid() || q.State != "active" || !q.allowed("webdav_read") ||
		!q.allowed("list_directory") || !q.allowed("read_file") {
		return ""
	}
	return digest([]string{q.ID, q.Key, q.d.WebDAV.Profile, q.principal, q.f.Context.AccessIdentity, q.f.Context.BindingRevision})
}
func (q *invocation) webDAVInfo() map[string]string {
	if q.d.WebDAV == nil {
		return map[string]string{"state": "disabled"}
	}
	mapping := q.mapping()
	if mapping == "" {
		return map[string]string{"state": "unavailable"}
	}
	return map[string]string{"state": "available", "mode": "read_only", "href": "/api/v1/dav/" + url.PathEscape(q.f.Context.Subject.InstanceRef) + "/" + mapping + "/"}
}

// The authenticated OIS gateway calls the same pinned publication for every
// request and every chunk. No credential or physical path leaves the Host.
func (q *invocation) webDAVRead() (any, error) {
	id := q.mapping()
	if id == "" || id != q.f.Input["mapping"] {
		return nil, protocol.Err("FORBIDDEN", "mapping unavailable or expired")
	}
	path := filepath.Join(q.d.Root, q.ID)
	name, _ := q.f.Input["path"].(string)
	op, _ := q.f.Input["operation"].(string)
	if op == "GET" {
		return readChunk(path, name, q.f.Input)
	}
	if op != "stat" && op != "list" {
		return nil, invalid("read-only mapping")
	}
	file, info, err := openRelative(path, name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	view := func(base string, st fs.FileInfo) map[string]any {
		return map[string]any{"name": base, "size": st.Size(), "directory": st.IsDir()}
	}
	rows := []map[string]any{view("", info)}
	if op == "list" && info.IsDir() {
		entries, e := file.Readdir(1001)
		if e != nil && e != io.EOF || len(entries) > 1000 {
			return nil, protocol.Err("RESULT_TOO_LARGE", "directory too large for WebDAV")
		}
		for _, entry := range entries {
			if entry.IsDir() || entry.Mode().IsRegular() {
				rows = append(rows, view(entry.Name(), entry))
			}
		}
	}
	return map[string]any{"entries": rows}, nil
}

func openRelative(root, name string) (*os.File, os.FileInfo, error) {
	missing := protocol.Err("NOT_FOUND", "file unavailable")
	if !fs.ValidPath(name) || !filepath.IsLocal(name) || strings.ContainsAny(name, "\\:\x00") {
		return nil, nil, missing
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, nil, changed()
	}
	defer r.Close()
	info, err := r.Lstat(name)
	if err != nil || !info.Mode().IsRegular() && !info.IsDir() {
		return nil, nil, missing
	}
	f, err := r.Open(name)
	if err != nil {
		return nil, nil, missing
	}
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		f.Close()
		return nil, nil, changed()
	}
	return f, actual, nil
}

func readChunk(root, name string, in map[string]any) (any, error) {
	f, info, err := openRelative(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	offset, _ := in["offset"].(int64)
	if v, ok := in["offset"].(float64); ok {
		offset = int64(v)
	}
	if !info.Mode().IsRegular() || offset < 0 || offset > info.Size() {
		return nil, invalid("expected a file and a valid offset")
	}
	data := make([]byte, min(192<<10, info.Size()-offset))
	if _, err = f.ReadAt(data, offset); err != nil {
		return nil, changed()
	}
	return map[string]any{"content_base64": base64.StdEncoding.EncodeToString(data), "size": info.Size(), "offset": offset,
		"version": digest([]any{fileID(f, info), info.Size(), info.ModTime().UnixNano()})}, nil
}
