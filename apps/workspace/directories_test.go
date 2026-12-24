package workspace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestArchiveRecoveryAndGeneration(t *testing.T) {
	type obj = map[string]any
	stateDir := t.TempDir()
	root := t.TempDir()
	d := Definition{ID: protocol.ID("ws_"), Desired: "running", InstanceIDs: map[string]string{"filesystem": "files"},
		Selection: Selection{Policy: DirectoryPolicy{Mode: "per_subject", SubjectKind: "agent"}}}
	if err := reserveRoot(&d, root); err != nil {
		t.Fatal(err)
	}
	a := App{directories: newDirectories(stateDir), state: state{Projects: map[string]Definition{d.ID: d}}}
	subject := protocol.Subject{Kind: "agent", InstanceRef: "office", Host: "host", Issuer: "ois", Namespace: "tenant", ID: "writer", Principal: "principal", Expires: time.Now().Add(time.Hour).UnixMilli(), Actions: []string{"directory_info", "archive_directory", "start_directory", "read_file", "write_file", "read_archive"}}
	call := func(name string, in obj, key string) (any, error) {
		t.Helper()
		return a.Directory(d.ID, "p1", protocol.Frame{CallID: "lease", Handler: name, Input: in, Context: protocol.Context{AccessIdentity: "managed:id", Subject: &subject, BindingRevision: "p1", IdempotencyKey: key}})
	}
	must := func(name string, in obj, key string) any {
		t.Helper()
		v, e := call(name, in, key)
		if e != nil {
			t.Fatal(name, e)
		}
		return v
	}
	lease := func() string {
		return must("acquire_scope", obj{"action": "read_file", "app": "files"}, "").(map[string]string)["directory"]
	}
	release := func() { must("release_scope", obj{"lease": "lease"}, "") }
	first := lease()
	if got := must("archive_directory", nil, "").(obj); got["in_flight"] != 1 || got["preview_ref"] != nil {
		t.Fatal(got)
	}
	release()
	if err := os.WriteFile(filepath.Join(root, first, "report.md"), []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	subject.Namespace = "other"
	other := lease()
	if other == first {
		t.Fatal("tenant collision")
	}
	release()
	subject.Namespace = "tenant"
	preview := must("archive_directory", nil, "").(obj)
	confirm := obj{"preview_ref": preview["preview_ref"], "confirm": true}
	subject.Principal = "second"
	if _, e := call("archive_directory", confirm, "k"); e == nil {
		t.Fatal("preview transferable")
	}
	subject.Principal = "principal"
	if lease() != first {
		t.Fatal("did not resume existing binding")
	}
	if _, e := call("archive_directory", confirm, "k"); e == nil {
		t.Fatal("open lease did not block archive")
	}
	release()
	result := must("archive_directory", confirm, "k").(obj)
	id := result["operation_id"].(string)
	// Restore the durable intent after the rename has succeeded, matching
	// a process failure between moving the data and saving the final record.
	key := digest([]string{subject.Host, d.ID, subject.Issuer, subject.Namespace, subject.Kind, subject.ID})
	path := filepath.Join(stateDir, "bindings", key+".json")
	raw, e := os.ReadFile(path)
	var b binding
	if e != nil || json.Unmarshal(raw, &b) != nil {
		t.Fatal(e)
	}
	b.State = "archiving"
	if e := saveJSON(path, b); e != nil {
		t.Fatal(e)
	}
	a.directories = newDirectories(stateDir)
	if got := must("archive_directory", confirm, "k").(obj); got["operation_id"] != id {
		t.Fatal(got)
	}
	if _, e := call("acquire_scope", obj{"action": "write_file", "app": "files"}, ""); e == nil {
		t.Fatal("archive automatically reopened")
	}
	if _, e := call("read_archive", obj{"archive_id": id, "path": "../report.md"}, ""); e == nil {
		t.Fatal("archive traversal")
	}
	if _, e := call("archive_directory", obj{"preview_ref": "other", "confirm": true}, "k"); e == nil {
		t.Fatal("reused operation accepted different input")
	}
	reopened := must("start_directory", nil, "reopen").(obj)
	if reopened["operation_id"] != must("start_directory", nil, "reopen").(obj)["operation_id"] {
		t.Fatal("reopened twice")
	}
	current := lease()
	if current == first {
		t.Fatal("retired generation reused")
	}
	release()
	if err := os.Rename(filepath.Join(root, current), filepath.Join(root, "unexpected")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, current), 0700); err != nil {
		t.Fatal(err)
	}
	if _, e := call("acquire_scope", obj{"action": "write_file", "app": "files"}, ""); e == nil {
		t.Fatal("replacement adopted")
	}
}

func TestPrivateRootCannotBeExposedAgain(t *testing.T) {
	base := t.TempDir()
	private := filepath.Join(base, "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	private, _ = filepath.EvalSymlinks(private)
	d := Definition{ID: protocol.ID("ws_"), Root: private, Selection: Selection{Environment: "projects", Directory: "private", Policy: DirectoryPolicy{Mode: "per_subject", SubjectKind: "session"}}}
	app := App{path: filepath.Join(t.TempDir(), "workspaces.json"), config: Config{Environments: map[string]string{"projects": base}}}
	app.state.protect(d)
	for _, dir := range []string{".", "private", "private/subdir"} {
		if err := app.checkRoots(Definition{Selection: Selection{Environment: "projects", Directory: dir}}); err == nil {
			t.Fatal(dir)
		}
	}
	if err := app.checkRoots(Definition{Selection: Selection{Environment: "projects", Directory: "sibling"}}); err != nil {
		t.Fatal(err)
	}
}
