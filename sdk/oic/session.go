package oic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

type route struct{ app, action string }
type routeInfo struct {
	ready            bool
	revision, format string
}
type registration struct {
	actions map[route]routeInfo
	receive func(Frame)
}

// Session is one authenticated, negotiated connection. It owns a single
// reader and serializes concurrent writes, including registration snapshots.
type Session struct {
	ws                 *websocket.Conn
	done               chan struct{}
	once               sync.Once
	serving            atomic.Bool
	formats            []string
	host               string
	writes             sync.Mutex
	pending            sync.Map // correlation id -> chan Frame
	mu                 sync.Mutex
	queue              []registration
	current, confirmed map[route]routeInfo
}

// Done closes when this connection ends.
func (s *Session) Done() <-chan struct{} { return s.done }

// Close releases the session. It can be called from any goroutine.
func (s *Session) Close() { s.once.Do(func() { close(s.done); _ = s.ws.Close() }) }

// Formats returns the negotiated result formats.
func (s *Session) Formats() []string { return slices.Clone(s.formats) }

func (s *Session) write(msg []byte) error {
	_ = s.ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
	err := s.ws.WriteMessage(websocket.TextMessage, msg)
	if err != nil {
		s.Close()
	}
	return err
}
func (s *Session) send(f Frame) error {
	data, e := protocol.MarshalFrame(f, false)
	if e != nil {
		if f.Type != "result" && f.Type != "error" {
			return e
		}
		problem := Failure("RESULT_TOO_LARGE", "result exceeds the channel frame limit")
		problem.CallID = f.CallID
		data, e = protocol.MarshalFrame(problem, false)
		if e != nil {
			return e
		}
	}
	s.writes.Lock()
	defer s.writes.Unlock()
	return s.write(data)
}

// Register replaces the whole registration. Pass nil apps to withdraw.
// receive runs once on the reader for this snapshot's registered frame, in
// order, and must not block. PublishedApps reports the actual service grants.
// Use a goroutine to issue requests after an acknowledgement.
func (s *Session) Register(host HostInfo, apps []AppInfo, receive func(Frame)) error {
	if host.ID == "" {
		host.ID = s.host
	}
	if host.ID != s.host {
		return errors.New("registration host differs from bound host")
	}
	actions := map[route]routeInfo{}
	for _, app := range apps {
		for _, action := range app.Actions {
			actions[route{app.App, action.Name}] = routeInfo{
				ready: app.Ready && action.Ready, revision: action.Revision, format: action.ResultFormat,
			}
		}
	}
	data, err := protocol.MarshalFrame(Frame{Type: "register", Host: &host, Apps: apps}, false)
	if err != nil {
		return err
	}
	s.writes.Lock()
	defer s.writes.Unlock()
	s.mu.Lock()
	if len(s.queue) >= 1024 {
		s.mu.Unlock()
		return protocol.Err("CAPACITY_EXCEEDED", "too many pending registrations")
	}
	s.queue = append(s.queue, registration{actions, receive})
	s.current = actions
	s.mu.Unlock()
	return s.write(data)
}
func (s *Session) registered(f Frame) error {
	s.mu.Lock()
	if len(s.queue) == 0 {
		s.mu.Unlock()
		return errors.New("unexpected registration acknowledgement")
	}
	reg := s.queue[0]
	s.queue[0] = registration{}
	s.queue = s.queue[1:]
	s.confirmed = reg.actions
	s.mu.Unlock()
	if reg.receive != nil {
		reg.receive(f)
	}
	return nil
}

// Request sends an authorized upstream operation and waits for the associated
// request_result. ChildID is the stable logical request ID. CallID is always
// local to this transport attempt. Errors after sending never cause a replay.
func (s *Session) Request(ctx context.Context, f Frame) (Frame, error) {
	return s.RequestWithDispatch(ctx, f, nil)
}

