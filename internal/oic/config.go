// Package oic hosts applications without interpreting their business actions.
package oic

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/wyw-ai/loom-oi/apps/workspace"
	"github.com/wyw-ai/loom-oi/internal/protocol"
	"gopkg.in/yaml.v3"
)

type Config struct {
	Version int `yaml:"version" json:"version"`
	Host    struct {
		ID   string `yaml:"id" json:"id"`
		Name string `yaml:"name" json:"name"`
	} `yaml:"host" json:"host"`
	Channel struct {
		ID string `yaml:"id" json:"id"`
	} `yaml:"channel" json:"channel"`
	OIS              ConnectionConfig                `yaml:"ois" json:"ois"`
	Connections      map[string]ConnectionConfig     `yaml:"connections,omitempty" json:"connections,omitempty"`
	Management       ManagementConfig                `yaml:"management,omitempty" json:"management,omitempty"`
	LocalOnly        bool                            `yaml:"local_only,omitempty" json:"local_only,omitempty"`
	StateDir         string                          `yaml:"state_dir" json:"state_dir"`
	AppConfig        map[string]map[string]any       `yaml:"app_config" json:"app_config,omitempty"`
	WorkspaceRoles   map[string]WorkspaceDeclaration `yaml:"workspace_roles" json:"workspace_roles,omitempty"`
	WorkspaceManager *workspace.Config               `yaml:"workspace_manager" json:"workspace_manager,omitempty"`
}

type AppDefinition struct {
	Version int `yaml:"version" json:"version"`
	App     struct {
		Code     string `yaml:"code" json:"code"`
		Version  string `yaml:"version,omitempty" json:"version,omitempty"`
		Platform string `yaml:"platform,omitempty" json:"platform,omitempty"`
		Arch     string `yaml:"arch,omitempty" json:"arch,omitempty"`
	} `yaml:"app" json:"app"`
	Exports   *protocol.AppExports        `yaml:"exports,omitempty" json:"exports,omitempty"`
	Metadata  map[string]any              `yaml:"metadata,omitempty" json:"metadata,omitempty"`
	Runtime   map[string]any              `yaml:"runtime" json:"runtime,omitempty"`
	Actions   map[string]ActionDefinition `yaml:"actions" json:"actions"`
	Events    map[string]EventDefinition  `yaml:"events,omitempty" json:"events,omitempty"`
	Workspace *WorkspacePackage           `yaml:"workspace,omitempty" json:"workspace,omitempty"`
}

// WorkspacePackage opts an installed App into Host-managed instances.
// Only the listed actions are exported. The Host owns the root setting.
type WorkspacePackage struct {
	ScopeProtocol string   `yaml:"scope_protocol,omitempty" json:"scope_protocol,omitempty"`
	RootField     string   `yaml:"root_field" json:"root_field"`
	Role          string   `yaml:"role" json:"role,omitempty"`
	Version       string   `yaml:"version" json:"version,omitempty"`
	Actions       []string `yaml:"actions" json:"actions"`
}

type EventDefinition struct {
	Description string         `yaml:"description,omitempty" json:"description,omitempty"`
	Schema      map[string]any `yaml:"payload_schema,omitempty" json:"payload_schema,omitempty"`
}

type ActionDefinition struct {
	Description  string            `yaml:"description" json:"description"`
	InputSchema  map[string]any    `yaml:"input_schema" json:"input_schema"`
	InputMapping map[string]string `yaml:"input_mapping" json:"input_mapping,omitempty"`
	Handler      string            `yaml:"handler" json:"handler"`
	ResultFormat string            `yaml:"result_format,omitempty" json:"result_format,omitempty"`
	Runtime      map[string]any    `yaml:"runtime" json:"runtime,omitempty"`
}

type runtimeSpec struct {
	command []string
	key     string
	formats map[string]bool
}
type appSpec struct {
	definition      AppDefinition
	path, dir, hash string
	runtimes        map[string]runtimeSpec
	actionRuntime   map[string]string
}

func readConfig(path string) (Config, string, error) {
	var c Config
	abs, err := filepath.Abs(path)
	if err != nil {
		return c, "", err
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		return c, "", err
	}
	if err = yaml.Unmarshal(b, &c); err != nil {
		return c, "", err
	}
	if c.Version != 1 || c.Host.ID == "" || (!c.LocalOnly && (c.Channel.ID == "" || c.OIS.URL == "")) {
		return c, "", fmt.Errorf("version 1, host.id, channel.id and ois.url are required")
	}
	if err := validateWorkspaceRoles(c.WorkspaceRoles); err != nil {
		return c, "", err
	}
	if _, _, err := connectionEndpoint(c.OIS.URL, c.OIS.CAFile); !c.LocalOnly && err != nil {
		return c, "", err
	}
	base := filepath.Dir(abs)
	if c.OIS.CredentialFile != "" {
		if c.OIS.CredentialEnv != "" {
			return c, "", fmt.Errorf("choose a credential file or environment reference, not both")
		}
		c.OIS.CredentialFile = resolvePath(base, c.OIS.CredentialFile)
	}
	if c.StateDir == "" {
		c.StateDir = ".oic"
	}
	c.StateDir = resolvePath(base, c.StateDir)
	if m := c.WorkspaceManager; m != nil {
		if m.LegacyProject != "" && (!projectID.MatchString(m.LegacyProject) || m.Default == nil) {
			return c, "", fmt.Errorf("workspace_manager.legacy_project needs a valid project and default")
		}
		for _, paths := range []map[string]string{m.Environments, m.Packages} {
			for key, path := range paths {
				if !projectID.MatchString(key) || strings.TrimSpace(path) == "" {
					return c, "", fmt.Errorf("invalid workspace_manager path for %q", key)
				}
				paths[key] = resolvePath(base, path)
			}
		}
	}
	if c.OIS.CAFile != "" {
		c.OIS.CAFile = resolvePath(base, c.OIS.CAFile)
	}
	if err := c.validateProfiles(base); err != nil {
		return c, "", err
	}
	return c, abs, nil
}

