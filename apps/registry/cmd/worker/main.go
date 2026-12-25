// Registry is an optional OIApp. Its read-only Service is separate from
// publication and never forwards an issuer credential to an artifact origin.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

type config struct {
	StateDir   string            `json:"state_dir"`
	Source     string            `json:"source"`
	Origins    []string          `json:"artifact_origins"`
	Publishers map[string]string `json:"publishers"`
}
type ref struct {
	Store  string `json:"store"`
	FileID string `json:"file_id"`
	Size   int64  `json:"size_bytes"`
	SHA256 string `json:"sha256"`
}
type artifact struct {
	URL string `json:"url"`
	Ref ref    `json:"file_ref"`
}
type release struct {
	Kind       string         `json:"kind"`
	Publisher  string         `json:"publisher"`
	Name       string         `json:"name"`
	Version    string         `json:"version"`
	Platform   string         `json:"platform"`
	Arch       string         `json:"arch"`
	Manifest   map[string]any `json:"manifest"`
	Artifact   artifact       `json:"artifact_ref"`
	Deprecated bool           `json:"deprecated,omitempty"`
}

func (r release) key() string {
	return strings.Join([]string{r.Kind, r.Name, r.Publisher, r.Version, r.Platform, r.Arch}, "/")
}

type catalog struct {
	cfg      config
	path     string
	releases []release
}

var tag = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.+-]{0,126}$")
var digest = regexp.MustCompile("^[0-9a-f]{64}$")
var handlers = []string{"search_packages", "search_bundles", "list_versions", "get_package", "get_bundle", "resolve_package", "publish_package", "publish_bundle", "deprecate_package"}

