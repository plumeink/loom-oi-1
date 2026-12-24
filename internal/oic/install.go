package oic

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
	"gopkg.in/yaml.v3"
)

type devicePackage struct {
	Owner     string                       `json:"owner"`
	Content   string                       `json:"content"`
	Registry  *RegistryOrigin              `json:"registry,omitempty"`
	Name      string                       `json:"name"`
	Version   string                       `json:"version"`
	Source    string                       `json:"source"`
	SHA256    string                       `json:"sha256"`
	Tree      string                       `json:"tree"`
	Manifest  string                       `json:"manifest"`
	Actions   []string                     `json:"actions"`
	Service   *protocol.ServiceDeclaration `json:"service,omitempty"`
	Contracts map[string]any               `json:"contracts,omitempty"`
}

func (p devicePackage) info() map[string]any {
	return map[string]any{"name": p.Name, "version": p.Version, "registry": p.Registry, "source": p.Source, "sha256": p.SHA256, "actions": p.Actions, "service": p.Service}
}

// Keep Windows worker paths short without truncating the content identity.
func (h *Host) artifactPath(digest string) string {
	b, _ := hex.DecodeString(digest)
	return filepath.Join(h.StateDir(), "pkgs", base64.RawURLEncoding.EncodeToString(b))
}
func (h *Host) packagePath(p devicePackage) string {
	return filepath.Join(h.artifactPath(p.Tree), p.Manifest)
}
func (h *Host) verifyPackage(ctx context.Context, p devicePackage) error {
	if !validDigest(p.Tree) || !filepath.IsLocal(p.Manifest) {
		return errors.New("invalid package record")
	}
	digest, err := packageTree(ctx, h.artifactPath(p.Tree), "")
	if err != nil {
		return err
	}
	if digest != p.Tree {
		return fmt.Errorf("package %s changed after verification", p.Name)
	}
	return nil
}

type installPlan struct {
	OperatorWorkspace bool             `json:"operator_workspace,omitempty"`
	Registry          *RegistryOrigin  `json:"registry,omitempty"`
	Host              string           `json:"host"`
	Actor             string           `json:"actor"`
	Source            string           `json:"source"`
	SHA256            string           `json:"sha256"`
	Tree              string           `json:"tree"`
	Bundle            string           `json:"bundle,omitempty"`
	Version           string           `json:"version,omitempty"`
	Inputs            map[string]any   `json:"inputs,omitempty"`
	Packages          []devicePackage  `json:"packages"`
	Instances         []deviceInstance `json:"instances"`
	Upgrade           bool             `json:"upgrade"`
}
type bundleManifest struct {
	Version int                                  `yaml:"version"`
	Bundle  struct{ Code, Name, Version string } `yaml:"bundle"`
	Inputs  map[string]struct {
		Type, Title string
		Required    bool
		Default     any
	} `yaml:"inputs"`
	Packages  []struct{ Path string } `yaml:"packages"`
	Instances []struct {
		ID         string `yaml:"id"`
		Package    string
		Autostart  bool
		Config     map[string]any
		Delegation map[string]any `yaml:"delegation,omitempty"`
	} `yaml:"instances"`
}

