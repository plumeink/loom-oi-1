package ois

import (
	"context"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

const (
	enrolledDevicesRoute = "POST /api/v1/host/devices"
	deviceActionRoute    = "POST /api/v1/host/devices/{channel}/actions/{action}"
)

// This is a private operator scope. The OIC App remains unpublished for
// enrolled channels. Neither the workspace grant nor instance discovery
// gives an agent the ability to install software.
var operatorFields = map[string][]string{
	"get_host":        {},
	"list_apps":       {},
	"list_instances":  {"package"},
	"list_registries": {},
	"search_packages": {"keyword", "limit", "cursor"},
	"plan_install":    {"source", "version", "sha256", "inputs", "instance", "grant"},
	"install_app":     {"plan_id"},
	"upgrade_app":     {"name", "version", "sha256", "dry_run", "restart"},
	"uninstall_app":   {"name"},
	"start_instance":  {"instance_id"},
	"stop_instance":   {"instance_id"},
	"remove_instance": {"instance_id", "cleanup_revision"},
}

// The device binds this relative name to the automatic Registry on the
// incoming connection. No URL, local path, other registry or trust update.
func deviceArgumentsAllowed(action string, args map[string]any) bool {
	fields, known := operatorFields[action]
	if args == nil || !known {
		return false
	}
	for k := range args {
		if !slices.Contains(fields, k) {
			return false
		}
	}
	if action == "plan_install" {
		if value, ok := args["grant"]; ok {
			if _, boolean := value.(bool); !boolean || args["instance"] == nil {
				return false
			}
		}
		source, _ := args["source"].(string)
		parts := strings.Split(source, "/")
		return len(parts) == 3 && (parts[0] == "app" || parts[0] == "bundle") && validID(parts[1]) && validID(parts[2])
	}
	return true
}

type enrolledHost struct {
	Host     string   `json:"host"`
	Channel  string   `json:"channel"`
	Name     string   `json:"name"`
	Platform string   `json:"platform"`
	Arch     string   `json:"arch"`
	Online   bool     `json:"online"`
	Managed  bool     `json:"managed"`
	Actions  []string `json:"actions"`
}

func (s *Server) enrolledHostLocked(channel, recipient string) (enrolledHost, bool) {
	d, ok := s.state.DeviceEnrollments[channel]
	ch := s.state.Channels[channel]
	if !ok || d.Subject != recipient || !d.enabled(s.cfg.DeviceInvites) || s.state.HostTokens[channel] == "" ||
		channel != ch.ExpectedHostID || len(ch.ManagementActions) != 0 {
		return enrolledHost{}, false
	}
	snap := s.snapshots[channel]
	row := enrolledHost{Host: channel, Channel: channel, Name: snap.Host.Name, Platform: snap.Host.OS, Arch: snap.Host.Arch, Actions: []string{}}
	if d.Binding != nil {
		if p := s.state.Published[d.Binding.InstanceRef]; p.Channel == channel && p.EnrollmentSubject == recipient && p.Name != "" {
			row.Name = p.Name
		}
	}
	if row.Name == "" {
		row.Name = channel
	}
	c := s.registeredLocked(channel)
	row.Online = c != nil && c.registered && c.hostID == channel && snap.Host.ID == channel
	if !row.Online {
		return row, true
	}
	secure := c.secureDevice
	if s.live[channel] == nil {
		secure = s.state.Registrations[channel].SecureDevice
	}
	if !secure {
		return row, true
	}
	for _, app := range snap.Apps {
		if app.App != "oic" || !app.Ready || app.Exports == nil || app.Exports.Name != "oic" {
			continue
		}
		for _, a := range app.Actions {
			if _, allowed := operatorFields[a.Name]; allowed && a.Ready && slices.Contains(app.Exports.Actions, a.Name) {
				row.Actions = append(row.Actions, a.Name)
			}
		}
	}
	slices.Sort(row.Actions)
	row.Managed = len(row.Actions) != 0
	return row, true
}

func (s *Server) enrolledDevices(w http.ResponseWriter, r *http.Request) {
	p := s.cfg.DeviceInvites
	if p == nil {
		writeError(w, 404, "", protocol.Err("NOT_FOUND", "device invitations are disabled"))
		return
	}
	if !s.pairingTransport(w, r) {
		return
	}
	bearer := token(r)
	if !matchesEnv(bearer, p.IssuerEnv) {
		writeError(w, 401, "", protocol.Err("UNAUTHENTICATED", "device issuer credential required"))
		return
	}
	var input struct {
		Subject   string         `json:"subject"`
		Arguments map[string]any `json:"arguments"`
	}
	if readJSON(w, r, &input) != nil || !subjectPart(input.Subject) {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "enrollment subject required"))
		return
	}
	s.mu.RLock()
	instance := s.state.InstanceID
	if instance == "" || r.Header.Get("Loom-Expected-Instance") != instance {
		s.mu.RUnlock()
		writeError(w, 409, "", protocol.Err("INSTANCE_CHANGED", "expected OIS instance required"))
		return
	}
	channel := r.PathValue("channel")
	if channel == "" {
		items := []enrolledHost{}
		for _, id := range keys(s.state.DeviceEnrollments) {
			if row, ok := s.enrolledHostLocked(id, input.Subject); ok {
				items = append(items, row)
			}
		}
		s.mu.RUnlock()
		if !writeBoundedJSON(w, 200, map[string]any{"instance_id": instance, "items": items}) {
			writeError(w, 422, "", protocol.Err("RESULT_TOO_LARGE", "device list exceeds response budget"))
		}
		return
	}
	s.mu.RUnlock()
	ctx, cancel := context.WithTimeout(context.Background(), duration(s.cfg.Server.RequestTimeoutMS))
	defer cancel()
	src := Source{Channel: channel, App: "oic", Action: r.PathValue("action")}
	id, out := s.invokeDevice(ctx, input.Subject, src, input.Arguments, bearer)
	if out.err != nil {
		writeError(w, errorStatus(out.err), id, out.err)
		return
	}
	if !writeBoundedJSON(w, 200, map[string]any{"instance_id": instance, "call_id": id, "result": out.result}) {
		writeError(w, 422, id, protocol.Err("RESULT_TOO_LARGE", "device reply exceeds response budget"))
	}
}

