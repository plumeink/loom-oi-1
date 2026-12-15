package main

// Deterministic virtual device. Each operation has an independent scene. Only
// pixels leave the device, including the toolbar and the warning under the player.
type visualStage struct {
	tick, x, y, cooldown int
}

func (s *visualStage) advance(key string) bool {
	switch key {
	case "w":
		s.y = max(-2, s.y-1)
	case "s":
		s.y = min(2, s.y+1)
	case "a":
		s.x = max(-5, s.x-1)
	case "d":
		s.x = min(5, s.x+1)
	case "q":
		if s.tick < 13 || s.tick < s.cooldown {
			return false
		}
		s.cooldown = s.tick + 6
	default:
		return false
	}
	return true
}

func (s *visualStage) sample() [][]int {
	s.tick++
	t := s.tick
	screen := make([][]int, 48)
	for y := range screen {
		screen[y] = make([]int, 96)
		for x := range screen[y] {
			screen[y][x] = 12 + (x+2*y+t)%5
		}
	}
	// The camera shifts and zooms. Static pixel coordinates are insufficient.
	scale := 1 + (t/7)%2
	project := func(x, y int) (int, int) {
		return 47 + 4*scale*x + t%5 - 2, 22 + 4*scale*y + t%3 - 1
	}
	// A three-stripe glyph, with a little deterministic sensor noise.
	paint := func(x, y, a, b, z int) {
		for i, luma := range []int{a, b, a} {
			for j := 0; j < z; j++ {
				screen[y][x+i*z+j] = luma + (x+y+i+j+t)%5 - 2
			}
		}
	}
	badge := func(x, y, a, b int) {
		u, v := project(x, y)
		paint(u, v, a, b, scale)
	}
	// The first target disappears, then shares its appearance with a distractor.
	// After returning it moves to another row.
	if t != 4 && t != 5 {
		row := 0
		if t >= 14 {
			row = 1
		}
		badge(4, row, 208, 181)
	}
	if t == 6 || t == 7 {
		badge(-2, 2, 208, 181)
	}
	badge(-4, 0, 208, 107)
	badge(-1, -2, 208, 134)
	badge(2, 2, 208, 126)
	if t == 9 || t == 10 {
		// A horizontal strip spans three cells. A second strip rules out moving down.
		left, right := s.x-1, s.x+1
		if t == 10 {
			left, right = 1, 3
		}
		for y := 0; y <= 1; y++ {
			for x := max(-5, left); x <= min(5, right); x++ {
				u, v := project(x, y)
				for i := -1; i < 3*scale; i++ {
					screen[v+1][u+i] = 67 + (i+t)%4
				}
			}
		}
	}
	badge(s.x, s.y, 148, 97)
	status := 80
	if t >= 13 && t >= s.cooldown {
		status = 34
	}
	paint(17+t%3*13, 45, 244, status, 1)
	return screen
}
