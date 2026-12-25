package oic_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/wyw-ai/loom-oi/sdk/oic"
)

func TestDeploymentMismatchBlocksCredential(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/loom-oi" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected credential request to %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"product":"loom-oi","instance_id":"changed"}`)
	}))
	defer server.Close()
	_, err := oic.Dial(context.Background(), oic.Config{URL: server.URL, ChannelID: "win", HostID: "embedded", InstanceID: "expected", Credential: func(context.Context) (string, error) {
		t.Fatal("loaded credential for another deployment")
		return "", nil
	}})
	if err == nil {
		t.Fatal("unexpected successful bind")
	}
}

func wait[T any](t *testing.T, ctx context.Context, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		var zero T
		return zero
	}
}

func TestReconnectDoesNotReplay(t *testing.T) {
	// The first OIS sees the request but drops the connection before replying.
	// A reconnect restores the provider, never the interrupted side effect.
	var count atomic.Int32
	sockets := make(chan *websocket.Conn, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		count.Add(1)
		sockets <- ws
	}))
	defer server.Close()
	ctx, stop := context.WithTimeout(context.Background(), 8*time.Second)
	defer stop()
	ready := make(chan *oic.Session, 3)
	finished := make(chan error, 1)
	go func() {
		finished <- oic.Run(ctx, oic.Config{URL: server.URL, ChannelID: "win", HostID: "embedded"}, func(ctx context.Context, s *oic.Session) error {
			apps := []oic.AppInfo{{App: "bridge", Ready: true, Actions: []oic.ActionInfo{{Name: "echo", Revision: "r1", Ready: true}}}}
			if err := s.Register(oic.HostInfo{}, apps, func(oic.Frame) { ready <- s }); err != nil {
				return err
			}
			return s.Serve(ctx, oic.Handlers{Invoke: func(ctx context.Context, _ oic.Frame) oic.Frame {
				<-ctx.Done()
				return oic.Failure("CANCELLED", "cancelled by caller")
			}})
		})
	}()
	receive := func(ws *websocket.Conn) oic.Frame {
		t.Helper()
		var f oic.Frame
		if err := ws.ReadJSON(&f); err != nil {
			t.Fatal(err)
		}
		return f
	}
	send := func(ws *websocket.Conn, f oic.Frame) {
		t.Helper()
		if err := ws.WriteJSON(f); err != nil {
			t.Fatal(err)
		}
	}
	connect := func() (*websocket.Conn, *oic.Session) {
		t.Helper()
		ws := wait(t, ctx, sockets)
		t.Cleanup(func() { ws.Close() })
		deadline, _ := ctx.Deadline()
		ws.SetReadDeadline(deadline)
		if f := receive(ws); f.Type != "bind" || f.HostID != "embedded" || f.ChannelID != "win" {
			t.Fatalf("bind: %+v", f)
		}
		send(ws, oic.Frame{Type: "bound", Protocol: oic.Version})
		if f := receive(ws); f.Type != "register" || len(f.Apps) != 1 || f.Apps[0].App != "bridge" {
			t.Fatalf("register: %+v", f)
		}
		send(ws, oic.Frame{Type: "registered"})
		return ws, wait(t, ctx, ready)
	}
	first, s1 := connect()
	unknown := make(chan error, 1)
	go func() {
		_, err := s1.Call(ctx, "bridge", "first", "reader", "read", oic.Source{Channel: "remote", App: "fs", Action: "read"}, "r1", nil)
		unknown <- err
	}()
	if f := receive(first); f.Type != "request" || f.ChildID != "first" {
		t.Fatal(f)
	}
	first.Close()
	var failure *oic.Error
	if err := wait(t, ctx, unknown); !errors.As(err, &failure) || failure.Code != "CALL_RESULT_UNKNOWN" {
		t.Fatalf("unexpected outcome: %v", err)
	}
	second, s2 := connect()
	if s1 == s2 {
		t.Fatal("session reused across reconnect")
	}
	// Send concurrent calls, answer in reverse order.
	values := make(chan error, 2)
	for _, id := range []string{"a", "b"} {
		go func() {
			f, err := s2.Request(ctx, oic.Frame{Type: "catalog", App: "bridge", ChildID: id})
			if err == nil && string(f.Result) != fmt.Sprintf("%q", id) {
				err = fmt.Errorf("request %q got %s", id, f.Result)
			}
			values <- err
		}()
	}
	a, b := receive(second), receive(second)
	if a.Type != "catalog" || b.Type != "catalog" || a.CallID == b.CallID {
		t.Fatal("old operation replayed or correlation reused")
	}
	for _, r := range []oic.Frame{b, a} {
		body, _ := json.Marshal(r.ChildID)
		send(second, oic.Frame{Type: "request_result", CallID: r.CallID, Result: body})
	}
	for range 2 {
		if err := wait(t, ctx, values); err != nil {
			t.Fatal(err)
		}
	}
	call := oic.Frame{Type: "invoke", App: "bridge", Action: "echo", CallID: "old", Context: oic.Caller{InstanceRef: "echo", AccessIdentity: "owner", ActionRevision: "r0"}}
	send(second, call)
	if f := receive(second); f.Error == nil || f.Error.Code != "REVISION_CONFLICT" {
		t.Fatalf("unexpected stale call result: %+v", f)
	}
	call.CallID = "stop"
	call.Context.ActionRevision = "r1"
	send(second, call)
	send(second, oic.Frame{Type: "cancel", CallID: call.CallID})
	if f := receive(second); f.CallID != "stop" || f.Error == nil || f.Error.Code != "CANCELLED" {
		t.Fatalf("cancel result: %+v", f)
	}
	if count.Load() != 2 {
		t.Fatal("unexpected reconnect")
	}
	stop()
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop")
	}
}