func resolvePath(base, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(base, path)
}

func readApp(path string, localConfig map[string]map[string]any) (*appSpec, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		return nil, err
	}
	var d AppDefinition
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("app YAML: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("App YAML must contain exactly one document")
	}
	if strings.TrimSpace(d.App.Code) == "" || (d.Version != 1 && d.Version != 2) || d.Version == 1 && (len(d.Actions) == 0 || len(d.Events) > 0) {
		return nil, fmt.Errorf("App requires app.code and either a v1 Action or a v2 worker")
	}
	for name, event := range d.Events {
		if !projectID.MatchString(name) || (event.Schema != nil && validateSchema(event.Schema, true) != nil) {
			return nil, fmt.Errorf("invalid event declaration %q", name)
		}
	}
	if d.App.Code == "oic" {
		return nil, fmt.Errorf("oic is reserved for the host management App")
	}
	if d.Exports != nil {
		d.Exports.Name = d.App.Code
	}
	if err := validatePublication(d.Exports, d.Actions); err != nil {
		return nil, err
	}
	s := &appSpec{definition: d, path: abs, dir: filepath.Dir(abs), runtimes: map[string]runtimeSpec{}, actionRuntime: map[string]string{}}
	for name, a := range d.Actions {
		if strings.TrimSpace(name) == "" || strings.TrimSpace(a.Description) == "" {
			return nil, fmt.Errorf("each Action requires a name and description")
		}
		if err := validateSchema(a.InputSchema, true); err != nil {
			return nil, fmt.Errorf("action %s: %w", name, err)
		}
		if a.ResultFormat != "" && a.ResultFormat != protocol.FormatJSON && a.ResultFormat != protocol.FormatContent {
			return nil, fmt.Errorf("action %s: unsupported result_format %q", name, a.ResultFormat)
		}
		if a.Handler == "" {
			a.Handler = name
		}
		for dest, src := range a.InputMapping {
			if dest == "" || src == "" {
				return nil, fmt.Errorf("action %s: input_mapping names must not be empty", name)
			}
		}
		d.Actions[name] = a
		effective := map[string]any{}
		for k, v := range d.Runtime {
			effective[k] = v
		}
		for k, v := range a.Runtime {
			effective[k] = v
		}
		key := "root"
		if len(a.Runtime) != 0 {
			key = "action:" + name
		}
		command, err := commandArray(effective["command"])
		if err != nil {
			return nil, fmt.Errorf("action %s runtime: %w", name, err)
		}
		rt := s.runtimes[key]
		if rt.formats == nil {
			rt = runtimeSpec{command: command, key: key, formats: map[string]bool{}}
		}
		format := a.ResultFormat
		if format == "" {
			format = protocol.FormatJSON
		}
		rt.formats[format] = true
		s.runtimes[key] = rt
		s.actionRuntime[name] = key
	}
	if d.Version == 2 && (len(d.Actions) == 0 || d.Runtime["command"] != nil) {
		if _, ok := s.runtimes["root"]; !ok {
			command, err := commandArray(d.Runtime["command"])
			if err != nil {
				return nil, fmt.Errorf("v2 root runtime: %w", err)
			}
			s.runtimes["root"] = runtimeSpec{command: command, key: "root", formats: map[string]bool{protocol.FormatJSON: true}}
		}
	}
	s.definition = d
	// Identity is based on parsed definitions, location and local configuration,
	// so whitespace-only YAML edits do not restart a live application.
	canonical, err := json.Marshal(struct {
		Definition AppDefinition
		Directory  string
		Config     map[string]any
	}{d, s.dir, localConfig[d.App.Code]})
	if err != nil {
		return nil, fmt.Errorf("app contains non-JSON data: %w", err)
	}
	sum := sha256.Sum256(canonical)
	s.hash = hex.EncodeToString(sum[:])
	return s, nil
}

func commandArray(v any) ([]string, error) {
	items, ok := v.([]any)
	if !ok || len(items) == 0 {
		return nil, fmt.Errorf("command must be a non-empty string array")
	}
	command := make([]string, len(items))
	for i, v := range items {
		str, ok := v.(string)
		if !ok || (i == 0 && str == "") {
			return nil, fmt.Errorf("command entries must be strings and program must not be empty")
		}
		command[i] = str
	}
	return command, nil
}
