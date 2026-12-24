package integration

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSubjectWorkspaceBundle(t *testing.T) {
	bundle := os.Getenv("OIC_TEST_WORKSPACE_BUNDLE")
	if bundle == "" {
		t.Skip("set OIC_TEST_WORKSPACE_BUNDLE to a release bundle.yaml")
	}
	root := filepath.Join(t.TempDir(), "projects")
	type obj = map[string]any
	d := pairConfiguredDevice(t, map[string]obj{
		"workspace": {"webdav_profiles": obj{"office": obj{"read_only": true}}},
	})
	manage := func(action string, in obj) obj {
		t.Helper()
		result, e := d.host.LocalManage(context.Background(), action, in)
		if e != nil {
			t.Fatal(action, e)
		}
		return result.(obj)
	}
	plan := manage("plan_install", obj{"source": bundle, "inputs": obj{"name": "dev", "root": root, "read_only": "false"}})
	manage("install_app", obj{"plan_id": plan["plan_id"]})
	const manager = "workspace-manager"
	d.waitFor(manager)
	admin := d.grant(manager)
	query := func(action string, args obj) obj { return d.call(admin, manager, manager, action, args) }
	first := query("list_workspaces", obj{})["workspaces"].([]any)[0].(obj)
	query("update_workspace", obj{"workspace_id": first["workspace_id"], "revision": first["revision"], "changes": obj{"directory": "dev", "apps": []string{"filesystem"}}})
	office := query("create_workspace", obj{"name": "office", "environment": "projects", "directory": "office", "apps": []string{"filesystem"}, "directory_policy": obj{"mode": "per_subject", "subject_kind": "session"}, "webdav": obj{"profile": "office"}})
	if office["status"] != "ready" {
		t.Fatal(office)
	}
	projectRef := manager + "-" + office["workspace_id"].(string)
	grant := func(id string, extra ...string) (string, string) {
		p := d.post("/api/v1/consumer/pairings", "", obj{})
		actions := append([]string{"directory_info", "write_file", "read_file", "list_directory"}, extra...)
		g := d.post(p["verification_path"].(string)+"/approve", "admin-secret", obj{"user_code": p["user_code"], "instances": []string{projectRef},
			"subjects": obj{projectRef: obj{"kind": "session", "namespace": "tenant", "id": id, "expires_at_ms": time.Now().Add(time.Hour).UnixMilli(), "actions": actions}}})
		token := d.post("/api/v1/consumer/pairings/"+p["id"].(string)+"/token", "", obj{"device_code": p["device_code"]})
		return token["access_token"].(string), g["grant_id"].(string)
	}
	one, gid := grant("same", "archive_directory", "start_directory", "read_archive", "webdav_read")
	two, _ := grant("other", "read_archive")
	rows := d.catalog(one)
	if len(rows) != 1 || rows[0]["revision"] == nil || rows[0]["metadata"].(obj)["subject_kind"] != "session" {
		t.Fatal(rows)
	}
	members := map[string]any{}
	for _, raw := range rows[0]["actions"].([]any) {
		m := raw.(obj)
		members[m["name"].(string)] = m["source"]
	}
	for _, raw := range d.catalog(two)[0]["actions"].([]any) {
		if raw.(obj)["name"] == "archive_directory" {
			t.Fatal("archive leaked into discovery")
		}
	}
	httpCall := func(method, path, token string, in obj) (int, []byte) {
		body, _ := json.Marshal(in)
		req, err := http.NewRequest(method, d.server.URL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Depth", "1")
		response, err := d.server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		b, e := io.ReadAll(response.Body)
		if e != nil {
			t.Fatal(e)
		}
		return response.StatusCode, b
	}
	call := func(token, action string, input obj, key string, want string) obj {
		t.Helper()
		_, b := httpCall("POST", "/api/v1/exec", token, obj{"instance_ref": projectRef, "action": action, "arguments": input,
			"expected_source": members[action], "expected_revision": rows[0]["revision"], "idempotency_key": key})
		var out struct {
			Result obj
			Error  struct{ Code string }
		}
		if json.Unmarshal(b, &out) != nil || out.Error.Code != want || want == "" && out.Result == nil {
			t.Fatalf("%s want %q got %s", action, want, b)
		}
		return out.Result
	}
	info := call(one, "directory_info", obj{}, "", "")
	if info["state"] != "unallocated" {
		t.Fatal(info)
	}
	checkCount := func(count int) {
		entries, e := os.ReadDir(filepath.Join(root, "office"))
		if e != nil || len(entries) != count {
			t.Fatal(entries, e)
		}
	}
	checkCount(0)
	call(two, "archive_directory", obj{}, "", "SUBJECT_REQUIRED")
	call(one, "write_file", obj{"path": "report.md", "content": "x", "session_id": "other"}, "", "INVALID_ARGUMENT")
	checkCount(0)
	// Two independently approved consumers for the same subject race their
	// first use. Both must receive the same binding.
	replica, _ := grant("same")
	var wg sync.WaitGroup
	errs := make(chan string, 2)
	for i, pair := range []string{one, replica} {
		wg.Go(func() {
			name := []string{"a.txt", "b.txt"}[i]
			code, b := httpCall("POST", "/api/v1/exec", pair, obj{"instance_ref": projectRef, "action": "write_file", "arguments": obj{"path": name, "content": name},
				"expected_source": members["write_file"], "expected_revision": rows[0]["revision"]})
			if code != 200 {
				errs <- string(b)
			}
		})
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
	checkCount(1)
	for _, name := range []string{"a.txt", "b.txt"} {
		if call(replica, "read_file", obj{"path": name}, "", "")["text"] != name {
			t.Fatal("lost concurrent first use")
		}
	}
	write := func(who, value string) { call(who, "write_file", obj{"path": "report.md", "content": value}, "", "") }
	write(one, "first")
	write(two, "second")
	checkCount(2)
	if call(one, "read_file", obj{"path": "report.md"}, "", "")["text"] != "first" || call(two, "read_file", obj{"path": "report.md"}, "", "")["text"] != "second" {
		t.Fatal("subject isolation failed")
	}
	readMapping := func() string { return call(one, "directory_info", obj{}, "", "")["webdav"].(obj)["href"].(string) }
	link := readMapping()
	if code, b := httpCall("GET", link+"report.md", one, nil); code != 200 || string(b) != "first" {
		t.Fatal(code, string(b))
	}
	if code, b := httpCall("PROPFIND", link, one, nil); code != 207 || !strings.Contains(string(b), "report.md") {
		t.Fatal(code, string(b))
	}
	if code, _ := httpCall("PUT", link+"report.md", one, nil); code != 405 {
		t.Fatal(code)
	}
	if code, _ := httpCall("GET", link+"report.md", two, nil); code == 200 {
		t.Fatal("mapping reused by other caller")
	}
	preview := call(one, "archive_directory", obj{}, "", "")
	call(one, "write_file", obj{"path": "another.txt", "content": "ok"}, "file-1", "")
	confirm := obj{"preview_ref": preview["preview_ref"], "confirm": true}
	call(one, "archive_directory", confirm, "archive-1", "PREVIEW_EXPIRED")
	confirm["preview_ref"] = call(one, "archive_directory", obj{}, "", "")["preview_ref"]
	archived := call(one, "archive_directory", confirm, "archive-2", "")
	call(one, "read_file", obj{"path": "report.md"}, "", "DIRECTORY_ARCHIVED")
	call(one, "start_directory", obj{}, "open", "")
	call(one, "write_file", obj{"path": "another.txt", "content": "ok"}, "file-1", "DIRECTORY_CHANGED")
	write(one, "replacement")
	if result := call(one, "archive_directory", confirm, "archive-2", ""); result["operation_id"] != archived["operation_id"] {
		t.Fatal("archive receipt changed")
	}
	old := obj{"archive_id": archived["operation_id"], "path": "report.md"}
	call(two, "read_archive", old, "", "NOT_FOUND")
	if got := call(one, "read_archive", old, "", "")["content_base64"]; got != base64.StdEncoding.EncodeToString([]byte("first")) {
		t.Fatal(got)
	}
	if code, _ := httpCall("GET", link+"report.md", one, nil); code == 200 {
		t.Fatal("retired mapping reused")
	}
	link = readMapping()
	if code, _ := httpCall("DELETE", "/api/v1/consumer/grants/"+gid, "admin-secret", nil); code != 204 {
		t.Fatal(code)
	}
	if code, _ := httpCall("GET", link+"report.md", one, nil); code == 200 {
		t.Fatal("revoked mapping still readable")
	}
	checkCount(3)
}
