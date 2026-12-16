package ois

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-core/transport"
	"github.com/wyw-ai/loom-core/wire"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Secrets are resolved by the host. A peer can consume only services granted
// to its bound principal, never an identity selected in a command body.
type CoreConfig struct {
	Local       bool                `yaml:"local,omitempty" json:"local,omitempty"`
	Realm       string              `yaml:"realm" json:"realm"`
	Endpoint    string              `yaml:"endpoint" json:"endpoint"`
	RedisURLEnv string              `yaml:"redis_url_env" json:"redis_url_env"`
	DatabaseEnv string              `yaml:"database_env,omitempty" json:"database_env,omitempty"`
	Peers       map[string]CorePeer `yaml:"peers" json:"peers"`
}
type CorePeer struct {
	Channel          string `yaml:"channel,omitempty" json:"channel,omitempty"`
	KeyEnv           string `yaml:"key_env" json:"key_env"`
	ConsumerTokenEnv string `yaml:"consumer_token_env" json:"consumer_token_env"`
	RedisURLEnv      string `yaml:"redis_url_env,omitempty" json:"redis_url_env,omitempty"`
	ForwardCaller    bool   `yaml:"forward_caller,omitempty" json:"forward_caller,omitempty"`
}
type nativeRuntime struct {
	ctx         context.Context
	cancel      context.CancelFunc
	instance    string
	store       *storage.Store
	closeClient func() error
	wg          sync.WaitGroup
}

