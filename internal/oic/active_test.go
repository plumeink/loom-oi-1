package oic

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestStartupCallerProcess(t *testing.T) {
	if os.Args[len(os.Args)-1] != "startup-caller" {
		return
	}
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	var f protocol.Frame
	if in.Decode(&f) != nil || f.Type != "start" {
		os.Exit(2)
	}
	out.Encode(protocol.Frame{Type: "ready", Protocol: 1, Handlers: []string{"probe"}})
	out.Encode(protocol.Frame{Type: "request", CallID: "one", Target: "instance", InstanceRef: "svc", Action: "read"})
	out.Encode(protocol.Frame{Type: "publish", CallID: "two", Event: "seen"})
	out.Encode(protocol.Frame{Type: "subscribe", CallID: "three", InstanceRef: "svc", Event: "changed"})
	for range 3 {
		var reply protocol.Frame
		if in.Decode(&reply) != nil || reply.Type != "result" || string(reply.Result) != `"`+reply.CallID+`"` {
			os.Exit(3)
		}
	}
	os.WriteFile("startup-result", []byte("ok"), 0600)
	io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

func TestStartupCallsWaitForRegistrationInSendOrder(t *testing.T) {
	connected := make(chan *websocket.Conn, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var upgrader websocket.Upgrader
		if ws, err := upgrader.Upgrade(w, r, nil); err == nil {
			connected <- ws
		}
	}))
	defer server.Close()
	h, path, _ := newFixture(t, nil)
	h.config.OIS.URL, h.config.OIS.CredentialEnv = server.URL, ""
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	app := fixtureDefinition(t)
	app.Version = 2
	app.Runtime["command"] = []string{exe, "-test.run=^TestStartupCallerProcess$", "--", "startup-caller"}
	app.Actions = map[string]ActionDefinition{"probe": {Description: "probe", InputSchema: map[string]any{"type": "object"}}}
	app.Events = map[string]EventDefinition{"seen": {Description: "seen"}}
	writeYAML(t, path, app)
	if _, err := h.Load(path); err != nil {
		t.Fatal(err)
	}
	worker := h.apps["fixture"].workers["root"]
	eventually(t, func() bool { return len(worker.active) == 3 })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	defer func() { cancel(); <-done }()
	var ws *websocket.Conn
	select {
	case ws = <-connected:
		defer ws.Close()
	case <-time.After(4 * time.Second):
		t.Fatal("OIC did not connect")
	}
	ws.SetReadDeadline(time.Now().Add(4 * time.Second))
	read := func(want string) protocol.Frame {
		t.Helper()
		var frame protocol.Frame
		if err := ws.ReadJSON(&frame); err != nil || frame.Type != want {
			t.Fatalf("expected %s, got %+v: %v", want, frame, err)
		}
		return frame
	}
	read("bind")
	ws.WriteJSON(protocol.Frame{Type: "bound"})
	read("register")
	ws.WriteJSON(protocol.Frame{Type: "ping"})
	read("pong")
	if len(worker.active) != 3 {
		t.Fatal("a startup operation failed before the registration ACK")
	}
	ws.WriteJSON(protocol.Frame{Type: "registered"})
	// Each send must proceed independently of responses to earlier frames.
	requests := []protocol.Frame{read("request"), read("publish"), read("subscribe")}
	for i := len(requests) - 1; i >= 0; i-- {
		f := requests[i]
		if f.App != "fixture" || f.WorkerID != worker.identity {
			t.Fatalf("wrong identity: %+v", f)
		}
		reply := protocol.ResultFrame(f.CallID, f.ChildID)
		reply.Type = "request_result"
		if err := ws.WriteJSON(reply); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, func() bool {
		data, _ := os.ReadFile(filepath.Join(filepath.Dir(path), "startup-result"))
		return string(data) == "ok"
	})
}
