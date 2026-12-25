package ois

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/wyw-ai/loom-oi/internal/oic"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

const (
	invitePath     = "/api/v1/host/invitations"
	inviteIssuer   = "dedicated-issuer"
	inviteConsumer = "device-consumer"
	inviteSubject  = "tenant:abc/user-1"
)

func invitationFixture(t *testing.T, localCore bool) *fixture {
	t.Helper()
	t.Setenv("OIS_JOIN_TEST", inviteIssuer)
	t.Setenv("OIS_ACCESS_TEST", inviteConsumer)
	return testFixture(t, func(c *Config) {
		c.DeviceInvites = &DeviceInviteConfig{
			IssuerEnv: "OIS_JOIN_TEST", ConsumerEnv: "OIS_ACCESS_TEST",
			ManagedApp: "workspace-manager", Capability: projectCapability,
		}
		if localCore {
			c.Core = &CoreConfig{Local: true, Realm: "local", Endpoint: "ois"}
		}
	})
}

func TestDeviceInvitePolicy(t *testing.T) {
	req := map[string]string{"subject": inviteSubject}
	testFixture(t, nil).must("POST", invitePath, "", req, 404)
	f := invitationFixture(t, false)
	for _, token := range []string{"", "secret-admin", inviteConsumer} {
		f.must("POST", invitePath, token, req, 401)
	}
	for _, body := range []map[string]string{{}, {"subject": " "}, {"subject": strings.Repeat("x", 257)}, {"subject": inviteSubject, "host_id": "linux-151"}} {
		f.must("POST", invitePath, inviteIssuer, body, 400)
	}
	f.must("GET", "/api/v1/channels", inviteIssuer, nil, 403)
	f.must("GET", "/api/v1/consumer/instances", inviteIssuer, nil, 403)
	r := httptest.NewRequest("POST", "http://remote.example"+invitePath, strings.NewReader(`{"subject":"recipient"}`))
	r.Header.Set("Authorization", "Bearer "+inviteIssuer)
	w := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatalf("remote HTTP invitation = %d", w.Code)
	}
	for _, value := range []string{"", "secret-admin", inviteConsumer, "two words"} {
		t.Setenv("OIS_JOIN_TEST", value)
		if _, err := ReadConfig(f.config); err == nil {
			t.Fatal("invalid or shared issuer credential accepted")
		}
	}
}

func TestDeviceInviteExchange(t *testing.T) {
	f := invitationFixture(t, false)
	start := time.Now()
	issue := func() map[string]any {
		return f.must("POST", invitePath, inviteIssuer, map[string]string{"subject": inviteSubject}, 201).data
	}
	a, b := issue(), issue()
	for _, key := range []string{"host_id", "pairing_id", "poll_token"} {
		if a[key] == b[key] || a[key] == "" {
			t.Fatalf("invitation did not generate a fresh %s", key)
		}
	}
	exp, err := time.Parse(time.RFC3339, a["expires_at"].(string))
	if err != nil || exp.Before(start.Add(10*time.Minute)) || exp.After(time.Now().Add(10*time.Minute)) || a["instance_id"] != f.s.state.InstanceID {
		t.Fatal("unexpected invitation lifetime or instance")
	}
	path := "/api/v1/host/pairings/" + a["pairing_id"].(string) + "/exchange"
	f.must("POST", path, "", map[string]any{"poll_token": b["poll_token"]}, 410)
	// Use the existing connect --invite path directly with the public URL.
	a["url"] = f.http.URL
	raw, _ := json.Marshal(a)
	dir := t.TempDir()
	file := filepath.Join(dir, "invite.json")
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if changed, err := oic.Pair(t.Context(), filepath.Join(dir, "oic.yaml"), "", oic.PairOptions{Invite: file, NonInteractive: true}); err != nil || !changed {
		t.Fatalf("connect --invite failed: %v", err)
	}
	f.must("POST", path, "", map[string]any{"poll_token": a["poll_token"]}, 410)
	f.s.mu.Lock()
	f.s.hostPairings[b["pairing_id"].(string)].Expires = start
	f.s.mu.Unlock()
	f.must("POST", "/api/v1/host/pairings/"+b["pairing_id"].(string)+"/exchange", "", map[string]any{"poll_token": b["poll_token"]}, 410)
}

func TestDeviceEnrollmentPublication(t *testing.T) {
	for _, mode := range []string{"file", "sqlite"} {
		t.Run(mode, func(t *testing.T) {
			testDevicePublication(t, invitationFixture(t, mode == "sqlite"))
		})
	}
}

