package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRestrictedReadOnlyDirectory(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer private" {
			t.Error("wrong management credential")
		}
		if r.URL.Path == "/api/v1/actions" {
			json.NewEncoder(w).Encode(object{"items": []object{
				{"host_id": "a", "channel": "ca", "app": "skills", "action": "read_skill"},
				{"host_id": "b", "channel": "cb", "app": "skills", "action": "read_skill"},
				{"host_id": "a", "channel": "ca", "app": "skills", "action": "unused"},
			}})
			return
		}
		if r.Method != http.MethodGet {
			t.Error("expected a read-only request")
		}
		visible := object{"id": "owned", "access": object{"credential_env": "PRIVATE"}, "metadata": object{"enrollment_subject": "OWNER"}, "actions": []object{{"name": "read", "source": source{"ca", "skills", "read_skill"}, "description": "Read a skill"}}}
		switch r.URL.Path {
		case "/api/v1/instances":
			json.NewEncoder(w).Encode(object{"items": []object{visible, {"id": "private"}}})
			return
		case "/api/v1/instances/owned":
			json.NewEncoder(w).Encode(visible)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("private\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c := caller{"manage", "consumer:manage:TOKEN"}
	rule := accessRule{c.InstanceRef, c.Identity, []string{"a"}, []source{{"ca", "skills", "read_skill"}}, []string{"owned"}}
	cfg, _ := json.Marshal(object{"base_url": server.URL, "admin_token_file": tokenFile, "allowed_callers": []accessRule{rule}})
	m, err := configure(cfg)
	if err != nil {
		t.Fatal(err)
	}
	request := func(as caller, name string, args object) (any, error) {
		raw, _ := json.Marshal(args)
		return m.call(context.Background(), as, name, raw)
	}
	rows, err := request(c, "list_actions", object{})
	if err != nil {
		t.Fatal(err)
	}
	items := rows.(object)["items"].([]object)
	if len(items) != 1 || items[0]["source"] != (source{"ca", "skills", "read_skill"}) {
		t.Fatal(items)
	}
	rows, err = request(c, "list_instances", object{})
	if err != nil {
		t.Fatal(err)
	}
	items = rows.(object)["items"].([]object)
	if len(items) != 1 || items[0]["instance_ref"] != "owned" || items[0]["access"] != nil || items[0]["metadata"] != nil {
		t.Fatal(items)
	}
	detail, err := request(c, "get_instance", object{"instance_ref": "owned"})
	if err != nil {
		t.Fatal(err)
	}
	if detail.(object)["actions"].([]object)[0]["description"] != "Read a skill" || detail.(object)["access"] != nil || detail.(object)["metadata"] != nil {
		t.Fatal(detail)
	}
	before := calls
	for _, tc := range []struct {
		act  string
		args object
	}{
		{"get_instance", object{"instance_ref": "another"}},
		{"get_instance", object{"instance_ref": "../outside"}},
		{"list_apps", object{"host_id": "b"}},
		{"list_instances", object{"identity": "spoof"}},
		{"delete_instance", object{"instance_ref": "owned"}},
	} {
		if _, err := request(c, tc.act, tc.args); err == nil {
			t.Fatal("unexpected success", tc)
		}
	}
	if _, err := request(caller{"other", c.Identity}, "list_instances", object{}); err == nil {
		t.Fatal("mismatched instance")
	}
	if calls != before {
		t.Fatal("out of scope HTTP request")
	}
}

func TestManagementUpstreamDoesNotForwardTokenOrDiagnostics(t *testing.T) {
	secret := "test-management-credential"
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("management request followed a redirection")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer other.Close()
	ois := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/hosts":
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		default:
			w.WriteHeader(http.StatusBadGateway)
			json.NewEncoder(w).Encode(object{"error": object{"code": "PROXY_ERROR", "message": r.Header.Get("Authorization")}})
		}
	}))
	defer ois.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(secret), 0600); err != nil {
		t.Fatal(err)
	}
	c := caller{"catalog", "consumer:catalog:READ"}
	cfg, _ := json.Marshal(object{"base_url": ois.URL, "admin_token_file": tokenFile, "allowed_callers": []object{{"instance_ref": c.InstanceRef, "identity": c.Identity}}})
	m, err := configure(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"list_hosts", "list_instances"} {
		if _, err := m.call(context.Background(), c, action, json.RawMessage("{}")); err == nil || strings.Contains(err.Error(), secret) {
			t.Fatal("expected a sanitized management error")
		}
	}
}
