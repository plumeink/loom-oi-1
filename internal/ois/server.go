package ois

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

type snapshot struct {
	Host protocol.HostInfo
	Apps []protocol.AppInfo
}

type Server struct {
	executions        map[string]*execution
	executionReports  map[string]executionReport
	executionForwards atomic.Uint64
	connections       sync.WaitGroup
	revision          int64
	remote            map[string]*connection
	native            *nativeRuntime
	cfg               Config
	mu                sync.RWMutex
	state             persisted
	live              map[string]*connection
	snapshots         map[string]snapshot
	pending           map[string]*pendingCall
	sessions          map[string]*mcpSession
	pairings          map[string]*consumerPairing
	hostPairings      map[string]*hostPairing
	catalogKey        [32]byte
	workspaces        map[string][]workspaceProfile
	workspaceManagers map[string]bool
	workspaceIssues   []workspaceIssue
	workspaceDirty    bool
	draining          bool
	nativeWorkers     int
	httpCalls         int
	closed            bool
	mux               *http.ServeMux
}

func New(configPath string) (*Server, error) {
	cfg, err := loadConfig(configPath)
	if err != nil {
		return nil, err
	}
	st, err := loadState(cfg)
	if err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, state: st, live: make(map[string]*connection), snapshots: make(map[string]snapshot), pending: make(map[string]*pendingCall), sessions: make(map[string]*mcpSession)}
	s.mux = http.NewServeMux()
	if err := s.validateExecutionPolicies(); err != nil {
		return nil, err
	}
	s.mux.HandleFunc("GET /api/v1/executions/{operation}", s.executionStatus)
	s.mux.HandleFunc("DELETE /api/v1/executions/{operation}", s.executionRevoke)
	s.registerConsumerRoutes()
	s.registerHostPairingRoutes()
	if err := s.startNative(); err != nil {
		return nil, err
	}
	s.mux.HandleFunc("/healthz", s.health)
	s.mux.HandleFunc("/api/v1/oic/connect", s.connect)
	if cfg.RegistryArtifacts != nil {
		s.mux.HandleFunc(registryDownloadPattern, s.registryDownload)
	}
	s.mux.HandleFunc("/api/v1/exec", s.restExec)
	s.mux.HandleFunc("GET /api/v1/consumer/events", s.eventStream)
	s.mux.HandleFunc("/api/v1/", s.admin)
	s.mux.HandleFunc("/mcp/", s.mcp)
	return s, nil
}

// Config returns startup settings and credential references, never resolved tokens.
func (s *Server) Config() Config {
	b, _ := json.Marshal(s.cfg)
	var cfg Config
	_ = decodeJSONNumbers(b, &cfg)
	return cfg
}

