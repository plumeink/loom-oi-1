package integration

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wyw-ai/loom-oi/internal/ois"
)

var placementTopologies = []struct {
	name          string
	remote, split bool
}{
	{"same-host", false, false}, {"cross-host", true, false}, {"split-owners", true, true},
}

// Count the actual bytes read and written over OIC connections only.
// Observe the socket below HTTP hijacking so WS framing is included.
type placementMeter struct {
	controller *httptest.Server
	wire       atomic.Int64
	base       int64
	started    time.Time
	revision   string
	owners     []*ois.Server
}
type socketKey struct{}
type observedListener struct {
	net.Listener
	meter *placementMeter
}
type observedSocket struct {
	net.Conn
	meter   *placementMeter
	enabled atomic.Bool
}

func (l observedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &observedSocket{Conn: c, meter: l.meter}, nil
}
func (c *observedSocket) Read(b []byte) (int, error) {
	n, e := c.Conn.Read(b)
	if c.enabled.Load() {
		c.meter.wire.Add(int64(n))
	}
	return n, e
}
func (c *observedSocket) Write(b []byte) (int, error) {
	n, e := c.Conn.Write(b)
	if c.enabled.Load() {
		c.meter.wire.Add(int64(n))
	}
	return n, e
}
func (m *placementMeter) serve(s *ois.Server) *httptest.Server {
	h := s.Handler()
	if m == nil {
		return httptest.NewServer(h)
	}
	m.owners = append(m.owners, s)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/oic/connect" {
			r.Context().Value(socketKey{}).(*observedSocket).enabled.Store(true)
		}
		h.ServeHTTP(w, r)
	}))
	srv.Listener = observedListener{srv.Listener, m}
	srv.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context { return context.WithValue(ctx, socketKey{}, c) }
	srv.Start()
	return srv
}

func quantiles(samples []int64) string {
	if len(samples) == 0 {
		return "n=0"
	}
	slices.Sort(samples)
	at := func(p int) int64 { return samples[(len(samples)*p+99)/100-1] }
	return fmt.Sprintf("n=%d p50=%d p95=%d", len(samples), at(50), at(95))
}

// Synthetic surface only. These workers share a clock and all transports
// are loopback. This measures protocol placement, not a physical network.
func TestExecutionPlacement(t *testing.T) {
	programs, device := os.Getenv("LOOM_TEST_CODE_MODE"), os.Getenv("LOOM_TEST_COMPUTER_USE")
	if programs == "" || device == "" {
		t.Skip("set LOOM_TEST_CODE_MODE and LOOM_TEST_COMPUTER_USE")
	}
	commands := map[string][]string{"code-mode": {programs}, "computer-use": {device}}
	for name, cmd := range commands {
		raw, err := os.ReadFile(cmd[0])
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s sha256=%x", name, sha256.Sum256(raw))
	}
	for _, topology := range placementTopologies {
		t.Run(topology.name, func(t *testing.T) {
			m := new(placementMeter)
			srv := runExecutionTopology(t, topology.remote, topology.split, commands, false, "sandbox", m)
			var age, stop, release, first []int64
			var dropped, steps, frames, delayed int64
			var forwards uint64
			const rounds = 10
			for i := 0; i < rounds; i++ {
				op := "demo"
				start := m.started
				if i > 0 {
					op = fmt.Sprintf("measure_%d", i)
					start = time.Now()
					args := startInput(op, m.revision)
					args["interval_ms"] = 120
					programAction(t, m.controller, "start_program", args, 200)
				}
				q := executionObject{"operation_id": op}
				poll := func(done func(executionObject) bool) executionObject {
					deadline := time.Now().Add(3 * time.Second)
					for {
						state := programAction(t, m.controller, "get_program_state", q, 200)
						if done(state) {
							return state
						}
						if state["status"] == "failed" || time.Now().After(deadline) {
							t.Fatalf("step or receipt missing: %v", state)
						}
						time.Sleep(6 * time.Millisecond)
					}
				}
				poll(func(state executionObject) bool { n, _ := state["steps"].(float64); return n >= 1 })
				first = append(first, time.Since(start).Microseconds())
				poll(func(state executionObject) bool { n, _ := state["steps"].(float64); return n >= 3 })
				path := "/api/v1/executions/" + op
				sent := time.Now().UnixMicro()
				executionHTTP(t, srv, "DELETE", path, "device-secret", nil, 202)
				state := poll(func(state executionObject) bool { return state["fenced"] == true && state["release_confirmed"] == true })
				read := func(key string) int64 {
					n, ok := state[key].(float64)
					if !ok {
						t.Fatalf("missing %s from worker receipt: %v", key, state)
					}
					return int64(n)
				}
				arrived, elapsed := read("stop_received_at_us"), read("release_latency_ns")
				if arrived < sent || elapsed < 0 || read("device_steps") < 3 || read("frame_age_us") > 250000 {
					t.Fatalf("invalid receipt: %v", state)
				}
				age = append(age, read("frame_age_us"))
				stop = append(stop, arrived-sent)
				if state["held_at_stop"] == true {
					release = append(release, elapsed)
				}
				if arrived-sent > 500000 || elapsed > 100000000 {
					delayed++
				}
				steps += read("device_steps")
				frames += read("observations")
				dropped += read("reports_dropped")
				deadline := time.Now().Add(2 * time.Second)
				for {
					summary := executionHTTP(t, srv, "GET", path, "device-secret", nil, 200)
					if summary["local"] == topology.remote || summary["active"] != false {
						t.Fatalf("unexpected route or active after revoke: %v", summary)
					}
					if summary["release_confirmed"] == true && summary["device_steps"] == state["device_steps"] {
						break
					}
					if time.Now().After(deadline) {
						t.Fatalf("independent device receipt missing: %v", summary)
					}
					time.Sleep(12 * time.Millisecond)
				}
			}
			for _, owner := range m.owners {
				forwards += owner.Status().(map[string]any)["execution_forwards"].(uint64)
			}
			if (forwards == 0) == topology.remote || m.wire.Load() <= m.base {
				t.Fatalf("invalid route counters: %d, %d", forwards, m.wire.Load()-m.base)
			}
			t.Logf("revision=%s OIC_wire_bytes=%d OIS_device_forwards=%d frames=%d inputs=%d dropped_reports=%d over_budget=%d", m.revision, m.wire.Load()-m.base, forwards, frames, steps, dropped, delayed)
			t.Logf("first_launch_to_observed_step_us=%d later_launch_to_observed_step_us=(%s) last_frame_to_input_us=(%s) stop_to_device_us=(%s) held_release_ns=(%s)", first[0], quantiles(first[1:]), quantiles(age), quantiles(stop), quantiles(release))
		})
	}
}
