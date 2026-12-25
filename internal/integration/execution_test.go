package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/wyw-ai/loom-oi/internal/oic"
	"github.com/wyw-ai/loom-oi/internal/ois"
	"github.com/wyw-ai/loom-oi/internal/protocol"
	"gopkg.in/yaml.v3"
)

type executionObject = map[string]any

func runExecutionTrial(t *testing.T, remote bool, commands map[string][]string, fixture bool, watch ...func(*oic.Host, string)) *httptest.Server {
	t.Helper()
	return runExecutionScenario(t, remote, commands, fixture, "sandbox", watch...)
}

func runExecutionScenario(t *testing.T, remote bool, commands map[string][]string, fixture bool, surface string, watch ...func(*oic.Host, string)) *httptest.Server {
	return runExecutionTopology(t, remote, false, commands, fixture, surface, nil, watch...)
}

func runExecutionTopology(t *testing.T, remote, replicas bool, commands map[string][]string, fixture bool, surface string, meter *placementMeter, watch ...func(*oic.Host, string)) *httptest.Server {
	t.Helper()
	t.Setenv("OI_EXEC_APP", "device-secret")
	t.Setenv("OI_EXEC_ORIGIN", "controller-code")
	t.Setenv("OI_EXEC_TARGET", "device-code")
	root := t.TempDir()
	write := func(dir, name string, v any) string {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(root, dir, name)
		if err = os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	targets := []string{"capture_surface", "input_step", "get_input_state", "stop_input"}
	keys := []string{"w", "a", "d"}
	if surface == "sandbox-vision" {
		keys = []string{"w", "a", "s", "d", "q"}
	}
	grant := func(app, ch string, names []string) executionObject {
		return executionObject{"app": app, "channel": ch, "access": executionObject{"credential_env": "OI_EXEC_APP"}, "actions": names}
	}
	programs := []string{"save_program", "publish_program", "start_program", "update_program", "stop_program", "get_program_state"}
	channels := executionObject{"origin": executionObject{"expected_host_id": "origin", "credential_env": "OI_EXEC_ORIGIN"}}
	device := "origin"
	hosts := map[string][]string{"origin": {"code-mode", "computer-use"}}
	if remote {
		device = "target"
		channels[device] = executionObject{"expected_host_id": device, "credential_env": "OI_EXEC_TARGET"}
		hosts = map[string][]string{"origin": {"code-mode"}, device: {"computer-use"}}
	}
	controller, receiver := localRef("origin", "code-mode"), localRef(device, "computer-use")
	cfg := executionObject{"version": 1, "server": executionObject{"listen": "127.0.0.1:0", "request_timeout_ms": 7000},
		"channels": channels, "instance_grants": []executionObject{grant("code-mode", "origin", programs), grant("computer-use", device, targets)},
		"execution_policies": executionObject{controller: executionObject{
			"release_actions":     []string{"stop_input", "get_input_state"},
			"observation_actions": []string{"capture_surface"}, "max_observations": 240,
			"instance_ref": receiver, "start": "start_program", "update": "update_program", "stop": "stop_program", "status": "get_program_state",
			"surface_id": surface, "actions": targets, "keys": keys, "max_steps": 100, "max_duration_ms": 100, "ttl_ms": 15000, "allow_remote": remote,
		}},
	}
	if surface == "sandbox-desktop" {
		policy := cfg["execution_policies"].(executionObject)[controller].(executionObject)
		policy["max_move"] = 8
		policy["buttons"] = []string{"left"}
	}
	if fixture {
		channels["origin"].(executionObject)["app_consumers"] = executionObject{
			"code-mode": executionObject{"credential_env": "OI_EXEC_APP", "instances": []string{receiver}, "local_actions": []string{receiver + "/inspect"}}}
		delete(cfg, "execution_policies")
		cfg["instance_grants"].([]executionObject)[1] = grant("computer-use", device, []string{"inspect"})
		commands["code-mode"] = append([]string{commands["code-mode"][0], "-test.run=^TestRouteWorker$", "--", device}, "route-worker", "code-mode")
	}
	if replicas {
		t.Setenv("TRIAL_REDIS", "redis://"+miniredis.RunT(t).Addr())
		t.Setenv("TRIAL_SHARED", filepath.Join(root, "shared.sqlite")+"?_pragma=journal_mode(WAL)")
		cfg["core"] = executionObject{"realm": "trial", "endpoint": "ois", "database_env": "TRIAL_SHARED", "redis_url_env": "TRIAL_REDIS"}
	}
	s, err := ois.New(write("server", "ois.yaml", cfg))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	srv := meter.serve(s)
	t.Cleanup(srv.Close)
	targetServer := srv
	if replicas {
		b, e := ois.New(write("server-b", "ois.yaml", cfg))
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { b.Close() })
		targetServer = meter.serve(b)
		t.Cleanup(targetServer.Close)
	}
	deps := executionObject{}
	for _, name := range targets {
		deps[name] = executionObject{"instance_ref": receiver, "action": name, "expected_source": protocol.Source{Channel: device, App: "computer-use", Action: name}}
	}
	for channel, apps := range hosts {
		appConfig := executionObject{
			"code-mode":    executionObject{"state_dir": filepath.Join(root, "programs"), "approved_dependencies": executionObject{"walk": deps}},
			"computer-use": executionObject{"output_root": filepath.Join(root, "captures"), "action_surface": surface}}
		if surface == "sandbox-desktop" {
			appConfig["computer-use"].(executionObject)["sandbox_events"] = []executionObject{
				{"event": "relayout", "after_ms": 800}, {"event": "blur", "after_ms": 3200},
			}
		}
		if err = os.MkdirAll(filepath.Join(root, "captures"), 0700); err != nil {
			t.Fatal(err)
		}
		key := "OI_EXEC_ORIGIN"
		hostServer := srv
		if channel == "target" {
			key = "OI_EXEC_TARGET"
			hostServer = targetServer
		}
		hc := executionObject{"version": 1, "host": executionObject{"id": channel}, "channel": executionObject{"id": channel},
			"ois": executionObject{"url": hostServer.URL, "credential_env": key}, "app_config": appConfig}
		h, err := oic.New(write(channel, "oic.yaml", hc))
		if err != nil {
			t.Fatal(err)
		}
		for _, app := range apps {
			var spec executionObject
			if fixture {
				names := programs
				if app == "computer-use" {
					names = append(append([]string{}, targets...), "inspect")
				}
				defs := executionObject{}
				for _, name := range names {
					defs[name] = executionObject{"description": name, "input_schema": executionObject{"type": "object", "properties": executionObject{}, "additionalProperties": true}}
				}
				spec = executionObject{"version": 1, "app": executionObject{"code": app}, "actions": defs}
			} else {
				data, e := os.ReadFile(filepath.Join("../../apps", app, "app.yaml"))
				if e != nil {
					t.Fatal(e)
				}
				if e = yaml.Unmarshal(data, &spec); e != nil {
					t.Fatal(e)
				}
			}
			spec["runtime"] = executionObject{"command": commands[app]}
			path := write(filepath.Join(channel, app), "app.yaml", spec)
			if _, err = h.Load(path); err != nil {
				h.Close(context.Background())
				t.Fatal(err)
			}
			if app == "code-mode" {
				for _, observe := range watch {
					observe(h, path)
				}
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- h.Run(ctx) }()
		t.Cleanup(func() { cancel(); <-done; h.Close(context.Background()) })
		for _, app := range apps {
			deviceTrial{t: t, server: hostServer, host: h}.waitFor(app)
		}
	}
	if !fixture {
		program := executionObject{"id": "walk", "description": "Move a sandbox pointer", "code": "return {keys={'d'},duration_ms=40}",
			"dependencies": deps, "schema": executionObject{"input": executionObject{"type": "object"}, "output": executionObject{"type": "object"}}}
		args := startInput("demo", nil)
		if meter != nil {
			program["code"] = "return {keys={'d'},duration_ms=100}"
			args["interval_ms"] = 120
			meter.controller = srv
		}
		if surface == "sandbox-desktop" {
			source, err := os.ReadFile("../../apps/code-mode/examples/desktop-select.lua")
			if err != nil {
				t.Fatal(err)
			}
			program["code"] = string(source)
			args["surface_id"], args["interval_ms"] = surface, 30
		}
		if surface == "sandbox-vision" {
			source, err := os.ReadFile("../../apps/code-mode/examples/visual-follow.lua")
			if err != nil {
				t.Fatal(err)
			}
			program["code"] = string(source)
			raw, err := os.ReadFile("../../apps/code-mode/examples/visual-follow.json")
			if err != nil {
				t.Fatal(err)
			}
			var settings executionObject
			if err = json.Unmarshal(raw, &settings); err != nil {
				t.Fatal(err)
			}
			args["surface_id"], args["interval_ms"], args["input"] = surface, 35, settings
			args["intent"] = executionObject{"target": "river", "standoff": 1, "reserve": false}
		}
		doc := programAction(t, srv, "save_program", program, 200)
		args["revision"] = doc["revision"]
		programAction(t, srv, "publish_program", executionObject{"id": "walk", "revision": doc["revision"]}, 200)
		if meter != nil {
			meter.started = time.Now()
			meter.revision = doc["revision"].(string)
			meter.base = meter.wire.Load()
		}
		programAction(t, srv, "start_program", args, 200)
	}
	return targetServer
}

func startInput(op string, revision any) executionObject {
	return executionObject{"operation_id": op, "program_id": "walk", "revision": revision, "surface_id": "sandbox",
		"intent_revision": 1, "interval_ms": 80, "input": executionObject{}, "intent": executionObject{}}
}
func executionHTTP(t *testing.T, srv *httptest.Server, method, path, token string, body any, status int) executionObject {
	t.Helper()
	b, _ := json.Marshal(body)
	req, err := http.NewRequest(method, srv.URL+path, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var obj executionObject
	_ = json.NewDecoder(res.Body).Decode(&obj)
	if res.StatusCode != status {
		t.Fatalf("%s %s (%v): HTTP %d expected %d: %v", method, path, body, res.StatusCode, status, obj)
	}
	return obj
}
func programAction(t *testing.T, srv *httptest.Server, action string, args executionObject, status int) executionObject {
	t.Helper()
	d := deviceTrial{server: srv, t: t}
	row := d.instance("device-secret", "origin", "code-mode")
	res := executionHTTP(t, srv, "POST", "/api/v1/exec", "device-secret", boundInput(row, action, args), status)
	result, _ := res["result"].(executionObject)
	return result
}
func verifyExecution(t *testing.T, srv *httptest.Server, remote bool) {
	t.Helper()
	const path = "/api/v1/executions/demo"
	executionHTTP(t, srv, "GET", path, "unknown", nil, 404)
	deadline := time.Now().Add(6 * time.Second)
	var state, summary executionObject
	q := executionObject{"operation_id": "demo"}
	for time.Now().Before(deadline) {
		summary = executionHTTP(t, srv, "GET", path, "device-secret", nil, 200)
		state = programAction(t, srv, "get_program_state", q, 200)
		report := summary["report"].(executionObject)
		field, unused := "local_calls", "remote_calls"
		if remote {
			field, unused = unused, field
		}
		if summary["local"] == remote || report[unused] != float64(0) {
			t.Fatalf("invalid route: %v", summary)
		}
		if report[field].(float64) > 0 && state["steps"] != nil && state["steps"].(float64) > 0 {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if state["steps"] == nil || state["steps"].(float64) <= 0 || summary["report"].(executionObject)["errors"] != float64(0) {
		t.Fatalf("operation did not progress: %v %v", state, summary)
	}
	t.Logf("progress before new intent: %v %v", state, summary["report"])
	update := executionObject{"operation_id": "demo", "expected_intent_revision": 1, "intent_revision": 2, "request_id": "change", "intent": executionObject{"mode": "careful"}}
	programAction(t, srv, "update_program", update, 200)
	programAction(t, srv, "update_program", update, 200)
	update["request_id"] = "stale"
	programAction(t, srv, "update_program", update, 403)
	summary = executionHTTP(t, srv, "GET", path, "device-secret", nil, 200)
	if summary["grant"].(executionObject)["intent_revision"] != float64(2) {
		t.Fatal("intent revision did not advance")
	}
	for until := time.Now().Add(3 * time.Second); time.Now().Before(until); {
		state = programAction(t, srv, "get_program_state", q, 200)
		if state["effective_intent_revision"] == float64(2) {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if state["effective_intent_revision"] != float64(2) {
		t.Fatalf("worker did not adopt new intent: %v", state)
	}
	executionHTTP(t, srv, "DELETE", path, "device-secret", nil, 202)
	summary = executionHTTP(t, srv, "GET", path, "device-secret", nil, 200)
	if summary["active"] != false {
		t.Fatal("revoked operation still active")
	}
	programAction(t, srv, "start_program", startInput("demo", "other"), 403)
	for until := time.Now().Add(3 * time.Second); time.Now().Before(until); {
		state = programAction(t, srv, "get_program_state", q, 200)
		if state["status"] == "revoked" || state["status"] == "stopped" || state["status"] == "expired" {
			if state["release_confirmed"] != true || state["fenced"] != true {
				t.Fatalf("release not confirmed: %v", state)
			}
			t.Logf("after revoke: %v", state)
			return
		}
		time.Sleep(60 * time.Millisecond)
	}
	t.Fatalf("worker kept running: %v", state)
}

// An ordinary App does not know how its request is routed and never sees
// the route cache in the OIC. The fixture receiver exposes only a route bit.
func TestRouteWorker(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "route-worker" {
		return
	}
	device := os.Args[len(os.Args)-1] == "computer-use"
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	var start protocol.Frame
	if in.Decode(&start) != nil || start.Type != "start" {
		os.Exit(2)
	}
	names := []string{"save_program", "publish_program", "start_program", "update_program", "stop_program", "get_program_state"}
	if device {
		names = []string{"capture_surface", "input_step", "get_input_state", "stop_input", "inspect"}
	}
	out.Encode(protocol.Frame{Type: "ready", Protocol: 1, Handlers: names})
	parent := ""
	for {
		var frame protocol.Frame
		if in.Decode(&frame) != nil {
			os.Exit(0)
		}
		switch frame.Type {
		case "invoke":
			if device {
				out.Encode(protocol.ResultFrame(frame.CallID, executionObject{"local": strings.HasPrefix(frame.CallID, "local_"), "identity": frame.Context.AccessIdentity, "idempotency_key": frame.Context.IdempotencyKey}))
			} else {
				parent = frame.CallID
				channel := os.Args[len(os.Args)-3]
				out.Encode(protocol.Frame{Type: "request", Target: "instance", InstanceRef: localRef(channel, "computer-use"), ExpectedSource: &protocol.Source{Channel: channel, App: "computer-use", Action: "inspect"}, Action: "inspect", CallID: "stable-operation", Input: executionObject{}})
			}
		case "result", "error":
			if frame.ExecutionRoute != nil {
				os.Exit(3)
			}
			frame.CallID = parent
			out.Encode(frame)
		default:
			os.Exit(4)
		}
	}
}

func TestOrdinaryInstanceLocalRouting(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	commands := map[string][]string{}
	for _, app := range []string{"code-mode", "computer-use"} {
		commands[app] = []string{exe, "-test.run=^TestRouteWorker$", "--", "route-worker", app}
	}
	for _, remote := range []bool{false, true} {
		t.Run(map[bool]string{false: "same-host", true: "cross-host"}[remote], func(t *testing.T) {
			srv := runExecutionTrial(t, remote, commands, true)
			first := programAction(t, srv, "save_program", executionObject{}, 200)
			next := programAction(t, srv, "save_program", executionObject{}, 200)
			if first["local"] != false || next["local"] == remote || first["identity"] != next["identity"] ||
				first["idempotency_key"] != next["idempotency_key"] || next["idempotency_key"] == "" {
				t.Fatalf("route or identity changed: %v %v", first, next)
			}
		})
	}
}

// Opt-in packaged-worker acceptance uses a synthetic surface exclusively.
func TestExecutionWorkers(t *testing.T) {
	programs, device := os.Getenv("LOOM_TEST_CODE_MODE"), os.Getenv("LOOM_TEST_COMPUTER_USE")
	if programs == "" || device == "" {
		t.Skip("set LOOM_TEST_CODE_MODE and LOOM_TEST_COMPUTER_USE to local worker binaries")
	}
	for _, remote := range []bool{false, true} {
		t.Run(map[bool]string{false: "same-host", true: "cross-host"}[remote], func(t *testing.T) {
			srv := runExecutionTrial(t, remote, map[string][]string{"code-mode": {programs}, "computer-use": {device}}, false)
			verifyExecution(t, srv, remote)
		})
	}
	t.Run("split-owners", func(t *testing.T) {
		srv := runExecutionTopology(t, true, true, map[string][]string{"code-mode": {programs}, "computer-use": {device}}, false, "sandbox", nil)
		verifyExecution(t, srv, true)
	})
}

// The helper owns this one child and can interrupt it without letting Code
// Mode send its normal stop_input operation. The device process stays alive.
func TestInterruptibleController(t *testing.T) {
	args := os.Args
	if len(args) < 4 || args[len(args)-3] != "interruptible" {
		return
	}
	worker, signal := args[len(args)-2], args[len(args)-1]
	child := exec.Command(worker)
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	if child.Start() != nil {
		os.Exit(2)
	}
	go func() {
		for {
			if _, err := os.Stat(signal); err == nil {
				_ = child.Process.Kill()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	if child.Wait() != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

func TestExecutionWorkersControllerExit(t *testing.T) {
	programs, device := os.Getenv("LOOM_TEST_CODE_MODE"), os.Getenv("LOOM_TEST_COMPUTER_USE")
	if programs == "" || device == "" {
		t.Skip("set LOOM_TEST_CODE_MODE and LOOM_TEST_COMPUTER_USE to local worker binaries")
	}
	helper, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, topology := range placementTopologies {
		t.Run(topology.name, func(t *testing.T) {
			signal := filepath.Join(t.TempDir(), "interrupt")
			var host *oic.Host
			var manifest string
			commands := map[string][]string{
				"code-mode":    {helper, "-test.run=^TestInterruptibleController$", "--", "interruptible", programs, signal},
				"computer-use": {device},
			}
			srv := runExecutionTopology(t, topology.remote, topology.split, commands, false, "sandbox", nil, func(h *oic.Host, path string) { host, manifest = h, path })
			steps := func(op string) executionObject {
				for end := time.Now().Add(3 * time.Second); time.Now().Before(end); {
					v := programAction(t, srv, "get_program_state", executionObject{"operation_id": op}, 200)
					if v["status"] != "running" {
						t.Fatalf("operation did not reach device: %v", v)
					}
					if n, ok := v["steps"].(float64); ok && n > 0 {
						return v
					}
					time.Sleep(20 * time.Millisecond)
				}
				t.Fatal("no device steps")
				return nil
			}
			state := steps("demo")
			began := time.Now()
			if err := os.WriteFile(signal, []byte("interrupt"), 0600); err != nil {
				t.Fatal(err)
			}
			for {
				status := executionHTTP(t, srv, "GET", "/api/v1/executions/demo", "device-secret", nil, 200)
				if status["active"] == false && status["stopped"] != "" {
					break
				}
				if time.Since(began) > 3*time.Second {
					t.Fatalf("controller disappeared but grant survived: %v", status)
				}
				time.Sleep(30 * time.Millisecond)
			}
			// The controller no longer has a live directory entry. The
			// caller's receipt must remain private even after withdrawal.
			executionHTTP(t, srv, "GET", "/api/v1/executions/demo", "another-caller", nil, 404)
			if err := host.Unload("code-mode"); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(signal); err != nil {
				t.Fatal(err)
			}
			if _, err := host.Load(manifest); err != nil {
				t.Fatal(err)
			}
			deviceTrial{t: t, server: srv, host: host}.waitFor("code-mode")
			programAction(t, srv, "start_program", startInput("demo", state["revision"]), 403)
			// Exclusive ownership makes a successful new step impossible unless
			// the original control was fenced and the surface was released.
			programAction(t, srv, "start_program", startInput("recovery", state["revision"]), 200)
			steps("recovery")
			if time.Now().UnixMilli() >= int64(state["expires_at_ms"].(float64)) {
				t.Fatal("recovery relied on original TTL")
			}
			t.Logf("worker exit to fresh exclusive device step: %v", time.Since(began))
			programAction(t, srv, "stop_program", executionObject{"operation_id": "recovery"}, 200)
		})
	}
}