func (h *Host) stage(ctx context.Context, source, expected string, origin RegistryOrigin) (string, string, string, error) {
	cache := filepath.Join(h.StateDir(), "pkgs")
	if err := os.MkdirAll(cache, 0700); err != nil {
		return "", "", "", err
	}
	if info, err := os.Lstat(cache); err != nil || !info.IsDir() {
		return "", "", "", errors.New("expected a private package cache directory")
	}
	// resolveSource already rechecked the caller, release and Registry binding.
	// Local sources are mutable and must be read again, even on a pinned upgrade.
	if !filepath.IsAbs(source) {
		if tree := h.cachedArtifact(source, expected, origin); tree != "" {
			dir := h.artifactPath(tree)
			info, err := os.Lstat(dir)
			if !errors.Is(err, os.ErrNotExist) {
				if err != nil || !info.IsDir() {
					return "", "", "", errors.New("invalid cached package directory")
				}
				digest, err := packageTree(ctx, dir, "")
				if err != nil || digest != tree {
					return "", "", "", errors.New("cached artifact failed integrity check")
				}
				path, err := manifestIn(dir)
				if err != nil {
					return "", "", "", err
				}
				manifest, err := filepath.Rel(dir, path)
				return manifest, tree, expected, err
			}
		}
	}
	stage, err := os.MkdirTemp(cache, ".incoming-")
	if err != nil {
		return "", "", "", err
	}
	defer os.RemoveAll(stage)
	content := filepath.Join(stage, "content")
	if err = os.Mkdir(content, 0700); err != nil {
		return "", "", "", err
	}
	file := source
	digest := ""
	if !filepath.IsAbs(file) {
		file = filepath.Join(stage, "download.zip")
		if err = h.download(ctx, source, expected, file, origin); err != nil {
			return "", "", "", err
		}
	}
	info, err := os.Lstat(file)
	if err != nil {
		return "", "", "", err
	}
	if info.IsDir() {
		file, err = manifestIn(file)
		if err != nil {
			return "", "", "", err
		}
	} else if !info.Mode().IsRegular() {
		return "", "", "", errors.New("expected regular package file")
	}
	var manifest, tree string
	if strings.EqualFold(filepath.Ext(file), ".zip") {
		digest, err = fileDigest(file)
		if err == nil && expected != "" && digest != expected {
			err = errors.New("archive SHA-256 mismatch")
		}
		if err == nil {
			err = extractArchive(ctx, file, content)
		}
		if err == nil {
			manifest, err = manifestIn(content)
		}
		if err == nil {
			manifest, err = filepath.Rel(content, manifest)
		}
		if err == nil {
			tree, err = packageTree(ctx, content, "")
		}
	} else {
		parent, e := filepath.EvalSymlinks(filepath.Dir(file))
		if e != nil {
			return "", "", "", e
		}
		canonicalCache, e := filepath.EvalSymlinks(cache)
		if e != nil {
			return "", "", "", e
		}
		if rel, e := filepath.Rel(parent, canonicalCache); e == nil && filepath.IsLocal(rel) {
			return "", "", "", errors.New("use a dedicated package directory outside the OIC state tree")
		}
		manifest = filepath.Base(file)
		tree, err = packageTree(ctx, parent, content)
		digest = tree
	}
	if err != nil {
		return "", "", "", err
	}
	if expected != "" && expected != digest {
		return "", "", "", errors.New("package SHA-256 mismatch")
	}
	dst := h.artifactPath(tree)
	info, err = os.Lstat(dst)
	if errors.Is(err, os.ErrNotExist) {
		// On Windows the first scan of large freshly extracted DLLs can
		// briefly keep a handle open without FILE_SHARE_DELETE.
		for delay := 50 * time.Millisecond; ; delay *= 2 {
			err = os.Rename(content, dst)
			if err == nil || runtime.GOOS != "windows" || !errors.Is(err, os.ErrPermission) || delay > 4*time.Second {
				break
			}
			select {
			case <-ctx.Done():
				return "", "", "", ctx.Err()
			case <-time.After(delay):
			}
		}
	} else if err == nil {
		if !info.IsDir() {
			return "", "", "", errors.New("invalid cached package directory")
		}
		existing, e := packageTree(ctx, dst, "")
		if e != nil || existing != tree {
			return "", "", "", errors.New("existing artifact failed integrity check")
		}
	}
	return manifest, tree, digest, err
}

func (p *installPlan) addPackage(ctx context.Context, h *Host, manifest string) error {
	if !filepath.IsLocal(manifest) {
		return errors.New("package path escapes bundle")
	}
	record := devicePackage{Owner: p.Actor, Registry: p.Registry, Manifest: manifest, Tree: p.Tree, SHA256: p.SHA256, Source: p.Source}
	spec, err := readInstalled(h.packagePath(record), h.config.AppConfig)
	if err != nil {
		return err
	}
	d := spec.definition
	if !projectID.MatchString(d.App.Code) || strings.HasPrefix(d.App.Code, "wi_") {
		return errors.New("invalid package identity")
	}
	if d.App.Platform != "" && d.App.Platform != runtime.GOOS || d.App.Arch != "" && d.App.Arch != runtime.GOARCH {
		return errors.New("package does not support this platform")
	}
	record.Name = d.App.Code
	record.Content = record.Tree
	if filepath.Dir(manifest) != "." {
		record.Content, err = packageTree(ctx, spec.dir, "")
		if err != nil {
			return err
		}
	}
	record.Version = d.App.Version
	if record.Version == "" && d.Workspace != nil {
		record.Version = d.Workspace.Version
	}
	if record.Version == "" {
		record.Version = "sha256:" + record.Content
	}
	record.Actions = slices.Sorted(maps.Keys(d.Actions))
	record.Service = d.Service
	if d.Workspace != nil {
		var schema map[string]any
		if err := parseObject(d.Workspace, &schema); err != nil {
			return err
		}
		record.Contracts = map[string]any{"workspace": schema}
	}
	for _, prior := range p.Packages {
		if record.Name == prior.Name {
			return errors.New("duplicate package in bundle")
		}
	}
	p.Packages = append(p.Packages, record)
	return nil
}

