package integration

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/wyw-ai/loom-oi/internal/oic"
	"github.com/wyw-ai/loom-oi/internal/ois"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Each process implements a different worker. The legacy action target only
// recognizes start/invoke and receives exactly the mapped business fields.
func TestEventWorkerProcess(t *testing.T) {
	args := os.Args
	if len(args) < 4 || args[len(args)-3] != "event-worker" {
		return
	}
	app, log := args[len(args)-2], args[len(args)-1]
	scanner := bufio.NewScanner(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	pending := map[string]string{}
	for scanner.Scan() {
		var f protocol.Frame
		if json.Unmarshal(scanner.Bytes(), &f) != nil {
			os.Exit(2)
		}
		switch f.Type {
		case "start":
			out.Encode(protocol.Frame{Type: "ready", Protocol: 1, Handlers: []string{"publish", "record_message", "listen", "stop"}})
		case "invoke":
			if app == "today-use" {
				if f.Handler != "record_message" || len(f.Input) != 1 || f.Input["text"] != "817" {
					os.Exit(3)
				}
				os.WriteFile(log, []byte("817"), 0600)
				out.Encode(protocol.ResultFrame(f.CallID, "ok"))
				continue
			}
			req := protocol.Frame{CallID: protocol.ID("request_"), ParentCallID: f.CallID}
			pending[req.CallID] = f.CallID
			switch f.Handler {
			case "publish":
				req.Type = "publish"
				req.Event = "incoming"
				req.EventID = f.Input["id"].(string)
				req.Payload = map[string]any{"sender": "alice", "content": "817"}
			case "listen":
				req.Type = "subscribe"
				req.InstanceRef = localRef("sender", "wechat")
				req.Event = "incoming"
			case "stop":
				req.Type = "unsubscribe"
				req.SubscriptionID = f.Input["id"].(string)
			}
			out.Encode(req)
		case "error", "result":
			f.CallID = pending[f.CallID]
			out.Encode(f)
		case "event":
			if app != "rules" || f.Payload["sender"] != "alice" || f.SubscriptionID == "" || f.WorkerID != "" {
				os.Exit(4)
			}
			os.WriteFile(log, []byte(f.SubscriptionID), 0600)
			out.Encode(protocol.ResultFrame(f.CallID, true))
		default:
			os.Exit(5)
		}
	}
	os.Exit(0)
}

func TestEventHostToHost(t *testing.T) {
	url := os.Getenv("LOOM_TEST_REDIS_URL")
	if url == "" {
		url = "redis://" + miniredis.RunT(t).Addr()
	}
	t.Setenv("E2E_EVENTS_REDIS", url)
	t.Setenv("E2E_APP_TOKEN", "private-token")
	t.Setenv("E2E_HOST_A", "sender-token")
	t.Setenv("E2E_HOST_B", "target-token")
	cfg := `version: 1
server: {listen: "127.0.0.1:0", request_timeout_ms: 6000}
core: {realm: ` + protocol.ID("test_") + `, endpoint: ois, redis_url_env: E2E_EVENTS_REDIS}
channels:
 sender: {expected_host_id: sender, credential_env: E2E_HOST_A}
 receiver:
  expected_host_id: receiver
  credential_env: E2E_HOST_B
  app_consumers:
   rules: {credential_env: E2E_APP_TOKEN, instances: [` + localRef("sender", "wechat") + `]}
instance_grants:
 - {channel: sender, app: wechat, actions: [publish], events: [incoming], access: {credential_env: E2E_APP_TOKEN}}
 - {channel: receiver, app: today-use, actions: [record_message], access: {credential_env: E2E_APP_TOKEN}}
 - {channel: receiver, app: rules, actions: [listen, stop], access: {credential_env: E2E_APP_TOKEN}}
subscriptions:
 wechat-to-today:
  source: {instance_ref: ` + localRef("sender", "wechat") + `, event: incoming}
  target: {instance_ref: ` + localRef("receiver", "today-use") + `, action: record_message}
  credential_env: E2E_APP_TOKEN
  input_mapping: {text: content}
`
	root := t.TempDir()
	path := filepath.Join(root, "ois.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := ois.New(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	server := httptest.NewServer(s.Handler())
	t.Cleanup(server.Close)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for id, apps := range map[string][]string{"sender": {"wechat"}, "receiver": {"today-use", "rules"}} {
		write := func(name string, body any) string {
			b, _ := json.Marshal(body)
			path := filepath.Join(root, id, name)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, b, 0600); err != nil {
				t.Fatal(err)
			}
			return path
		}
		cred := "E2E_HOST_A"
		if id == "receiver" {
			cred = "E2E_HOST_B"
		}
		host, err := oic.New(write("oic.yaml", map[string]any{"version": 1, "host": map[string]string{"id": id}, "channel": map[string]string{"id": id}, "ois": map[string]any{"url": server.URL, "credential_env": cred}}))
		if err != nil {
			t.Fatal(err)
		}
		for _, app := range apps {
			actions := map[string]any{}
			spec := map[string]any{"version": 2, "app": map[string]string{"code": app}, "actions": actions, "runtime": map[string]any{"command": []string{exe, "-test.run=^TestEventWorkerProcess$", "--", "event-worker", app, filepath.Join(root, app+".result")}}}
			if app == "today-use" {
				spec["version"] = 1
			}
			if app == "wechat" {
				spec["events"] = map[string]any{"incoming": map[string]any{"payload_schema": map[string]any{"type": "object", "required": []string{"sender", "content"}, "properties": map[string]any{"sender": map[string]string{"type": "string"}, "content": map[string]string{"type": "string"}}}}}
			}
			for _, action := range map[string][]string{"wechat": {"publish"}, "rules": {"listen", "stop"}, "today-use": {"record_message"}}[app] {
				field := "id"
				if app == "today-use" {
					field = "text"
				}
				actions[action] = map[string]any{"description": action, "input_schema": map[string]any{"type": "object", "properties": map[string]any{field: map[string]string{"type": "string"}}}}
			}
			if _, err := host.Load(write(app+"/app.yaml", spec)); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- host.Run(ctx) }()
		t.Cleanup(func() { cancel(); <-done; host.Close(context.Background()) })
		for _, app := range apps {
			deviceTrial{t: t, server: server, host: host}.waitFor(app)
		}
	}
	call := func(app, action, id string) map[string]any {
		channel := "receiver"
		if app == "wechat" {
			channel = "sender"
		}
		args := map[string]any{"id": id}
		res := deviceTrial{t: t, server: server}.post("/api/v1/exec", "private-token", map[string]any{"instance_ref": localRef(channel, app), "expected_source": protocol.Source{Channel: channel, App: app, Action: action}, "action": action, "arguments": args})
		result, ok := res["result"].(map[string]any)
		if !ok {
			t.Fatalf("unexpected result: %+v", res)
		}
		return result
	}
	sub := call("rules", "listen", "")["subscription_id"].(string)
	open := func(last string) *http.Response {
		client := &http.Client{Timeout: 6 * time.Second}
		req, _ := http.NewRequest(http.MethodGet, server.URL+"/api/v1/consumer/events?instance_ref="+localRef("sender", "wechat")+"&event=incoming", nil)
		req.Header.Set("Authorization", "Bearer private-token")
		if last != "" {
			req.Header.Set("Last-Event-ID", last)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
			resp.Body.Close()
			t.Fatal("event stream unavailable")
		}
		return resp
	}
	receive := func(resp *http.Response) string {
		defer resp.Body.Close()
		scanner := bufio.NewScanner(resp.Body)
		cursor := ""
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "id: ") {
				cursor = line[4:]
			}
			if strings.HasPrefix(line, "data: ") {
				if cursor == "" || !strings.Contains(line, `"content":"817"`) || strings.Contains(line, "private-token") {
					t.Fatalf("invalid SSE %s", line)
				}
				return cursor
			}
		}
		t.Fatalf("event missing %v", scanner.Err())
		return ""
	}
	resp := open("")
	if call("wechat", "publish", "first")["duplicate"] != false {
		t.Fatal("expected fresh publication")
	}
	cursor := receive(resp)
	wait := func(app, expected string) {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			b, _ := os.ReadFile(filepath.Join(root, app+".result"))
			if string(b) == expected {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("missing %s delivery", app)
	}
	wait("today-use", "817")
	wait("rules", sub)
	if call("wechat", "publish", "first")["duplicate"] != true {
		t.Fatal("not deduplicated")
	}
	if call("rules", "stop", sub)["active"] != false {
		t.Fatal("subscription not cancelled")
	}
	if err := os.Remove(filepath.Join(root, "rules.result")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "today-use.result")); err != nil {
		t.Fatal(err)
	}
	call("wechat", "publish", "second")
	if receive(open(cursor)) == cursor {
		t.Fatal("event cursor did not advance")
	}
	wait("today-use", "817")
	if _, err := os.Stat(filepath.Join(root, "rules.result")); !os.IsNotExist(err) {
		t.Fatal("cancelled worker received event")
	}
}