// RequestWithDispatch runs sent after the frame has been written, before
// waiting for its response. A successful write is not a delivery receipt.
func (s *Session) RequestWithDispatch(ctx context.Context, f Frame, sent func()) (Frame, error) {
	if err := ctx.Err(); err != nil {
		return Frame{}, err
	}
	select {
	case <-s.done:
		return Frame{}, protocol.Err("CHANNEL_UNAVAILABLE", "connection is closed")
	default:
	}
	switch f.Type {
	case "request", "publish", "subscribe", "unsubscribe", "catalog", "request_status", "request_cancel", "subscriptions", "subscribe_action", "unsubscribe_action", "execution_report":
	default:
		return Frame{}, errors.New("unsupported OIC request type")
	}
	if f.App == "" {
		return Frame{}, errors.New("source app required")
	}
	f.CallID = protocol.ID("up_")
	if f.ChildID == "" {
		f.ChildID = f.CallID
	}
	f.ChannelID, f.HostID, f.Connection = "", "", ""
	f.Context = Caller{}
	ch := make(chan Frame, 1)
	s.pending.Store(f.CallID, ch)
	defer s.pending.Delete(f.CallID)
	if err := s.send(f); err != nil {
		return Frame{}, protocol.Err("CALL_RESULT_UNKNOWN", "could not confirm delivery")
	}
	if sent != nil {
		sent()
	}
	decode := func(r Frame) (Frame, error) {
		if r.Error != nil {
			return r, r.Error
		}
		if len(r.Result) == 0 {
			return r, protocol.Err("CALL_RESULT_UNKNOWN", "no result received")
		}
		return r, nil
	}
	select {
	case r := <-ch:
		return decode(r)
	case <-s.done:
	case <-ctx.Done():
	}
	// A response may already be buffered when the server closes the socket.
	select {
	case r := <-ch:
		return decode(r)
	default:
		return Frame{}, protocol.Err("CALL_RESULT_UNKNOWN", "connection lost or deadline elapsed, verify request before retrying")
	}
}

// Call invokes a fixed service member as the named local application.
func (s *Session) Call(ctx context.Context, app, requestID, service, action string, source Source, revision string, input map[string]any) (Frame, error) {
	if requestID == "" || source.Channel == "" || source.App == "" || source.Action == "" {
		return Frame{}, errors.New("stable request id and fixed source required")
	}
	return s.Request(ctx, Frame{Type: "request", Target: "instance", App: app, InstanceRef: service, Action: action, Input: input, ExpectedSource: &source, ExpectedRevision: revision, ChildID: requestID})
}

// Publish submits a fact with a producer-assigned identity.
func (s *Session) Publish(ctx context.Context, app, event, id string, payload map[string]any) (Frame, error) {
	if id == "" {
		return Frame{}, errors.New("stable event id required")
	}
	return s.Request(ctx, Frame{Type: "publish", App: app, Event: event, EventID: id, ChildID: id, Payload: payload})
}

// Subscribe starts at the current head (empty cursor) or replays after a
// committed cursor. Retry the same registration with the same worker and id.
func (s *Session) Subscribe(ctx context.Context, app, worker, id, service, event, cursor string) (Frame, error) {
	if worker == "" || id == "" {
		return Frame{}, errors.New("worker and subscription request id required")
	}
	return s.Request(ctx, Frame{Type: "subscribe", App: app, WorkerID: worker, ChildID: id, InstanceRef: service, Event: event, Cursor: cursor})
}

// Unsubscribe uses the opaque subscription_id returned by Subscribe.
func (s *Session) Unsubscribe(ctx context.Context, app, worker, subscription string) (Frame, error) {
	return s.Request(ctx, Frame{Type: "unsubscribe", App: app, WorkerID: worker, SubscriptionID: subscription})
}

func (s *Session) accept(f Frame) (string, *Error) {
	if f.Type == "event" {
		return FormatJSON, nil
	}
	if f.Context.AccessIdentity == "" || f.Context.InstanceRef == "" {
		return "", protocol.Err("ACCESS_DENIED", "missing caller identity")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := route{f.App, f.Action}
	r1, enabled := s.current[key]
	r2, acknowledged := s.confirmed[key]
	if !enabled || !acknowledged {
		return "", protocol.Err("ACTION_UNAVAILABLE", "action is not registered")
	}
	if !protocol.SupportsFormat(s.formats, r1.format) || !protocol.SupportsFormat(s.formats, r2.format) {
		return "", protocol.Err("RESULT_FORMAT_UNSUPPORTED", "this connection cannot deliver the registered result format")
	}
	if !r1.ready || !r2.ready {
		return "", protocol.Err("ACTION_UNAVAILABLE", "action is not ready")
	}
	if r1 != r2 || r1.revision != f.Context.ActionRevision {
		return "", protocol.Err("REVISION_CONFLICT", "action revision changed")
	}
	return r1.format, nil
}

func (s *Session) heartbeat() {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-t.C:
			if s.send(Frame{Type: "ping"}) != nil {
				return
			}
		}
	}
}

