package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Exercise the release as a user would, including the actual detached process,
// worker startup and publication over TLS. Supply a built Workspace release.
func TestJoinWorkspaceCLI(t *testing.T) {
	bundle := os.Getenv("OIC_TEST_WORKSPACE_BUNDLE")
	if bundle == "" {
		t.Skip("set OIC_TEST_WORKSPACE_BUNDLE to a release bundle.yaml")
	}
	binary := filepath.Join(filepath.Dir(filepath.Dir(bundle)), "oic")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	if _, err := os.Stat(binary); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode                        string
		write, shell, skills, login bool
	}{
		{mode: "readonly"},
		{mode: "writable", write: true},
		{mode: "optional", shell: true, skills: true, login: true},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			const token = "consumer-test"
			t.Setenv("OI_TEST_ISSUER", "issuer-test")
			t.Setenv("OI_TEST_CONSUMER", token)
			d, ca := testOIS(t, "device_invites: {issuer_env: OI_TEST_ISSUER, consumer_env: OI_TEST_CONSUMER, managed_app: workspace-manager, capability: loom.workspace.v1}\n")
			dir := t.TempDir()
			for _, key := range []string{"APPDATA", "XDG_CONFIG_HOME", "HOME", "USERPROFILE"} {
				t.Setenv(key, dir)
			}
			root := filepath.Join(dir, "我的 项目")
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "probe.txt"), []byte("in project"), 0600); err != nil {
				t.Fatal(err)
			}
			config := filepath.Join(dir, "device", "oic.yaml")
			invite := filepath.Join(dir, "invite.json")
			p := d.post("/api/v1/host/invitations", "issuer-test", map[string]any{"subject": "project-owner"})
			host := p["host_id"].(string)
			p["url"] = d.server.URL
			raw, _ := json.Marshal(p)
			if err := os.WriteFile(invite, raw, 0600); err != nil {
				t.Fatal(err)
			}
			cli := func(args ...string) *exec.Cmd {
				ctx, cancel := context.WithTimeout(context.Background(), 70*time.Second)
				t.Cleanup(cancel)
				return exec.CommandContext(ctx, binary, append([]string{"--config", config}, args...)...)
			}
			defer func() {
				if out, err := cli("stop").CombinedOutput(); err != nil {
					t.Errorf("stop: %v %s", err, out)
				}
			}()
			join := func() string {
				t.Helper()
				cmd := cli("join", "--invite", invite, "--bundle", bundle, "--ca-file", ca)
				// root, name, write, shell, skills, login, confirmation
				answer := func(enabled bool) string {
					if enabled {
						return "y"
					}
					return ""
				}
				cmd.Stdin = strings.NewReader(strings.Join([]string{root, "工作 电脑", answer(tc.write), answer(tc.shell), answer(tc.skills), answer(tc.login), "y", ""}, "\r\n"))
				var progress bytes.Buffer
				cmd.Stderr = &progress
				out, err := cmd.Output()
				if bytes.Contains(append(out, progress.Bytes()...), []byte(p["poll_token"].(string))) {
					t.Fatal("printed private invitation")
				}
				if err != nil {
					t.Fatalf("join: %v %s", err, progress.String())
				}
				var reply map[string]any
				if json.Unmarshal(out, &reply) != nil || reply["name"] != "工作 电脑" || reply["host_id"] != host || reply["read_only"] != !tc.write || reply["autostart"] != tc.login {
					t.Fatalf("unexpected response: %s", out)
				}
				return reply["workspace_id"].(string)
			}
			id := join()
			if again := join(); again != id {
				t.Fatal("retry replaced the workspace")
			}
			if runtime.GOOS == "windows" {
				hooks, err := filepath.Glob(filepath.Join(dir, "Microsoft", "Windows", "Start Menu", "Programs", "Startup", "loom-oic-*.cmd"))
				if err != nil || (len(hooks) == 1) != tc.login || len(hooks) > 1 {
					t.Fatal("unexpected login hooks", hooks, err)
				}
			}
			svc := "workspace-manager-" + id
			check := func() {
				t.Helper()
				var rows []map[string]any
				for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
					rows = d.catalog(token)
					if len(rows) == 1 && rows[0]["ready"] == true {
						break
					}
				}
				if len(rows) != 1 || rows[0]["ready"] != true || rows[0]["name"] != "工作 电脑" {
					t.Fatal(rows)
				}
				row := rows[0]
				if row["id"] != svc || row["metadata"].(map[string]any)["enrollment_subject"] != "project-owner" {
					t.Fatal("wrong device enrollment", row)
				}
				actions := map[string]any{}
				for _, v := range row["actions"].([]any) {
					member := v.(map[string]any)
					actions[member["name"].(string)] = member["source"]
				}
				for name, want := range map[string]bool{
					"exec_command": tc.shell, "write_stdin": tc.shell, "list_skills": tc.skills, "read_skill": tc.skills,
					"write_file": tc.write, "edit_file": tc.write, "read_file": true,
				} {
					if (actions[name] != nil) != want {
						t.Fatal("wrong permissions", actions)
					}
				}
				call := func(name string, args map[string]any) map[string]any {
					t.Helper()
					v := d.post("/api/v1/exec", token, map[string]any{"instance_ref": svc, "action": name, "arguments": args, "expected_source": actions[name], "expected_revision": row["revision"]})
					result, ok := v["result"].(map[string]any)
					if !ok {
						t.Fatalf("%s failed: %v", name, v["error"])
					}
					return result
				}
				if got := call("read_file", map[string]any{"path": "probe.txt"})["text"]; got != "in project" {
					t.Fatal(got)
				}
				if tc.write {
					call("write_file", map[string]any{"path": "new.txt", "content": "written"})
					path := filepath.Join(root, "new.txt")
					if b, err := os.ReadFile(path); err != nil || string(b) != "written" {
						t.Fatal(string(b), err)
					}
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}
			}
			check()
			if err := os.Remove(invite); err != nil {
				t.Fatal(err)
			}
			if out, err := cli("restart").CombinedOutput(); err != nil {
				t.Fatalf("restart: %v %s", err, out)
			}
			check()
		})
	}
}
