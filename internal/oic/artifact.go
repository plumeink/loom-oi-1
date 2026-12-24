package oic

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/wyw-ai/loom-oi/internal/protocol"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

const maxArtifactBytes int64 = 1 << 30

func validDigest(s string) bool {
	_, e := hex.DecodeString(s)
	return len(s) == 64 && e == nil
}
func validEndpoint(raw string) error {
	u, e := url.Parse(raw)
	if e != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || (u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())) {
		return errors.New("use an HTTPS endpoint without credentials, query or fragment (HTTP only on loopback)")
	}
	return nil
}

func (h *Host) issuerClient() (*http.Client, error) {
	c, e := pairHTTPClient(h.config.OIS.CAFile)
	if e != nil {
		return nil, e
	}
	c.Timeout = 3 * time.Minute
	return c, nil
}

type RegistryOrigin struct {
	Name        string `json:"name"`
	Instance    string `json:"instance_id"`
	Endpoint    string `json:"endpoint"`
	InstanceRef string `json:"instance_ref"`
	Binding     string `json:"binding,omitempty"`
	Publisher   string `json:"publisher"`
	Kind        string `json:"kind"`
	Package     string `json:"package"`
	Version     string `json:"version"`
	Size        int64  `json:"size_bytes"`
	Deprecated  bool   `json:"deprecated,omitempty"`
}

func (h *Host) registryIdentity(ctx context.Context, endpoint string) (string, error) {
	return ConnectionConfig{URL: endpoint, CAFile: h.config.OIS.CAFile}.lookup(ctx)
}
func (p ConnectionConfig) verify(ctx context.Context) error {
	if p.InstanceID == "" {
		return nil
	}
	got, err := p.lookup(ctx)
	if err != nil {
		return err
	}
	if got != p.InstanceID {
		return errors.New("OIS deployment identity changed, reconnect after verification")
	}
	return nil
}
func (p ConnectionConfig) lookup(ctx context.Context) (string, error) {
	endpoint := p.baseURL()
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/.well-known/loom-oi", nil)
	if e != nil {
		return "", e
	}
	client, e := pairHTTPClient(p.CAFile)
	if e != nil {
		return "", e
	}
	defer client.CloseIdleConnections()
	res, e := client.Do(req)
	if e != nil {
		return "", e
	}
	defer res.Body.Close()
	var info struct {
		Product  string
		Instance string `json:"instance_id"`
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 65536)).Decode(&info) != nil || info.Product != "loom-oi" || info.Instance == "" {
		return "", errors.New("expected a valid OIS identity")
	}
	return info.Instance, nil
}
func (h *Host) registryName(key string) string {
	if key == "" {
		key = str(h.device.Settings, "default_registry")
	}
	if key == "" && len(h.device.Registries) == 1 {
		for name := range h.device.Registries {
			return name
		}
	}
	return key
}
func (h *Host) registryRefAllowed(key, ref string) bool {
	pin := h.config.Management.RegistryInstances[key]
	return ref != "" && (pin == "" || ref == pin)
}

type registryBinding struct {
	Channel     string                     `json:"channel,omitempty"`
	SourceHost  string                     `json:"source_host,omitempty"`
	InstanceRef string                     `json:"instance_ref"`
	Revision    string                     `json:"revision,omitempty"`
	Sources     map[string]protocol.Source `json:"sources"`
}

func (h *Host) registryHeaders(req *http.Request, key, ep, instance string) error {
	req.Header.Set("Loom-Expected-Instance", instance)
	if env := h.config.Management.RegistryCredentials[key]; env != "" {
		if h.config.Management.Registries[key] != ep || strings.TrimSpace(os.Getenv(env)) == "" {
			return errors.New("registry credentials unavailable")
		}
		req.Header.Set("Authorization", "Bearer "+os.Getenv(env))
	}
	return nil
}

