// Package protocol defines the business-neutral messages shared by OIS, OIC,
// and independently hosted applications.
package protocol

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

const Version = 1
const MCPVersion = "2025-11-25"
const MaxFrameBytes = 1 << 20

type Error struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

func (e *Error) Error() string        { return e.Code + ": " + e.Message }
func Err(code, message string) *Error { return &Error{Code: code, Message: message} }

// ToolDescriptor is discoverable metadata for a delegated invocation. It is
// never a credential or a replacement for checking the live parent grant.
type ToolDescriptor struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"input_schema"`
}

// Subject is added by the authorizing server, never decoded from tool input.
// Issuer includes the deployment. The principal is independent of the subject.
type Subject struct {
	Host        string   `json:"host"`
	Issuer      string   `json:"issuer"`
	Namespace   string   `json:"namespace"`
	Kind        string   `json:"kind"`
	ID          string   `json:"id"`
	Principal   string   `json:"principal"`
	InstanceRef string   `json:"instance_ref"`
	Actions     []string `json:"actions"`
	Expires     int64    `json:"expires_at_ms"`
}

type Context struct {
	Subject *Subject `json:"subject,omitempty"`
	// Scope is supplied exclusively by a Host-local instance owner.
	Scope           *map[string]string `json:"scope,omitempty"`
	ExecutionGrant  *ExecutionGrant    `json:"execution_grant,omitempty"`
	Tools           *[]ToolDescriptor  `json:"tools,omitempty"`
	BindingRevision string             `json:"binding_revision,omitempty"`
	ActionRevision  string             `json:"action_revision,omitempty"`
	AccessIdentity  string             `json:"access_identity"`
	// V1 worker ABI field. The value is the selected instance reference.
	// There is no separate virtual endpoint, fallback or second field.
	InstanceRef    string `json:"instance_ref"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

type HostInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

type ActionInfo struct {
	Revision     string         `json:"revision,omitempty" yaml:"revision,omitempty"`
	Name         string         `json:"name"`
	Description  string         `json:"description,omitempty"`
	InputSchema  map[string]any `json:"input_schema"`
	Ready        bool           `json:"ready"`
	ResultFormat string         `json:"result_format,omitempty"`
}

// WorkspaceRole describes a fixed execution root without publishing its path.
// Only roles sharing a root on the same authenticated Host can be composed.
type WorkspaceRole struct {
	Role          string `json:"role"`
	RootID        string `json:"root_id"`
	Project       string `json:"project,omitempty"`
	WorkspaceID   string `json:"workspace_id,omitempty"`
	Name          string `json:"name,omitempty"`
	Alias         string `json:"alias,omitempty"`
	Revision      string `json:"revision,omitempty"`
	LegacyRootID  string `json:"legacy_root_id,omitempty"`
	LegacyProject string `json:"legacy_project,omitempty"`
}

type AppExports struct {
	Name    string   `json:"instance_ref,omitempty" yaml:"-"`
	Actions []string `json:"actions" yaml:"actions"`
}

// A device instance cannot pick or shadow a deployment-wide instance reference.
func DeviceInstanceRef(host, instance string) string {
	h := sha256.Sum256([]byte(host + "\x00" + instance))
	return "device-" + instance[:min(len(instance), 32)] + "-" + hex.EncodeToString(h[:10])
}

type AppInfo struct {
	ProjectBound    bool   `json:"project_bound,omitempty"`
	DevicePublisher string `json:"device_publisher,omitempty"`
	DeviceRevision  string `json:"device_revision,omitempty"`
	// Process hosts send the complete live set (including []). Embedded
	// clients without process workers may omit it and manage logical IDs.
	WorkerIDs    []string       `json:"worker_ids,omitzero"`
	Publications []Publication  `json:"publications,omitempty"`
	Metadata     map[string]any `json:"metadata,omitempty"`
	Exports      *AppExports    `json:"exports,omitempty"`
	Events       []EventInfo    `json:"events,omitempty"`
	App          string         `json:"app"`
	Package      string         `json:"package,omitempty"`
	Ready        bool           `json:"ready"`
	Actions      []ActionInfo   `json:"actions"`
	Workspace    *WorkspaceRole `json:"workspace,omitempty"`
}