func matchesIssuerDigest(cfg *DeviceInviteConfig, digest string) bool {
	v := os.Getenv(cfg.IssuerEnv)
	return v != "" && secretDigest(v) == digest
}

// Dispatch exclusively to the authenticated built-in App for this recipient.
// Keep this out of execRequest's externally selectable instance namespace.
// The local transport and the Core ownership relay are shared with exec.
func (s *Server) invokeDevice(ctx context.Context, recipient string, src Source, arguments map[string]any, issuer string) (string, outcome) {
	if src.App != "oic" || !deviceArgumentsAllowed(src.Action, arguments) {
		return "", outcome{err: protocol.Err("INVALID_REQUEST", "unsupported device action or arguments")}
	}
	s.mu.Lock()
	reject := func(code, msg string) (string, outcome) {
		s.mu.Unlock()
		return "", outcome{err: protocol.Err(code, msg)}
	}
	row, ok := s.enrolledHostLocked(src.Channel, recipient)
	if !ok {
		return reject("NOT_FOUND", "device not enrolled for this recipient")
	}
	if s.closed || !row.Online {
		return reject("CHANNEL_UNAVAILABLE", "device is offline")
	}
	if !slices.Contains(row.Actions, src.Action) {
		return reject("FORBIDDEN", "device owner has not enabled this action")
	}
	instance := "oic-" + src.Channel
	c := s.live[src.Channel]
	if c == nil {
		if _, relayed := ctx.Value(nativeCommandKey{}).(storage.Work); relayed || issuer == "" || s.native == nil {
			return reject("OWNERSHIP_CHANGED", "device changed owner")
		}
		req := execRequest{InstanceRef: instance, Action: src.Action, Arguments: arguments, ExpectedSource: &src}
		scope := relayScope{Host: src.Channel, DeviceRecipient: recipient}
		s.mu.Unlock()
		return s.relay(ctx, req, scope, issuer)
	}
	action, ready := s.readyActionLocked(src)
	if !ready || ctx.Err() != nil {
		return reject("APP_UNAVAILABLE", "device manager unavailable")
	}
	id := protocol.ID("call_")
	p := &pendingCall{conn: c, source: src, format: action.ResultFormat, done: make(chan outcome, 1)}
	if src.Action == "install_app" {
		if plan, _ := arguments["plan_id"].(string); strings.HasPrefix(plan, devicePlanPrefix) {
			var raw string
			raw, p.deviceScope = s.openDevicePlan(src.Channel, recipient, plan)
			if p.deviceScope == "" {
				return reject("FORBIDDEN", "invalid device publication plan")
			}
			arguments = map[string]any{"plan_id": raw}
		}
	}
	// The issuer approves consumption separately. The Host only receives
	// installation parameters and cannot add a grant to its own preview.
	grant := arguments["grant"] == true
	input := maps.Clone(arguments)
	delete(input, "grant")
	frame := protocol.Frame{Type: "invoke", CallID: id, App: src.App, Action: src.Action, Input: input,
		Context: protocol.Context{AccessIdentity: "oic-manager:device:" + src.Channel, InstanceRef: instance, ActionRevision: action.Revision}}
	s.pending[id] = p
	s.mu.Unlock()
	call, result := s.deliverPending(ctx, p, frame)
	if result.err == nil {
		switch {
		case src.Action == "plan_install" && grant:
			result = s.sealDevicePlan(src.Channel, recipient, arguments, result)
		case src.Action == "remove_instance":
			instance, _ := arguments["instance_id"].(string)
			if err := s.forgetDeviceInstance(src.Channel, recipient, instance); err != nil {
				return call, outcome{err: protocol.Err("CALL_RESULT_UNKNOWN", "device instance withdrawal could not be confirmed")}
			}
		}
	}
	return call, result
}