// Pin the concrete Registry and read contract. Unpinned discovery must
// inspect every page and reject an ambiguous or incomplete catalog.
func (h *Host) discoverRegistry(ctx context.Context, key, ep, instance string) (registryBinding, error) {
	var binding registryBinding
	c, e := h.issuerClient()
	if e != nil {
		return binding, e
	}
	defer c.CloseIdleConnections()
	pin := h.config.Management.RegistryInstances[key]
	binding.Sources = map[string]protocol.Source{}
	cursor := ""
	for page := 0; page < 100; page++ {
		req, e := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(ep, "/")+"/api/v1/consumer/instances?limit=100", nil)
		if e != nil {
			return binding, e
		}
		if cursor != "" {
			q := req.URL.Query()
			q.Set("cursor", cursor)
			req.URL.RawQuery = q.Encode()
		}
		if err := h.registryHeaders(req, key, ep, instance); err != nil {
			return binding, err
		}
		res, e := c.Do(req)
		if e != nil {
			return binding, e
		}
		var reply struct {
			Instance  string `json:"instance_id"`
			Next      string `json:"next_cursor"`
			Instances []struct {
				ID       string `json:"id"`
				Package  string `json:"package"`
				Revision string `json:"revision"`
				Actions  []struct {
					Name   string
					Source protocol.Source
				}
			} `json:"instances"`
		}
		e = json.NewDecoder(io.LimitReader(res.Body, protocol.MaxFrameBytes)).Decode(&reply)
		res.Body.Close()
		if res.StatusCode != 200 || e != nil || reply.Instance != instance {
			return binding, errors.New("unexpected Registry catalog response")
		}
		for _, item := range reply.Instances {
			if !h.registryRefAllowed(key, item.ID) || (pin == "" && item.Package != "registry") {
				continue
			}
			if binding.InstanceRef != "" {
				return registryBinding{}, errors.New("multiple Registry instances are visible, specify registry_instances")
			}
			binding.InstanceRef = item.ID
			binding.Revision = item.Revision
			for _, m := range item.Actions {
				if (m.Name == "resolve_package" || m.Name == "search_packages") && m.Source.Channel != "" && m.Source.App != "" && m.Source.Action == m.Name {
					binding.Sources[m.Name] = m.Source
				}
			}
			search, resolve := binding.Sources["search_packages"], binding.Sources["resolve_package"]
			if len(binding.Sources) != 2 || search.Channel != resolve.Channel || search.App != resolve.App {
				return binding, errors.New("Registry read actions missing or unavailable")
			}
			if pin != "" {
				return binding, nil
			}
		}
		cursor = reply.Next
		if cursor == "" {
			if binding.InstanceRef != "" {
				return binding, nil
			}
			return binding, errors.New("Registry instance not visible under this grant")
		}
	}
	return registryBinding{}, errors.New("incomplete Registry catalog")
}

func (h *Host) registryCall(ctx context.Context, reg registrySource, action string, input map[string]any) (map[string]any, error) {
	if reg.peer != nil {
		return reg.callDevice(ctx, action, input)
	}
	key, ep := reg.name, reg.endpoint
	if ep == "" {
		return nil, errors.New("specify one configured registry or use a local package or trusted URL")
	}
	if e := validEndpoint(ep); e != nil {
		return nil, e
	}
	instance, err := h.registryIdentity(ctx, ep)
	if err != nil {
		return nil, err
	}
	if instance != reg.instance {
		return nil, errors.New("Registry OIS identity changed")
	}
	binding := reg.binding
	source, ok := binding.Sources[action]
	if !ok || !h.registryRefAllowed(key, binding.InstanceRef) {
		return nil, errors.New("verify the Registry catalog with registry add")
	}
	data, e := json.Marshal(map[string]any{"instance_ref": binding.InstanceRef, "action": action, "arguments": input, "expected_source": source, "expected_revision": binding.Revision})
	if e != nil {
		return nil, e
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(ep, "/")+"/api/v1/exec", bytes.NewReader(data))
	if e != nil {
		return nil, e
	}
	req.Header.Set("Content-Type", "application/json")
	if e = h.registryHeaders(req, key, ep, instance); e != nil {
		return nil, e
	}
	c, e := h.issuerClient()
	if e != nil {
		return nil, e
	}
	defer c.CloseIdleConnections()
	res, e := c.Do(req)
	if e != nil {
		return nil, e
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("Registry returned HTTP %d", res.StatusCode)
	}
	var out struct {
		Result map[string]any `json:"result"`
	}
	if e := json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&out); e != nil || out.Result == nil {
		return nil, errors.New("missing Registry result")
	}
	return out.Result, nil
}

