package ois

import (
	"github.com/wyw-ai/loom-oi/internal/protocol"
	"strings"
	"testing"
)

func TestInstancePublicationAndMemberGrant(t *testing.T) {
	t.Setenv("READER_KEY", "read-token")
	f := testFixture(t, func(c *Config) {
		c.InstanceGrants = []InstanceGrant{{Channel: "linux-151", App: "browser", Actions: []string{"exec_command"}, Access: Access{CredentialEnv: "READER_KEY"}}, {Channel: "windows-local", App: "browser", All: true, Access: Access{CredentialEnv: "OIS_TEST_CONSUMER"}}}
	})
	linux := f.connectWithApps("linux-151", fakeApps("browser"))
	f.connectWithApps("windows-local", fakeApps("browser"))
	left, right := testRef("linux-151", "browser"), testRef("windows-local", "browser")
	scoped := f.must("GET", workspaceCatalogPath, "read-token", nil, 200)
	if !strings.Contains(scoped.raw, left) || strings.Contains(scoped.raw, right) || strings.Contains(scoped.raw, "write_stdin") {
		t.Fatalf("leaked action or sibling %s", scoped.raw)
	}
	other := f.must("GET", workspaceCatalogPath, "secret-consumer", nil, 200)
	if strings.Contains(other.raw, left) || !strings.Contains(other.raw, right) || !strings.Contains(other.raw, "write_stdin") {
		t.Fatal(other.raw)
	}
	args := map[string]any{"action": "exec_command", "instance_ref": left, "expected_source": Source{Channel: "windows-local", App: "browser", Action: "exec_command"}, "arguments": map[string]any{}}
	f.must("POST", "/api/v1/exec", "read-token", args, 409)
	args["action"] = "write_stdin"
	args["expected_source"] = Source{Channel: "linux-151", App: "browser", Action: "write_stdin"}
	f.must("POST", "/api/v1/exec", "read-token", args, 404)
	updateApps(t, linux, []protocol.AppInfo{})
	f.must("GET", "/api/v1/instances/"+left, "secret-admin", nil, 404)
	if r := f.must("GET", workspaceCatalogPath, "secret-consumer", nil, 200); !strings.Contains(r.raw, right) {
		t.Fatal("unrelated peer lost its publication")
	}
}
func TestNoSyntheticServiceOrImplicitAuthorization(t *testing.T) {
	f := testFixture(t, nil)
	f.connectWithApps("linux-151", fakeApps("unapproved"))
	r := f.must("GET", workspaceCatalogPath, "", nil, 200)
	if strings.Contains(r.raw, "unapproved") || strings.Contains(r.raw, "exec_command") {
		t.Fatal("published without grant")
	}
	for _, path := range []string{"/api/v1/services", "/api/v1/tools", "/api/v1/vmcps", "/api/v1/consumer/services", "/mcp/aggregate"} {
		f.must("GET", path, "secret-admin", nil, 404)
	}
	f.must("POST", "/api/v1/exec", "secret-consumer", map[string]any{"service": "anything", "action": "read", "arguments": map[string]any{}}, 400)
}
