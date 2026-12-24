package ois

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

const pairingLifetime = 10 * time.Minute
const pairedPrefix = "oi_consumer_"

//go:embed pairing.html
var pairingPage []byte

type consumerGrant struct {
	Subjects          map[string]subjectGrant `json:"subjects,omitempty"`
	ID                string                  `json:"id"`
	Instances         map[string]Access       `json:"instances"`
	Workspaces        bool                    `json:"workspaces,omitempty"`
	WorkspaceManagers map[string]bool         `json:"workspace_managers,omitempty"`
}

func (g consumerGrant) permits(id string, access Access) bool {
	old, ok := g.Instances[id]
	return ok && old == access && (access.CredentialEnv == "" || access.CredentialEnv == pairedOnly || os.Getenv(access.CredentialEnv) != "")
}

type consumerPairing struct {
	deviceHash string
	userCode   string
	expires    time.Time
	issued     string
}

func secretDigest(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func (s *Server) registerConsumerRoutes() {
	s.pairings = make(map[string]*consumerPairing)
	rand.Read(s.catalogKey[:])
	s.mux.HandleFunc("GET /.well-known/loom-oi", func(w http.ResponseWriter, r *http.Request) {
		s.mu.RLock()
		id := s.state.InstanceID
		s.mu.RUnlock()
		info := map[string]any{"product": "loom-oi", "protocol": "loom-oi-connect.v1", "instance_id": id}
		if s.native != nil {
			info["core"] = map[string]any{"realm": s.cfg.Core.Realm, "endpoint": s.cfg.Core.Endpoint, "protocol": "loom-v1"}
		}
		writeJSON(w, 200, info)
	})
	s.mux.HandleFunc("GET /api/v1/consumer/instances", s.consumerInstances)
	s.mux.HandleFunc("/api/v1/dav/{instance_ref}/{mapping}/{path...}", s.webDAV)
	s.mux.HandleFunc("POST /api/v1/consumer/pairings", s.startPairing)
	s.mux.HandleFunc("POST /api/v1/consumer/pairings/{id}/token", s.exchangePairing)
	s.mux.HandleFunc("GET /pair/{id}", s.pairingForm)
	s.mux.HandleFunc("GET /pair/{id}/instances", s.pairingScopes)
	s.mux.HandleFunc("POST /pair/{id}/approve", s.approvePairing)
	s.mux.HandleFunc("POST /pair/{id}/reject", s.rejectPairing)
	s.mux.HandleFunc("GET /api/v1/consumer/grants", s.manageGrants)
	s.mux.HandleFunc("DELETE /api/v1/consumer/grants/{grant}", s.manageGrants)
}

func (s *Server) consumerInstances(w http.ResponseWriter, r *http.Request) {
	limit, cursor, err := catalogPageRequest(r)
	if err != nil {
		writeError(w, 400, "", err)
		return
	}
	bearer := token(r)
	s.mu.Lock()
	grant, paired := s.state.ConsumerGrants[secretDigest(bearer)]
	workspaceAccess := grant.Workspaces || (!paired && s.workspaceCredential(bearer))
	managementAccess := len(grant.WorkspaceManagers) != 0 || (!paired && s.managementCredential(bearer))
	if (workspaceAccess || managementAccess) && s.workspaceDirty {
		if err := s.reconcileWorkspacesLocked(); err != nil {
			s.mu.Unlock()
			writeError(w, 500, "", protocol.Err("INTERNAL_ERROR", "cannot persist managed workspace instances"))
			return
		}
	}
	instances := []map[string]any{}
	workspacePairing := !workspaceAccess && (s.cfg.Workspaces.CredentialEnv != "" || s.hasWorkspaceAppsLocked())
	requiresPairing := !paired && !workspaceAccess && (len(s.state.Bindings) == 0 || workspacePairing)
	acceptedBearer := paired || bearer == "" || workspaceAccess || managementAccess
	if cfg := s.cfg.DeviceInvites; cfg != nil && matchesEnv(bearer, cfg.ConsumerEnv) {
		// Discovery also works while the first device is still connecting.
		acceptedBearer = true
	}
	for _, id := range keys(s.state.Bindings) {
		svc, _, authErr := s.authorizedBindingLocked(id, bearer, r.TLS != nil, false)
		if authErr != nil {
			if !paired && authErr.Code == "UNAUTHENTICATED" {
				requiresPairing = true
			}
			continue
		}
		pub, isProjectBinding := s.state.WorkspacePublications[id]
		if pub.Withdrawn {
			continue
		}
		if !isProjectBinding && s.state.WorkspaceHosts[id] != "" && len(s.workspaces[id]) == 0 {
			continue
		}
		if svc.Access.CredentialEnv != "" {
			acceptedBearer = true
		}
		if isProjectBinding && !s.workspaceManagers[id] && len(s.workspaces[id]) == 0 {
			// A live manager omitting a project has withdrawn its execution
			// endpoint. Offline hosts retain a diagnostic-only catalog entry.
			host := s.state.WorkspaceHosts[id]
			if pub.WorkspaceID != "" && s.workspaceManagers[managerID(host)] {
				continue
			}
			row := map[string]any{"id": id, "ready": false, "actions": []any{}, "error": "workspace registration unavailable"}
			pub.describe(row, host)
			instances = append(instances, row)
			continue
		}
		actions := make([]map[string]any, 0, len(svc.Actions))
		subject, scoped := grant.Subjects[id]
		if s.subjectKindLocked(id) != "" && (!scoped || !s.subjectGrantValidLocked(id, subject)) {
			continue
		}
		ready := true
		for _, member := range svc.Actions {
			if scoped && (!slices.Contains(subject.Actions, member.Name) || member.Name == "webdav_read") {
				continue
			}
			info, permitted := s.actionDescriptionLocked(id, member, workspaceAccess, grant.ID)
			if !permitted {
				continue
			}
			m := s.resolveMemberLocked(member)
			// Device display metadata is informational, never part of the route.
			// Do not expose the machine name through anonymous public instances.
			if svc.Access.CredentialEnv != "" {
				host := s.snapshots[m.Source.Channel].Host
				if host.ID != "" && host.ID == info["host"] {
					if host.Name != "" {
						info["host_name"] = host.Name
					}
					if host.OS != "" {
						info["host_os"] = host.OS
					}
				}
			}
			schema := m.InputSchema
			if schema == nil {
				ready = false
				break
			}
			info["name"], info["description"], info["inputSchema"], info["source"] = m.Name, m.Description, schema, m.Source
			if a, _ := s.catalogActionLocked(m.Source); a.Revision != "" {
				info["action_revision"] = a.Revision
			}
			if s.native != nil && s.sdkPeerLocked(m.Source.Channel) == "" {
				info["routing_key"] = "channel:" + m.Source.Channel
			}
			actions = append(actions, info)
		}
		row := map[string]any{"id": id, "actions": actions, "ready": ready}
		if scoped {
			row["subject_source"] = "fixed"
			if subject.Peer != "" {
				row["subject_source"] = "core"
			}
		}
		if len(svc.Events) > 0 {
			row["events"] = svc.Events
		}
		if pub, ok := s.state.Published[id]; ok {
			pub.describe(row)
			row["host"], row["app"], row["package"] = pub.Host, pub.App, pub.Package
			if pub.Package == "" {
				row["package"] = pub.App
			}
			live := s.registeredLocked(pub.Channel)
			row["ready"] = ready && (s.sdkPeerLocked(pub.Channel) != "" || live != nil && live.registered)
			if svc.Access.CredentialEnv != "" {
				host := s.snapshots[pub.Channel].Host
				if host.ID == pub.Host {
					row["host_name"], row["host_os"] = host.Name, host.OS
				}
			}
		}
		if isProjectBinding {
			pub.describe(row, s.state.WorkspaceHosts[id])
			host := s.snapshots[pub.Channel].Host
			if host.ID == s.state.WorkspaceHosts[id] {
				row["host_name"], row["host_os"] = host.Name, host.OS
			}
		}
		if !ready {
			row["actions"] = []any{}
			row["error"] = "published Action schema is unavailable"
		}
		instances = append(instances, row)
	}
	id := s.state.InstanceID
	reply := map[string]any{"instance_id": id, "instances": instances, "requires_pairing": requiresPairing}
	if s.nativeBindingLocked(bearer) != nil && s.securePairing(r) {
		reply["core_available"] = true
	}
	if workspacePairing {
		reply["workspace_pairing"] = true
	}
	if workspaceAccess && len(s.workspaceManagers) != 0 {
		// An execution-only consumer may have zero projects (e.g. after
		// deletion). Report Host readiness without exposing management
		// Instances, their Actions or an administrator credential.
		hosts := make([]map[string]any, 0, len(s.workspaceManagers))
		for _, mid := range keys(s.workspaceManagers) {
			hosts = append(hosts, map[string]any{
				"host": s.state.WorkspaceHosts[mid], "channel": s.state.WorkspacePublications[mid].Channel, "ready": true,
			})
		}
		reply["workspace_hosts"] = hosts
	}
	if workspaceAccess || managementAccess {
		var issues []workspaceIssue
		for _, issue := range s.workspaceIssues {
			if workspaceAccess || (!paired && s.managementCredential(bearer)) || grant.WorkspaceManagers[managerID(issue.Host)] {
				issues = append(issues, issue)
			}
		}
		reply["workspace_issues"] = issues
	}
	s.mu.Unlock()
	if !acceptedBearer {
		writeError(w, 401, "", protocol.Err("UNAUTHENTICATED", "consumer credential is unknown"))
		return
	}
	if limit != 0 {
		s.writeCatalogPage(w, bearer, limit, cursor, reply, instances)
		return
	}
	if !writeBoundedJSON(w, 200, reply) {
		writeError(w, 422, "", protocol.Err("RESULT_TOO_LARGE", "consumer catalog exceeds the transport limit"))
	}
}

const maxCatalogPage = 100

func catalogPageRequest(r *http.Request) (int, string, *protocol.Error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	header := r.Header.Values("Loom-Catalog-Limit")
	if err != nil || len(header) > 1 || len(q["limit"]) > 1 || len(q["cursor"]) > 1 ||
		(len(header) != 0 && q.Has("limit") && q.Get("limit") != header[0]) {
		return 0, "", protocol.Err("INVALID_REQUEST", "invalid catalog pagination parameters")
	}
	cursor := q.Get("cursor")
	if q.Has("cursor") && cursor == "" {
		return 0, "", protocol.Err("INVALID_CURSOR", "empty catalog cursor")
	}
	if !q.Has("limit") && len(header) == 0 {
		if cursor != "" {
			return maxCatalogPage, cursor, nil
		}
		return 0, "", nil // Unpaged clients retain the original response shape.
	}
	raw := q.Get("limit")
	if len(header) > 0 {
		raw = header[0]
	}
	limit, bad := strconv.ParseUint(raw, 10, 8)
	if bad != nil || limit == 0 || limit > maxCatalogPage {
		return 0, "", protocol.Err("INVALID_REQUEST", "catalog limit must be between 1 and 100")
	}
	return int(limit), cursor, nil
}

// A page token identifies an offset in one consumer's exact authorized
// catalog. Reevaluate access before every page. No snapshot or token cache
// can preserve a revoked grant, or be shared across simultaneous consumers.
func (s *Server) catalogMAC(bearer string, payload []byte) []byte {
	h := hmac.New(sha256.New, s.catalogKey[:])
	h.Write([]byte(bearer))
	h.Write(payload)
	return h.Sum(nil)
}

func (s *Server) writeCatalogPage(w http.ResponseWriter, bearer string, limit int, cursor string, reply map[string]any, instances []map[string]any) {
	// The source list and diagnostic fields are sorted. Stream one row at a
	// time into the digest rather than serializing a second full catalog.
	delete(reply, "instances")
	digest := sha256.New()
	enc := json.NewEncoder(digest)
	if err := enc.Encode(reply); err != nil {
		writeError(w, 500, "", protocol.Err("INTERNAL_ERROR", "cannot encode catalog metadata"))
		return
	}
	sizes := make([]int, len(instances))
	for i, row := range instances {
		raw, err := json.Marshal(row)
		if err != nil {
			writeError(w, 500, "", protocol.Err("INTERNAL_ERROR", "cannot encode catalog entry"))
			return
		}
		sizes[i] = len(raw)
		digest.Write(raw)
	}
	rev := digest.Sum(nil)
	reply["revision"] = hex.EncodeToString(rev)
	const payloadSize = 8 + sha256.Size
	start := 0
	if cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || len(raw) != payloadSize+sha256.Size || !hmac.Equal(raw[payloadSize:], s.catalogMAC(bearer, raw[:payloadSize])) {
			writeError(w, 400, "", protocol.Err("INVALID_CURSOR", "catalog cursor is not valid for this consumer"))
			return
		}
		if !bytes.Equal(raw[8:payloadSize], rev) {
			writeError(w, 409, "", protocol.Err("CATALOG_CHANGED", "authorized catalog changed; restart from the first page"))
			return
		}
		start = int(binary.BigEndian.Uint64(raw))
		if start <= 0 || start >= len(instances) {
			writeError(w, 400, "", protocol.Err("INVALID_CURSOR", "catalog offset is out of range"))
			return
		}
	}
	// Large Action schemas can exhaust the byte budget before the row limit.
	// Keep Instances whole and continue at the first omitted row.
	end, remaining := start, protocol.MaxFrameBytes
	for end < len(instances) && end-start < limit && sizes[end] <= remaining {
		remaining -= sizes[end]
		end++
	}
	for end > start || len(instances) == 0 {
		reply["instances"] = instances[start:end]
		if end < len(instances) {
			payload := binary.BigEndian.AppendUint64(nil, uint64(end))
			payload = append(payload, rev...)
			reply["next_cursor"] = base64.RawURLEncoding.EncodeToString(append(payload, s.catalogMAC(bearer, payload)...))
		}
		if writeBoundedJSON(w, 200, reply) {
			return
		}
		if end-start <= 1 {
			break
		}
		end = start + (end-start)/2
	}
	writeError(w, 422, "", protocol.Err("RESULT_TOO_LARGE", "catalog entry exceeds the transport limit"))
}

