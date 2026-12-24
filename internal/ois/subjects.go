package ois

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wyw-ai/loom-core/wire"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// A pairing can bind a fixed, administrator-verified subject or authorize
// a signed Core peer to issue session/agent identities in one namespace.
// No identifier in HTTP arguments, SDK tool inputs or metadata is evidence.
type subjectGrant struct {
	Kind      string   `json:"kind"`
	Namespace string   `json:"namespace"`
	ID        string   `json:"id,omitempty"`
	Peer      string   `json:"peer,omitempty"`
	Owner     string   `json:"owner,omitempty"`
	Agent     string   `json:"agent_id,omitempty"`
	Actions   []string `json:"actions"`
	Expires   int64    `json:"expires_at_ms"`
}

type nativeSubject struct {
	Deployment, Owner, Agent, Session string
}
type subjectKey struct{}

// Decode the versioned direct caller assertion of any approved Core peer. The subsequent grant check binds
// issuer, peer, owner, actions and expiry. Session is a resource scope, not a caller.
func workspaceCaller(e wire.Envelope, rawSession json.RawMessage) (*nativeSubject, bool) {
	inv, err := e.RequireInvocation()
	var session string
	if err != nil || inv.OnBehalfOf != nil || inv.Initiator != nil ||
		!subjectPart(inv.Caller.Issuer) || len(inv.Caller.Subject) > 700 ||
		json.Unmarshal(rawSession, &session) != nil || !subjectPart(session) {
		return nil, false
	}
	fields := strings.Split(inv.Caller.Subject, ".")
	if len(fields) != 3 || fields[0] != "actor1" {
		return nil, false
	}
	for i := 1; i <= 2; i++ {
		part, err := base64.RawURLEncoding.Strict().DecodeString(fields[i])
		if err != nil || !utf8.Valid(part) || !subjectPart(string(part)) ||
			base64.RawURLEncoding.EncodeToString(part) != fields[i] {
			return nil, false
		}
		fields[i] = string(part)
	}
	return &nativeSubject{Deployment: inv.Caller.Issuer, Owner: fields[1], Agent: fields[2], Session: session}, true
}

func subjectPart(id string) bool {
	return len(id) > 0 && len(id) <= 256 && strings.TrimSpace(id) == id && !strings.ContainsAny(id, "\r\n\x00")
}

func (s *Server) subjectKindLocked(instance string) string {
	pub := s.state.Published[instance]
	if !pub.Aggregate {
		return ""
	}
	kind, _ := pub.Metadata["subject_kind"].(string)
	return kind
}
func (s *Server) subjectGrantValidLocked(instance string, g subjectGrant) bool {
	if !subjectPart(g.Namespace) || g.Expires <= time.Now().UnixMilli() || g.Kind != s.subjectKindLocked(instance) ||
		(g.Kind != "agent" && g.Kind != "session" && g.Kind != "user") || len(g.Actions) == 0 {
		return false
	}
	if g.Peer != "" {
		if s.cfg.Core == nil || !s.cfg.Core.Peers[g.Peer].ForwardCaller || !subjectPart(g.Owner) {
			return false
		}
		if g.Kind == "user" {
			// A peer cannot assert a user on its own. Bind the administrator's
			// verified user explicitly to the one authorized agent and owner.
			if !subjectPart(g.ID) || !subjectPart(g.Agent) {
				return false
			}
		} else if g.ID != "" || g.Agent != "" {
			return false
		}
	} else if !subjectPart(g.ID) || g.Owner != "" || g.Agent != "" {
		return false
	}
	for _, action := range g.Actions {
		if !slices.ContainsFunc(s.state.Bindings[instance].Actions, func(m BoundAction) bool { return m.Name == action }) {
			return false
		}
	}
	return true
}

func (s *Server) resolveSubjectLocked(ctx context.Context, instance, action, bearer, relayDigest string) (*protocol.Subject, *protocol.Error) {
	claim, _ := ctx.Value(subjectKey{}).(*nativeSubject)
	deny := protocol.Err("SUBJECT_REQUIRED", "reconnect through an approved identity with permission for this action")
	if s.subjectKindLocked(instance) == "" {
		if claim != nil {
			return nil, deny
		}
		return nil, nil
	}
	if relayDigest == "" {
		relayDigest = secretDigest(bearer)
	}
	grant := s.state.ConsumerGrants[relayDigest]
	g, ok := grant.Subjects[instance]
	if !ok || (claim != nil && g.Peer == "") || !s.subjectGrantValidLocked(instance, g) || !slices.Contains(g.Actions, action) {
		return nil, deny
	}
	subject := &protocol.Subject{Host: s.state.Published[instance].Host, Kind: g.Kind, Issuer: s.state.InstanceID, Namespace: g.Namespace, ID: g.ID, Principal: grant.ID, InstanceRef: instance, Actions: g.Actions, Expires: g.Expires}
	if g.Peer != "" {
		parent := parentFrom(ctx)
		if claim == nil || parent == nil || parent.peer != g.Peer || claim.Deployment != g.Namespace || claim.Owner != g.Owner ||
			!subjectPart(claim.Agent) || !subjectPart(claim.Session) || !time.Now().Before(parent.deadline) {
			return nil, deny
		}
		if g.Kind == "user" {
			if claim.Agent != g.Agent {
				return nil, deny
			}
		} else {
			subject.Issuer += "/" + g.Peer
			subject.Namespace = storageKey(g.Namespace, g.Owner)
			subject.ID = claim.Session
			if g.Kind == "agent" {
				subject.ID = claim.Agent
			}
		}
		subject.Principal = storageKey(grant.ID, claim.Agent, claim.Session)
		subject.Expires = min(g.Expires, parent.deadline.UnixMilli())
	}
	return subject, nil
}

func storageKey(parts ...string) string { return secretDigest(strings.Join(parts, "\x00")) }