func (n *nativeRuntime) stop() { n.cancel(); n.wg.Wait(); n.closeClient(); n.store.DB.Close() }
func (n *nativeRuntime) background(fn func(context.Context)) {
	n.wg.Add(1)
	go func() { defer n.wg.Done(); fn(n.ctx) }()
}
func pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
func (s *Server) startNative() error {
	cfg := s.cfg.Core
	if cfg == nil {
		return nil
	}
	if _, conflict := cfg.Peers[localSource]; conflict || cfg.Endpoint == localSource || !wire.RoutePart(cfg.Realm) || !wire.RoutePart(cfg.Endpoint) {
		return errors.New("invalid Core realm or endpoint")
	}
	url := os.Getenv(cfg.RedisURLEnv)
	if cfg.Local {
		if cfg.DatabaseEnv != "" || len(cfg.Peers) > 0 || cfg.RedisURLEnv != "" {
			return errors.New("local Core requires single-process SQLite without Redis peers")
		}
	}
	db := s.cfg.Server.DataFile + ".core.db"
	if cfg.DatabaseEnv != "" {
		db = os.Getenv(cfg.DatabaseEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store, err := storage.Open(ctx, db, cfg.Realm+"/"+cfg.Endpoint)
	if err != nil {
		return fmt.Errorf("open Core storage: %w", err)
	}
	n := &nativeRuntime{store: store, instance: protocol.ID("oisproc_"), closeClient: func() error { return nil }}
	n.ctx, n.cancel = context.WithCancel(context.Background())
	s.native = n
	if err := s.openShared(ctx); err != nil {
		n.stop()
		return fmt.Errorf("OIS shared database: %w", err)
	}
	if !cfg.Local {
		if err := s.attachStreams(ctx, n, cfg, url); err != nil {
			n.stop()
			return err
		}
	}
	if err := n.touch(ctx); err != nil {
		n.stop()
		return err
	}
	n.background(n.presence)
	n.background(s.processReplays)
	n.background(s.maintainEventHistory)
	s.nativeWorkers = 4
	for range s.nativeWorkers {
		n.background(s.processNative)
	}
	s.mux.HandleFunc("GET /api/v1/consumer/core", s.discoverCore)
	return nil
}

func (s *Server) attachStreams(ctx context.Context, n *nativeRuntime, cfg *CoreConfig, url string) error {
	store := n.store
	client, err := transport.Client(url)
	if err != nil {
		return err
	}
	n.closeClient = client.Close
	if err = client.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("Core Redis unavailable: %w", err)
	}
	for name, peer := range cfg.Peers {
		if peer.Channel != "" {
			channel, ok := s.state.Channels[peer.Channel]
			if !ok || channel.ExpectedHostID != name {
				return fmt.Errorf("Core peer %q requires a channel with matching expected_host_id", name)
			}
		}
		route := wire.Route{Realm: cfg.Realm, From: name, To: cfg.Endpoint}
		secret := []byte(os.Getenv(peer.KeyEnv))
		if !route.Valid() || len(secret) == 0 || os.Getenv(peer.ConsumerTokenEnv) == "" {
			return fmt.Errorf("invalid Core peer or missing credential for %q", name)
		}
		if peer.ForwardCaller {
			for other, binding := range cfg.Peers {
				if (other != name && string(secret) == os.Getenv(binding.KeyEnv)) || string(secret) == os.Getenv(binding.ConsumerTokenEnv) {
					return fmt.Errorf("Core peer %q requires a dedicated signing key for caller forwarding", name)
				}
			}
		}
		in := transport.Stream{Client: client, Route: route, Secret: secret}
		out := transport.Stream{Client: client, Route: route.Reverse(), Secret: secret}
		if err = in.Prepare(ctx); err != nil {
			return fmt.Errorf("prepare Core stream: %w", err)
		}
		n.background(func(ctx context.Context) {
			for ctx.Err() == nil {
				_ = in.Receive(ctx, n.instance, 3*time.Second, func(ctx context.Context, d transport.Delivery) error {
					id := storage.Digest(in.Route.Key(), d.ID)
					if d.Invalid != nil {
						return store.Quarantine(ctx, id, d.Invalid.Error())
					}
					e := d.Envelope
					if e.Kind == "event" {
						return s.acceptSDKEvent(ctx, id, d)
					}
					if e.Kind == "receipt" {
						err := store.RecordReceipt(ctx, e, d.Raw)
						if errors.Is(err, storage.ErrMessageChanged) || errors.Is(err, storage.ErrUnexpectedReceipt) {
							return store.Quarantine(ctx, id, err.Error())
						}
						return err
					}
					if e.Kind != "command" {
						return store.Quarantine(ctx, id, "unsupported message")
					}
					token := os.Getenv(peer.ConsumerTokenEnv)
					if token == "" {
						return store.Quarantine(ctx, id, "peer disabled")
					}
					err := store.Accept(ctx, e, d.Raw, secretDigest(token))
					if err == nil && e.RoutingKey == "" && (e.Type == "oi.cancel" || e.Type == "oi.status") {
						// A cancellation cannot wait behind the blocked calls it
						// is trying to interrupt. The durable queue still wins on crash.
						if w, claimErr := store.TryClaim(ctx, storage.RequestKey(e, secretDigest(token)), 10*time.Second); claimErr == nil {
							id, res := s.executeNative(ctx, w)
							return store.Complete(ctx, w, nativeReply(w.Command, id, res))
						}
					}
					if errors.Is(err, storage.ErrMessageChanged) {
						return store.Quarantine(ctx, id, err.Error())
					}
					if errors.Is(err, storage.ErrRequestChanged) {
						// Conflicting retries cannot overwrite a previously accepted response.
						if err = store.Quarantine(ctx, id, err.Error()); err != nil {
							return err
						}
						tx, err := store.DB.BeginTx(ctx, nil)
						if err != nil {
							return err
						}
						defer tx.Rollback()
						resp := nativeReply(e, "", outcome{err: protocol.Err("REQUEST_CONFLICT", "request ID used with different parameters")})
						if err = store.Enqueue(ctx, tx, resp); err != nil {
							return err
						}
						return tx.Commit()
					}
					return err
				})
				pause(ctx, 250*time.Millisecond)
			}
		})
		n.background(func(ctx context.Context) {
			for ctx.Err() == nil {
				item, err := store.Next(ctx, name)
				if errors.Is(err, sql.ErrNoRows) {
					pause(ctx, 30*time.Millisecond)
					continue
				}
				if err == nil {
					err = out.SendRaw(ctx, []byte(item.Data))
				}
				if err == nil {
					err = store.Sent(ctx, item)
				}
				if err != nil {
					pause(ctx, 250*time.Millisecond)
				}
			}
		})
	}
	return nil
}
func (s *Server) discoverCore(w http.ResponseWriter, r *http.Request) {
	if !s.pairingTransport(w, r) {
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if binding := s.nativeBindingLocked(token(r)); binding != nil {
		writeJSON(w, http.StatusOK, binding)
		return
	}
	writeError(w, 403, "", protocol.Err("FORBIDDEN", "no native binding available for this consumer"))
}

func (s *Server) nativeBindingLocked(bearer string) map[string]any {
	if s.native == nil || bearer == "" {
		return nil
	}
	cfg := s.cfg.Core
	for name, peer := range cfg.Peers {
		// An issuer of caller assertions must have a private, operator-provisioned
		// signing key. Never distribute its identity through consumer discovery.
		if peer.ForwardCaller || peer.RedisURLEnv == "" || !matchesEnv(bearer, peer.ConsumerTokenEnv) {
			continue
		}
		if strings.HasPrefix(bearer, pairedPrefix) {
			_, ok := s.state.ConsumerGrants[secretDigest(bearer)]
			if !ok {
				break
			}
		}
		// Only a separately provisioned, per-peer ACL URL may leave the host.
		uri := os.Getenv(peer.RedisURLEnv)
		if uri == "" || uri == os.Getenv(cfg.RedisURLEnv) {
			break
		}
		binding := map[string]any{"realm": cfg.Realm, "endpoint": cfg.Endpoint, "peer": name, "key": os.Getenv(peer.KeyEnv), "redis_url": uri}
		if executor := s.executorLocked(bearer); executor != nil {
			binding["executor"] = executor
		}
		return binding
	}
	return nil
}

func (s *Server) executorLocked(bearer string) map[string]any {
	var executor map[string]any
	for id := range s.state.Services {
		svc, _, err := s.accessedServiceLocked(id, bearer, true, false)
		if err != nil || s.state.Published[id].Aggregate {
			continue
		}
		for _, member := range svc.Actions {
			src := member.Source
			if src.App != "code-mode" || src.Action != "execute" || !slices.Contains(s.state.Channels[src.Channel].DelegateActions, "code-mode.execute") {
				continue
			}
			if _, ok := s.catalogActionLocked(src); !ok {
				continue
			}
			if current := s.registeredLocked(src.Channel); current == nil || !current.registered {
				continue
			}
			if executor != nil {
				return nil
			}
			executor = map[string]any{"service": id, "action": member.Name, "expected_source": src}
		}
	}
	return executor
}
func (s *Server) processNative(ctx context.Context) {
	n := s.native
	defer func() { s.mu.Lock(); s.nativeWorkers--; s.mu.Unlock() }()
	for ctx.Err() == nil {
		s.mu.RLock()
		stop := s.draining || s.closed
		s.mu.RUnlock()
		if stop {
			return
		}
		w, err := n.store.Claim(ctx, n.instance, duration(s.cfg.Server.RequestTimeoutMS)+10*time.Second)
		if err != nil {
			pause(ctx, 40*time.Millisecond)
			continue
		}
		s.mu.RLock()
		stop = s.draining || s.closed
		s.mu.RUnlock()
		if stop && !w.Uncertain {
			// A claim can race shutdown. Only pre-dispatch work can go
			// back to the queue for a different replica.
			_ = n.store.Relinquish(ctx, w)
			return
		}
		id, res := s.executeNative(ctx, w)
		if id != "" && res.err != nil && res.err.Code == "CALL_RESULT_UNKNOWN" && workerDelivery(w.Command) && time.Now().Before(*w.Command.Deadline) {
			// Let this attempt's short lease expire. Do not retry an ordinary
			// Action or let a lost ACK spin in a tight requeue loop.
			continue
		}
		if res.err != nil && res.err.Code == "OWNERSHIP_CHANGED" && id == "" {
			_ = n.store.Relinquish(ctx, w)
			pause(ctx, 50*time.Millisecond)
			continue
		}
		finish, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		complete := n.store.Complete
		if w.Command.From == localSource {
			complete = n.store.CompleteLocal
		}
		err = complete(finish, w, nativeReply(w.Command, id, res))
		cancel()
		if err != nil {
			pause(ctx, time.Second)
		}
	}
}
func workerDelivery(e wire.Envelope) bool {
	if e.From != localSource || e.Type != "oi.dispatch" {
		return false
	}
	var payload struct {
		EventID string `json:"event_id"`
	}
	return json.Unmarshal(e.Payload, &payload) == nil && payload.EventID != ""
}

func nativeReply(e wire.Envelope, id string, res outcome) wire.Envelope {
	payload := map[string]any{"call_id": id}
	if len(res.localCalls) > 0 {
		payload["local_calls"] = res.localCalls
	}
	status := "succeeded"
	if res.err != nil {
		status = "rejected"
		payload["error"] = res.err
		if id != "" {
			status = "failed"
		}
		switch res.err.Code {
		case "CANCELLED":
			status = "cancelled"
		case "CALL_RESULT_UNKNOWN":
			status = "unknown"
		}
	} else {
		payload["result"] = res.result
		if res.resultFormat == protocol.FormatContent {
			payload["result_format"] = res.resultFormat
		}
	}
	b, _ := json.Marshal(payload)
	return wire.Envelope{V: 1, Kind: "receipt", Realm: e.Realm, From: e.To, To: e.From, Type: e.Type, SchemaVersion: e.SchemaVersion, RequestID: e.RequestID, CreatedAt: time.Now().UTC(), MessageID: protocol.ID("receipt_"), Seq: 1, Status: status, Payload: b, Cause: &wire.Ref{Realm: e.Realm, Producer: e.From, Kind: "message", ID: e.MessageID}}
}

type nativeCommandKey struct{}
type delegatedToolsKey struct{}

func (s *Server) executeNative(ctx context.Context, w storage.Work) (string, outcome) {
	s.mu.Lock()
	storageErr := s.refreshSharedLocked(ctx)
	s.mu.Unlock()
	if storageErr != nil {
		return "", outcome{err: protocol.Err("UNAVAILABLE", "cannot verify shared state")}
	}
	e := w.Command
	reject := func(code, msg string) (string, outcome) { return "", outcome{err: protocol.Err(code, msg)} }
	if w.Uncertain {
		return reject("CALL_RESULT_UNKNOWN", "original dispatch needs reconciliation")
	}
	if cancelled, err := s.native.store.Cancelled(ctx, w.ID); err != nil {
		return reject("UNAVAILABLE", "cannot verify cancellation")
	} else if cancelled {
		return reject("CANCELLED", "cancelled before dispatch")
	}
	if e.From == localSource {
		return s.executeLocal(ctx, w)
	}
	if e.SchemaVersion == 1 && (e.Type == "oi.status" || e.Type == "oi.cancel") {
		return s.controlNative(ctx, w)
	}
	if e.SchemaVersion != 1 || (e.Type != "oi.invoke" && e.Type != "oi.register") {
		return reject("UNSUPPORTED_PROTOCOL", "unknown command contract")
	}
	if e.Type == "oi.register" {
		return s.registerNative(w)
	}
	var req struct {
		execRequest
		Tools      *[]protocol.ToolDescriptor `json:"tools,omitempty"`
		Bindings   map[string]localBinding    `json:"local_bindings,omitempty"`
		Caller     json.RawMessage            `json:"caller,omitempty"`
		Invocation *wire.InvocationContext    `json:"invocation,omitempty"`
		Session    json.RawMessage            `json:"session_id,omitempty"`
	}
	d := json.NewDecoder(bytes.NewReader(e.Payload))
	d.UseNumber()
	d.DisallowUnknownFields()
	if d.Decode(&req) != nil || !validID(req.Service) || !validID(req.Action) || req.ExpectedSource == nil || req.Arguments == nil || len(req.IdempotencyKey) > 200 || req.VMCP != "" || req.Tool != "" {
		return reject("INVALID_REQUEST", "expected service, action, arguments and fixed source")
	}
	s.mu.RLock()
	sdk := s.sdkPeerLocked(req.ExpectedSource.Channel)
	s.mu.RUnlock()
	if (sdk == "" && e.RoutingKey != "channel:"+req.ExpectedSource.Channel) || (sdk != "" && e.RoutingKey != "") {
		return reject("BINDING_CHANGED", "resource key must match the expected channel")
	}
	if !time.Now().Before(*e.Deadline) {
		return reject("DEADLINE_EXCEEDED", "command expired before dispatch")
	}
	p, ok := s.cfg.Core.Peers[e.From]
	bearer := os.Getenv(p.ConsumerTokenEnv)
	if !ok || bearer == "" || secretDigest(bearer) != w.Principal {
		return reject("FORBIDDEN", "native authorization changed")
	}
	ctx, cancel := context.WithTimeout(ctx, duration(s.cfg.Server.RequestTimeoutMS))
	defer cancel()
	ctx, stop := s.watchCancellation(ctx, w.ID)
	defer stop()
	ctx = context.WithValue(ctx, nativeCommandKey{}, w)
	if req.Invocation != nil || req.Session != nil {
		subject, ok := workspaceCaller(e, req.Session)
		if !ok || !p.ForwardCaller || sdk != "" || req.Caller != nil {
			return reject("FORBIDDEN", "workspace invocation requires an authorized Core peer and device target")
		}
		ctx = context.WithValue(ctx, subjectKey{}, subject)
	}
	if req.Caller != nil {
		// Only the authenticated native sender can supply opaque caller data.
		// This is deliberately not a field of execRequest (HTTP/MCP).
		if !p.ForwardCaller || sdk == "" {
			return reject("FORBIDDEN", "caller forwarding requires a trusted peer and SDK destination")
		}
		var claims map[string]any
		if len(req.Caller) > 4096 || decodeJSONNumbers(req.Caller, &claims) != nil || len(claims) == 0 {
			return reject("INVALID_REQUEST", "invalid caller context")
		}
		ctx = context.WithValue(ctx, nativeCallerKey{}, claims)
	}
	var directory *localDirectory
	if len(req.Bindings) > 0 && req.Tools == nil {
		return reject("FORBIDDEN", "bindings require a delegated directory")
	}
	if req.Tools != nil {
		seen := make(map[string]bool)
		for _, tool := range *req.Tools {
			if tool.Name == "" || len(tool.Name) > 256 || seen[tool.Name] || tool.InputSchema == nil {
				return reject("INVALID_REQUEST", "invalid delegated tool descriptor")
			}
			seen[tool.Name] = true
		}
		ctx = context.WithValue(ctx, delegatedToolsKey{}, req.Tools)
		for name, b := range req.Bindings {
			if !seen[name] || !validID(b.Service) || !validID(b.Action) || b.Source.Channel == "" || b.Source.App == "" || b.Source.Action == "" {
				return reject("INVALID_REQUEST", "invalid local member binding")
			}
		}
		directory = &localDirectory{tools: seen, bindings: req.Bindings, calls: map[string]*localAttempt{}}
		ctx = context.WithValue(ctx, localDirectoryKey{}, directory)
	}
	id, res := s.invoke(ctx, req.Service, req.Action, req.Arguments, bearer, true, "", req.ExpectedSource, req.Workspace, req.IdempotencyKey, req.ExpectedRevision)
	if directory != nil {
		res.localCalls = directory.finish()
	}
	return id, res
}
func (s *Server) checkDispatch(ctx context.Context, c *connection) *protocol.Error {
	if s.native == nil {
		return nil
	}
	s.mu.RLock()
	owner := c.ownership
	s.mu.RUnlock()
	if cmd, ok := ctx.Value(nativeCommandKey{}).(storage.Work); ok {
		if err := s.native.store.BeforeDispatch(ctx, cmd, owner); err != nil {
			if cancelled, _ := s.native.store.Cancelled(context.WithoutCancel(ctx), cmd.ID); cancelled {
				return protocol.Err("CANCELLED", "cancelled before dispatch")
			}
			return protocol.Err("OWNERSHIP_CHANGED", "channel ownership or deadline changed")
		}
	} else if !s.native.store.Current(ctx, owner) {
		return protocol.Err("CHANNEL_UNAVAILABLE", "connection no longer owns this channel")
	}
	return nil
}
func (c *connection) acquireOwnership() error {
	n := c.s.native
	if n == nil {
		return nil
	}
	cfg := c.s.cfg.Core
	key := storage.Digest(cfg.Realm, cfg.Endpoint, "channel:"+c.channel)
	h, err := n.store.Acquire(n.ctx, key, n.instance, duration(c.s.cfg.Server.HeartbeatTimeoutMS))
	if err == nil {
		c.ownership = h
	}
	return err
}
func (c *connection) releaseOwnership() {
	n := c.s.native
	if n == nil || c.ownership.Generation == 0 {
		return
	}
	_ = n.store.Release(context.Background(), c.ownership)
}
func (c *connection) renewOwnership() bool {
	n := c.s.native
	if n == nil {
		return true
	}
	c.s.mu.RLock()
	h := c.ownership
	c.s.mu.RUnlock()
	if h.Generation == 0 {
		return true
	}
	return n.store.Renew(n.ctx, h, duration(c.s.cfg.Server.HeartbeatTimeoutMS)) == nil
}