// Pairing credentials must not cross an unencrypted remote connection. Require both the
// local peer and a loopback Host for HTTP, never infer transport from forwarded headers.
func (s *Server) securePairing(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(peer)
	if err != nil || ip == nil || (!ip.IsLoopback() && ip.String() != s.cfg.Server.HostLoopbackPeer) {
		return false
	}
	host := (&url.URL{Host: r.Host}).Hostname()
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

func (s *Server) pairingTransport(w http.ResponseWriter, r *http.Request) bool {
	if s.securePairing(r) {
		return true
	}
	writeError(w, 403, "", protocol.Err("HTTPS_REQUIRED", "use the OIS HTTPS endpoint or loopback for pairing"))
	return false
}

// When the management API is intentionally anonymous, control of the OIS state
// directory authorizes the human approver. Merely arriving from a proxy is insufficient.
func (s *Server) localPairingKey() (string, error) {
	path := s.cfg.Server.DataFile + ".pairing-key"
	existing, err := os.ReadFile(path)
	if err == nil {
		return strings.TrimSpace(string(existing)), nil
	}
	if !os.IsNotExist(err) {
		return "", err
	}
	key := protocol.ID("oi_approve_")
	f, err := createPairingKeyFile(path)
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(key + "\n")
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		_ = os.Remove(path)
		if err != nil {
			return "", err
		}
		return "", closeErr
	}
	return key, nil
}

