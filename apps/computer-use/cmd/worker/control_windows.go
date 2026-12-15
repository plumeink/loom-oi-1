package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os"
	"reflect"
	"slices"
	"sync"
	"time"
)

// executionGrant comes from the host envelope, never the action arguments.
type executionGrant struct {
	Operation   string   `json:"operation_id"`
	Generation  int64    `json:"controller_generation"`
	Intent      int64    `json:"intent_revision"`
	Expires     int64    `json:"expires_at_ms"`
	Program     string   `json:"program_id"`
	Revision    string   `json:"revision"`
	Service     string   `json:"service"`
	Surface     string   `json:"surface_id"`
	Actions     []string `json:"actions"`
	Keys        []string `json:"keys"`
	MaxDuration int64    `json:"max_duration_ms"`
	MaxSteps    int64    `json:"max_steps"`
}

type device struct {
	mu         sync.Mutex
	root       *os.Root
	mode       string
	capture    func() (*image.RGBA, error)
	operations map[string]*operation
	exclusive  *operation
	x, y       int
}

type operation struct {
	actor                 string
	grant                 executionGrant
	deadline              time.Time
	expiry, hold          *time.Timer
	held, stopped, frame  string
	frameAt               time.Time
	steps, sent, released int64
	lastHash              [32]byte
	stage                 visualStage
}

func (d *device) virtualInput() bool {
	return d.mode == "sandbox" || d.mode == "sandbox-vision"
}

func newDevice(root *os.Root, mode string, capture func() (*image.RGBA, error)) (*device, error) {
	if mode != "" && mode != "sandbox" && mode != "sandbox-vision" && mode != "desktop-readonly" {
		return nil, errors.New("invalid action_surface")
	}
	if mode != "" {
		if err := root.MkdirAll("control", 0700); err != nil {
			return nil, err
		}
	}
	return &device{root: root, mode: mode, operations: make(map[string]*operation), capture: capture, x: 3, y: 3}, nil
}

// Persist admission before the first observation. A restarted process cannot
// reconstruct delivery from RAM and must reject any old operation, even if the
// host retries with a valid grant. Each marker holds no image or input data.
func (d *device) reserve(id string) error {
	name := fmt.Sprintf("control/%x.used", sha256.Sum256([]byte(id)))
	f, err := d.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("unknown previous outcome or unavailable control storage")
	}
	defer f.Close()
	return f.Sync()
}
func (o *operation) release() {
	if o.hold != nil {
		o.hold.Stop()
		o.hold = nil
	}
	if o.held != "" {
		o.held = ""
		o.released = time.Now().UnixMilli()
	}
}
func (o *operation) stop(why string) {
	if o.stopped != "" {
		return
	}
	o.stopped = why
	o.frame = ""
	if o.expiry != nil {
		o.expiry.Stop()
	}
	o.release()
}
func (d *device) close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, o := range d.operations {
		o.stop("disconnected")
	}
}
func (d *device) revoke(id string, generation int64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if id == "" || generation < 1 || d.mode == "" {
		return nil
	}
	if o := d.operations[id]; o != nil {
		if o.grant.Generation == generation {
			o.stop("revoked")
		}
		return nil
	}
	if err := d.reserve(id); err != nil {
		return err
	}
	d.operations[id] = &operation{grant: executionGrant{Operation: id, Generation: generation}, stopped: "revoked"}
	return nil
}
func (o *operation) status() map[string]any {
	held := []string{}
	if o.held != "" {
		held = append(held, o.held)
	}
	return map[string]any{"operation_id": o.grant.Operation, "controller_generation": o.grant.Generation,
		"intent_revision": o.grant.Intent, "step_seq": o.steps, "held": held,
		"sent_at_ms": o.sent, "released_at_ms": o.released, "release_confirmed": o.held == "",
		"fenced": o.stopped != "", "reason": o.stopped}
}
func (o *operation) expired() bool {
	return !time.Now().Before(o.deadline) || time.Now().UnixMilli() >= o.grant.Expires
}

