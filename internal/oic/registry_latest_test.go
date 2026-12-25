package oic

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestLatestRegistryRelease(t *testing.T) {
	type row = map[string]any
	digest := strings.Repeat("a", 64)
	stable := row{
		"name": "demo", "publisher": "official", "kind": "bundle", "version": "1.10.0",
		"platform": runtime.GOOS, "arch": runtime.GOARCH, "deprecated": false,
		"url": "https://releases.example/demo.zip", "sha256": digest, "size_bytes": 123,
	}
	with := func(field string, value any) row {
		copy := maps.Clone(stable)
		copy[field] = value
		return copy
	}
	old := with("version", "1.9.12")
	deprecated := with("version", "2.0.0")
	deprecated["deprecated"] = true
	first := []any{old, deprecated, with("version", "2.0.0-rc1"), with("version", "2.0"), with("name", "demo-extended"), with("platform", "other"), with("arch", "other")}
	second := []any{stable}
	final := stable
	check := func(source, version, problem string) {
		t.Helper()
		pageOne, pageTwo, resolved := first, second, final
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/.well-known/loom-oi" {
				json.NewEncoder(w).Encode(row{"instance_id": "test", "product": "loom-oi"})
				return
			}
			var body struct {
				Action    string
				Arguments row
			}
			if r.URL.Path != "/api/v1/exec" || json.NewDecoder(r.Body).Decode(&body) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			args := body.Arguments
			var result row
			switch body.Action {
			case "search_packages":
				if args["cursor"] == nil {
					result = row{"items": pageOne, "next_cursor": "continue"}
				} else if args["cursor"] == "continue" {
					result = row{"items": pageTwo}
				}
			case "resolve_package":
				if args["version"] == nil {
					result = row{"candidates": []any{old, stable}}
				} else if args["publisher"] == "official" && args["kind"] == "bundle" && args["version"] == "1.10.0" {
					result = resolved
				}
			}
			json.NewEncoder(w).Encode(row{"result": result})
		}))
		defer server.Close()
		h := &Host{device: newDeviceState()}
		h.device.Registries["store"] = server.URL
		h.device.RegistryIDs["store"] = "test"
		h.device.RegistryBindings["store"] = registryBinding{InstanceRef: "registry", Sources: map[string]protocol.Source{
			"resolve_package": {Channel: "store", App: "registry", Action: "resolve_package"},
			"search_packages": {Channel: "store", App: "registry", Action: "search_packages"},
		}}
		var r RegistryOrigin
		_, got, err := h.resolveSource(t.Context(), "local", row{"source": source, "version": version}, &r)
		if problem != "" {
			if err == nil || !strings.Contains(err.Error(), problem) {
				t.Fatalf("expected %q, got %v", problem, err)
			}
		} else if err != nil || got != digest || r.Version != "1.10.0" || r.Publisher != "official" || r.Kind != "bundle" {
			t.Fatalf("unexpected release: %+v, %v", r, err)
		}
	}
	check("demo", "", "ambiguous")
	check("demo", "latest", "")
	check("https://releases.example/demo.zip", "latest", "requires a Registry")
	second = []any{stable, with("publisher", "other")}
	check("demo", "latest", "ambiguous")
	check("store/bundle/official/demo", "latest", "")
	second = []any{stable, with("kind", "app")}
	check("demo", "latest", "ambiguous")
	second = []any{stable, stable}
	check("demo", "latest", "ambiguous")
	second = []any{stable}
	final = with("deprecated", true)
	check("demo", "latest", "changed")
	final = with("sha256", strings.Repeat("b", 64))
	check("demo", "latest", "verifiable")
	final = with("version", "1.11.0")
	check("demo", "latest", "changed")
	first, second = []any{deprecated}, []any{}
	check("demo", "latest", "no non-deprecated")
}

func TestRegistryDiscoverySelectsOneConcreteInstance(t *testing.T) {
	type row = map[string]any
	candidate := func(id string) row {
		var actions []row
		for _, name := range []string{"resolve_package", "search_packages"} {
			actions = append(actions, row{"name": name, "source": protocol.Source{Channel: id, App: "market", Action: name}})
		}
		return row{"id": id, "package": "registry", "actions": actions}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/consumer/instances" || r.Header.Get("Loom-Expected-Instance") != "fixture" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		result := row{"instance_id": "fixture", "instances": []row{candidate("inst-b")}}
		if r.URL.Query().Get("cursor") == "" {
			unrelated := candidate("registry")
			unrelated["package"] = "demo"
			result["instances"] = []row{unrelated, candidate("inst-a")}
			result["next_cursor"] = "page2"
		}
		_ = json.NewEncoder(w).Encode(result)
	}))
	defer server.Close()
	h := &Host{}
	if _, err := h.discoverRegistry(t.Context(), "main", server.URL, "fixture"); err == nil || !strings.Contains(err.Error(), "multiple Registry") {
		t.Fatal("ambiguous discovery", err)
	}
	h.config.Management.RegistryInstances = map[string]string{"main": "inst-b"}
	binding, err := h.discoverRegistry(t.Context(), "main", server.URL, "fixture")
	if err != nil || binding.InstanceRef != "inst-b" || binding.Sources["resolve_package"].Channel != "inst-b" {
		t.Fatal(binding, err)
	}
	h.config.Management.RegistryInstances["main"] = "inst-c"
	if h.registryRefAllowed("main", binding.InstanceRef) {
		t.Fatal("accepted a stale binding after pin changed")
	}
	if _, err := h.discoverRegistry(t.Context(), "main", server.URL, "fixture"); err == nil {
		t.Fatal("missing pin must not select another instance")
	}
}
