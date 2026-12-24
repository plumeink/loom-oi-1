package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/oic"
)

func TestAppManagementConsentAndIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "oic.yaml")
	const body = `version: 1
host: {id: test-device}
channel: {id: test-device}
ois:
  url: https://site.invalid
  instance_id: site
  credential_file: channel.key
connections:
  other:
    url: https://other.invalid
    instance_id: other
    channel_id: test-device
    credential_file: another.key
`
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(answer, mode string, flags ...string) error {
		args := []string{"--config", path, "app-management", mode, "--connection", "default"}
		c, err := parse(append(args, flags...))
		if err != nil {
			return err
		}
		var out bytes.Buffer
		err = c.appManagement(strings.NewReader(answer), &out, io.Discard)
		if err == nil && (!json.Valid(out.Bytes()) || strings.Contains(out.String(), "channel.key")) {
			t.Fatal(out.String())
		}
		return err
	}
	for _, flags := range [][]string{
		{"--expect-host", "other", "--publisher", "site"},
		{"--expect-instance", "other", "--publisher", "site"},
		{"--publisher", "site", "--delegate", "../unrelated"},
		{"--publisher", "site", "--workspace-root", filepath.Dir(path)},
		{"--delegate", "test"},
	} {
		if run("yes\n", "enable", flags...) == nil {
			t.Fatalf("accepted %v", flags)
		}
	}
	if run("\n", "enable", "--publisher", "site") == nil {
		t.Fatal("implicit approval")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != body {
		t.Fatal("changed config without approval")
	}
	dir := t.TempDir()
	if err := run("y\n", "enable", "--publisher", "site", "--expect-host", "test-device", "--expect-instance", "site", "--delegate", "code-mode,bundle:workspace", "--workspace-root", dir); err != nil {
		t.Fatal(err)
	}
	read := func(name string) *oic.AppManagementGrant {
		t.Helper()
		_, profile, err := oic.AppManagementTarget(path, name)
		if err != nil {
			t.Fatal(err)
		}
		if len(profile.Management) != 0 {
			t.Fatal("inherited general OIC management privileges")
		}
		return profile.AppManagement
	}
	grant := read("default")
	if grant == nil || grant.Publisher != "site" || !slices.Equal(grant.Delegate, []string{"code-mode", "bundle:workspace"}) || grant.WorkspaceRoot == "" || read("other") != nil {
		t.Fatal("bad connection grant", grant)
	}
	if err := run("", "disable"); err != nil || read("default") != nil {
		t.Fatal("failed to revoke", err)
	}
}
