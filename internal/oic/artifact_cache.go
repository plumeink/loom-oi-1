package oic

import (
	"encoding/base64"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// A dry-run upgrade must not create a committable plan or change device.json.
// Keep its verified download only for the review window. Install previews and
// installed packages already carry durable receipts in the device state.
type upgradeArtifact struct {
	target string
	pkg    devicePackage
	until  time.Time
}

func (h *Host) cacheUpgrade(p installPlan) {
	if filepath.IsAbs(p.Source) {
		return
	}
	pkg := p.Packages[0]
	name := pkg.Name
	if p.Bundle != "" {
		name = "bundle:" + p.Bundle
	}
	if h.upgradeCache == nil {
		h.upgradeCache = map[string]upgradeArtifact{}
	}
	// One pending choice per owner and target bounds speculative downloads.
	h.upgradeCache[hashValue([2]string{p.Actor, name})] = upgradeArtifact{name, pkg, time.Now().Add(30 * time.Minute)}
}

func (h *Host) forgetUpgrades(name string) {
	for key, entry := range h.upgradeCache {
		if entry.target == name {
			delete(h.upgradeCache, key)
		}
	}
}

// The archive digest is not a tree digest. Reuse only a verified association
// for the same source and release. The caller verifies the extracted files.
func (h *Host) cachedArtifact(source, digest string, origin RegistryOrigin) string {
	match := func(pkg devicePackage) bool {
		if pkg.Source != source || pkg.SHA256 != digest || !validDigest(pkg.Tree) {
			return false
		}
		if pkg.Registry == nil {
			return origin.Name == ""
		}
		return *pkg.Registry == origin
	}
	// An orphaned package record (e.g. a retained bundle member) keeps the
	// tree alive, but is not itself a receipt for the whole signed release.
	for id, p := range h.device.Plans {
		if len(p.Packages) > 0 && match(p.Packages[0]) && p.Tree == p.Packages[0].Tree && p.SHA256 == digest && hashValue(p) == id {
			return p.Tree
		}
	}
	for _, preview := range h.upgradeCache {
		if time.Now().Before(preview.until) && match(preview.pkg) {
			return preview.pkg.Tree
		}
	}
	return ""
}

// Run under lifecycle only after an operation, including all worker restarts
// and potential rollback, has settled. Never infer a tree's liveness from
// package name: retained bundle members can share the same directory.
func (h *Host) collectArtifacts() {
	cache := filepath.Join(h.StateDir(), "pkgs")
	info, err := os.Lstat(cache)
	if err != nil || !info.IsDir() {
		return
	}
	root, err := os.OpenRoot(cache)
	if err != nil {
		return
	}
	defer root.Close()
	keep := map[string]bool{}
	keyFor := func(s string) string {
		if runtime.GOOS == "windows" {
			return strings.ToLower(s)
		}
		return s
	}
	retain := func(tree string) {
		if validDigest(tree) {
			keep[keyFor(filepath.Base(h.artifactPath(tree)))] = true
		}
	}
	for _, pkg := range h.device.Packages {
		retain(pkg.Tree)
	}
	for _, p := range h.device.Plans {
		retain(p.Tree)
	}
	now := time.Now()
	for k, p := range h.upgradeCache {
		if p.until.After(now) {
			retain(p.pkg.Tree)
		} else {
			delete(h.upgradeCache, k)
		}
	}
	// A local administrator can load an unpacked manifest directly.
	keepPath := func(path string) {
		if rel, e := filepath.Rel(cache, path); e == nil && filepath.IsLocal(rel) {
			name, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
			keep[keyFor(name)] = true
		}
	}
	h.mu.RLock()
	for _, app := range h.apps {
		keepPath(app.spec.path)
	}
	for _, record := range h.records {
		keepPath(record.Path)
	}
	for _, path := range h.installed {
		keepPath(path)
	}
	if cfg := h.config.WorkspaceManager; cfg != nil {
		for _, path := range cfg.Packages {
			keepPath(path)
		}
	}
	h.mu.RUnlock()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || keep[keyFor(name)] {
			continue
		}
		// A hard stop can leave a staging directory. Allow a generous grace
		// period; a live download never races this sweep on the same Host.
		if suffix, ok := strings.CutPrefix(name, ".incoming-"); ok {
			if _, err := strconv.ParseUint(suffix, 10, 32); err == nil {
				if fi, err := entry.Info(); err == nil && now.Sub(fi.ModTime()) > 24*time.Hour {
					_ = root.RemoveAll(name)
				}
			}
			continue
		}
		key, retired := strings.CutPrefix(name, ".retired-")
		if b, e := base64.RawURLEncoding.Strict().DecodeString(key); e != nil || len(b) != 32 || len(key) != 43 {
			continue
		}
		// First hide a whole tree. A locked Windows DLL can prevent deletion;
		// partial garbage must not block a later install of the same release.
		if !retired {
			if _, err := manifestIn(filepath.Join(cache, name)); err != nil {
				continue // a digest-shaped directory alone is not an OIC package
			}
			to := ".retired-" + key
			if root.Rename(name, to) != nil {
				continue
			}
			name = to
		}
		_ = root.RemoveAll(name) // retried on the next package operation
	}
}
