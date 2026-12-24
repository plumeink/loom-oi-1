package oic

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func checkArtifactCount(t *testing.T, h *Host, want int) {
	t.Helper()
	files, err := os.ReadDir(filepath.Join(h.StateDir(), "pkgs"))
	if err != nil || len(files) != want {
		t.Fatalf("want %d cached trees, got %v: %v", want, files, err)
	}
}

func TestArtifactCacheRechecksReleaseAndTree(t *testing.T) {
	h, cfg := newDeviceTest(t)
	type obj = map[string]any
	var downloads atomic.Int32
	archives := map[string][]byte{}
	digests := map[string]string{}
	for _, version := range []string{"1", "2"} {
		app := fixtureDefinition(t)
		app.App.Version = version
		data, err := yaml.Marshal(app)
		if err != nil {
			t.Fatal(err)
		}
		archives["/"+version], digests[version] = packageZip(t, map[string][]byte{"release/app.yaml": data})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloads.Add(1)
		w.Write(archives[r.URL.Path])
	}))
	defer server.Close()
	source := server.URL + "/1"
	p := mustLocal(t, h, "plan_install", obj{"source": source, "sha256": digests["1"]})
	h.Close(context.Background())
	h = restoredHost(t, cfg)
	// Pending reviews are durable across normal OIC restarts.
	if got := mustLocal(t, h, "plan_install", obj{"source": source, "sha256": digests["1"]}); got["plan_id"] != p["plan_id"] || downloads.Load() != 1 {
		t.Fatal("lost prior review or re-downloaded exact package")
	}
	if _, err := h.LocalManage(t.Context(), "plan_install", obj{"source": source, "sha256": digests["2"]}); err == nil || downloads.Load() != 2 {
		t.Fatal("accepted different expected release")
	}
	// The failed preview must not purge the first pending plan.
	mustLocal(t, h, "install_app", obj{"plan_id": p["plan_id"]})
	old := h.device.Packages["fixture"]
	base := obj{"source": server.URL + "/2", "name": "fixture", "sha256": digests["2"]}
	base["dry_run"] = true
	mustLocal(t, h, "upgrade_app", base)
	checkArtifactCount(t, h, 2)
	if len(h.upgradeCache) != 1 {
		t.Fatal("missing reviewed upgrade artifact")
	}
	var candidate devicePackage
	for _, staged := range h.upgradeCache {
		candidate = staged.pkg
	}
	if err := os.WriteFile(h.packagePath(candidate), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	delete(base, "dry_run")
	if _, err := h.LocalManage(t.Context(), "upgrade_app", base); err == nil || !strings.Contains(err.Error(), "integrity") || h.device.Packages["fixture"].Tree != old.Tree {
		t.Fatalf("tampered upgrade accepted or replaced prior package: %v", err)
	}
	for key, staged := range h.upgradeCache {
		staged.until = time.Now().Add(-time.Second)
		h.upgradeCache[key] = staged
	}
	h.collectArtifacts()
	checkArtifactCount(t, h, 1)
	if err := h.verifyPackage(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	mustLocal(t, h, "upgrade_app", base)
	if downloads.Load() != 4 || h.device.Packages["fixture"].Version != "2" {
		t.Fatal("expired cache not re-fetched")
	}
	if _, err := os.Stat(h.artifactPath(old.Tree)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("upgrade did not release superseded tree", err)
	}
	mustLocal(t, h, "uninstall_app", obj{"name": "fixture"})
	checkArtifactCount(t, h, 0)
}

func TestArtifactGCOnlyTouchesUnreferencedPackageData(t *testing.T) {
	h, _ := newDeviceTest(t)
	dir := filepath.Join(h.StateDir(), "pkgs")
	live := h.artifactPath(hashValue("loaded"))
	stale := filepath.Join(dir, ".incoming-123")
	fresh := filepath.Join(dir, ".incoming-456")
	user := filepath.Join(h.StateDir(), "instances", "fixture")
	other := filepath.Join(dir, "unrelated")
	notPkg := h.artifactPath(hashValue("user-data"))
	for _, path := range []string{live, stale, fresh, user, other, notPkg} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(live, "app.yaml"), []byte("loaded"), 0600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(stale, past, past); err != nil {
		t.Fatal(err)
	}
	h.records["explicit"] = loadRecord{App: "explicit", Path: filepath.Join(live, "app.yaml")}
	h.collectArtifacts()
	for _, path := range []string{live, fresh, user, other, notPkg} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("removed unrelated or referenced path %s: %v", path, err)
		}
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale partial download left behind: %v", err)
	}
}