// Serve is the sole reader and runs until disconnection or cancellation.
// Invocations are accepted on this session only after acknowledgement of their
// registration. Context cancellation can race with a real external effect.
// Handlers must reconcile persistent effects by the supplied operation key.
func (s *Session) Serve(ctx context.Context, h Handlers) error {
	if !s.serving.CompareAndSwap(false, true) {
		return errors.New("session already serving")
	}
	live, cancel := context.WithCancel(ctx)
	defer cancel()
	defer s.Close()
	stop := context.AfterFunc(live, s.Close)
	defer stop()
	go s.heartbeat()
	var calls sync.Map
	slots := make(chan struct{}, 256)
	for {
		_ = s.ws.SetReadDeadline(time.Now().Add(30 * time.Second))
		f, e := readFrame(s.ws)
		if e != nil {
			return e
		}
		switch f.Type {
		case "ping":
			if err := s.send(Frame{Type: "pong"}); err != nil {
				return err
			}
		case "pong":
		case "registered":
			if err := s.registered(f); err != nil {
				return err
			}
		case "revoke":
			if h.Revoke != nil {
				h.Revoke(f)
			}
		case "invoke", "event":
			handle := h.Invoke
			if f.Type == "event" {
				handle = h.Event
			}
			if f.CallID == "" {
				return errors.New("incoming operation requires a call ID")
			}
			format, err := s.accept(f)
			if err == nil && handle == nil {
				err = protocol.Err("APP_UNAVAILABLE", "handler not registered")
			}
			if err == nil {
				select {
				case slots <- struct{}{}:
				default:
					err = protocol.Err("CAPACITY_EXCEEDED", "too many in-flight calls")
				}
			}
			if err != nil {
				if e := s.send(Frame{Type: "error", Error: err, CallID: f.CallID}); e != nil {
					return e
				}
				continue
			}
			work, abort := context.WithCancel(live)
			if _, dup := calls.LoadOrStore(f.CallID, abort); dup {
				abort()
				<-slots
				if e := s.send(Frame{Type: "error", Error: protocol.Err("CALL_ID_CONFLICT", "operation already in progress"), CallID: f.CallID}); e != nil {
					return e
				}
				continue
			}
			go func() {
				defer func() { abort(); calls.Delete(f.CallID); <-slots }()
				r := handle(work, f)
				if r.Type == "result" {
					if err := protocol.ValidateResult(format, r); err != nil {
						var pe *Error
						if !errors.As(err, &pe) {
							pe = protocol.Err("EXECUTION_ERROR", "invalid handler result")
						}
						r = Frame{Type: "error", Error: pe}
					}
				} else if r.Type != "error" || r.Error == nil {
					r = Failure("EXECUTION_ERROR", "invalid handler response")
				}
				r.CallID = f.CallID
				if s.send(r) != nil {
					s.Close()
				}
			}()
		case "cancel":
			if fn, ok := calls.Load(f.CallID); ok {
				fn.(context.CancelFunc)()
			}
		case "request_result":
			if ch, ok := s.pending.LoadAndDelete(f.CallID); ok {
				ch.(chan Frame) <- f
			}
		case "error":
			if f.Error != nil {
				return f.Error
			}
			return errors.New("OIS reported an error")
		default:
			return fmt.Errorf("unexpected OIS frame %q", f.Type)
		}
	}
}

func readFrame(ws *websocket.Conn) (protocol.Frame, error) {
	kind, b, err := ws.ReadMessage()
	if err != nil {
		return protocol.Frame{}, err
	}
	var f protocol.Frame
	if kind != websocket.TextMessage {
		return f, fmt.Errorf("expected a JSON text frame")
	}
	if err := protocol.ValidateJSON(b); err != nil {
		return f, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err = dec.Decode(&f); err != nil {
		return f, err
	}
	return f, nil
}