func testDevicePublication(t *testing.T, f *fixture) {
	const manager = "workspace-manager"
	const project = manager + "-one"
	const catalog = "/api/v1/consumer/instances"
	a := f.must("POST", invitePath, inviteIssuer, map[string]string{"subject": inviteSubject}, 201).data
	host := a["host_id"].(string)
	exchange := "/api/v1/host/pairings/" + a["pairing_id"].(string) + "/exchange"
	poll := map[string]any{"poll_token": a["poll_token"]}
	device := f.must("POST", exchange, "", poll, 200).data
	key := device["token"].(string)
	managerApp := fakeApps(manager)[0]
	managerApp.Exports = &protocol.AppExports{Name: manager, Actions: []string{"exec_command"}}
	managerApp.Metadata = map[string]any{"capabilities": []string{projectCapability}, "enrollment_subject": "fake"}
	projectInfo := protocol.Publication{
		ID: project, Revision: "r1", Members: []protocol.PublishedMember{{Name: "read", App: "files", Action: "exec_command"}},
		Metadata: map[string]any{"workspace_id": "one", "manager_ref": manager, "capabilities": []string{projectCapability}, "enrollment_subject": "fake"},
	}
	other, wrong, management := projectInfo, projectInfo, projectInfo
	other.ID = manager + "-two"
	wrong.ID, wrong.Metadata = manager+"-different", map[string]any{"workspace_id": "other", "manager_ref": manager, "capabilities": []string{"other"}}
	management.ID = manager + "-unsafe"
	management.Members = []protocol.PublishedMember{{Name: "admin", App: manager, Action: "exec_command"}}
	legacy := fakeApps("legacy")[0]
	legacy.Workspace, legacy.Package = &protocol.WorkspaceRole{Role: "manager"}, "workspace"
	legacy.Actions[0].Name = "create_workspace"
	dial := func() *websocket.Conn {
		t.Helper()
		c := f.dial(host, host, key)
		if frame := readTestFrame(t, c); frame.Type != "bound" {
			t.Fatal(frame)
		}
		return c
	}
	c := dial()
	register := func(pubs ...protocol.Publication) {
		t.Helper()
		managerApp.Publications = pubs
		apps := []protocol.AppInfo{managerApp, fakeApps("files")[0], legacy}
		if err := c.WriteJSON(protocol.Frame{Type: "register", Apps: apps}); err != nil {
			t.Fatal(err)
		}
		if frame := readTestFrame(t, c); frame.Type != "registered" {
			t.Fatal(frame)
		}
	}
	check := func(expected bool) {
		t.Helper()
		r := f.must("GET", catalog, inviteConsumer, nil, 200)
		rows := r.data["instances"].([]any)
		if !expected {
			if len(rows) != 0 {
				t.Fatalf("unapproved access: %s", r.raw)
			}
			return
		}
		if len(rows) != 1 {
			t.Fatalf("expected one aggregate, got %s", r.raw)
		}
		row := rows[0].(map[string]any)
		if row["id"] != project || row["host_id"] != host || row["ready"] != true ||
			row["metadata"].(map[string]any)["enrollment_subject"] != inviteSubject || len(row["actions"].([]any)) != 1 {
			t.Fatal(r.raw)
		}
	}
	check(false)
	register(wrong, management, projectInfo, other)
	check(true)
	f.must("GET", "/api/v1/instances/"+managerID(host), "secret-admin", nil, 404)
	for _, id := range []string{manager, wrong.ID, management.ID, other.ID} {
		body := map[string]any{"instance_ref": id, "action": "read", "arguments": map[string]any{}}
		f.must("POST", "/api/v1/exec", inviteConsumer, body, 401)
		if strings.Contains(f.must("GET", "/api/v1/instances/"+id, "secret-admin", nil, 200).raw, "enrollment_subject") {
			t.Fatal("accepted forged enrollment metadata")
		}
	}
	register(other) // withdrawal must not transfer the invitation
	check(false)
	f.s.Close()
	f.http.Close()
	s, err := New(f.config)
	if err != nil {
		t.Fatal(err)
	}
	f = &fixture{t: t, s: s, http: httptest.NewServer(s.Handler()), config: f.config}
	t.Cleanup(func() { s.Close(); f.http.Close() })
	f.must("POST", exchange, "", poll, 410)
	c = dial()
	register(other)
	check(false)
	s.mu.RLock()
	second := hostPublication{Host: "second", Channel: "second", App: manager, Aggregate: true}
	alias := managedInstanceRef(s.state, s.state.Channels[host], nil, project, second)
	s.mu.RUnlock()
	if alias != project+"--second" {
		t.Fatalf("another device took the enrolled name during withdrawal: %s", alias)
	}
	expanded := projectInfo
	expanded.Members = append(expanded.Members, protocol.PublishedMember{Name: "write", App: "files", Action: "write_stdin"})
	register(expanded)
	check(false)
	changed := projectInfo
	changed.Revision = "r2"
	register(changed)
	check(false)
	register(other, projectInfo)
	check(true)
	body := map[string]any{
		"instance_ref": project, "action": "read", "arguments": map[string]any{},
		"expected_source":   Source{Channel: host, App: "files", Action: "exec_command"},
		"expected_revision": projectInfo.Revision,
	}
	result := make(chan reply, 1)
	go func() { result <- f.request("POST", "/api/v1/exec", inviteConsumer, body, nil) }()
	call := readTestFrame(t, c)
	if call.Type != "invoke" || call.App != "files" || call.Context.InstanceRef != project {
		t.Fatal(call)
	}
	if err := c.WriteJSON(protocol.ResultFrame(call.CallID, true)); err != nil {
		t.Fatal(err)
	}
	if r := awaitReply(t, result); r.status != 200 {
		t.Fatal(r.raw)
	}
}
