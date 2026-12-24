package ois

import (
	"crypto/subtle"
	"net/http"
	"reflect"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Keep the editable resource identical to Channel. GET metadata may be
// echoed by PUT, but cannot change the resource ID or connection state.
type channelResource struct {
	Channel
	ID     string `json:"id"`
	Online bool   `json:"online"`
}

func (s *Server) adminAuthorized(t string) bool {
	if !s.cfg.Admin.configured() {
		return true
	}
	return t != "" && subtle.ConstantTimeCompare([]byte(s.cfg.Admin.token()), []byte(t)) == 1
}
func (s *Server) admin(w http.ResponseWriter, r *http.Request) {
	if !s.adminAuthorized(token(r)) {
		writeError(w, 401, "", protocol.Err("UNAUTHENTICATED", "management credentials are required"))
		return
	}
	p := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/"), "/"), "/")
	if p[0] == "instances" && !s.approvalAuth(w, r) {
		return
	}
	if p[0] == "app-subscriptions" {
		// Runtime records and delivery diagnostics need the same protection
		// as trace data, even when the basic catalog is anonymous.
		if !s.approvalAuth(w, r) {
			return
		}
		if r.Method == http.MethodGet {
			s.adminAppSubscriptions(w, r, p)
			return
		}
		if r.Method != http.MethodDelete {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
	}
	if r.Method == http.MethodGet {
		if p[0] == "event-retention" && len(p) == 1 {
			if s.approvalAuth(w, r) {
				s.eventRetentionStatus(w, r)
			}
			return
		}
		if p[0] == "requests" || p[0] == "events" && len(p) > 1 {
			if s.approvalAuth(w, r) {
				s.trace(w, r, p)
			}
			return
		}
		if p[0] == "replicas" || p[0] == "pairings" {
			if s.approvalAuth(w, r) {
				s.deploymentView(w, r, p)
			}
			return
		}
		s.adminGet(w, r, p)
		return
	}
	if len(p) != 2 || !validID(p[1]) || (p[0] != "channels" && p[0] != "subscriptions" && p[0] != "app-subscriptions") {
		writeError(w, 404, "", protocol.Err("NOT_FOUND", "management resource does not exist"))
		return
	}
	if r.Method != http.MethodPut && r.Method != http.MethodDelete {
		w.WriteHeader(405)
		return
	}
	var resource channelResource
	var subscription ActionSubscription
	if r.Method == http.MethodPut {
		var dst any
		switch p[0] {
		case "subscriptions":
			dst = &subscription
		case "channels":
			dst = &resource

		}
		if err := readJSON(w, r, dst); err != nil {
			writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "invalid resource JSON"))
			return
		}
		if resource.ID != "" && resource.ID != p[1] {
			writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "channel ID does not match URL"))
			return
		}
	}
	ch := resource.Channel
	s.mu.Lock()
	defer s.mu.Unlock()
	next := cloneState(s.state)
	id := p[1]
	status := 200
	fail := func(code, msg string) { e := protocol.Err(code, msg); writeError(w, errorStatus(e), "", e) }
	var response any
	switch p[0] {
	case "app-subscriptions":
		if _, exists := next.AppSubscriptions[id]; !exists {
			fail("NOT_FOUND", "App subscription not found")
			return
		}
		delete(next.AppSubscriptions, id)
	case "subscriptions":
		_, exists := next.Subscriptions[id]
		if r.Method == http.MethodDelete {
			if !exists {
				fail("NOT_FOUND", "subscription not found")
				return
			}
			delete(next.Subscriptions, id)
		} else {
			if s.native == nil || !subscription.valid() || subscription.Origin != nil {
				fail("INVALID_REQUEST", "invalid subscription or Core is disabled")
				return
			}
			if _, _, _, ok := s.bindEventLocked(subscription); !ok {
				fail("FORBIDDEN", "source or target is unavailable to this identity")
				return
			}
			next.Subscriptions[id] = subscription
			if !exists {
				status = 201
			}
			response = subscription
		}
	case "channels":
		old, exists := next.Channels[id]
		// A description edit must neither disconnect the host nor withdraw
		// its published instances. Compare the operational fields only.
		old.Description = ch.Description
		changed := !reflect.DeepEqual(old, ch)
		if changed || r.Method == http.MethodDelete {
			delete(next.DeviceEnrollments, id)
		}
		if exists && s.registeredLocked(id) != nil && changed && r.Method == http.MethodPut && (len(ch.ManagementActions) > 0 || len(old.ManagementActions) > 0 || len(ch.ManagedApps) > 0 || len(old.ManagedApps) > 0) {
			fail("CHANNEL_CONNECTED", "stop the connected OIC before changing publication grants")
			return
		}
		if exists && (r.Method == http.MethodDelete || old.ExpectedHostID != ch.ExpectedHostID || old.CredentialEnv != ch.CredentialEnv) {
			delete(next.HostTokens, id)
			delete(next.Registrations, id)
		}
		// A reused channel ID must not transfer either side of a runtime
		// subscription to another Host. Rotating keys keeps the same Host.
		if r.Method == http.MethodDelete || old.ExpectedHostID != ch.ExpectedHostID {
			for key, sub := range next.AppSubscriptions {
				if sub.Channel == id || sub.Source.Channel == id {
					delete(next.AppSubscriptions, key)
				}
			}
		}
		for sid, pub := range next.Published {
			if pub.Channel == id && (r.Method == http.MethodDelete || changed) {
				withdraw(&next, sid)
			}
		}
		if r.Method == http.MethodDelete {
			if !exists {
				fail("NOT_FOUND", "channel does not exist")
				return
			}
			if s.registeredLocked(id) != nil {
				fail("CHANNEL_CONNECTED", "stop the connected OIC before deleting its channel")
				return
			}
			delete(next.Channels, id)
		} else {
			if exists && s.registeredLocked(id) != nil && (old.CredentialEnv != ch.CredentialEnv || old.ExpectedHostID != ch.ExpectedHostID) {
				fail("CHANNEL_CONNECTED", "identity cannot change while the channel is connected")
				return
			}
			if !exists {
				status = 201
			}
			next.Channels[id] = ch
			response = channelResource{Channel: ch, ID: id, Online: s.registeredLocked(id) != nil}
		}
		if exists && (r.Method == http.MethodDelete || old.ExpectedHostID != ch.ExpectedHostID || old.CredentialEnv != ch.CredentialEnv) {
			// Retain the Host's managed ID, not the old channel's executable
			// members. A replacement channel must register its own roles.
			for sid := range next.WorkspaceHosts {
				binding := next.Bindings[sid]
				kept := binding.Actions[:0]
				for _, member := range binding.Actions {
					if member.Source.Channel != id {
						kept = append(kept, member)
					}
				}
				binding.Actions = kept
				next.Bindings[sid] = binding
			}
		}
	}
	if err := validateState(next, s.cfg.Server); err != nil {
		fail("INVALID_REQUEST", err.Error())
		return
	}
	if r.URL.Query().Get("dry_run") == "true" {
		writeJSON(w, 200, map[string]any{"dry_run": true, "id": id, "resource": p[0], "method": r.Method})
		return
	}
	if err := s.saveLocked(next); err != nil {
		fail("INTERNAL_ERROR", "cannot persist configuration")
		return
	}
	if p[0] == "channels" {
		old := s.state.Channels[id]
		if r.Method == http.MethodDelete || old.ExpectedHostID != ch.ExpectedHostID || old.CredentialEnv != ch.CredentialEnv {
			delete(s.snapshots, id)
			// Without an embedded catalog the short-lived pairing records
			// live only in memory. Invalidate their previous poll credentials
			// on revocation just as the shared catalog does.
			if s.native == nil && s.state.HostTokens[id] != "" {
				for key, pairing := range s.hostPairings {
					if pairing.HostID == id {
						delete(s.hostPairings, key)
					}
				}
			}
		}
	}
	s.state = next
	s.workspaceDirty = true
	if r.Method == http.MethodDelete {
		w.WriteHeader(204)
		return
	}
	writeJSON(w, status, response)
}

