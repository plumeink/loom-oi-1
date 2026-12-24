package integration

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wyw-ai/loom-oi/internal/oic"
	"github.com/wyw-ai/loom-oi/internal/protocol"
	"gopkg.in/yaml.v3"
)

func TestDeviceOptionalRegistry(t *testing.T) {
	src := os.Getenv("OIC_TEST_REGISTRY_APP")
	if src == "" {
		t.Skip("set OIC_TEST_REGISTRY_APP to a packaged Registry app.yaml")
	}
	d := pairDeviceTrial(t)
	var zipbuf bytes.Buffer
	writer := zip.NewWriter(&zipbuf)
	entry, err := writer.Create("app.yaml")
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(entry, `version: 2
app: {code: fixture, version: "1.0.1"}
runtime: {command: [%q]}
`, exe)
	if e := writer.Close(); e != nil {
		t.Fatal(e)
	}
	artifact := zipbuf.Bytes()
	artifacts := map[string][]byte{"/package.zip": artifact}
	if manifest := os.Getenv("OIC_TEST_FILESYSTEM"); manifest != "" {
		dir := filepath.Dir(manifest)
		for _, kind := range []string{"app", "bundle"} {
			var buf bytes.Buffer
			z := zip.NewWriter(&buf)
			for _, item := range []string{"app.yaml", "runtime"} {
				root := filepath.Join(dir, item)
				err := filepath.Walk(root, func(filename string, info os.FileInfo, err error) error {
					if err != nil {
						return err
					}
					if info.IsDir() {
						return nil
					}
					header, e := zip.FileInfoHeader(info)
					if e != nil {
						return e
					}
					rel, e := filepath.Rel(dir, filename)
					if e != nil {
						return e
					}
					header.Name = filepath.ToSlash(rel)
					if kind == "bundle" {
						header.Name = "pkg/" + header.Name
					}
					w, e := z.CreateHeader(header)
					if e != nil {
						return e
					}
					raw, e := os.ReadFile(filename)
					if e != nil {
						return e
					}
					_, e = w.Write(raw)
					return e
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			if kind == "bundle" {
				w, e := z.Create("bundle.yaml")
				if e != nil {
					t.Fatal(e)
				}
				fmt.Fprint(w, `version: 1
bundle: {code: filesystem, version: "1"}
packages: [{path: pkg/app.yaml}]
inputs: {root: {type: directory, required: true}}
instances:
  - id: registry-reader
    package: filesystem
    autostart: true
    config: {root: "${inputs.root}"}
`)
			}
			if e := z.Close(); e != nil {
				t.Fatal(e)
			}
			artifacts["/"+kind+".zip"] = buf.Bytes()
		}
	}
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("forwarded a Registry credential")
		}
		w.Write(artifacts[r.URL.Path])
	}))
	t.Cleanup(issuer.Close)
	ctx := context.Background()
	manage := func(h *oic.Host, action string, input map[string]any) map[string]any {
		t.Helper()
		v, e := h.LocalManage(ctx, action, input)
		if e != nil {
			t.Fatal(action, e)
		}
		wire, _ := json.Marshal(v)
		var out map[string]any
		if e = json.Unmarshal(wire, &out); e != nil {
			t.Fatal(e)
		}
		return out
	}
	cfg := map[string]any{"source": "official", "state_dir": t.TempDir(), "artifact_origins": []any{issuer.URL}, "publishers": map[string]any{"consumer:publisher:OI_PUBLISHER": "official"}}
	p := manage(d.host, "plan_install", map[string]any{"source": src, "instance": map[string]any{"name": "registry", "config": cfg}})
	manage(d.host, "install_app", map[string]any{"plan_id": p["plan_id"]})
	d.waitFor("registry")
	token := d.grant(instanceRef("canfuu-windows", "canfuu-windows", "registry", "registry"))
	manifest := map[string]any{"name": "fixture", "platform": runtime.GOOS, "arch": runtime.GOARCH, "version": "1.0.1"}
	ref := map[string]any{"store": "releases", "file_id": "original", "size_bytes": len(artifact), "sha256": fmt.Sprintf("%x", sha256.Sum256(artifact))}
	publish := func(subject string) protocol.Frame {
		return d.host.Invoke(ctx, protocol.Frame{CallID: protocol.ID("p_"), App: "registry", Action: "publish_package", Context: protocol.Context{InstanceRef: "publisher", AccessIdentity: subject}, Input: map[string]any{"manifest": manifest, "artifact_ref": map[string]any{"url": issuer.URL + "/package.zip", "file_ref": ref}}})
	}
	if r := publish("consumer:ordinary:OI_READER"); r.Error == nil || r.Error.Code != "FORBIDDEN" {
		t.Fatal("unauthorized publication", r)
	}
	for range 2 {
		if r := publish("consumer:publisher:OI_PUBLISHER"); r.Error != nil {
			t.Fatal(r.Error)
		}
	}
	ref["file_id"] = "different"
	if r := publish("consumer:publisher:OI_PUBLISHER"); r.Error == nil || r.Error.Code != "RELEASE_CONFLICT" {
		t.Fatal("overwrote published release", r)
	}
	dir := t.TempDir()
	t.Setenv("OI_REGISTRY_TOKEN", token)
	var c oic.Config
	c.Version = 1
	c.LocalOnly = true
	c.Host.ID = "other"
	c.OIS.CAFile = d.host.Config().OIS.CAFile
	c.Management.Registries = map[string]string{"remote": d.server.URL}
	c.Management.RegistryCredentials = map[string]string{"remote": "OI_REGISTRY_TOKEN"}
	file := filepath.Join(dir, "oic.yaml")
	b, _ := yaml.Marshal(c)
	if e := os.WriteFile(file, b, 0600); e != nil {
		t.Fatal(e)
	}
	client, e := oic.New(file)
	if e != nil {
		t.Fatal(e)
	}
	defer client.Close(ctx)
	manage(client, "add_registry", map[string]any{"name": "remote", "endpoint": d.server.URL})
	if got := manage(client, "search_packages", map[string]any{"keyword": "fixture"}); len(got["items"].([]any)) != 1 {
		t.Fatal(got)
	}
	plan := manage(client, "plan_install", map[string]any{"source": "remote/app/official/fixture"})
	commit := map[string]any{"plan_id": plan["plan_id"]}
	manage(client, "remove_registry", map[string]any{"name": "remote"})
	if _, e := client.LocalManage(ctx, "install_app", commit); e == nil {
		t.Fatal("install succeeded despite source revocation")
	}
	manage(client, "add_registry", map[string]any{"name": "remote", "endpoint": d.server.URL})
	manage(client, "install_app", commit)
	manage(client, "remove_registry", map[string]any{"name": "remote"})
	if got := manage(client, "inspect_app", map[string]any{"name": "fixture"}); got["version"] != "1.0.1" || got["registry"] == nil {
		t.Fatal(got)
	}
	manage(client, "uninstall_app", map[string]any{"name": "fixture"})
	if got := manage(client, "list_apps", nil); len(got["apps"].([]any)) != 0 {
		t.Fatal("removed package still visible")
	}
	if _, e := client.LocalManage(ctx, "install_app", commit); e == nil {
		t.Fatal("obsolete receipt accepted")
	}
	if artifacts["/app.zip"] != nil {
		ref["file_id"] = "app"
		for _, kind := range []string{"app", "bundle"} {
			content := artifacts["/"+kind+".zip"]
			m := map[string]any{"name": "filesystem", "platform": runtime.GOOS, "arch": runtime.GOARCH, "version": "1"}
			action := "publish_package"
			if kind == "bundle" {
				action = "publish_bundle"
				m["packages"] = []any{map[string]any{"name": "filesystem", "version": "1", "publisher": "official", "sha256": fmt.Sprintf("%x", sha256.Sum256(artifacts["/app.zip"]))}}
			}
			file := map[string]any{"store": "releases", "file_id": kind, "size_bytes": len(content), "sha256": fmt.Sprintf("%x", sha256.Sum256(content))}
			r := d.host.Invoke(ctx, protocol.Frame{CallID: protocol.ID("release_"), App: "registry", Action: action, Context: protocol.Context{InstanceRef: "publisher", AccessIdentity: "consumer:publisher:OI_PUBLISHER"}, Input: map[string]any{"manifest": m, "artifact_ref": map[string]any{"url": issuer.URL + "/" + kind + ".zip", "file_ref": file}}})
			if r.Error != nil {
				t.Fatal(r.Error)
			}
		}
		manage(client, "add_registry", map[string]any{"name": "remote", "endpoint": d.server.URL})
		if _, err := client.LocalManage(ctx, "plan_install", map[string]any{"source": "filesystem"}); err == nil || !strings.Contains(err.Error(), "ambiguous") {
			t.Fatalf("ambiguous resolution: %v", err)
		}
		root := t.TempDir()
		if e := os.WriteFile(filepath.Join(root, "probe.txt"), []byte("offline-ready"), 0600); e != nil {
			t.Fatal(e)
		}
		for _, kind := range []string{"app", "bundle"} {
			in := map[string]any{"source": "remote/" + kind + "/official/filesystem"}
			if kind == "bundle" {
				in["inputs"] = map[string]any{"root": root}
			}
			planned := manage(client, "plan_install", in)
			manage(client, "install_app", map[string]any{"plan_id": planned["plan_id"]})
		}
		manage(client, "remove_registry", map[string]any{"name": "remote"})
		issuer.Close()
		if err := client.Close(ctx); err != nil {
			t.Fatal(err)
		}
		offline, err := oic.New(file)
		if err != nil {
			t.Fatal(err)
		}
		ctx2, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); _ = offline.Run(ctx2) }()
		defer func() { cancel(); <-done }()
		for deadline := time.Now().Add(5 * time.Second); ; {
			apps := offline.Apps()
			if len(apps) == 1 && apps[0].Ready {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal(apps)
			}
			time.Sleep(10 * time.Millisecond)
		}
		got := manage(offline, "test", map[string]any{"ref": "registry-reader.read_file", "arguments": map[string]any{"path": "probe.txt"}})
		if !strings.Contains(fmt.Sprint(got), "offline-ready") {
			t.Fatal(got)
		}
	}
	if client.Status().Connected {
		t.Fatal("consumer OIC connected its management plane to publisher OIS")
	}
}
