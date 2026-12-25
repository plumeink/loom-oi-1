package ois

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type davEntry struct {
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Directory bool   `json:"directory"`
}
type davResult struct {
	Content string     `json:"content_base64"`
	Version string     `json:"version"`
	Size    int64      `json:"size"`
	Offset  int64      `json:"offset"`
	Entries []davEntry `json:"entries"`
}

// The read-only gateway has no local filesystem or independent grants.
// A mapping is only a locator. Every fetch goes through normal authorization,
// including the pinned instance revision and a live subject on the owner.
func (s *Server) webDAV(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if !s.securePairing(r) {
		w.WriteHeader(403)
		return
	}
	switch r.Method {
	case "OPTIONS", "GET", "HEAD", "PROPFIND":
	default:
		w.WriteHeader(405)
		return
	}
	if r.Method == "PROPFIND" && r.Header.Get("Depth") != "0" && r.Header.Get("Depth") != "1" {
		w.WriteHeader(403)
		return
	}
	instance, mapping := r.PathValue("instance_ref"), r.PathValue("mapping")
	name := strings.TrimSuffix(r.PathValue("path"), "/")
	if name == "" {
		name = "."
	}
	bearer := token(r)
	var src Source
	s.mu.RLock()
	revision := s.state.Published[instance].Revision
	if s.subjectKindLocked(instance) != "" && revision != "" {
		for _, m := range s.state.Bindings[instance].Actions {
			if m.Name == "webdav_read" {
				src = m.Source
				break
			}
		}
	}
	s.mu.RUnlock()
	if src.App == "" || bearer == "" || len(mapping) != 64 {
		w.WriteHeader(403)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(s.cfg.Server.RequestTimeoutMS)*time.Millisecond)
	defer cancel()
	fetch := func(op string, offset int64) (davResult, int) {
		args := map[string]any{"operation": op, "path": name, "mapping": mapping, "offset": offset}
		_, out := s.invoke(ctx, instance, "webdav_read", args, bearer, r.TLS != nil, "", &src, "", revision)
		var result davResult
		if out.err != nil {
			if out.err.Code == "NOT_FOUND" {
				return result, 404
			}
			if out.err.Code == "CHANNEL_UNAVAILABLE" || out.err.Code == "APP_UNAVAILABLE" {
				return result, 503
			}
			return result, 403
		}
		if json.Unmarshal(out.result, &result) != nil {
			return result, 502
		}
		return result, 200
	}
	if r.Method == "GET" || r.Method == "HEAD" {
		var version string
		var size int64
		for offset := int64(0); ; {
			result, code := fetch("GET", offset)
			if code != 200 {
				if offset == 0 {
					w.WriteHeader(code)
				}
				return
			}
			b, err := base64.StdEncoding.DecodeString(result.Content)
			if err != nil || result.Offset != offset || result.Version == "" || result.Size < offset+int64(len(b)) || len(b) == 0 && offset < result.Size {
				if offset == 0 {
					w.WriteHeader(502)
				}
				return
			}
			if offset == 0 {
				size, version = result.Size, result.Version
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
				w.Header().Set("ETag", strconv.Quote(version))
				if r.Method == "HEAD" {
					return
				}
			} else if result.Size != size || result.Version != version {
				return
			}
			if _, err := w.Write(b); err != nil {
				return
			}
			offset += int64(len(b))
			if offset == size {
				return
			}
		}
	}
	op := "stat"
	if r.Method == "PROPFIND" && r.Header.Get("Depth") == "1" {
		op = "list"
	}
	result, code := fetch(op, 0)
	if code != 200 {
		w.WriteHeader(code)
		return
	}
	if len(result.Entries) == 0 {
		w.WriteHeader(502)
		return
	}
	w.Header().Set("DAV", "1")
	w.Header().Set("Allow", "GET, HEAD, OPTIONS, PROPFIND")
	if r.Method == "OPTIONS" {
		w.WriteHeader(204)
		return
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(207)
	fmt.Fprint(w, xml.Header+"<D:multistatus xmlns:D=\"DAV:\">")
	for _, entry := range result.Entries {
		href := strings.TrimSuffix(r.URL.EscapedPath(), "/")
		if entry.Name != "" {
			href += "/" + url.PathEscape(entry.Name)
		}
		resource := "<D:resourcetype/>"
		if entry.Directory {
			resource = "<D:resourcetype><D:collection/></D:resourcetype>"
			href += "/"
		}
		fmt.Fprint(w, "<D:response><D:href>")
		xml.EscapeText(w, []byte(href))
		fmt.Fprintf(w, "</D:href><D:propstat><D:prop>%s<D:getcontentlength>%d</D:getcontentlength></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>", resource, entry.Size)
	}
	fmt.Fprint(w, "</D:multistatus>")
}