// DeviceBindingRevision pins both the installed artifact and the reviewed
// actions without changing across reconnects, worker IDs or readiness updates.
func (a AppInfo) DeviceBindingRevision() string {
	if a.Exports == nil || a.DevicePublisher == "" || a.DeviceRevision == "" {
		return ""
	}
	actions := make(map[string]string, len(a.Exports.Actions))
	for _, name := range a.Exports.Actions {
		actions[name] = ""
	}
	for _, action := range a.Actions {
		if _, ok := actions[action.Name]; ok {
			actions[action.Name] = action.Revision
		}
	}
	payload, _ := json.Marshal([]any{"device-binding/v1", a.App, a.Package, a.DevicePublisher, a.DeviceRevision, a.Exports.Name, actions})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

type Source struct {
	Channel string `json:"channel" yaml:"channel"`
	App     string `json:"app" yaml:"app"`
	Action  string `json:"action" yaml:"action"`
}
type Publication struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	Revision string            `json:"revision"`
	Metadata map[string]any    `json:"metadata,omitempty"`
	Members  []PublishedMember `json:"members"`
}
type PublishedMember struct {
	ScopeProtocol string `json:"scope_protocol,omitempty"`
	Name          string `json:"name"`
	App           string `json:"app"`
	Action        string `json:"action"`
}

type EventInfo struct {
	Name        string         `json:"name" yaml:"name"`
	Description string         `json:"description,omitempty" yaml:"description,omitempty"`
	Schema      map[string]any `json:"schema,omitempty" yaml:"schema,omitempty"`
}

// Frame is an envelope, not a schema for application results. Application
// payloads remain opaque to the two generic hosts.
type Frame struct {
	DeviceRegistry       *DeviceRegistry   `json:"device_registry,omitempty"`
	OperationID          string            `json:"operation_id,omitempty"`
	ControllerGeneration int64             `json:"controller_generation,omitempty"`
	ExecutionRoute       *ExecutionRoute   `json:"execution_route,omitempty"`
	Connection           string            `json:"connection,omitempty"`
	WorkerID             string            `json:"worker_id,omitempty"`
	SubscriptionID       string            `json:"subscription_id,omitempty"`
	Cursor               string            `json:"cursor,omitempty"`
	PreviousCursor       string            `json:"previous_cursor,omitempty"`
	ExpectedRevision     string            `json:"expected_revision,omitempty"`
	PublishedApps        map[string]string `json:"published_apps,omitempty"`
	Published            []string          `json:"published,omitempty"`
	ChildID              string            `json:"child_id,omitempty"`
	ParentCallID         string            `json:"parent_call_id,omitempty"`
	Target               string            `json:"target,omitempty"`
	InstanceRef          string            `json:"instance_ref,omitempty"`
	Actions              []ActionInfo      `json:"actions,omitempty"`
	ExpectedSource       *Source           `json:"expected_source,omitempty"`
	Event                string            `json:"event,omitempty"`
	EventID              string            `json:"event_id,omitempty"`
	Payload              map[string]any    `json:"payload,omitempty"`
	Type                 string            `json:"type,omitempty"`
	Protocol             int               `json:"protocol,omitempty"`
	CallID               string            `json:"call_id,omitempty"`
	HostID               string            `json:"host_id,omitempty"`
	ChannelID            string            `json:"channel_id,omitempty"`
	Host                 *HostInfo         `json:"host,omitempty"`
	Apps                 []AppInfo         `json:"apps,omitempty"`
	App                  string            `json:"app,omitempty"`
	Action               string            `json:"action,omitempty"`
	Handler              string            `json:"handler,omitempty"`
	Handlers             []string          `json:"handlers,omitempty"`
	Input                map[string]any    `json:"input,omitempty"`
	Config               map[string]any    `json:"config,omitempty"`
	Context              Context           `json:"context,omitempty"`
	Result               json.RawMessage   `json:"result,omitempty"`
	ResultFormat         string            `json:"result_format,omitempty"`
	ResultFormats        []string          `json:"result_formats,omitempty"`
	Error                *Error            `json:"error,omitempty"`
}

func ID(prefix string) string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Errorf("random identifier: %w", err))
	}
	return prefix + hex.EncodeToString(b)
}

func ResultFrame(callID string, result any) Frame {
	b, err := json.Marshal(result)
	if err != nil {
		return Frame{Type: "error", CallID: callID, Error: Err("INTERNAL_ERROR", "cannot encode result")}
	}
	return Frame{Type: "result", CallID: callID, Result: b}
}