func str(m map[string]any, k string) string { s, _ := m[k].(string); return s }
func decode(raw any, target any) error {
	data, e := json.Marshal(raw)
	if e != nil {
		return e
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	return d.Decode(target)
}
func open(cfg config) (*catalog, error) {
	if !tag.MatchString(cfg.Source) || !filepath.IsAbs(cfg.StateDir) {
		return nil, errors.New("provide source and an absolute private state_dir")
	}
	if err := os.MkdirAll(cfg.StateDir, 0700); err != nil {
		return nil, err
	}
	c := &catalog{cfg: cfg, path: filepath.Join(cfg.StateDir, "releases.json")}
	b, err := os.ReadFile(c.path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil || json.Unmarshal(b, &c.releases) != nil {
		return nil, errors.New("unreadable Registry index")
	}
	return c, nil
}
func (c *catalog) save(next []release) error {
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(c.cfg.StateDir, ".index-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), c.path); err != nil {
		return err
	}
	c.releases = next
	return nil
}
func (c *catalog) verify(ctx context.Context, a artifact) error {
	u, err := url.Parse(a.URL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())) || !slices.Contains(c.cfg.Origins, u.Scheme+"://"+u.Host) {
		return errors.New("artifact requires an approved downloadable HTTPS origin")
	}
	r := a.Ref
	if !tag.MatchString(r.Store) || r.FileID == "" || len(r.FileID) > 256 || r.Size < 1 || r.Size > 1<<30 || !digest.MatchString(r.SHA256) {
		return errors.New("invalid file_ref")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", a.URL, nil)
	if err != nil {
		return err
	}
	client := http.Client{Timeout: 40 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("no redirects") }}
	res, err := client.Do(req)
	if err != nil {
		return errors.New("artifact download failed")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return errors.New("artifact not readable")
	}
	sum := sha256.New()
	n, err := io.Copy(sum, io.LimitReader(res.Body, r.Size+1))
	if err != nil || n != r.Size || hex.EncodeToString(sum.Sum(nil)) != r.SHA256 {
		return errors.New("artifact does not match File Store receipt")
	}
	return nil
}

func (c *catalog) describe(r release, full bool) map[string]any {
	out := map[string]any{"source": c.cfg.Source, "name": r.Name, "version": r.Version, "kind": r.Kind, "publisher": r.Publisher, "platform": r.Platform, "arch": r.Arch, "deprecated": r.Deprecated, "sha256": r.Artifact.Ref.SHA256, "size_bytes": r.Artifact.Ref.Size}
	if full {
		out["manifest"] = r.Manifest
		out["file_ref"] = r.Artifact.Ref
		out["url"] = r.Artifact.URL
	}
	return out
}

func (c *catalog) publish(ctx context.Context, publisher, kind string, in map[string]any) (any, error) {
	manifest, _ := in["manifest"].(map[string]any)
	item := release{Kind: kind, Publisher: publisher, Name: str(manifest, "name"), Version: str(manifest, "version"), Platform: str(manifest, "platform"), Arch: str(manifest, "arch"), Manifest: manifest}
	if !tag.MatchString(item.Name) || !tag.MatchString(item.Version) || !tag.MatchString(item.Platform) || !tag.MatchString(item.Arch) || str(manifest, "publisher") != "" && str(manifest, "publisher") != publisher {
		return nil, protocol.Err("INVALID_ARGUMENT", "expected name, version, platform, arch and matching publisher")
	}
	if kind == "bundle" {
		children, _ := manifest["packages"].([]any)
		if len(children) == 0 {
			return nil, errors.New("missing pinned bundle packages")
		}
		names := map[string]bool{}
		for _, v := range children {
			entry, _ := v.(map[string]any)
			name := str(entry, "name")
			if names[name] || !slices.ContainsFunc(c.releases, func(r release) bool {
				return r.Kind == "app" && r.Name == name && r.Version == str(entry, "version") && r.Publisher == str(entry, "publisher") && r.Artifact.Ref.SHA256 == str(entry, "sha256") && r.Platform == item.Platform && r.Arch == item.Arch
			}) {
				return nil, errors.New("unresolved or duplicate bundle member")
			}
			names[name] = true
		}
	}
	target := in["artifact_ref"]
	if target == nil {
		target = manifest["artifact_ref"]
	}
	if err := decode(target, &item.Artifact); err != nil {
		return nil, errors.New("invalid artifact reference")
	}
	for _, existing := range c.releases {
		if existing.key() != item.key() {
			continue
		}
		item.Deprecated = existing.Deprecated
		a, _ := json.Marshal(item)
		b, _ := json.Marshal(existing)
		if !bytes.Equal(a, b) {
			return nil, protocol.Err("RELEASE_CONFLICT", "published versions are immutable")
		}
		return c.describe(existing, false), nil
	}
	if err := c.verify(ctx, item.Artifact); err != nil {
		return nil, err
	}
	next := append(slices.Clone(c.releases), item)
	sort.Slice(next, func(i, j int) bool { return next[i].key() < next[j].key() })
	if err := c.save(next); err != nil {
		return nil, err
	}
	return c.describe(item, false), nil
}
func (c *catalog) call(ctx context.Context, f protocol.Frame) (any, error) {
	in := f.Input
	action := f.Handler
	kind := str(in, "kind")
	if action == "publish_package" || action == "publish_bundle" || action == "deprecate_package" {
		publisher := c.cfg.Publishers[f.Context.AccessIdentity]
		if !tag.MatchString(publisher) || f.Context.InstanceRef == "" || strings.HasPrefix(f.Context.AccessIdentity, "anonymous:") {
			return nil, protocol.Err("FORBIDDEN", "no publication grant")
		}
		if action == "publish_package" {
			return c.publish(ctx, publisher, "app", in)
		}
		if action == "publish_bundle" {
			return c.publish(ctx, publisher, "bundle", in)
		}
		if kind == "" {
			kind = "app"
		}
		next := slices.Clone(c.releases)
		var n int
		for i, r := range next {
			if r.Kind == kind && r.Name == str(in, "name") && r.Version == str(in, "version") && r.Publisher == publisher {
				next[i].Deprecated = true
				n++
			}
		}
		if n == 0 {
			return nil, protocol.Err("NOT_FOUND", "no matching release")
		}
		return map[string]any{"deprecated": n}, c.save(next)
	}
	if action == "search_bundles" || action == "get_bundle" {
		kind = "bundle"
	}
	if action == "get_package" {
		kind = "app"
	}
	if !slices.Contains(handlers, action) {
		return nil, errors.New("unknown Registry action")
	}
	limit := 25
	if v, ok := in["limit"].(float64); ok {
		limit = int(v)
	}
	if limit < 1 || limit > 100 {
		return nil, errors.New("invalid page size")
	}
	keyword := strings.ToLower(str(in, "keyword"))
	after := str(in, "cursor")
	rows := []map[string]any{}
	var first release
	next := ""
	list := action == "list_versions" || action == "search_packages" || action == "search_bundles"
	for _, r := range c.releases {
		if kind != "" && r.Kind != kind || r.key() <= after && list || !strings.Contains(strings.ToLower(r.Name), keyword) {
			continue
		}
		match := true
		for k, v := range map[string]string{"platform": r.Platform, "arch": r.Arch, "name": r.Name, "version": r.Version, "publisher": r.Publisher} {
			if want := str(in, k); want != "" && want != v {
				match = false
			}
		}
		caps, _ := r.Manifest["capabilities"].([]any)
		if cap := str(in, "capability"); cap != "" && !slices.ContainsFunc(caps, func(c any) bool { return c == cap }) {
			match = false
		}
		if !match {
			continue
		}
		if len(rows) >= limit && list {
			break
		}
		if len(rows) >= 100 {
			break
		}
		first = r
		rows = append(rows, c.describe(r, false))
		next = r.key()
	}
	if list {
		out := map[string]any{"items": rows, "source": c.cfg.Source}
		if len(rows) == limit {
			out["next_cursor"] = next
		}
		return out, nil
	}
	if len(rows) == 0 {
		return nil, protocol.Err("NOT_FOUND", "no such release")
	}
	if len(rows) != 1 {
		return map[string]any{"source": c.cfg.Source, "candidates": rows}, nil
	}
	return c.describe(first, true), nil
}

func run() error {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(nil, protocol.MaxFrameBytes)
	var f protocol.Frame
	if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &f) != nil || f.Type != "start" || f.Protocol != protocol.Version {
		return errors.New("missing start")
	}
	var cfg config
	if err := decode(f.Config, &cfg); err != nil {
		return err
	}
	c, err := open(cfg)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	if err := enc.Encode(protocol.Frame{Type: "ready", Protocol: 1, Handlers: handlers}); err != nil {
		return err
	}
	for scanner.Scan() {
		var req protocol.Frame
		if json.Unmarshal(scanner.Bytes(), &req) != nil || req.CallID == "" {
			return errors.New("invalid request")
		}
		if req.Type != "invoke" {
			continue
		}
		value, err := c.call(context.Background(), req)
		reply := protocol.ResultFrame(req.CallID, value)
		if err != nil {
			var failure *protocol.Error
			if !errors.As(err, &failure) {
				failure = protocol.Err("REGISTRY_ERROR", err.Error())
			}
			reply = protocol.Frame{Type: "error", CallID: req.CallID, Error: failure}
		}
		if err := enc.Encode(reply); err != nil {
			return err
		}
	}
	return scanner.Err()
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
