package ois

import (
	"fmt"
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestAuthorizedCatalogPagesAreSnapshotAndConsumerBound(t *testing.T) {
	f := testFixture(t, nil)
	f.connect("linux-151")
	f.s.mu.Lock()
	for i := 0; i < 201; i++ {
		f.s.state.Bindings[fmt.Sprintf("entry-%03d", i)] = instanceBinding{Actions: []BoundAction{}}
	}
	f.s.mu.Unlock()
	plain := f.must("GET", workspaceCatalogPath, "", nil, 200).data
	if len(plain["instances"].([]any)) != 201 || plain["revision"] != nil || plain["next_cursor"] != nil {
		t.Fatal("unpaged clients must receive the complete original shape")
	}
	page := f.request("GET", workspaceCatalogPath, "", nil, map[string]string{"Loom-Catalog-Limit": "100"})
	if page.status != 200 {
		t.Fatal(page.raw)
	}
	revision := page.data["revision"]
	cursor := page.data["next_cursor"].(string)
	if revision == nil || revision == "" || cursor == "" {
		t.Fatal("insufficient page metadata")
	}
	initial := f.must("GET", workspaceCatalogPath+"?limit=100", "", nil, 200)
	if initial.raw != page.raw {
		t.Fatal("header and query disagree")
	}
	path := workspaceCatalogPath + "?cursor=" + cursor
	if r := f.must("GET", path, "secret-consumer", nil, 400); r.errorCode() != "INVALID_CURSOR" {
		t.Fatal("cursor crossed grants", r.raw)
	}
	if r := f.must("GET", path, "expired", nil, 401); r.errorCode() != "UNAUTHENTICATED" {
		t.Fatal(r.raw)
	}
	// A non-authorized change must not invalidate this consumer's snapshot.
	f.s.mu.Lock()
	f.s.state.Bindings["hidden"] = instanceBinding{Access: Access{CredentialEnv: "OIS_TEST_CONSUMER"}}
	f.s.mu.Unlock()
	index := 0
	for _, count := range []int{100, 100, 1} {
		entries := page.data["instances"].([]any)
		if len(entries) != count || page.data["revision"] != revision {
			t.Fatal("unsynchronized page")
		}
		for _, raw := range entries {
			if raw.(map[string]any)["id"] != fmt.Sprintf("entry-%03d", index) {
				t.Fatal("unexpected entry", raw, index)
			}
			index++
		}
		if next, ok := page.data["next_cursor"].(string); ok {
			page = f.must("GET", workspaceCatalogPath+"?cursor="+next, "", nil, 200)
		}
	}
	if index != 201 || page.data["next_cursor"] != nil {
		t.Fatal("lost or repeated entry")
	}
	f.s.mu.Lock()
	f.s.state.Bindings["visible"] = instanceBinding{}
	f.s.mu.Unlock()
	if got := f.must("GET", path, "", nil, 409); got.errorCode() != "CATALOG_CHANGED" || got.data["instances"] != nil {
		t.Fatal(got.raw)
	}
	for _, suffix := range []string{"?limit=0", "?limit=101", "?limit=no", "?cursor=bad", "?cursor=", "?cursor=" + cursor + "x", "?limit=1&limit=2"} {
		f.must("GET", workspaceCatalogPath+suffix, "", nil, 400)
	}
}

func TestCatalogPagesRespectTransportLimit(t *testing.T) {
	f := testFixture(t, nil)
	for _, id := range []string{"large-a", "large-b"} {
		large := instanceBinding{Actions: []BoundAction{{Name: "probe", Source: Source{Channel: "linux-151", App: "probe", Action: "read"}, Description: strings.Repeat("x", protocol.MaxFrameBytes/2), InputSchema: map[string]any{"type": "object"}}}}
		f.s.mu.Lock()
		f.s.state.Bindings[id] = large
		f.s.mu.Unlock()
	}
	f.must("GET", workspaceCatalogPath, "", nil, 422)
	page := f.must("GET", workspaceCatalogPath+"?limit=100", "", nil, 200)
	for _, id := range []string{"large-a", "large-b"} {
		entries := page.data["instances"].([]any)
		if len(entries) != 1 || len(page.raw) > protocol.MaxFrameBytes || entries[0].(map[string]any)["id"] != id {
			t.Fatal("unbounded or truncated page", id)
		}
		if id == "large-a" {
			page = f.must("GET", workspaceCatalogPath+"?cursor="+page.data["next_cursor"].(string), "", nil, 200)
		}
	}
	if page.data["next_cursor"] != nil {
		t.Fatal("unexpected extra page")
	}
}
