package integration

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"text/template"

	"github.com/wyw-ai/loom-oi/internal/oic"
	"github.com/wyw-ai/loom-oi/internal/ois"
	"gopkg.in/yaml.v3"
)

func TestShellWaitContracts(t *testing.T) {
	check := func(name, description string, schema map[string]any) {
		t.Helper()
		props, _ := schema["properties"].(map[string]any)
		wait, _ := props["yield_time_ms"].(map[string]any)
		help, _ := wait["description"].(string)
		if wait["type"] != "integer" || wait["minimum"] != 0 || wait["maximum"] != 30000 || !strings.Contains(help, "0..30000") {
			t.Fatalf("%s wait schema: %#v", name, wait)
		}
		if strings.HasSuffix(name, "exec_command") {
			if wait["default"] != 10000 || !strings.Contains(description, strings.TrimSuffix(name, "exec_command")+"write_stdin") {
				t.Fatalf("%s needs its matching continuation tool and default wait", name)
			}
		} else if _, fixed := wait["default"]; fixed {
			t.Fatalf("%s defaults must depend on chars", name)
		}
		for _, term := range []string{"yield_time_ms", "0..30000", "session_id", `chars=""`, "exit_code"} {
			if !strings.Contains(description, term) {
				t.Fatalf("%s description lacks %q", name, term)
			}
		}
	}
	manifest, err := template.ParseFiles("../../apps/shell/app.yaml.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	for _, interpreter := range []string{"Bash", "PowerShell 7"} {
		var buf bytes.Buffer
		if err := manifest.Execute(&buf, map[string]string{"Binary": "oiapp-shell", "Interpreter": interpreter}); err != nil {
			t.Fatal(err)
		}
		var app oic.AppDefinition
		if err := yaml.Unmarshal(buf.Bytes(), &app); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"exec_command", "write_stdin"} {
			action := app.Actions[name]
			check(name, action.Description, action.InputSchema)
		}
	}
	data, err := os.ReadFile("../../examples/ois.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var example ois.Config
	if err := yaml.Unmarshal(data, &example); err != nil {
		t.Fatal(err)
	}
	for _, action := range example.Services["workbench"].Actions {
		if action.Source.App == "shell" {
			check(action.Name, action.Description, action.InputSchema)
		}
	}
}

// The standalone App distributions cannot import the project documentation.
// Check their embedded contracts and the consumer bindings at the repository boundary.
func TestOfficialAppContracts(t *testing.T) {
	base := "../../docs/spec/reference/oiapps"
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	var center ois.Config
	if err := yaml.Unmarshal(read(filepath.Join(base, "examples/ois.yaml")), &center); err != nil {
		t.Fatal(err)
	}
	exposed := make(map[string]bool)
	for _, name := range center.VMCPS["workbench"].Tools {
		if exposed[name] {
			t.Fatalf("duplicate Tool in workbench: %s", name)
		}
		exposed[name] = true
	}
	checked := 0
	for _, app := range []string{"filesystem", "browser"} {
		source := filepath.Join("../../apps", app)
		var documented, embedded any
		if err := json.Unmarshal(read(filepath.Join(base, app+".schemas.json")), &documented); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(read(filepath.Join(source, "contract/schemas.json")), &embedded); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(documented, embedded) {
			t.Fatalf("%s input/output definitions differ from the published contract", app)
		}
		var manifest, example oic.AppDefinition
		if err := yaml.Unmarshal(read(filepath.Join(source, "app.yaml")), &manifest); err != nil {
			t.Fatal(err)
		}
		if err := yaml.Unmarshal(read(filepath.Join(base, "examples", app, "app.yaml")), &example); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(manifest, example) || manifest.App.Code != app {
			t.Fatalf("%s source and example manifests differ", app)
		}
		for name, action := range manifest.Actions {
			toolName := app + "_" + name
			tool := center.Tools[toolName]
			if !exposed[toolName] || tool.Source != (ois.Source{Channel: "local-workstation", App: app, Action: name}) || !reflect.DeepEqual(tool.InputSchema, action.InputSchema) {
				t.Fatalf("%s Tool does not expose its declared Action", toolName)
			}
			checked++
		}
	}
	if checked != 25 || len(exposed) != checked || len(center.Tools) != checked {
		t.Fatalf("expected 25 bindings, got %d declared, %d tools and %d exposed", checked, len(center.Tools), len(exposed))
	}
}
