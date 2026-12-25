package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wyw-ai/loom-oi/internal/ois"
)

// This exercises a separate OIC process, using the same install/run/restart
// commands as a user. The Rust worker and state are isolated from the source.
func TestDeviceCodeMode(t *testing.T) {
	cli, worker := os.Getenv("OIC_TEST_BINARY"), os.Getenv("OIC_TEST_CODE_MODE")
	fs := os.Getenv("OIC_TEST_FILESYSTEM")
	if cli == "" || worker == "" || fs == "" {
		t.Skip("set OIC_TEST_BINARY, OIC_TEST_CODE_MODE to executables and OIC_TEST_FILESYSTEM to the packaged filesystem app.yaml")
	}
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		t.Helper()
		name = filepath.Join(dir, name)
		if err := os.WriteFile(name, data, 0700); err != nil {
			t.Fatal(err)
		}
		return name
	}
	read := func(name string) []byte {
		t.Helper()
		b, e := os.ReadFile(name)
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	if err := os.Mkdir(filepath.Join(dir, "package"), 0700); err != nil {
		t.Fatal(err)
	}
	exe := "package/loom-code-mode"
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	write(exe, read(worker))
	app := read("../../apps/code-mode/app.yaml")
	// This administrator opts into the full program editor for this test.
	// A production executor should normally expose only execute.
	manifest := write("package/app.yaml", append(app, []byte("\nexports: {actions: [execute, save_program, get_program, list_programs, test_program, publish_program, unpublish_program, delete_program, list_executions]}\n")...))
	t.Setenv("OI_TEST_CODE_CHANNEL", "channel-key")
	t.Setenv("OI_TEST_CODE_AUTHOR", "author-key")
	t.Setenv("OI_TEST_CODE_ADMIN", "admin-secret")
	t.Setenv("OI_TEST_CODE_READ", "read-only")
	if err := os.Mkdir(filepath.Join(dir, "files"), 0700); err != nil {
		t.Fatal(err)
	}
	write("files/first.txt", []byte("first-live-file"))
	write("files/second.txt", []byte("second-live-file"))
	reader := instanceRef("canfuu-windows", "canfuu-windows", "filesystem", "filesystem")
	cfg := write("ois.yaml", []byte(`version: 1
admin: {token_env: OI_TEST_CODE_ADMIN}
server: {listen: '127.0.0.1:25100'}
channels:
  canfuu-windows:
    expected_host_id: canfuu-windows
    credential_env: OI_TEST_CODE_CHANNEL
    app_consumers:
      code-mode: {credential_env: OI_TEST_CODE_READ, instances: [`+reader+`]}
instance_grants:
  - {channel: canfuu-windows, app: filesystem, actions: [read_file], access: {credential_env: OI_TEST_CODE_READ}}
  - {channel: canfuu-windows, app: code-mode, all: true, access: {credential_env: OI_TEST_CODE_AUTHOR}}
`))
	s, e := ois.New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	server := httptest.NewTLSServer(s.Handler())
	defer server.Close()
	write("ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	config := write("oic.yaml", []byte(fmt.Sprintf(`version: 1
host: {id: canfuu-windows}
channel: {id: canfuu-windows}
ois: {url: '%s', credential_env: OI_TEST_CODE_CHANNEL, ca_file: ca.pem}
app_config:
  filesystem: {root: '%s'}
  code-mode:
    state_dir: '%s'
    approved_dependencies:
      read_pair:
        read:
          instance_ref: `+reader+`
          action: read_file
          expected_source: {channel: canfuu-windows, app: filesystem, action: read_file}
`, server.URL, filepath.ToSlash(filepath.Join(dir, "files")), filepath.ToSlash(filepath.Join(dir, "state")))))
	run := func(args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		c := exec.CommandContext(ctx, cli, append([]string{"--config", config}, args...)...)
		c.Dir = dir
		if b, err := c.CombinedOutput(); err != nil {
			t.Fatalf("oic %v failed: %v: %s", args, err, b)
		}
	}
	run("start")
	defer run("stop")
	run("install", fs)
	run("run", "filesystem")
	run("install", manifest)
	run("run", "code-mode")
	d := deviceTrial{t: t, server: server}
	request := func(method, path, token string, body any) (int, map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, err := http.NewRequest(method, server.URL+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var obj map[string]any
		if res.StatusCode != http.StatusNoContent {
			if e := json.NewDecoder(res.Body).Decode(&obj); e != nil {
				t.Fatal(e)
			}
		}
		return res.StatusCode, obj
	}
	const author = "author-key"
	svc := instanceRef("canfuu-windows", "canfuu-windows", "code-mode", "code-mode")
	const id = "read_pair"
	wait := func(name, revision string) {
		t.Helper()
		for end := time.Now().Add(12 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			status, obj := request("GET", "/api/v1/consumer/instances", author, nil)
			if status != 200 {
				continue
			}
			for _, x := range obj["instances"].([]any) {
				row := x.(map[string]any)
				if row["id"] != svc || row["ready"] != true {
					continue
				}
				for _, raw := range row["actions"].([]any) {
					a := raw.(map[string]any)
					if a["name"] == name && (revision == "" || a["action_revision"] == revision) {
						return
					}
				}
			}
		}
		t.Fatalf("catalog did not expose %s revision %s", name, revision)
	}
	denied := func(token, name string, input map[string]any) {
		t.Helper()
		status, obj := request("POST", "/api/v1/exec", token, map[string]any{"instance_ref": svc, "expected_source": map[string]any{"channel": "canfuu-windows", "app": "code-mode", "action": name}, "action": name, "arguments": input})
		if status < 400 || obj["error"] == nil {
			t.Fatalf("unexpected access to %s: %v", name, obj)
		}
	}
	call := func(token, name string, input map[string]any) map[string]any {
		t.Helper()
		return d.call(token, svc, "code-mode", name, input)
	}
	wait("save_program", "")
	schema := map[string]any{"type": "object", "properties": map[string]any{"msg": map[string]any{"type": "string"}}}
	target := map[string]any{"instance_ref": reader, "action": "read_file", "expected_source": map[string]any{"channel": "canfuu-windows", "app": "filesystem", "action": "read_file"}}
	program := map[string]any{"id": id, "code": `local pair = tools.parallel({{id="read",args={path="first.txt"}},{id="read",args={path="second.txt"}}});return {first=pair[1],second=pair[2],msg=input.msg}`, "description": "Read two allowed files", "schema": map[string]any{"input": schema, "output": map[string]any{"type": "object"}}, "dependencies": map[string]any{"read": target}}
	revision := call(author, "save_program", program)["revision"].(string)
	verify := func(result map[string]any) {
		t.Helper()
		if result["msg"] != "one" || !strings.Contains(fmt.Sprint(result["first"]), "first-live-file") || !strings.Contains(fmt.Sprint(result["second"]), "second-live-file") {
			t.Fatal(result)
		}
	}
	input := map[string]any{"msg": "one"}
	denied(author, id, input)
	published := call(author, "publish_program", map[string]any{"id": id, "revision": revision})
	if published["registration"].(map[string]any)["published"] != true {
		t.Fatal(published)
	}
	wait(id, revision)
	verify(call(author, id, input))
	run("restart")
	wait(id, revision)
	verify(call(author, id, input))
	p := d.post("/api/v1/consumer/pairings", "", map[string]any{})
	grant := d.post(p["verification_path"].(string)+"/approve", "admin-secret", map[string]any{"user_code": p["user_code"], "instances": []string{svc}})
	peer := d.post("/api/v1/consumer/pairings/"+p["id"].(string)+"/token", "", map[string]any{"device_code": p["device_code"]})["access_token"].(string)
	if len(call(peer, "list_executions", map[string]any{})["items"].([]any)) != 0 {
		t.Fatal("other caller saw private history")
	}
	if len(call(peer, "list_programs", map[string]any{})["items"].([]any)) != 0 {
		t.Fatal("program visible to another caller")
	}
	denied(peer, "get_program", map[string]any{"id": id})
	denied(peer, "unpublish_program", map[string]any{"id": id})
	denied(peer, "save_program", program)
	if status, _ := request("POST", "/api/v1/exec", peer, map[string]any{"instance_ref": reader, "action": "read_file", "arguments": map[string]any{"path": "first.txt"}}); status != 403 {
		t.Fatal("peer got filesystem access", status)
	}
	verify(call(peer, id, input))
	if r := call(peer, "list_executions", map[string]any{})["items"].([]any); len(r) != 1 || r[0].(map[string]any)["revision"] != revision || len(r[0].(map[string]any)["children"].([]any)) != 2 {
		t.Fatal(r)
	}
	if status, _ := request("DELETE", "/api/v1/consumer/grants/"+grant["grant_id"].(string), "admin-secret", nil); status != 204 {
		t.Fatal(status)
	}
	denied(peer, id, input)
	target["action"] = "write"
	program["expected_revision"] = revision
	bad := call(author, "save_program", program)["revision"]
	denied(author, "publish_program", map[string]any{"id": id, "revision": bad})
	verify(call(author, id, input))
	t.Setenv("OI_TEST_CODE_READ", "")
	blocked := call(author, id, input)
	if !strings.Contains(fmt.Sprint(blocked["first"]), "error") || !strings.Contains(fmt.Sprint(blocked["second"]), "error") {
		t.Fatal("dependency still allowed after revocation", blocked)
	}
	call(author, "unpublish_program", map[string]any{"id": id})
	denied(author, id, input)
	call(author, "delete_program", map[string]any{"id": id})
}