func (h *Host) registryAction(ctx context.Context, actor, action string, in map[string]any) (any, error) {
	name, endpoint := str(in, "name"), str(in, "endpoint")
	switch action {
	case "list_registries":
		if deviceGrantFor(ctx) != nil {
			return h.operatorRegistries(ctx), nil
		}
		return h.listRegistries(ctx), nil
	case "add_registry":
		if !projectID.MatchString(name) {
			return nil, errors.New("invalid registry name")
		}
		if err := validEndpoint(endpoint); err != nil {
			return nil, err
		}
		if actor != "local" && h.config.Management.Registries[name] != endpoint {
			return nil, errors.New("registry is not approved by this host")
		}
		if prior := h.device.Registries[name]; prior != "" && prior != endpoint {
			return nil, errors.New("registry name already belongs to a different origin")
		}
		if ref := str(in, "credential_ref"); ref != "" && (ref != h.config.Management.RegistryCredentials[name] || endpoint != h.config.Management.Registries[name]) {
			return nil, errors.New("unknown host-approved registry credential")
		}
		instance, e := h.registryIdentity(ctx, endpoint)
		if e != nil {
			return nil, e
		}
		if previous := h.device.RegistryIDs[name]; previous != "" && previous != instance {
			return nil, errors.New("Registry OIS identity changed")
		}
		binding, e := h.discoverRegistry(ctx, name, endpoint, instance)
		if e != nil {
			return nil, e
		}
		if earlier, ok := h.device.RegistryBindings[name]; ok && hashValue(earlier) != hashValue(binding) {
			return nil, errors.New("registry source changed, verify before removing and re-adding it")
		}
		return map[string]any{"name": name, "instance_id": instance, "binding": binding}, h.change(func(d *deviceState) {
			d.Registries[name] = endpoint
			d.RegistryIDs[name] = instance
			d.RegistryBindings[name] = binding
		})
	case "remove_registry":
		if h.registrySources(ctx)[name].peer != nil {
			return nil, errors.New("automatic Registry belongs to its OIS connection")
		}
		return map[string]string{"removed": name}, h.change(func(d *deviceState) {
			delete(d.Registries, name)
			delete(d.RegistryIDs, name)
			delete(d.RegistryBindings, name)
			if str(d.Settings, "default_registry") == name {
				delete(d.Settings, "default_registry")
			}
		})
	case "search_packages":
		args := maps.Clone(in)
		delete(args, "registry")
		args["platform"], args["arch"] = runtime.GOOS, runtime.GOARCH
		result, err := h.registryCall(ctx, h.selectRegistry(ctx, str(in, "registry")), "search_packages", args)
		if grant := deviceGrantFor(ctx); grant != nil && err == nil {
			// Keep the full platform catalog browsable. The device, not a registry
			// field or a UI choice, decides which publisher was approved.
			items, _ := result["items"].([]any)
			for _, raw := range items {
				if item, ok := raw.(map[string]any); ok {
					item["publisher_allowed"] = str(item, "publisher") == grant.Publisher
				}
			}
		}
		return result, err
	default:
		return nil, errors.New("unsupported management operation")
	}
}

func (h *Host) trustedDigest(source string) string {
	if s := h.config.Management.TrustedPackages[source]; s != "" {
		return strings.ToLower(s)
	}
	return h.device.Trusted[source]
}

