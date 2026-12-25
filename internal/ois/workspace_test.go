package ois

import (
	"testing"

	"github.com/gorilla/websocket"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

const workspaceCatalogPath = "/api/v1/consumer/instances"

func updateApps(t *testing.T, ch *websocket.Conn, apps []protocol.AppInfo) {
	t.Helper()
	if err := ch.WriteJSON(protocol.Frame{Type: "register", Apps: apps}); err != nil {
		t.Fatal(err)
	}
	if frame := readTestFrame(t, ch); frame.Type != "registered" {
		t.Fatal(frame)
	}
}
