package ois

import (
	"crypto/subtle"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

type hostPairing struct {
	Invitation  *deviceEnrollment `json:"invitation,omitempty"`
	HostID      string
	Name        string
	Code        string
	PollHash    string
	Expires     time.Time
	Approved    bool
	Rejected    bool
	Actions     []string
	Services    []string
	ManagedApps []string
}

func (s *Server) registerHostPairingRoutes() {
	s.hostPairings = map[string]*hostPairing{}
	s.mux.HandleFunc("POST /api/v1/host/invitations", s.inviteDevice)
	s.mux.HandleFunc(enrolledDevicesRoute, s.enrolledDevices)
	s.mux.HandleFunc(deviceActionRoute, s.enrolledDevices)
	s.mux.HandleFunc("GET /api/v1/channels/{channel}/workspace-binding", s.workspaceBinding)
	s.mux.HandleFunc("POST /api/v1/channels/{channel}/workspace-binding", s.workspaceBinding)
	s.mux.HandleFunc("POST /api/v1/host/pairings", s.startHostPairing)
	s.mux.HandleFunc("GET /host/pair/{id}", s.hostForm)
	s.mux.HandleFunc("POST /api/v1/host/pairings/{id}/approve", s.approveHost)
	s.mux.HandleFunc("POST /api/v1/host/pairings/{id}/reject", s.rejectHost)
	s.mux.HandleFunc("POST /api/v1/host/pairings/{id}/exchange", s.exchangeHost)
}
func (s *Server) activeHost(id string) *hostPairing {
	p := s.hostPairings[id]
	if p == nil || !p.Expires.After(time.Now()) {
		return nil
	}
	return p
}

// Both approval flows share the same bounded pool and exchange endpoint.
func (s *Server) reserveHostLocked(w http.ResponseWriter, p *hostPairing) (string, string) {
	for id := range s.hostPairings {
		if s.activeHost(id) == nil {
			delete(s.hostPairings, id)
		}
	}
	if len(s.hostPairings) >= 128 {
		writeError(w, 429, "", protocol.Err("CAPACITY_EXCEEDED", "too many pending devices"))
		return "", ""
	}
	id, poll := protocol.ID("host_"), protocol.ID("device_")
	p.PollHash = secretDigest(poll)
	p.Expires = time.Now().UTC().Add(pairingLifetime)
	s.hostPairings[id] = p
	if err := s.savePairingLocked(); err != nil {
		delete(s.hostPairings, id)
		writeError(w, 503, "", protocol.Err("UNAVAILABLE", "cannot reserve host pairing"))
		return "", ""
	}
	return id, poll
}

func (s *Server) startHostPairing(w http.ResponseWriter, r *http.Request) {
	if !s.pairingTransport(w, r) {
		return
	}
	var req struct {
		HostID string `json:"host_id"`
		Name   string `json:"name"`
	}
	if readJSON(w, r, &req) != nil || !validID(req.HostID) || len(req.Name) > 256 {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "invalid Host identity"))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.cfg.Admin.configured() {
		if _, err := s.localPairingKey(); err != nil {
			writeError(w, 500, "", protocol.Err("INTERNAL_ERROR", "approval key unavailable"))
			return
		}
	}
	raw := strings.ToUpper(protocol.ID("")[:10])
	code := raw[:5] + "-" + raw[5:]
	p := &hostPairing{HostID: req.HostID, Name: req.Name, Code: code}
	id, poll := s.reserveHostLocked(w, p)
	if id == "" {
		return
	}
	uri := s.cfg.Server.PublicURL
	if r.TLS != nil {
		uri = s.cfg.Server.httpsURL()
		if uri == "" {
			uri = "https://" + r.Host
		}
	}
	writeJSON(w, 201, map[string]any{"pairing_id": id, "code": code, "poll_token": poll, "expires_at": p.Expires, "verification_uri": uri + "/host/pair/" + id})
}

var hostPage = template.Must(template.New("Host").Parse(`<!doctype html><html lang="zh"><meta charset="utf-8"><title>批准设备接入 Loom OI</title>
<style>body{max-width:35rem;margin:3rem auto;font:16px system-ui;padding:1rem}label,input{display:block;width:100%}input,button{padding:.6rem;margin:.4rem 0 1rem}</style>
<h2>批准设备接入</h2><p>{{.Name}} · {{.HostID}}</p>
<form><label>设备显示的配对码<input name="code" required></label><label>管理员凭据<input name="admin" type="password" required></label>
<label>允许发布的管理 Action（逗号分隔，可留空）<input name="actions"></label><label>允许发布的 Service 名称（逗号分隔，可留空）<input name="services"></label>
<label>信任的管理 App 实例（逗号分隔，可留空）<input name="managed" placeholder="workspace-manager"></label>
<p>只填写你信任的实例。每个管理 App 可以发布自己的服务和同名前缀的项目服务。</p>
<p>此授权仅允许设备登记并发布指定服务。调用者需要另获使用权。</p><button>批准连接</button></form><output></output>
<script>document.querySelector('form').onsubmit=async e=>{e.preventDefault();const data=new FormData(e.target),list=k=>data.get(k).split(',').map(x=>x.trim()).filter(Boolean);
const res=await fetch('/api/v1/host/pairings/'+location.pathname.split('/').pop()+'/approve',{method:'POST',headers:{Authorization:'Bearer '+data.get('admin'),'Content-Type':'application/json'},body:JSON.stringify({code:data.get('code'),management_actions:list('actions'),publish_services:list('services'),managed_apps:list('managed')})});
document.querySelector('output').textContent=res.ok?'已批准，请返回设备。':(await res.json()).error.message;if(res.ok)e.target.remove()}</script></html>`))