func (d *device) invoke(f frame) (map[string]any, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	actor, g, a := f.Context.Identity, f.Context.Grant, f.Input
	deny := errors.New("invalid authorization, device, or operation")
	if actor == "" {
		return nil, deny
	}
	if f.Handler == "list_surfaces" {
		items := []any{}
		if d.mode != "" {
			items = append(items, map[string]any{"surface_id": d.mode, "control": d.virtualInput(), "layout_rev": 1})
		}
		return map[string]any{"items": items}, nil
	}
	if d.mode == "" || g.Surface != d.mode || g.Operation == "" || len(g.Operation) > 128 || g.Generation < 1 || g.Intent < 1 ||
		g.Revision == "" || g.Program == "" || g.Service == "" || a["operation_id"] != g.Operation || a["surface_id"] != g.Surface ||
		!slices.Contains(g.Actions, f.Handler) || (f.Context.Service != "" && f.Context.Service != g.Service) {
		return nil, deny
	}
	switch f.Handler {
	case "capture_surface", "stop_input", "get_input_state", "input_step":
	default:
		return nil, deny
	}
	stopping := f.Handler == "stop_input"
	status := f.Handler == "get_input_state"
	if !stopping && !status && (a["intent_revision"] != float64(g.Intent) || a["controller_generation"] != float64(g.Generation)) {
		return nil, deny
	}
	o := d.operations[g.Operation]
	if o == nil {
		if status || f.Handler == "input_step" {
			return nil, errors.New("no active observation")
		}
		if !stopping && (time.Now().UnixMilli() >= g.Expires || g.Expires > time.Now().Add(24*time.Hour).UnixMilli() ||
			g.MaxDuration < 1 || g.MaxDuration > 1000 || g.MaxSteps < 1 || g.MaxSteps > 1000000) {
			return nil, deny
		}
		if !stopping && slices.Contains(g.Actions, "input_step") {
			if !d.virtualInput() {
				return nil, deny
			}
			if old := d.exclusive; old != nil && old.stopped == "" {
				if !old.expired() {
					return nil, errors.New("surface busy")
				}
				old.stop("expired")
			}
		}
		if err := d.reserve(g.Operation); err != nil {
			return nil, err
		}
		o = &operation{actor: actor, grant: g}
		d.operations[g.Operation] = o
		if !stopping {
			if slices.Contains(g.Actions, "input_step") {
				d.exclusive = o
			}
			remaining := time.Until(time.UnixMilli(g.Expires))
			o.deadline = time.Now().Add(remaining)
			o.expiry = time.AfterFunc(remaining, func() {
				d.mu.Lock()
				defer d.mu.Unlock()
				o.stop("expired")
			})
		}
	}
	if o.grant.Generation != g.Generation {
		return nil, deny
	}
	// The authenticated revoke may arrive before the first request.
	if o.actor == "" && o.stopped == "revoked" && (stopping || status) {
		o.actor = actor
		o.grant = g
	}
	if o.actor != actor {
		return nil, deny
	}
	original := o.grant
	original.Intent = g.Intent
	if !reflect.DeepEqual(original, g) {
		return nil, deny
	}
	if stopping {
		o.stop("stopped")
		return o.status(), nil
	}
	if o.expired() {
		o.stop("expired")
	}
	if status {
		return o.status(), nil
	}
	if o.stopped != "" || g.Intent < o.grant.Intent {
		return nil, errors.New("operation or intent fenced")
	}
	if g.Intent > o.grant.Intent {
		if f.Handler != "capture_surface" {
			return nil, errors.New("intent requires new observation")
		}
		o.release()
		o.frame = ""
		o.grant.Intent = g.Intent
	}
	if f.Handler == "capture_surface" {
		img, err := d.sample(o)
		if err != nil {
			return nil, err
		}
		if o.expired() {
			o.stop("expired")
			return nil, deny
		}
		o.frame = rand.Text()
		o.frameAt = time.Now()
		return map[string]any{"frame_ref": o.frame, "captured_at_ms": o.frameAt.UnixMilli(), "surface_id": d.mode,
			"intent_revision": g.Intent, "controller_generation": g.Generation, "layout_rev": 1, "samples": img}, nil
	}
	if !d.virtualInput() || d.exclusive != o {
		return nil, deny
	}
	raw, err := json.Marshal(a)
	if err != nil {
		return nil, deny
	}
	hash := sha256.Sum256(raw)
	if o.steps > 0 && o.lastHash == hash {
		return o.status(), nil
	}
	if a["step_seq"] != float64(o.steps+1) || o.steps >= g.MaxSteps || a["layout_rev"] != float64(1) ||
		o.frame == "" || a["frame_ref"] != o.frame || time.Since(o.frameAt) > 250*time.Millisecond {
		return nil, errors.New("stale frame, step, layout or step budget")
	}
	duration, _ := a["duration_ms"].(float64)
	keys, _ := a["keys"].([]any)
	if len(keys) != 1 || duration < 1 || duration != float64(int64(duration)) || duration > float64(g.MaxDuration) {
		return nil, deny
	}
	hold := time.Duration(duration) * time.Millisecond
	if time.Until(o.deadline) <= hold {
		return nil, errors.New("insufficient time for input")
	}
	key, _ := keys[0].(string)
	if !slices.Contains(g.Keys, key) {
		return nil, deny
	}
	// This backend moves one cell per key press, never the Windows keyboard.
	if d.mode == "sandbox-vision" {
		if !o.stage.advance(key) {
			return nil, deny
		}
	} else {
		switch key {
		case "d":
			d.x = min(15, d.x+1)
		case "a":
			d.x = max(0, d.x-1)
		case "w":
			d.y = max(0, d.y-1)
		case "s":
			d.y = min(7, d.y+1)
		default:
			return nil, deny
		}
	}
	o.release()
	o.steps++
	o.frame = ""
	o.sent = time.Now().UnixMilli()
	o.held = key
	o.lastHash = hash
	step := o.steps
	o.hold = time.AfterFunc(hold, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if o.steps == step {
			o.release()
		}
	})
	return o.status(), nil
}

// Return small grayscale samples. Both modes use the same visual contract.
// The simulator paints a target and a movable cursor without exposing their coordinates.
func (d *device) sample(o *operation) ([][]int, error) {
	switch d.mode {
	case "sandbox-vision":
		return o.stage.sample(), nil
	case "sandbox":
		samples := make([][]int, 8)
		for i := range samples {
			samples[i] = make([]int, 16)
		}
		samples[3][10] = 220
		if samples[d.y][d.x] > 0 {
			samples[d.y][d.x] = 255
		} else {
			samples[d.y][d.x] = 110
		}
		return samples, nil
	case "desktop-readonly":
		src, err := d.capture()
		if err != nil {
			return nil, errors.New("desktop capture unavailable")
		}
		r := src.Bounds()
		if r.Empty() {
			return nil, errors.New("empty frame")
		}
		samples := make([][]int, 36)
		for i := range samples {
			samples[i] = make([]int, 64)
			for j := range samples[i] {
				c := src.RGBAAt(r.Min.X+(2*j+1)*r.Dx()/128, r.Min.Y+(2*i+1)*r.Dy()/72)
				samples[i][j] = (77*int(c.R) + 150*int(c.G) + 29*int(c.B)) >> 8
			}
		}
		return samples, nil
	}
	return nil, errors.New("no active surface")
}