func expandInputs(in any, vars map[string]any) (any, error) {
	switch v := in.(type) {
	case string:
		if !strings.Contains(v, "${") {
			return v, nil
		}
		if value, ok := vars[v]; ok {
			return value, nil
		}
		return nil, fmt.Errorf("unknown template expression %s", v)
	case map[string]any:
		result := map[string]any{}
		for key, x := range v {
			y, e := expandInputs(x, vars)
			if e != nil {
				return nil, e
			}
			result[key] = y
		}
		return result, nil
	case []any:
		result := []any{}
		for _, x := range v {
			y, e := expandInputs(x, vars)
			if e != nil {
				return nil, e
			}
			result = append(result, y)
		}
		return result, nil
	default:
		return v, nil
	}
}

// CLI --set carries strings. Normalise these and native JSON/YAML values
// before expanding a variable into a config or a local delegation.
func bundleInput(kind string, value any) (any, bool) {
	text, isText := value.(string)
	switch kind {
	case "string":
		return value, isText
	case "directory":
		return value, isText && filepath.IsAbs(text)
	case "boolean":
		if isText {
			return text == "true", text == "true" || text == "false"
		}
		_, ok := value.(bool)
		return value, ok
	case "string_list":
		var list []string
		if isText {
			list = strings.Split(text, ",")
		} else if parseObject(value, &list) != nil {
			return nil, false
		}
		seen := map[string]bool{}
		for _, item := range list {
			if item == "" || seen[item] {
				return nil, false
			}
			seen[item] = true
		}
		return list, len(list) > 0
	}
	return nil, false
}

func (p *installPlan) parseBundle(ctx context.Context, h *Host, manifest string) error {
	data, e := os.ReadFile(filepath.Join(h.artifactPath(p.Tree), manifest))
	if e != nil {
		return e
	}
	var b bundleManifest
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if e = dec.Decode(&b); e != nil {
		return e
	}
	if dec.Decode(new(any)) != io.EOF || b.Version != 1 || !projectID.MatchString(b.Bundle.Code) || b.Bundle.Version == "" || len(b.Packages) == 0 {
		return errors.New("invalid bundle")
	}
	p.Bundle = b.Bundle.Code
	p.Version = b.Bundle.Version
	hostName := h.config.Host.Name
	if hostName == "" {
		hostName = h.config.Host.ID
	}
	vars := map[string]any{"${host.name}": hostName}
	for k := range p.Inputs {
		if _, ok := b.Inputs[k]; !ok {
			return fmt.Errorf("undeclared bundle input %s", k)
		}
	}
	for k, decl := range b.Inputs {
		v, found := p.Inputs[k]
		if !found {
			v, e = expandInputs(decl.Default, vars)
			if e != nil {
				return e
			}
		}
		if (v == nil || v == "") && decl.Required {
			return fmt.Errorf("required bundle input %s", k)
		}
		if v != nil {
			var valid bool
			v, valid = bundleInput(decl.Type, v)
			if !valid {
				return fmt.Errorf("invalid input %s", k)
			}
		}
		vars["${inputs."+k+"}"] = v
	}
	for _, child := range b.Packages {
		if !filepath.IsLocal(child.Path) {
			return errors.New("bundle child must be a local relative path")
		}
		if e = p.addPackage(ctx, h, filepath.Join(filepath.Dir(manifest), child.Path)); e != nil {
			return e
		}
	}
	for _, item := range b.Instances {
		cfg, e := expandInputs(item.Config, vars)
		if e != nil {
			return e
		}
		x := deviceInstance{Name: item.ID, Package: item.Package, Desired: item.Autostart, Config: cfg.(map[string]any), Owner: p.Actor, Bundle: p.Bundle}
		if item.Delegation != nil {
			raw, err := expandInputs(item.Delegation, vars)
			if err != nil {
				return err
			}
			var grant InstanceManagerGrant
			if err = parseObject(raw, &grant); err != nil {
				return err
			}
			if grant.Package != "" || grant.SHA256 != "" || len(grant.Packages) == 0 || len(grant.Roots) == 0 {
				return errors.New("invalid instance delegation")
			}
			grant.Package = item.Package
			grant.SHA256 = p.SHA256
			for _, pkg := range grant.Packages {
				if pkg == item.Package || !projectID.MatchString(grant.Fields[pkg]) || !slices.ContainsFunc(p.Packages, func(child devicePackage) bool { return child.Name == pkg }) {
					return errors.New("instance delegation requires another bundled package and its directory field")
				}
				if _, ok := grant.Settings[pkg][grant.Fields[pkg]]; ok {
					return errors.New("delegated settings cannot replace the directory field")
				}
			}
			for _, root := range grant.Roots {
				if !filepath.IsAbs(root) {
					return errors.New("instance delegation requires absolute roots")
				}
			}
			x.Delegation = &grant
			// A local read-only workspace approval or an upgrade retaining
			// the exact previous delegation may reuse that existing scope.
			if p.Actor != "local" && !(deviceGrantFor(ctx) != nil && (p.Upgrade || deviceGrantFor(ctx).workspaceScope(p, x))) {
				policy := h.config.Management.InstanceManagers[item.ID]
				if hashValue(policy) != hashValue(grant) {
					return errors.New("local authorization for the exact instance scope is required")
				}
			}
		}
		if e = p.addInstance(x, nil); e != nil {
			return e
		}
	}
	return nil
}