func (s *Server) approvalAuth(w http.ResponseWriter, r *http.Request) bool {
	if !s.pairingTransport(w, r) {
		return false
	}
	t := token(r)
	ok := false
	if s.cfg.Admin.configured() {
		ok = s.adminAuthorized(t)
	} else {
		s.mu.Lock()
		key, err := s.localPairingKey()
		s.mu.Unlock()
		ok = err == nil && key != "" && subtle.ConstantTimeCompare([]byte(key), []byte(t)) == 1
	}
	if !ok {
		writeError(w, 401, "", protocol.Err("UNAUTHENTICATED", "OIS administrator authorization is required"))
	}
	return ok
}

func (s *Server) startPairing(w http.ResponseWriter, r *http.Request) {
	if !s.pairingTransport(w, r) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for id, p := range s.pairings {
		if !now.Before(p.expires) {
			delete(s.pairings, id)
		}
	}
	if len(s.pairings) >= 128 {
		writeError(w, 429, "", protocol.Err("CAPACITY_EXCEEDED", "too many pending pairings"))
		return
	}
	if !s.cfg.Admin.configured() {
		if _, err := s.localPairingKey(); err != nil {
			writeError(w, 500, "", protocol.Err("INTERNAL_ERROR", "cannot prepare local approval key"))
			return
		}
	}
	id := protocol.ID("pair_")
	device := protocol.ID("device_")
	var raw [5]byte
	rand.Read(raw[:])
	code := base32.StdEncoding.EncodeToString(raw[:])
	code = code[:4] + "-" + code[4:]
	s.pairings[id] = &consumerPairing{deviceHash: secretDigest(device), userCode: code, expires: now.Add(pairingLifetime)}
	if err := s.savePairingLocked(); err != nil {
		delete(s.pairings, id)
		writeError(w, 503, "", protocol.Err("UNAVAILABLE", "cannot reserve pairing"))
		return
	}
	writeJSON(w, 201, map[string]any{"id": id, "user_code": code, "device_code": device, "verification_path": "/pair/" + id, "expires_in": int(pairingLifetime.Seconds())})
}