func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if !s.validOrigin(r) {
			writeError(w, http.StatusForbidden, "", protocol.Err("FORBIDDEN", "origin is not permitted"))
			return
		}
		if s.native != nil {
			s.mu.Lock()
			err := s.refreshSharedLocked(r.Context())
			s.mu.Unlock()
			if err != nil {
				writeError(w, 503, "", protocol.Err("UNAVAILABLE", "shared state not available"))
				return
			}
		}
		s.mu.Lock()
		closed := s.closed || s.draining
		expected := r.Header.Get("Loom-Expected-Instance")
		wrongInstance := expected != "" && expected != s.state.InstanceID
		_, pattern := s.mux.Handler(r)
		dav := pattern == "/api/v1/dav/{service}/{mapping}/{path...}"
		if !closed && (dav || pattern == registryDownloadPattern || pattern == deviceActionRoute || r.Method == http.MethodPost && (r.URL.Path == "/api/v1/exec" || strings.HasPrefix(r.URL.Path, "/mcp/"))) {
			s.httpCalls++
			defer func() { s.mu.Lock(); s.httpCalls--; s.mu.Unlock() }()
		}
		s.mu.Unlock()
		if wrongInstance {
			writeError(w, http.StatusConflict, "", protocol.Err("INSTANCE_CHANGED", "unexpected OIS instance"))
			return
		}
		deviceRoute := pattern == "POST /api/v1/host/invitations" || pattern == enrolledDevicesRoute || pattern == deviceActionRoute
		if cfg := s.cfg.DeviceInvites; cfg != nil && matchesEnv(token(r), cfg.IssuerEnv) && !deviceRoute {
			writeError(w, 403, "", protocol.Err("FORBIDDEN", "credential is restricted to device enrollment and approved device actions"))
			return
		}
		if strings.HasPrefix(token(r), pairedPrefix) {
			path := r.URL.Path
			execution := pattern == "GET /api/v1/executions/{operation}" || pattern == "DELETE /api/v1/executions/{operation}"
			if !dav && !execution && path != "/api/v1/consumer/services" && path != "/api/v1/consumer/core" && path != "/api/v1/consumer/events" && path != "/api/v1/exec" && !strings.HasPrefix(path, "/mcp/") {
				writeError(w, http.StatusForbidden, "", protocol.Err("FORBIDDEN", "credential is restricted to Service consumption"))
				return
			}
			if !s.pairingTransport(w, r) {
				return
			}
		}
		if (s.workspaceCredential(token(r)) || s.managementCredential(token(r))) && (r.URL.Path == "/api/v1/consumer/services" || r.URL.Path == "/api/v1/exec") && !s.pairingTransport(w, r) {
			return
		}
		if closed {
			writeError(w, http.StatusServiceUnavailable, "", protocol.Err("UNAVAILABLE", "server is closing"))
			return
		}
		s.mux.ServeHTTP(w, r)
	})
}

// Shutdown stops admission but keeps live sockets, ownership renewals and
// receipt processing available to previously dispatched operations. Native
// workers exit only after persisting their response and transactional outbox.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.draining = true
	s.mu.Unlock()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		s.mu.RLock()
		idle := len(s.pending) == 0 && s.nativeWorkers == 0 && s.httpCalls == 0
		s.mu.RUnlock()
		if idle {
			return s.Close()
		}
		select {
		case <-ctx.Done():
			// Do not replay or assume cancellation if the execution owner
			// has not confirmed an outcome by the deployment deadline.
			return s.Close()
		case <-tick.C:
		}
	}
}

func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	conns := make([]*connection, 0, len(s.live))
	for _, c := range s.live {
		conns = append(conns, c)
	}
	for _, p := range s.pending {
		p.complete(outcome{err: protocol.Err("CALL_RESULT_UNKNOWN", "server closed after accepting the call")})
	}
	s.mu.Unlock()
	for _, c := range conns {
		c.close()
	}
	s.connections.Wait()
	if s.native != nil {
		s.native.stop()
	}
	return nil
}

func (s *Server) validOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	canonical := u.Scheme + "://" + u.Host
	// A loopback browser can open the pairing page by its literal IP even
	// when the listener advertised "localhost". Only accept its own origin.
	if strings.HasPrefix(r.URL.Path, "/pair/") && r.TLS == nil && s.securePairing(r) &&
		strings.EqualFold(canonical, "http://"+r.Host) {
		return true
	}
	for _, allowed := range s.cfg.Server.AllowedOrigins {
		if strings.EqualFold(strings.TrimRight(allowed, "/"), canonical) {
			return true
		}
	}
	if secure := s.cfg.Server.httpsURL(); secure != "" && strings.EqualFold(secure, canonical) {
		return true
	}
	if s.cfg.Server.PublicURL != "" {
		return strings.EqualFold(s.cfg.Server.PublicURL, canonical)
	}
	// Without a configured public origin, only an exact same-origin request is accepted.
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return strings.EqualFold(canonical, scheme+"://"+r.Host)
}

func token(r *http.Request) string {
	f := strings.Fields(r.Header.Get("Authorization"))
	if len(f) != 2 || !strings.EqualFold(f[0], "Bearer") {
		return ""
	}
	return f[1]
}