func (p *installPlan) addInstance(x deviceInstance, requested *protocol.ServiceDeclaration) error {
	if !validInstanceName(x.Name) || reservedApp(x.Name) {
		return errors.New("invalid instance name")
	}
	for _, prior := range p.Instances {
		if prior.Name == x.Name {
			return errors.New("duplicate instance name")
		}
	}
	for _, pkg := range p.Packages {
		if x.Package != pkg.Name {
			continue
		}
		if requested != nil {
			if requested.AutoPublish || pkg.Service == nil || requested.Name != pkg.Service.Name || len(requested.Actions) == 0 || len(requested.Actions) != len(slices.Compact(slices.Sorted(slices.Values(requested.Actions)))) {
				return errors.New("requested service differs from declared service")
			}
			for _, action := range requested.Actions {
				if !slices.Contains(pkg.Service.Actions, action) {
					return errors.New("requested service exceeds declared actions")
				}
			}
			x.Service = requested
		} else {
			x.Service = pkg.Service
		}
		x.Revision = hashValue(x)
		p.Instances = append(p.Instances, x)
		return nil
	}
	return errors.New("instance refers to an undeclared package")
}

func parseObject(value any, into any) error {
	data, e := json.Marshal(value)
	if e != nil {
		return e
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(into)
}

func (h *Host) preparePlan(ctx context.Context, actor string, in map[string]any, upgrade bool) (*installPlan, error) {
	var origin RegistryOrigin
	source, expected, err := h.resolveSource(ctx, actor, in, &origin)
	if err != nil {
		return nil, err
	}
	manifest, tree, digest, err := h.stage(ctx, source, expected, origin)
	if err != nil {
		return nil, err
	}
	plan := installPlan{Host: h.config.Host.ID, Actor: actor, Source: source, SHA256: digest, Tree: tree, Upgrade: upgrade, Instances: []deviceInstance{}}
	if origin.Name != "" {
		plan.Registry = &origin
	}
	plan.Inputs, _ = in["inputs"].(map[string]any)
	if filepath.Base(manifest) == "bundle.yaml" {
		if in["instance"] != nil || in["service"] != nil {
			return nil, errors.New("Bundle defines its own instances")
		}
		if err = plan.parseBundle(ctx, h, manifest); err != nil {
			return nil, err
		}
	} else {
		if len(plan.Inputs) > 0 {
			return nil, errors.New("inputs are only valid for a Bundle")
		}
		if err = plan.addPackage(ctx, h, manifest); err != nil {
			return nil, err
		}
		pkg := plan.Packages[0]
		plan.Version = pkg.Version
		if x := in["instance"]; x != nil {
			var cfg struct {
				Name   string         `json:"name"`
				Config map[string]any `json:"config"`
			}
			if err = parseObject(x, &cfg); err != nil {
				return nil, err
			}
			if cfg.Name == "" {
				cfg.Name = pkg.Name
			}
			var requested *protocol.ServiceDeclaration
			if s := in["service"]; s != nil {
				if err = parseObject(s, &requested); err != nil {
					return nil, err
				}
			}
			if err = plan.addInstance(deviceInstance{Name: cfg.Name, Package: pkg.Name, Desired: true, Config: cfg.Config, Owner: actor}, requested); err != nil {
				return nil, err
			}
		} else if in["service"] != nil {
			return nil, errors.New("publishing requires an instance")
		}
	}
	if in["publish"] == true {
		if err := h.approveDeviceService(ctx, &plan); err != nil {
			return nil, err
		}
	}
	if plan.Registry != nil {
		kind, name := "app", plan.Packages[0].Name
		if plan.Bundle != "" {
			kind, name = "bundle", plan.Bundle
		}
		if origin.Kind != kind || origin.Package != name || origin.Version != plan.Version {
			return nil, errors.New("Registry and installed manifest do not match")
		}
	}
	if v := str(in, "version"); v != "" && v != "latest" && v != plan.Version {
		return nil, errors.New("requested version does not match artifact")
	}
	if upgrade {
		target := plan.Packages[0].Name
		if plan.Bundle != "" {
			target = "bundle:" + plan.Bundle
		}
		if str(in, "name") != target {
			return nil, errors.New("upgrade must target the same package or bundle")
		}
	}
	if err := h.validateOperatorPlan(ctx, &plan); err != nil {
		return nil, err
	}
	plan.OperatorWorkspace = deviceGrantFor(ctx) != nil && plan.Bundle == "workspace"
	return &plan, nil
}

func (h *Host) preview(ctx context.Context, actor string, in map[string]any) (map[string]any, error) {
	p, err := h.preparePlan(ctx, actor, in, false)
	if err != nil {
		return nil, err
	}
	plan := *p
	if key := h.device.BundlePlans[plan.Bundle]; key != "" {
		prev := h.device.Plans[key]
		if prev.Actor != actor || prev.Tree != plan.Tree || hashValue(prev.Inputs) != hashValue(plan.Inputs) {
			return nil, errors.New("bundle already initialized with another plan; use upgrade")
		}
		return h.installResult(key, prev, h.device.Completed[key] != ""), nil
	}
	key := hashValue(plan)
	if h.device.Completed[key] == "" {
		if err = h.checkPlan(plan, nil); err != nil {
			return nil, err
		}
		if _, ok := h.device.Plans[key]; !ok {
			if len(h.device.Plans)-len(h.device.Completed) >= 100 {
				return nil, errors.New("too many uncommitted installation plans")
			}
			if err = h.change(func(d *deviceState) { d.Plans[key] = plan }); err != nil {
				return nil, err
			}
		}
	}
	r := h.installResult(key, plan, false)
	r["instances"] = plan.Instances
	return r, nil
}

func (h *Host) checkPlan(p installPlan, stopRequired map[string]bool) error {
	for _, pkg := range p.Packages {
		if h.installed[pkg.Name] != "" || (h.config.WorkspaceManager != nil && h.config.WorkspaceManager.Packages[pkg.Name] != "") {
			return errors.New("package belongs to an existing configuration")
		}
		if old, ok := h.device.Packages[pkg.Name]; ok && !samePackage(old, pkg) {
			if !p.Upgrade {
				return fmt.Errorf("package %s already installed; upgrade it explicitly", pkg.Name)
			}
			if err := h.canReplace(p, old, pkg, stopRequired); err != nil {
				return err
			}
		}
	}
	for _, x := range p.Instances {
		// The only remote operator's delegated instance is a workspace
		// matching the local root approval, or its retained upgrade.
		if err := h.validateSettings(p.Actor, x.Package, x.Config); err != nil && !(p.OperatorWorkspace && x.Delegation != nil) {
			return err
		}
		if _, exists := h.records[x.Name]; exists {
			return errors.New("instance conflicts with a loaded App")
		}
		// A Bundle may change fixed settings without changing any binaries.
		if p.Upgrade && x.Desired && x.Delegation != nil && x.Revision != h.device.Instances[x.Name].Revision {
			if stopRequired == nil {
				return fmt.Errorf("stop %s before changing its delegation", x.Name)
			}
			stopRequired[x.Name] = true
		}
		if existing, exists := h.device.Instances[x.Name]; exists && existing.Revision != x.Revision && !(p.Upgrade && x.Bundle != "" && existing.Owner == x.Owner && existing.Package == x.Package && existing.Bundle == x.Bundle) {
			return errors.New("instance already belongs to another configuration")
		}
	}
	return nil
}

func (h *Host) installResult(key string, p installPlan, done bool) map[string]any {
	packages := []map[string]any{}
	for _, pkg := range p.Packages {
		packages = append(packages, pkg.info())
	}
	instances := []map[string]any{}
	for _, x := range p.Instances {
		if current, ok := h.device.Instances[x.Name]; ok {
			instances = append(instances, h.instanceView(current))
		}
	}
	return map[string]any{"host": p.Host, "channel": h.Config().Channel.ID, "plan_id": key, "packages": packages, "instances": instances, "installed": done, "bundle": p.Bundle, "version": p.Version, "sha256": p.SHA256}
}
func (h *Host) install(ctx context.Context, actor, key string) (any, error) {
	plan, ok := h.device.Plans[key]
	if !ok || plan.Actor != actor || plan.Host != h.config.Host.ID || (plan.Upgrade && h.device.Completed[key] == "") || hashValue(plan) != key {
		return nil, errors.New("unknown or changed installation plan")
	}
	return h.commitPlan(ctx, key, plan, false)
}

func (h *Host) commitPlan(ctx context.Context, key string, plan installPlan, restart bool) (map[string]any, error) {
	if h.device.Completed[key] != "" {
		return h.installResult(key, plan, true), nil
	}
	if r := plan.Registry; r != nil && !h.registryMatches(r) {
		return nil, errors.New("distribution source changed since preview")
	}
	if deviceGrantFor(ctx) != nil {
		if err := h.recheckOperatorInstall(ctx, &plan); err != nil {
			return nil, err
		}
	} else if plan.Actor != "local" && h.trustedDigest(plan.Source) != plan.SHA256 {
		return nil, errors.New("package approval has changed")
	}
	if plan.Bundle != "" && !plan.Upgrade {
		if previous := h.device.BundlePlans[plan.Bundle]; previous != "" && previous != key {
			return nil, errors.New("bundle changed since preview; preview upgrade instead")
		}
	}
	var stopRequired map[string]bool
	if restart {
		stopRequired = map[string]bool{}
	}
	if err := h.checkPlan(plan, stopRequired); err != nil {
		return nil, err
	}
	if err := h.verifyPackage(ctx, plan.Packages[0]); err != nil {
		return nil, err
	}
	if len(stopRequired) > 0 {
		return h.restartUpgrade(ctx, key, plan, slices.Sorted(maps.Keys(stopRequired)))
	}
	var start []string
	if !plan.Upgrade {
		for _, x := range plan.Instances {
			if x.Desired {
				start = append(start, x.Name)
			}
		}
	}
	return h.applyPlan(ctx, key, plan, start)
}

func (h *Host) applyPlan(ctx context.Context, key string, plan installPlan, start []string) (map[string]any, error) {
	if err := h.change(func(d *deviceState) {
		d.Plans[key] = plan
		if plan.Bundle != "" {
			if old := d.BundlePlans[plan.Bundle]; old != "" && old != key {
				delete(d.Completed, old)
				delete(d.Plans, old)
			}
			d.BundlePlans[plan.Bundle] = key
			d.Bundles[plan.Bundle] = nil
		}
		for _, pkg := range plan.Packages {
			if old, exists := d.Packages[pkg.Name]; !exists || !samePackage(old, pkg) {
				if exists {
					d.dropReceipts(pkg.Name, key)
				}
				d.Packages[pkg.Name] = pkg
			}
			if plan.Bundle != "" {
				d.Bundles[plan.Bundle] = append(d.Bundles[plan.Bundle], pkg.Name)
			}
		}
		for _, i := range plan.Instances {
			if i.DevicePublisher != "" {
				i.DeviceInstallID = d.Instances[i.Name].DeviceInstallID
				if i.DeviceInstallID == "" {
					i.DeviceInstallID = protocol.ID("installation_")
				}
			}
			if i.Delegation != nil {
				g := *i.Delegation
				g.SHA256 = d.Packages[i.Package].SHA256
				i.Delegation = &g
			}
			d.Instances[i.Name] = i
		}
	}); err != nil {
		return nil, err
	}
	for _, name := range start {
		if _, err := h.startDevice(ctx, h.device.Instances[name]); err != nil {
			return nil, fmt.Errorf("starting instance %s: %w", name, err)
		}
	}
	if err := h.change(func(d *deviceState) { d.Completed[key] = plan.Tree }); err != nil {
		return nil, err
	}
	return h.installResult(key, plan, true), nil
}
