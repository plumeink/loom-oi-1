package ois

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-core/wire"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestWorkspaceInvocation(t *testing.T) {
	const actor = `{"issuer":"deployment","subject":"actor1.dQ.cmVhZGVy"}`
	read := func(inv, session string) (*nativeSubject, bool) {
		e := wire.Envelope{Kind: "command", Payload: json.RawMessage(`{"invocation":` + inv + `,"arguments":{"caller":"untrusted"}}`)}
		return workspaceCaller(e, json.RawMessage(session))
	}
	valid := `{"caller":` + actor + `}`
	x, ok := read(valid, `"s1"`)
	if !ok || *x != (nativeSubject{"deployment", "u", "reader", "s1"}) {
		t.Fatal("direct caller", x)
	}
	for _, inv := range []string{
		`{"caller":{"issuer":"deployment","subject":"ra.dQ.cmVhZGVy"}}`,
		"null", "{}", `{"caller":` + actor + `,"on_behalf_of":` + actor + `}`,
		`{"caller":` + actor + `,"initiator":` + actor + `}`,
		`{"caller":{"issuer":"deployment","subject":"actor1.dQ==.cmVhZGVy"}}`,
		`{"caller":{"issuer":"deployment","subject":"actor1.dQ._w"}}`,
		`{"caller":{"issuer":"deployment","subject":"actor1.dQ.cmVhZGVy.other"}}`,
	} {
		if _, ok := read(inv, `"s1"`); ok {
			t.Fatal("unexpected identity", inv)
		}
	}
	for _, session := range []string{"", "null", `""`, `" invalid"`, "[]"} {
		if _, ok := read(valid, session); ok {
			t.Fatal("unexpected session", session)
		}
	}
}

func TestSignedSubjectAuthorization(t *testing.T) {
	s := Server{cfg: Config{Core: &CoreConfig{Peers: map[string]CorePeer{"ra": {ForwardCaller: true}}}}}
	const service = "office"
	s.state.InstanceID = "ois-one"
	s.state.Published = map[string]hostPublication{service: {Host: "host", Aggregate: true, Metadata: map[string]any{}}}
	s.state.Bindings = map[string]instanceBinding{service: {Actions: []BoundAction{{Name: "write_file"}, {Name: "archive_directory"}}}}
	s.state.ConsumerGrants = map[string]consumerGrant{}
	deadline := time.Now().Add(2 * time.Minute)
	claim := nativeSubject{Deployment: "deployment", Owner: "tenant", Agent: "assistant", Session: "s1"}
	withPeer := func(peer string, identity nativeSubject) context.Context {
		work := storage.Work{}
		work.Command.From = peer
		work.Command.Type = "oi.invoke"
		work.Command.Deadline = &deadline
		ctx := context.WithValue(context.Background(), nativeCommandKey{}, work)
		return context.WithValue(ctx, subjectKey{}, &identity)
	}
	allow := func(g subjectGrant) {
		s.state.ConsumerGrants[secretDigest("pair")] = consumerGrant{ID: "grant", Subjects: map[string]subjectGrant{service: g}}
	}
	verify := func(ctx context.Context, action string, ok bool) *protocol.Subject {
		t.Helper()
		subject, e := s.resolveSubjectLocked(ctx, service, action, "pair", "")
		if (e == nil) != ok || (subject != nil) != ok {
			t.Fatal(action, subject, e)
		}
		return subject
	}
	for _, kind := range []string{"session", "agent", "user"} {
		s.state.Published[service].Metadata["subject_kind"] = kind
		g := subjectGrant{Kind: kind, Namespace: "deployment", Peer: "ra", Owner: "tenant", Expires: deadline.UnixMilli(), Actions: []string{"write_file"}}
		ctx := withPeer("ra", claim)
		if kind == "user" {
			allow(g)
			verify(ctx, "write_file", false)
			g.Agent = "assistant"
			g.ID = "human-1"
		}
		allow(g)
		one := verify(ctx, "write_file", true)
		verify(context.Background(), "write_file", false)
		verify(ctx, "archive_directory", false)
		verify(withPeer("untrusted", claim), "write_file", false)
		other := claim
		other.Session = "s2"
		two := verify(withPeer("ra", other), "write_file", true)
		if (one.ID == two.ID) != (kind != "session") || one.Principal == two.Principal {
			t.Fatal(one, two)
		}
		if kind == "user" {
			other.Agent = "another"
			verify(withPeer("ra", other), "write_file", false)
			if one.ID != "human-1" {
				t.Fatal(one)
			}
		}
		other = claim
		other.Owner = "another"
		verify(withPeer("ra", other), "write_file", false)
		g.Expires = time.Now().UnixMilli() - 1
		allow(g)
		verify(ctx, "write_file", false)
	}
}
