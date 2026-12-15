package ois

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestChannelResourceRoundTripsGrantsOnline(t *testing.T) {
	ch := Channel{
		ExpectedHostID: "linux-151", CredentialEnv: "OIS_TEST_LINUX",
		ManagedApps: []string{"bash"}, DelegateActions: []string{"bash.exec_command"},
		ManagementActions: []string{"install_app"}, PublishServices: []string{"terminal"},
		ManagementCredentialEnv: "OIS_TEST_ADMIN", PublishCredentialEnv: "OIS_TEST_CONSUMER",
		AppConsumers: map[string]AppConsumer{"bash": {Services: []string{"workbench"}, CredentialEnv: "OIS_TEST_CONSUMER"}},
	}
	f := testFixture(t, func(c *Config) { c.Channels["linux-151"] = ch })
	f.connect("linux-151")
	const path = "/api/v1/channels/linux-151"
	check := func(r reply) {
		t.Helper()
		var stored Channel
		if strings.Contains(r.raw, "secret-") || json.Unmarshal([]byte(r.raw), &stored) != nil ||
			!reflect.DeepEqual(ch, stored) || r.data["id"] != "linux-151" || r.data["online"] != true {
			t.Fatalf("incorrect channel response: %s", r.raw)
		}
	}
	r := f.must("GET", path, "secret-admin", nil, 200)
	check(r)
	ch.Description = "updated"
	r.data["description"], r.data["online"] = ch.Description, false
	check(f.must("PUT", path, "secret-admin", r.data, 200))
	check(f.must("GET", path, "secret-admin", nil, 200))
	r.data["id"] = "other"
	f.must("PUT", path, "secret-admin", r.data, 400)
	r.data["id"] = "linux-151"
	delete(r.data, "publish_services")
	f.must("PUT", path, "secret-admin", r.data, 409)
	check(f.must("GET", path, "secret-admin", nil, 200))
}