func (s *Server) hostForm(w http.ResponseWriter, r *http.Request) {
	if !s.pairingTransport(w, r) {
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	p := s.activeHost(r.PathValue("id"))
	if p == nil || p.Invitation != nil {
		pairingGone(w)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; connect-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; form-action 'none'; frame-ancestors 'none'")
	_ = hostPage.Execute(w, p)
}
func (s *Server) rejectHost(w http.ResponseWriter, r *http.Request) {
	if !s.approvalAuth(w, r) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.activeHost(r.PathValue("id"))
	if p == nil || p.Approved {
		pairingGone(w)
		return
	}
	p.Rejected = true
	if err := s.savePairingLocked(); err != nil {
		p.Rejected = false
		writeError(w, 503, "", protocol.Err("UNAVAILABLE", "cannot reject pairing"))
		return
	}
	writeJSON(w, 200, map[string]bool{"rejected": true})
}
func (s *Server) approveHost(w http.ResponseWriter, r *http.Request) {
	if !s.approvalAuth(w, r) {
		return
	}
	var req struct {
		Code        string   `json:"code"`
		Actions     []string `json:"management_actions"`
		Services    []string `json:"publish_services"`
		ManagedApps []string `json:"managed_apps"`
	}
	if readJSON(w, r, &req) != nil {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "invalid approval"))
		return
	}
	for _, group := range [][]string{req.Actions, req.Services, req.ManagedApps} {
		seen := map[string]bool{}
		for _, id := range group {
			if !validID(id) || seen[id] {
				writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "invalid or duplicate permission"))
				return
			}
			seen[id] = true
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.activeHost(r.PathValue("id"))
	if p == nil || p.Rejected || p.Approved {
		pairingGone(w)
		return
	}
	if subtle.ConstantTimeCompare([]byte(p.Code), []byte(strings.ToUpper(strings.TrimSpace(req.Code)))) != 1 {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "code does not match"))
		return
	}
	for id, ch := range s.state.Channels {
		if id == p.HostID || ch.ExpectedHostID == p.HostID {
			writeError(w, 409, "", protocol.Err("HOST_BOUND", "Host already has a channel"))
			return
		}
	}
	p.Approved = true
	p.Actions = req.Actions
	p.Services = req.Services
	p.ManagedApps = req.ManagedApps
	if err := s.savePairingLocked(); err != nil {
		p.Approved = false
		writeError(w, 503, "", protocol.Err("UNAVAILABLE", "cannot approve pairing"))
		return
	}
	writeJSON(w, 200, map[string]string{"host_id": p.HostID, "channel_id": p.HostID})
}
func (s *Server) exchangeHost(w http.ResponseWriter, r *http.Request) {
	if !s.pairingTransport(w, r) {
		return
	}
	var req struct {
		Poll string `json:"poll_token"`
	}
	if readJSON(w, r, &req) != nil {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "poll_token required"))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	pairID := r.PathValue("id")
	p := s.activeHost(pairID)
	if p == nil || p.Rejected || subtle.ConstantTimeCompare([]byte(secretDigest(req.Poll)), []byte(p.PollHash)) != 1 {
		pairingGone(w)
		return
	}
	if !p.Approved {
		writeJSON(w, 202, map[string]string{"state": "pending"})
		return
	}
	id := p.HostID
	token := "oi_host_" + secretDigest(s.state.InstanceID+"/"+id+"/"+req.Poll)
	if p.Invitation != nil {
		if !p.Invitation.enabled(s.cfg.DeviceInvites) {
			pairingGone(w)
			return
		}
		// The invitation is single-use. Even its issuer cannot derive the
		// permanent channel credential from a copy of the poll secret.
		token = protocol.ID("oi_host_")
	}
	if s.state.HostTokens[id] != secretDigest(token) {
		for chID, ch := range s.state.Channels {
			if chID == id || ch.ExpectedHostID == id {
				writeError(w, 409, "", protocol.Err("HOST_BOUND", "Host already bound"))
				return
			}
		}
		next := cloneState(s.state)
		next.Channels[id] = Channel{Description: p.Name, ExpectedHostID: id, ManagementActions: p.Actions, PublishServices: p.Services, ManagedApps: p.ManagedApps}
		next.HostTokens[id] = secretDigest(token)
		if p.Invitation != nil {
			if next.DeviceEnrollments == nil {
				next.DeviceEnrollments = map[string]deviceEnrollment{}
			}
			next.DeviceEnrollments[id] = *p.Invitation
			delete(s.hostPairings, pairID)
		}
		if err := s.saveLocked(next); err != nil {
			if p.Invitation != nil {
				s.hostPairings[pairID] = p
			}
			writeError(w, 500, "", protocol.Err("INTERNAL_ERROR", "cannot persist channel"))
			return
		}
		s.state = next
	}
	writeJSON(w, 200, map[string]any{"host_id": id, "channel_id": id, "token": token, "instance_id": s.state.InstanceID, "management_actions": p.Actions})
}
