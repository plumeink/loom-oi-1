package main

import (
	"errors"
	"slices"
	"time"
)

// This device has no OS input driver. All observers of this instance see the
// same synthetic window. Its clock and operator interrupts are independent of
// Lua, polling, notification traffic and the controller's connection.
type desktopEvent struct {
	AfterMS int64  `json:"after_ms"`
	Event   string `json:"event"`
}
type desktop struct {
	epoch    time.Time
	layout   int64
	focused  bool
	x, y     int
	selected bool
	events   []desktopEvent
	timers   []*time.Timer
}

func (d *device) configureEvents(events []desktopEvent) error {
	if len(events) > 32 || len(events) > 0 && d.mode != "sandbox-desktop" {
		return errors.New("sandbox_events require a synthetic desktop and at most 32 events")
	}
	var prior int64
	for _, e := range events {
		if e.AfterMS <= prior || e.AfterMS > 60000 || !slices.Contains([]string{"relayout", "blur", "focus", "takeover"}, e.Event) {
			return errors.New("invalid synthetic event or event time")
		}
		prior = e.AfterMS
	}
	d.screen.events = slices.Clone(events)
	return nil
}

func (d *device) beginDesktop() {
	if d.mode != "sandbox-desktop" || !d.screen.epoch.IsZero() {
		return
	}
	d.screen.epoch = time.Now()
	for _, e := range d.screen.events {
		d.screen.timers = append(d.screen.timers, time.AfterFunc(time.Duration(e.AfterMS)*time.Millisecond, func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.changeDesktop(e.Event)
		}))
	}
}

func (d *device) changeDesktop(event string) {
	d.screen.layout++
	switch event {
	case "blur", "takeover":
		d.screen.focused = false
	case "focus":
		d.screen.focused = true
	case "relayout":
		d.screen.selected = false
	}
	// A different window/layout can never inherit a frame or held input.
	// Restoring focus allows only a new control grant to run.
	if o := d.exclusive; o != nil && o.stopped == "" {
		o.release()
		o.frame = ""
		if !d.screen.focused {
			o.stop(event)
		}
	}
}

const (
	desktopWidth     = 72
	desktopHeight    = 40
	desktopMoveLimit = 16
)

func (s *desktop) button() (int, int) {
	if s.layout%2 == 1 {
		return 56, 12
	}
	return 13, 28
}

func (s *desktop) sample() [][]int {
	pixels := make([][]int, desktopHeight)
	bx, by := s.button()
	for y := range pixels {
		pixels[y] = make([]int, desktopWidth)
		for x := range pixels[y] {
			v := 18
			if x >= bx-4 && x <= bx+4 && y >= by-3 && y <= by+3 {
				v = 204
			}
			if s.selected && x >= 3 && x < 10 && y >= 3 && y < 7 {
				v = 158
			}
			pixels[y][x] = v
		}
	}
	phase := int(time.Since(s.epoch)/(40*time.Millisecond)) % desktopWidth
	pixels[desktopHeight-1][phase] = 90
	pixels[s.y][s.x] = 255
	return pixels
}

type proposal struct {
	keys   []string
	dx, dy int
	click  string
}

func parseStep(a map[string]any, g executionGrant, desktop bool) (proposal, error) {
	var p proposal
	deny := errors.New("invalid or unauthorized input")
	if g.ReadOnly {
		return p, deny
	}
	if raw, ok := a["click"]; ok {
		_, keys := a["keys"]
		_, move := a["move"]
		button, valid := raw.(string)
		if !desktop || keys || move || !valid || !slices.Contains([]string{"left", "middle", "right"}, button) ||
			!slices.Contains(g.Buttons, button) {
			return p, deny
		}
		p.click = button
		return p, nil
	}
	if raw, ok := a["keys"]; ok {
		keys, valid := raw.([]any)
		if !valid || len(keys) == 0 || len(keys) > 2 || !desktop && len(keys) != 1 {
			return p, deny
		}
		for _, value := range keys {
			key, ok := value.(string)
			if !ok || !slices.Contains(g.Keys, key) || slices.Contains(p.keys, key) {
				return p, deny
			}
			if desktop && !slices.Contains([]string{"w", "a", "s", "d"}, key) {
				return p, deny
			}
			p.keys = append(p.keys, key)
		}
		if slices.Contains(p.keys, "w") && slices.Contains(p.keys, "s") || slices.Contains(p.keys, "a") && slices.Contains(p.keys, "d") {
			return p, deny
		}
	}
	if raw, ok := a["move"]; ok {
		move, valid := raw.(map[string]any)
		if !desktop || !valid || len(move) != 2 || g.MaxMove <= 0 {
			return p, deny
		}
		dx, xok := move["dx"].(float64)
		dy, yok := move["dy"].(float64)
		bound := float64(min(g.MaxMove, desktopMoveLimit))
		if !xok || !yok || dx != float64(int(dx)) || dy != float64(int(dy)) || dx < -bound || dx > bound || dy < -bound || dy > bound || dx == 0 && dy == 0 {
			return p, deny
		}
		p.dx, p.dy = int(dx), int(dy)
	}
	if len(p.keys) == 0 && p.dx == 0 && p.dy == 0 {
		return p, deny
	}
	return p, nil
}

func (s *desktop) apply(p proposal) {
	for _, k := range p.keys {
		switch k {
		case "w":
			p.dy--
		case "s":
			p.dy++
		case "a":
			p.dx--
		case "d":
			p.dx++
		}
	}
	s.x = min(desktopWidth-1, max(0, s.x+p.dx))
	s.y = min(desktopHeight-1, max(0, s.y+p.dy))
	x, y := s.button()
	if p.click == "left" && s.x >= x-4 && s.x <= x+4 && s.y >= y-3 && s.y <= y+3 {
		s.selected = !s.selected
	}
	if p.click == "right" {
		s.selected = false
	}
	if p.click == "middle" {
		s.x, s.y = desktopWidth/2, desktopHeight/2
	}
}