func (s *Server) adminGet(w http.ResponseWriter, r *http.Request, p []string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	notFound := func() { writeError(w, 404, "", protocol.Err("NOT_FOUND", "resource does not exist")) }
	items := make([]any, 0)
	if len(p) == 1 && p[0] == "status" {
		registeredApps := 0
		availableApps := 0
		registeredActions := 0
		availableActions := 0
		hostOnline := make(map[string]bool)
		for ch, snap := range s.snapshots {
			live := s.registeredLocked(ch) != nil
			hostOnline[snap.Host.ID] = hostOnline[snap.Host.ID] || live
			for _, app := range snap.Apps {
				registeredApps++
				if live && s.registeredLocked(ch).registered && app.Ready {
					availableApps++
				}
				for _, action := range app.Actions {
					registeredActions++
					if s.availableLocked(Source{Channel: ch, App: app.App, Action: action.Name}) {
						availableActions++
					}
				}
			}
		}
		onlineHosts := 0
		for _, online := range hostOnline {
			if online {
				onlineHosts++
			}
		}
		writeJSON(w, 200, map[string]any{
			"status": "running", "hosts": map[string]int{"registered": len(hostOnline), "online": onlineHosts},
			"channels":  map[string]int{"configured": len(s.state.Channels), "online": len(s.directoryLocked())},
			"apps":      map[string]int{"registered": registeredApps, "available": availableApps},
			"actions":   map[string]int{"registered": registeredActions, "available": availableActions},
			"instances": map[string]int{"configured": len(s.state.Bindings)},
		})
		return
	}
	switch p[0] {
	case "events":
		for _, channel := range keys(s.snapshots) {
			for _, app := range s.snapshots[channel].Apps {
				for _, event := range app.Events {
					items = append(items, map[string]any{"channel": channel, "app": app.App, "event": event, "ready": app.Ready && s.registeredLocked(channel) != nil})
				}
			}
		}
	case "apps":
		if len(p) != 1 {
			notFound()
			return
		}
		writeJSON(w, 200, map[string]any{"items": s.appViewsLocked(r.URL.Query().Get("host_id"), r.URL.Query().Get("channel"))})
		return
	case "subscriptions":
		if len(p) == 2 {
			if sub, ok := s.state.Subscriptions[p[1]]; ok {
				writeJSON(w, 200, sub)
				return
			}
			notFound()
			return
		}
		if len(p) != 1 {
			notFound()
			return
		}
		for _, id := range keys(s.state.Subscriptions) {
			items = append(items, map[string]any{"id": id, "subscription": s.state.Subscriptions[id]})
		}
	case "channels":
		if len(p) == 1 {
			for _, id := range keys(s.state.Channels) {
				items = append(items, s.channelViewLocked(id))
			}
			break
		}
		if _, ok := s.state.Channels[p[1]]; !ok {
			notFound()
			return
		}
		if len(p) == 2 {
			writeJSON(w, 200, s.channelViewLocked(p[1]))
			return
		}
		if len(p) == 3 && p[2] == "apps" {
			writeJSON(w, 200, map[string]any{"channel": p[1], "online": s.registeredLocked(p[1]) != nil, "items": s.appViewsLocked("", p[1])})
			return
		}
		if (len(p) == 5 || len(p) == 6) && p[2] == "apps" && p[4] == "actions" {
			actions := s.actionViewsLocked("", p[1], p[3])
			if len(p) == 5 {
				writeJSON(w, 200, map[string]any{"items": actions})
				return
			}
			for _, a := range actions {
				if a["action"] == p[5] {
					writeJSON(w, 200, a)
					return
				}
			}
		}
		notFound()
		return
	case "instances":
		if len(p) == 1 {
			for _, id := range keys(s.state.Bindings) {
				items = append(items, s.bindingViewLocked(id, s.state.Bindings[id]))
			}
			break
		}
		if len(p) == 2 {
			if svc, ok := s.state.Bindings[p[1]]; ok {
				writeJSON(w, 200, s.bindingViewLocked(p[1], svc))
				return
			}
		}
		notFound()
		return
	case "hosts":
		hosts := s.hostViewsLocked()
		if len(p) == 1 {
			for _, id := range keys(hosts) {
				items = append(items, hosts[id])
			}
			break
		}
		if _, ok := hosts[p[1]]; !ok {
			notFound()
			return
		}
		if len(p) == 2 {
			writeJSON(w, 200, hosts[p[1]])
			return
		}
		if len(p) == 3 && p[2] == "apps" {
			writeJSON(w, 200, map[string]any{"items": s.appViewsLocked(p[1], "")})
			return
		}
		if len(p) == 3 && p[2] == "actions" {
			writeJSON(w, 200, map[string]any{"items": s.actionViewsLocked(p[1], "", "")})
			return
		}
		notFound()
		return
	case "actions":
		if len(p) != 1 {
			notFound()
			return
		}
		writeJSON(w, 200, map[string]any{"items": s.actionViewsLocked(r.URL.Query().Get("host_id"), r.URL.Query().Get("channel"), r.URL.Query().Get("app"))})
		return
	default:
		notFound()
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

func (s *Server) channelViewLocked(id string) any {
	return channelResource{Channel: s.state.Channels[id], ID: id, Online: s.registeredLocked(id) != nil}
}

func (s *Server) hostViewsLocked() map[string]map[string]any {
	result := make(map[string]map[string]any)
	for _, ch := range keys(s.snapshots) {
		snap := s.snapshots[ch]
		v := result[snap.Host.ID]
		if v == nil {
			v = map[string]any{"id": snap.Host.ID, "name": snap.Host.Name, "os": snap.Host.OS, "arch": snap.Host.Arch, "online": false, "channels": []any{}}
			result[snap.Host.ID] = v
		}
		online := s.registeredLocked(ch) != nil
		v["online"] = v["online"].(bool) || online
		v["channels"] = append(v["channels"].([]any), map[string]any{"id": ch, "online": online})
	}
	return result
}

func (s *Server) appViewsLocked(host, channel string) []map[string]any {
	result := make([]map[string]any, 0)
	for _, ch := range keys(s.snapshots) {
		snap := s.snapshots[ch]
		if (host != "" && host != snap.Host.ID) || (channel != "" && channel != ch) {
			continue
		}
		for _, app := range snap.Apps {
			live := s.registeredLocked(ch) != nil && s.registeredLocked(ch).registered
			view := map[string]any{"host_id": snap.Host.ID, "channel": ch, "app": app.App, "ready": app.Ready, "available": live && app.Ready, "stale": !live, "actions": app.Actions}
			includeInstance(view, app)
			result = append(result, view)
		}
	}
	return result
}

func (s *Server) actionViewsLocked(host, channel, appCode string) []map[string]any {
	result := make([]map[string]any, 0)
	for _, ch := range keys(s.snapshots) {
		snap := s.snapshots[ch]
		if (host != "" && host != snap.Host.ID) || (channel != "" && channel != ch) {
			continue
		}
		for _, app := range snap.Apps {
			if appCode != "" && app.App != appCode {
				continue
			}
			for _, a := range app.Actions {
				live := s.registeredLocked(ch) != nil && s.registeredLocked(ch).registered
				view := map[string]any{"host_id": snap.Host.ID, "channel": ch, "app": app.App, "action": a.Name, "description": a.Description, "input_schema": a.InputSchema, "ready": app.Ready && a.Ready, "available": live && app.Ready && a.Ready, "stale": !live}
				includeInstance(view, app)
				if a.ResultFormat != "" {
					view["result_format"] = a.ResultFormat
				}
				result = append(result, view)
			}
		}
	}
	return result
}

func includeInstance(view map[string]any, app protocol.AppInfo) {
	if app.Package != "" {
		view["package"], view["instance_id"] = app.Package, app.App
	}
	if role := app.Workspace; role != nil && role.WorkspaceID != "" {
		view["workspace_id"] = role.WorkspaceID
	}
}