func (s *Server) activePairing(id string) *consumerPairing {
	p := s.pairings[id]
	if p == nil || !time.Now().Before(p.expires) {
		return nil
	}
	return p
}

func pairingGone(w http.ResponseWriter) {
	writeError(w, 410, "", protocol.Err("PAIRING_EXPIRED", "pairing is expired or unknown; start again"))
}

func (s *Server) pairingForm(w http.ResponseWriter, r *http.Request) {
	if !s.pairingTransport(w, r) {
		return
	}
	s.mu.RLock()
	exists := s.activePairing(r.PathValue("id")) != nil
	s.mu.RUnlock()
	if !exists {
		pairingGone(w)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	_, _ = w.Write(pairingPage)
}

func (s *Server) pairingScopes(w http.ResponseWriter, r *http.Request) {
	if !s.approvalAuth(w, r) {
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.activePairing(r.PathValue("id")) == nil {
		pairingGone(w)
		return
	}
	privateIDs, publicIDs := []string{}, []string{}
	for _, id := range keys(s.state.Bindings) {
		if s.state.WorkspaceHosts[id] != "" || s.state.Published[id].DeviceApp {
			continue
		}
		if s.state.Bindings[id].Access.CredentialEnv == "" {
			publicIDs = append(publicIDs, id)
		} else {
			privateIDs = append(privateIDs, id)
		}
	}
	writeJSON(w, 200, map[string]any{"instances": privateIDs, "public_instances": publicIDs, "workspaces": true, "workspace_managers": keys(s.workspaceManagers)})
}

func (s *Server) approvePairing(w http.ResponseWriter, r *http.Request) {
	if !s.approvalAuth(w, r) {
		return
	}
	var req struct {
		UserCode          string                  `json:"user_code"`
		Instances         []string                `json:"instances"`
		Workspaces        bool                    `json:"workspaces"`
		WorkspaceManagers []string                `json:"workspace_managers"`
		Subjects          map[string]subjectGrant `json:"subjects"`
	}
	if readJSON(w, r, &req) != nil || (len(req.Instances) == 0 && !req.Workspaces && len(req.WorkspaceManagers) == 0) {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "provide the user code and select at least one instance"))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.activePairing(r.PathValue("id"))
	if p == nil {
		pairingGone(w)
		return
	}
	if subtle.ConstantTimeCompare([]byte(p.userCode), []byte(strings.ToUpper(strings.TrimSpace(req.UserCode)))) != 1 {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "user code does not match"))
		return
	}
	if p.issued != "" {
		writeError(w, 409, "", protocol.Err("PAIRING_APPROVED", "pairing was already approved"))
		return
	}
	grant := consumerGrant{ID: protocol.ID("grant_"), Instances: map[string]Access{}, Workspaces: req.Workspaces}
	for _, manager := range req.WorkspaceManagers {
		if !s.workspaceManagers[manager] {
			writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "unknown or offline workspace manager"))
			return
		}
		if grant.WorkspaceManagers == nil {
			grant.WorkspaceManagers = make(map[string]bool)
		}
		grant.WorkspaceManagers[manager] = true
	}
	for _, id := range req.Instances {
		svc, ok := s.state.Bindings[id]
		if !ok || s.state.WorkspaceHosts[id] != "" || s.state.Published[id].DeviceApp {
			writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "unknown instance"))
			return
		}
		if svc.Access.CredentialEnv == "" {
			continue
		}
		grant.Instances[id] = svc.Access
	}
	if len(grant.Instances) == 0 && !grant.Workspaces && len(grant.WorkspaceManagers) == 0 {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "select at least one protected instance"))
		return
	}
	for instance, subject := range req.Subjects {
		if _, ok := grant.Instances[instance]; !ok || !s.subjectGrantValidLocked(instance, subject) {
			writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "invalid subject, expiration or member scope"))
			return
		}
	}
	for instance := range grant.Instances {
		if s.subjectKindLocked(instance) != "" && req.Subjects[instance].Kind == "" {
			writeError(w, 400, "", protocol.Err("SUBJECT_REQUIRED", "explicit subject and member grant required"))
			return
		}
	}
	grant.Subjects = req.Subjects
	bearer := protocol.ID(pairedPrefix)
	if s.native != nil {
		bearer = s.issuedToken(r.PathValue("id"), p.deviceHash)
	}
	next := cloneState(s.state)
	if next.ConsumerGrants == nil {
		next.ConsumerGrants = make(map[string]consumerGrant)
	}
	next.ConsumerGrants[secretDigest(bearer)] = grant
	p.issued = bearer
	if err := s.saveLocked(next); err != nil {
		p.issued = ""
		writeError(w, 500, "", protocol.Err("INTERNAL_ERROR", "cannot persist consumer authorization"))
		return
	}
	s.state = next
	if grant.Workspaces {
		s.workspaceChangedLocked()
	}
	writeJSON(w, 200, map[string]any{"grant_id": grant.ID})
}