// Resolve a short name only via the selected Registry. Never infer download
// URLs from names or forward a Registry bearer token to the download server.
func (h *Host) resolveSource(ctx context.Context, actor string, in map[string]any, origin *RegistryOrigin) (string, string, error) {
	source, digest := str(in, "source"), strings.ToLower(str(in, "sha256"))
	if source == "" {
		return "", "", errors.New("missing source")
	}
	registry := !filepath.IsAbs(source) && !strings.Contains(source, "://")
	latest := str(in, "version") == "latest"
	if latest && !registry {
		return "", "", errors.New("latest requires a Registry package or Bundle")
	}
	if registry {
		reg, name, qualified := strings.Cut(source, "/")
		if !qualified {
			name, reg = reg, ""
		}
		selected := h.selectRegistry(ctx, reg)
		args := map[string]any{"platform": runtime.GOOS, "arch": runtime.GOARCH}
		if kind, rest, ok := strings.Cut(name, "/"); ok {
			if kind != "app" && kind != "bundle" {
				return "", "", errors.New("expected registry/[app|bundle]/[publisher/]name")
			}
			args["kind"] = kind
			name = rest
			if pub, rest, ok := strings.Cut(name, "/"); ok {
				args["publisher"] = pub
				name = rest
			}
		}
		if !projectID.MatchString(name) {
			return "", "", errors.New("use an absolute package path, Registry name, or trusted URL")
		}
		args["name"] = name
		if latest {
			release, err := h.latestRelease(ctx, selected, args)
			if err != nil {
				return "", "", err
			}
			args["kind"], args["publisher"], args["version"] = release["kind"], release["publisher"], release["version"]
			if digest != "" && !strings.EqualFold(digest, str(release, "sha256")) {
				return "", "", errors.New("latest release differs from requested SHA-256")
			}
			digest = strings.ToLower(str(release, "sha256"))
		} else if v := str(in, "version"); v != "" {
			args["version"] = v
		}
		found, e := h.registryCall(ctx, selected, "resolve_package", args)
		if e != nil {
			return "", "", e
		}
		if candidates, ok := found["candidates"]; ok {
			list, _ := json.Marshal(candidates)
			return "", "", fmt.Errorf("ambiguous result from Registry %q, specify type, publisher and version: %s", selected.name, list)
		}
		if args["version"] != nil && found["version"] != args["version"] || latest && found["deprecated"] != nil && found["deprecated"] != false {
			return "", "", errors.New("Registry release changed during resolution")
		}
		size, _ := found["size_bytes"].(float64)
		if size <= 0 || size > float64(maxArtifactBytes) || float64(int64(size)) != size || str(found, "name") != name || str(found, "platform") != runtime.GOOS || str(found, "arch") != runtime.GOARCH || str(found, "version") == "" || str(found, "publisher") == "" || str(args, "publisher") != "" && str(args, "publisher") != str(found, "publisher") || str(args, "kind") != "" && str(args, "kind") != str(found, "kind") {
			return "", "", errors.New("wrong or incomplete Registry release")
		}
		*origin = RegistryOrigin{Name: selected.name, Endpoint: selected.endpoint, Instance: selected.instance, InstanceRef: selected.binding.InstanceRef, Binding: hashValue(selected.binding), Publisher: str(found, "publisher"), Package: name, Kind: str(found, "kind"), Version: str(found, "version"), Size: int64(size), Deprecated: found["deprecated"] == true}
		source = str(found, "url")
		if validEndpoint(source) != nil || !validDigest(str(found, "sha256")) || (digest != "" && !strings.EqualFold(digest, str(found, "sha256"))) {
			return "", "", errors.New("Registry did not return a verifiable download")
		}
		digest = strings.ToLower(str(found, "sha256"))
	}
	trusted := h.trustedDigest(source)
	if deviceGrantFor(ctx) != nil {
		if !h.operatorArtifact(ctx, origin, source, digest) {
			return "", "", errors.New("expected a current release from the paired Registry")
		}
	} else if actor != "local" && trusted == "" {
		return "", "", errors.New("source not approved by this host (use local oic trust with the expected SHA-256)")
	}
	if trusted != "" {
		if digest != "" && digest != trusted {
			return "", "", errors.New("source digest differs from host approval")
		}
		digest = trusted
	}
	if digest != "" && !validDigest(digest) {
		return "", "", errors.New("invalid SHA-256")
	}
	if !filepath.IsAbs(source) {
		if e := validEndpoint(source); e != nil {
			return "", "", e
		}
		if digest == "" {
			return "", "", errors.New("download requires an approved SHA-256")
		}
	}
	return source, digest, nil
}

func (h *Host) download(ctx context.Context, source, expected, dest string, origin RegistryOrigin) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return err
	}
	c, err := h.downloadClient(req, expected, origin)
	if err != nil {
		return err
	}
	defer c.CloseIdleConnections()
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength > maxArtifactBytes {
		return fmt.Errorf("invalid download response (HTTP %d, length %d)", resp.StatusCode, resp.ContentLength)
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	digest := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, digest), io.LimitReader(resp.Body, maxArtifactBytes+1))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if n > maxArtifactBytes || origin.Size != 0 && n != origin.Size || (resp.ContentLength >= 0 && n != resp.ContentLength) || hex.EncodeToString(digest.Sum(nil)) != expected {
		return errors.New("download length or SHA-256 mismatch")
	}
	return nil
}

func fileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	n, e := io.Copy(h, io.LimitReader(f, maxArtifactBytes+1))
	if e != nil || n > maxArtifactBytes {
		return "", errors.New("invalid or oversized package file")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Reject links and special files even when the archive was signed. Names
// remain rooted on both Windows and Unix; duplicate file paths cannot replace
// already extracted bytes. Bound both entry count and total expanded size.
func extractArchive(ctx context.Context, src, dest string) error {
	z, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer z.Close()
	if len(z.File) > 64000 {
		return errors.New("too many archive entries")
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()
	remaining := 2 * maxArtifactBytes
	for _, f := range z.File {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name := strings.TrimSuffix(f.Name, "/")
		if !fs.ValidPath(name) || strings.ContainsAny(name, "\\:") || !filepath.IsLocal(name) || (!f.Mode().IsRegular() && !f.Mode().IsDir()) {
			return errors.New("unsafe ZIP entry")
		}
		if f.Mode().IsDir() {
			if e := root.MkdirAll(name, 0700); e != nil {
				return e
			}
			continue
		}
		if f.UncompressedSize64 > uint64(remaining) {
			return errors.New("archive expands beyond limit")
		}
		if err := root.MkdirAll(filepath.Dir(name), 0700); err != nil {
			return err
		}
		stream, err := f.Open()
		if err != nil {
			return err
		}
		out, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600|f.Mode().Perm()&0100)
		if err != nil {
			stream.Close()
			return err
		}
		n, err := io.Copy(out, io.LimitReader(stream, remaining+1))
		stream.Close()
		if e := out.Close(); err == nil {
			err = e
		}
		if err != nil {
			return err
		}
		remaining -= n
		if remaining < 0 {
			return errors.New("archive expands beyond limit")
		}
	}
	return nil
}

func packageTree(ctx context.Context, dir, dest string) (string, error) {
	h := sha256.New()
	var total int64
	files := 0
	base, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer base.Close()
	err = fs.WalkDir(base.FS(), ".", func(name string, entry fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if name == "." {
			return nil
		}
		files++
		if files > 64000 {
			return errors.New("too many package files")
		}
		if !entry.IsDir() && !entry.Type().IsRegular() {
			return errors.New("package contains a link or special file")
		}
		if entry.IsDir() {
			if dest != "" {
				return os.MkdirAll(filepath.Join(dest, name), 0700)
			}
			return nil
		}
		info, e := entry.Info()
		if e != nil {
			return e
		}
		total += info.Size()
		if total > 2*maxArtifactBytes {
			return errors.New("package exceeds size limit")
		}
		f, e := base.Open(name)
		if e != nil {
			return e
		}
		defer f.Close()
		digest := sha256.New()
		var out io.Writer = digest
		var copyFile *os.File
		if dest != "" {
			copyFile, e = os.OpenFile(filepath.Join(dest, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600|info.Mode().Perm()&0100)
			if e != nil {
				return e
			}
			out = io.MultiWriter(copyFile, digest)
		}
		n, e := io.Copy(out, io.LimitReader(f, info.Size()+1))
		if copyFile != nil {
			if x := copyFile.Close(); e == nil {
				e = x
			}
		}
		if e != nil {
			return e
		}
		if n != info.Size() {
			return errors.New("package file changed while copying")
		}
		fmt.Fprintf(h, "%q %o %x\n", name, info.Mode().Perm()&0100, digest.Sum(nil))
		return nil
	})
	return hex.EncodeToString(h.Sum(nil)), err
}

func manifestIn(dir string) (string, error) {
	for range 2 {
		entries, e := os.ReadDir(dir)
		if e != nil {
			return "", e
		}
		found := []string{}
		for _, item := range entries {
			if !item.IsDir() && slices.Contains([]string{"app.yaml", "bundle.yaml"}, item.Name()) {
				found = append(found, item.Name())
			}
		}
		if len(found) == 1 {
			return filepath.Join(dir, found[0]), nil
		}
		if len(entries) != 1 || !entries[0].IsDir() {
			break
		}
		dir = filepath.Join(dir, entries[0].Name())
	}
	return "", errors.New("expected one app.yaml or bundle.yaml at the package root")
}