func matchesEnv(t, env string) bool {
	// Empty is the explicit anonymous mode. A configured-but-missing variable
	// remains fail-closed, and arbitrary client headers never create identities.
	if env == "" {
		return true
	}
	want := os.Getenv(env)
	return t != "" && want != "" && subtle.ConstantTimeCompare([]byte(t), []byte(want)) == 1
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) error {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, protocol.MaxFrameBytes))
	if err != nil {
		return err
	}
	if err := protocol.ValidateJSON(raw); err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	d.DisallowUnknownFields()
	return d.Decode(v)
}

// Measure the serialized consumer envelope before writing any HTTP headers.
func writeBoundedJSON(w http.ResponseWriter, status int, v any) bool {
	data, err := json.Marshal(v)
	if err != nil || len(data)+1 > protocol.MaxFrameBytes {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(data, '\n'))
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, id string, err *protocol.Error) {
	body := struct {
		CallID string          `json:"call_id,omitempty"`
		Error  *protocol.Error `json:"error"`
	}{id, err}
	if !writeBoundedJSON(w, status, body) {
		body.Error = protocol.Err("RESULT_TOO_LARGE", "error response exceeds the HTTP budget")
		writeJSON(w, 422, body)
	}
}

func errorStatus(e *protocol.Error) int {
	switch e.Code {
	case "UNAUTHENTICATED":
		return 401
	case "FORBIDDEN", "HTTPS_REQUIRED", "ACCESS_DENIED":
		return 403
	case "NOT_FOUND":
		return 404
	case "INVALID_REQUEST":
		return 400
	case "RESOURCE_IN_USE", "BINDING_IMMUTABLE", "BINDING_CHANGED", "CHANNEL_CONNECTED", "SESSION_BUSY", "CALL_ID_CONFLICT", "ALIAS_CONFLICT", "REVISION_CONFLICT", "IDEMPOTENCY_CONFLICT", "WORKSPACE_MISMATCH":
		return 409
	case "CHANNEL_UNAVAILABLE", "APP_UNAVAILABLE", "CAPACITY_EXCEEDED":
		return 503
	case "CALL_RESULT_UNKNOWN":
		return 504
	case "INTERNAL_ERROR", "STORAGE_ERROR", "WORKSPACE_CLEANUP_FAILED":
		return 500
	case "EXECUTION_ERROR":
		return 502
	default:
		return 422
	}
}

func keys[T any](m map[string]T) []string {
	result := make([]string, 0, len(m))
	for k := range m {
		result = append(result, k)
	}
	sort.Strings(result)
	return result
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, 200, map[string]any{"status": "ok"})
}

func (s *Server) availableLocked(src Source) bool {
	_, ready := s.readyActionLocked(src)
	return ready
}

func (s *Server) readyActionLocked(src Source) (protocol.ActionInfo, bool) {
	c := s.registeredLocked(src.Channel)
	if c == nil || !c.registered {
		return protocol.ActionInfo{}, false
	}
	return s.catalogActionLocked(src)
}

func (s *Server) catalogActionLocked(src Source) (protocol.ActionInfo, bool) {
	for _, app := range s.snapshots[src.Channel].Apps {
		if app.App == src.App {
			for _, action := range app.Actions {
				if action.Name == src.Action {
					return action, app.Ready && action.Ready
				}
			}
		}
	}
	return protocol.ActionInfo{}, false
}

func authorizeAccess(id string, access Access, bearer string, secure bool) (string, *protocol.Error) {
	if access.RequireHTTPS && !secure {
		return "", protocol.Err("HTTPS_REQUIRED", "this service requires an HTTPS connection")
	}
	if !matchesEnv(bearer, access.CredentialEnv) {
		return "", protocol.Err("UNAUTHENTICATED", "valid service credentials are required")
	}
	if access.CredentialEnv == "" {
		return "anonymous:" + id, nil
	}
	return "consumer:" + id + ":" + access.CredentialEnv, nil
}

func duration(ms int) time.Duration { return time.Duration(ms) * time.Millisecond }