func (s *Server) exchangePairing(w http.ResponseWriter, r *http.Request) {
	if !s.pairingTransport(w, r) {
		return
	}
	var req struct {
		DeviceCode string `json:"device_code"`
	}
	if readJSON(w, r, &req) != nil || req.DeviceCode == "" {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "device code required"))
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	p := s.activePairing(r.PathValue("id"))
	if p == nil {
		pairingGone(w)
		return
	}
	if subtle.ConstantTimeCompare([]byte(p.deviceHash), []byte(secretDigest(req.DeviceCode))) != 1 {
		writeError(w, 401, "", protocol.Err("UNAUTHENTICATED", "invalid device code"))
		return
	}
	if p.issued == "" {
		writeJSON(w, 202, map[string]string{"status": "pending"})
		return
	}
	if _, ok := s.state.ConsumerGrants[secretDigest(p.issued)]; !ok {
		pairingGone(w)
		return
	}
	writeJSON(w, 200, map[string]string{"access_token": p.issued, "token_type": "Bearer"})
}

func (s *Server) manageGrants(w http.ResponseWriter, r *http.Request) {
	if !s.approvalAuth(w, r) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Method == http.MethodGet {
		grants := []map[string]any{}
		for _, digest := range keys(s.state.ConsumerGrants) {
			g := s.state.ConsumerGrants[digest]
			grants = append(grants, map[string]any{"id": g.ID, "instances": keys(g.Instances), "workspaces": g.Workspaces, "workspace_managers": keys(g.WorkspaceManagers)})
		}
		writeJSON(w, 200, map[string]any{"grants": grants})
		return
	}
	id := r.PathValue("grant")
	for digest, g := range s.state.ConsumerGrants {
		if g.ID != id {
			continue
		}
		next := cloneState(s.state)
		delete(next.ConsumerGrants, digest)
		if err := s.saveLocked(next); err != nil {
			writeError(w, 500, "", protocol.Err("INTERNAL_ERROR", "cannot revoke grant"))
			return
		}
		s.state = next
		if g.Workspaces {
			s.workspaceChangedLocked()
		}
		w.WriteHeader(204)
		return
	}
	writeError(w, 404, "", protocol.Err("NOT_FOUND", "unknown grant"))
}
