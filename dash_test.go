// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package raster

import (
	"fmt"
	"image"
	"math"
	"testing"

	"seehuhn.de/go/geom/matrix"
	"seehuhn.de/go/geom/path"
	"seehuhn.de/go/geom/vec"
)

// appendSquare adds a closed square subpath with corner (x, y) and side s.
func appendSquare(p *path.Data, x, y, s float64) {
	p.MoveTo(vec.Vec2{X: x, Y: y})
	p.LineTo(vec.Vec2{X: x + s, Y: y})
	p.LineTo(vec.Vec2{X: x + s, Y: y + s})
	p.LineTo(vec.Vec2{X: x, Y: y + s})
	p.Close()
}

// compareGrids fails the test where two coverage grids differ.
func compareGrids(t *testing.T, want, got [][]float32) {
	t.Helper()
	for y := range want {
		for x := range want[y] {
			if math.Abs(float64(want[y][x]-got[y][x])) > 1e-5 {
				t.Fatalf("pixel (%d,%d): coverage %g, want %g", x, y, got[y][x], want[y][x])
			}
		}
	}
}

// TestDashClosedSingleDash checks that a closed subpath which lies entirely
// within one dash is stroked exactly like the undashed subpath, with a join
// rather than caps at its start point.
func TestDashClosedSingleDash(t *testing.T) {
	p := &path.Data{}
	appendSquare(p, 20, 20, 50)

	solid := NewRasterizer(image.Rect(0, 0, 100, 100))
	solid.Width = 10
	want := renderGrid(t, solid, func(emit func(int, int, []float32)) { solid.Stroke(p.Iter(), emit) })

	dashed := NewRasterizer(image.Rect(0, 0, 100, 100))
	dashed.Width = 10
	dashed.Dash = []float64{1000, 10}
	got := renderGrid(t, dashed, func(emit func(int, int, []float32)) { dashed.Stroke(p.Iter(), emit) })

	compareGrids(t, want, got)
}

// TestDashClosedWrapSubpaths checks that when the dash pattern wraps around
// the start point of a closed subpath, the first and last dash merge into
// one for every subpath, not only the first: with square caps and round
// joins a leftover cap at the seam would protrude beyond the join.
func TestDashClosedWrapSubpaths(t *testing.T) {
	setup := func() *Rasterizer {
		r := NewRasterizer(image.Rect(0, 0, 100, 100))
		r.Width = 4
		r.Cap = path.CapSquare
		r.Join = path.JoinRound
		r.Dash = []float64{25, 5}
		r.DashPhase = 10 // the last dash runs on through the start point
		return r
	}
	a := &path.Data{}
	appendSquare(a, 10, 10, 30)
	b := &path.Data{}
	appendSquare(b, 60, 60, 30)
	ab := &path.Data{}
	appendSquare(ab, 10, 10, 30)
	appendSquare(ab, 60, 60, 30)

	r := setup()
	gridA := renderGrid(t, r, func(emit func(int, int, []float32)) { r.Stroke(a.Iter(), emit) })
	r = setup()
	gridB := renderGrid(t, r, func(emit func(int, int, []float32)) { r.Stroke(b.Iter(), emit) })
	r = setup()
	gridAB := renderGrid(t, r, func(emit func(int, int, []float32)) { r.Stroke(ab.Iter(), emit) })

	// the squares do not overlap, so the union is the sum
	for y := range gridA {
		for x := range gridA[y] {
			gridA[y][x] += gridB[y][x]
		}
	}
	compareGrids(t, gridA, gridAB)
}

// TestDashBoundaryOnVertex checks dash boundaries which fall on a corner of
// the path.  A dash ending there takes its cap from the segment before the
// corner, a dash starting there from the segment after it, and a
// zero-length dash there from the segment before it.  The path is also
// placed far from the origin, where the arc lengths computed for the
// boundaries and the vertex differ by rounding, on either side of the
// corner; the result must not depend on it.
func TestDashBoundaryOnVertex(t *testing.T) {
	// a polyline turning at arc length 0.9, into a 3-4-5 diagonal
	const turnAt = 0.9
	dir2 := vec.Vec2{X: 0.6, Y: 0.8}
	at := func(o vec.Vec2, s float64) vec.Vec2 {
		if s <= turnAt {
			return o.Add(vec.Vec2{X: s})
		}
		return o.Add(vec.Vec2{X: turnAt}).Add(dir2.Mul(s - turnAt))
	}

	type dashCase struct {
		name  string
		cap   path.CapStyle
		dash  []float64
		phase float64
		dots  bool // the dashes have zero length
	}
	cases := []dashCase{
		{name: "dash ends on corner", cap: path.CapRound, dash: []float64{0.1, 0.1}},
		{name: "dash starts on corner", cap: path.CapRound, dash: []float64{0.1, 0.1}, phase: 0.1},
		{name: "zero-length dash on corner", cap: path.CapSquare, dash: []float64{0, 0.3}, dots: true},
		// twice 0.45 is exactly 0.9, so that the dash lands on the corner
		// without rounding
		{name: "zero-length dash exactly on corner", cap: path.CapSquare, dash: []float64{0, 0.45}, dots: true},
	}

	const width = 0.05
	for _, tc := range cases {
		for _, offset := range []float64{0, 1e7, 2e7} {
			t.Run(fmt.Sprintf("%s/offset=%g", tc.name, offset), func(t *testing.T) {
				o := vec.Vec2{X: offset, Y: offset}
				setup := func() *Rasterizer {
					r := NewRasterizer(image.Rect(0, 0, 170, 170))
					r.CTM = matrix.Matrix{100, 0, 0, 100, 10 - 100*offset, 10 - 100*offset}
					r.Width = width
					r.Cap = tc.cap
					r.Join = path.JoinMiter
					r.MiterLimit = 10
					return r
				}

				p := (&path.Data{}).MoveTo(at(o, 0))
				p.LineTo(at(o, turnAt))
				p.LineTo(at(o, 2*turnAt))
				r := setup()
				r.Dash = tc.dash
				r.DashPhase = tc.phase
				got := renderGrid(t, r, func(emit func(int, int, []float32)) { r.Stroke(p.Iter(), emit) })

				// the reference draws each dash on its own, from the exact
				// arc lengths
				ref := &path.Data{}
				period := tc.dash[0] + tc.dash[1]
				for k := 0; float64(k)*period-tc.phase <= 2*turnAt+1e-6; k++ {
					s := float64(k)*period - tc.phase
					a, b := max(s, 0), min(s+tc.dash[0], 2*turnAt)
					if tc.dots {
						// a square of the line width, oriented along the
						// segment before any corner
						dir := vec.Vec2{X: 1}
						if a > turnAt+1e-6 {
							dir = dir2
						}
						c, h := at(o, a), width/2
						along, side := dir.Mul(h), dir.Rot90().Mul(h)
						ref.MoveTo(c.Sub(along).Sub(side))
						ref.LineTo(c.Add(along).Sub(side))
						ref.LineTo(c.Add(along).Add(side))
						ref.LineTo(c.Sub(along).Add(side))
						ref.Close()
						continue
					}
					if b-a < 1e-6 {
						continue // touches the path only at its end
					}
					ref.MoveTo(at(o, a))
					if a < turnAt-1e-6 && b > turnAt+1e-6 {
						ref.LineTo(at(o, turnAt))
					}
					ref.LineTo(at(o, b))
				}
				r = setup()
				var want [][]float32
				if tc.dots {
					want = renderGrid(t, r, func(emit func(int, int, []float32)) { r.FillNonZero(ref.Iter(), emit) })
				} else {
					want = renderGrid(t, r, func(emit func(int, int, []float32)) { r.Stroke(ref.Iter(), emit) })
				}

				compareGrids(t, want, got)
			})
		}
	}
}

// TestDashZeroLengthCases checks dashes which draw only their caps: a
// zero-length dash at the start point of a closed subpath, which takes the
// tangent of the closing segment, and a dash too short to stroke, which is
// drawn like a zero-length one.
func TestDashZeroLengthCases(t *testing.T) {
	const scale = 100
	setup := func(lineCap path.CapStyle, width float64) *Rasterizer {
		r := NewRasterizer(image.Rect(0, 0, 120, 120))
		r.CTM = matrix.Matrix{scale, 0, 0, scale, 10, 10}
		r.Width = width
		r.Cap = lineCap
		r.Join = path.JoinMiter
		r.MiterLimit = 10
		return r
	}

	t.Run("closed start point", func(t *testing.T) {
		// the closing segment runs along the diagonal (-0.8, -0.6)
		p := (&path.Data{}).MoveTo(vec.Vec2{X: 0.1, Y: 0.1})
		p.LineTo(vec.Vec2{X: 0.9, Y: 0.1})
		p.LineTo(vec.Vec2{X: 0.9, Y: 0.7})
		p.Close()

		r := setup(path.CapSquare, 0.1)
		r.Dash = []float64{0, 10}
		got := renderGrid(t, r, func(emit func(int, int, []float32)) { r.Stroke(p.Iter(), emit) })

		c, h := vec.Vec2{X: 0.1, Y: 0.1}, 0.05
		along := vec.Vec2{X: -0.8, Y: -0.6}.Mul(h)
		side := along.Rot90()
		square := (&path.Data{}).MoveTo(c.Sub(along).Sub(side))
		square.LineTo(c.Add(along).Sub(side))
		square.LineTo(c.Add(along).Add(side))
		square.LineTo(c.Sub(along).Add(side))
		square.Close()
		r = setup(path.CapSquare, 0.1)
		want := renderGrid(t, r, func(emit func(int, int, []float32)) { r.FillNonZero(square.Iter(), emit) })

		compareGrids(t, want, got)
	})

	t.Run("dash too short to stroke", func(t *testing.T) {
		// a path 0.001 long, of which the first dash covers 5e-11
		const s = 1e-3
		r := NewRasterizer(image.Rect(0, 0, 40, 40))
		r.CTM = matrix.Matrix{1e4, 0, 0, 1e4, -1e4 + 20, -1e4 + 20}
		r.Width = s
		r.Cap = path.CapRound
		r.Dash = []float64{5e-11, 1}
		p := (&path.Data{}).MoveTo(vec.Vec2{X: 1, Y: 1}).LineTo(vec.Vec2{X: 1 + s, Y: 1})
		got := renderGrid(t, r, func(emit func(int, int, []float32)) { r.Stroke(p.Iter(), emit) })

		r.Dash = nil
		dot := (&path.Data{}).MoveTo(vec.Vec2{X: 1, Y: 1}).LineTo(vec.Vec2{X: 1, Y: 1})
		want := renderGrid(t, r, func(emit func(int, int, []float32)) { r.Stroke(dot.Iter(), emit) })

		compareGrids(t, want, got)
	})
}

// TestDashClosedMergeWithTrailingDot checks the merging of the last and the
// first dash of a closed subpath where a zero-length dash follows the last
// dash, at the start point.
func TestDashClosedMergeWithTrailingDot(t *testing.T) {
	// a 3-4-5 triangle with perimeter 2.4, corners at arc length 0.8 and 1.4
	v := []vec.Vec2{{X: 0.1, Y: 0.1}, {X: 0.9, Y: 0.1}, {X: 0.9, Y: 0.7}}
	at := func(s float64) vec.Vec2 {
		switch {
		case s <= 0.8:
			return v[0].Add(vec.Vec2{X: s})
		case s <= 1.4:
			return v[1].Add(vec.Vec2{Y: s - 0.8})
		default:
			return v[2].Add(vec.Vec2{X: -0.8, Y: -0.6}.Mul(s - 1.4))
		}
	}
	setup := func() *Rasterizer {
		r := NewRasterizer(image.Rect(0, 0, 120, 120))
		r.CTM = matrix.Matrix{100, 0, 0, 100, 10, 10}
		r.Width = 0.05
		r.Cap = path.CapRound
		r.Join = path.JoinRound
		return r
	}

	p := (&path.Data{}).MoveTo(v[0])
	p.LineTo(v[1])
	p.LineTo(v[2])
	p.Close()
	r := setup()
	// With phase 0.2 the dashes are [-0.2, 0.3], [0.5, 1.0], [1.2, 1.7]
	// and [1.9, 2.4], each followed by a zero-length dash.  The last dash
	// ends on the start point, followed by the zero-length dash there.
	r.Dash = []float64{0.5, 0, 0, 0.2}
	r.DashPhase = 0.2
	got := renderGrid(t, r, func(emit func(int, int, []float32)) { r.Stroke(p.Iter(), emit) })

	ref := &path.Data{}
	ref.MoveTo(at(1.9)).LineTo(v[0]).LineTo(at(0.3))
	ref.MoveTo(at(0.5)).LineTo(v[1]).LineTo(at(1.0))
	ref.MoveTo(at(1.2)).LineTo(v[2]).LineTo(at(1.7))
	for _, s := range []float64{0.3, 1.0, 1.7} {
		ref.MoveTo(at(s)).LineTo(at(s))
	}
	ref.MoveTo(v[0]).LineTo(v[0])
	r = setup()
	want := renderGrid(t, r, func(emit func(int, int, []float32)) { r.Stroke(ref.Iter(), emit) })

	compareGrids(t, want, got)
}

// TestDashLongPathLargeScale checks a dashed line far longer than the clip
// rectangle, at a scale where every dash is many pixels long.  The pixels at
// the centre of each dash must be painted and those at the centre of each
// gap must be blank, wherever along the line the clip rectangle lies.
func TestDashLongPathLargeScale(t *testing.T) {
	const (
		scale  = 225
		length = 100000
		x0     = 50000.3 // user x at the left edge of the clip rectangle
		width  = 0.2
	)
	type dashCase struct {
		name  string
		cap   path.CapStyle
		dash  []float64
		phase float64
		on    [][2]float64 // dashes within one period, relative to its start
	}
	cases := []dashCase{
		{name: "even", dash: []float64{0.5, 0.5}, on: [][2]float64{{0, 0.5}}},
		{name: "odd", dash: []float64{0.3}, on: [][2]float64{{0, 0.3}}},
		{name: "phase", dash: []float64{0.2, 0.3, 0.1, 0.4}, phase: 0.35,
			on: [][2]float64{{0, 0.2}, {0.5, 0.6}}},
		{name: "dots", cap: path.CapRound, dash: []float64{0, 0.5}, on: [][2]float64{{0, 0}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRasterizer(image.Rect(0, 0, 512, 512))
			r.CTM = matrix.Matrix{scale, 0, 0, scale, -scale * x0, 256}
			r.Width = width
			r.Cap = tc.cap
			r.Dash = tc.dash
			r.DashPhase = tc.phase
			p := (&path.Data{}).MoveTo(vec.Vec2{}).LineTo(vec.Vec2{X: length})
			grid := renderGrid(t, r, func(emit func(int, int, []float32)) { r.Stroke(p.Iter(), emit) })

			period := 0.0
			for _, d := range tc.dash {
				period += d
			}
			if len(tc.dash)%2 == 1 {
				period *= 2
			}
			// device x of user x, and the coverage of the pixel there on the
			// centre line
			coverage := func(x float64) float32 {
				px := int(math.Floor((x - x0) * scale))
				return grid[256][px]
			}
			visible := func(x float64) bool {
				px := (x - x0) * scale
				return px >= 0 && px < 512
			}

			dashes, gaps := 0, 0
			first := math.Floor((x0+tc.phase)/period) - 1
			for k := first; k*period-tc.phase < x0+512.0/scale; k++ {
				start := k*period - tc.phase
				for i, d := range tc.on {
					// centre of the dash, and centre of the gap after it
					mid := start + (d[0]+d[1])/2
					nextOn := period + tc.on[0][0]
					if i+1 < len(tc.on) {
						nextOn = tc.on[i+1][0]
					}
					gapMid := start + (d[1]+nextOn)/2
					if visible(mid) {
						dashes++
						if c := coverage(mid); c < 0.99 {
							t.Errorf("dash centre at x=%g: coverage %g, want 1", mid, c)
						}
					}
					if visible(gapMid) {
						gaps++
						if c := coverage(gapMid); c > 0.01 {
							t.Errorf("gap centre at x=%g: coverage %g, want 0", gapMid, c)
						}
					}
				}
			}
			if dashes < 2 || gaps < 2 {
				t.Fatalf("only %d dashes and %d gaps checked", dashes, gaps)
			}
		})
	}
}

// longDashedPath returns a path which runs in from far away, turns a few
// corners and follows a large curve through the region around the origin,
// and runs out again.  Its total length far exceeds maxDashSegments dash
// periods of 0.5.
func longDashedPath() *path.Data {
	p := &path.Data{}
	p.MoveTo(vec.Vec2{X: -20000, Y: 1})
	p.LineTo(vec.Vec2{X: 0.5, Y: 1})
	p.LineTo(vec.Vec2{X: 1.5, Y: 3})
	p.LineTo(vec.Vec2{X: 2.5, Y: 0.5})
	p.LineTo(vec.Vec2{X: 4, Y: 2.5})
	// a curve much larger than the clip rectangles, passing through them
	p.CubeTo(vec.Vec2{X: 1000, Y: 1500}, vec.Vec2{X: -1000, Y: 1500}, vec.Vec2{X: 6, Y: 4})
	p.LineTo(vec.Vec2{X: 8, Y: 1})
	p.LineTo(vec.Vec2{X: 20000, Y: 20000})
	return p
}

// TestDashClipIndependence checks that the dashes inside the clip rectangle
// do not depend on where the clip rectangle lies: two overlapping clip
// rectangles and a large one agree on their overlap.
func TestDashClipIndependence(t *testing.T) {
	p := longDashedPath()
	setup := func(clip image.Rectangle) *Rasterizer {
		r := NewRasterizer(clip)
		r.CTM = matrix.Matrix{50, 0, 0, 50, 20, 20}
		r.Width = 0.1
		r.Cap = path.CapRound
		r.Join = path.JoinMiter
		r.MiterLimit = 4
		r.Dash = []float64{0.3, 0.2}
		r.DashPhase = 0.1
		return r
	}
	render := func(clip image.Rectangle, dashed bool) [][]float32 {
		r := setup(clip)
		if !dashed {
			r.Dash = nil
		}
		return renderGrid(t, r, func(emit func(int, int, []float32)) { r.Stroke(p.Iter(), emit) })
	}

	clips := []image.Rectangle{
		image.Rect(0, 0, 300, 200),
		image.Rect(150, 50, 450, 300),
		image.Rect(-200, -200, 700, 600),
	}
	grids := make([][][]float32, len(clips))
	for i, c := range clips {
		grids[i] = render(c, true)
	}
	solid := render(clips[0], false)

	overlap := clips[0].Intersect(clips[1])
	for i := range clips {
		for j := i + 1; j < len(clips); j++ {
			for y := overlap.Min.Y; y < overlap.Max.Y; y++ {
				for x := overlap.Min.X; x < overlap.Max.X; x++ {
					a := grids[i][y-clips[i].Min.Y][x-clips[i].Min.X]
					b := grids[j][y-clips[j].Min.Y][x-clips[j].Min.X]
					if math.Abs(float64(a-b)) > 1e-5 {
						t.Fatalf("pixel (%d,%d): coverage %g in clip %v, %g in clip %v",
							x, y, a, clips[i], b, clips[j])
					}
				}
			}
		}
	}

	// the overlap must show dashes and gaps, not a solid stroke
	dashes, gaps := 0, 0
	for y := overlap.Min.Y; y < overlap.Max.Y; y++ {
		for x := overlap.Min.X; x < overlap.Max.X; x++ {
			if solid[y-clips[0].Min.Y][x-clips[0].Min.X] < 0.99 {
				continue
			}
			switch c := grids[0][y-clips[0].Min.Y][x-clips[0].Min.X]; {
			case c > 0.99:
				dashes++
			case c == 0:
				gaps++
			}
		}
	}
	if dashes == 0 || gaps == 0 {
		t.Fatalf("found %d pixels of dashes and %d of gaps in the overlap", dashes, gaps)
	}
}

// TestDashMatchesShortPath checks that the dashes of a long path inside the
// clip rectangle are those of the visible part of the path alone, dashed
// with the phase it has along the long path.  This covers a closed subpath
// whose start point lies inside the clip rectangle, where the last dash runs
// on into the first, and one whose start point lies far away.
func TestDashMatchesShortPath(t *testing.T) {
	const (
		// The square's side, long enough to exceed maxDashSegments.  Where
		// the closed subpath starts at the corner, 4*side must be a multiple
		// of the pattern length, so that the pattern runs on unchanged
		// through the start point and the short reference path can stand in
		// with an adjusted phase.
		side  = 5000
		delta = 1.37 // the length of the visible part on either side of the corner
		phase = 0.13
	)
	setup := func() *Rasterizer {
		r := NewRasterizer(image.Rect(-60, -60, 100, 100))
		r.CTM = matrix.Matrix{100, 0, 0, 100, 0, 0}
		r.Width = 0.1
		r.Cap = path.CapSquare
		r.Join = path.JoinRound
		r.Dash = []float64{0.3, 0.2}
		return r
	}

	// the corner at the origin, from the y axis onto the x axis
	ref := (&path.Data{}).MoveTo(vec.Vec2{Y: delta}).LineTo(vec.Vec2{}).LineTo(vec.Vec2{X: delta})

	cases := []struct {
		name   string
		path   *path.Data
		corner float64 // arc length of the corner at the origin
	}{
		{"closed, start at corner", (&path.Data{}).MoveTo(vec.Vec2{}).
			LineTo(vec.Vec2{X: side}).LineTo(vec.Vec2{X: side, Y: side}).
			LineTo(vec.Vec2{Y: side}).Close(), 4 * side},
		{"closed, start far away", (&path.Data{}).MoveTo(vec.Vec2{X: side}).
			LineTo(vec.Vec2{X: side, Y: side}).LineTo(vec.Vec2{Y: side}).
			LineTo(vec.Vec2{}).Close(), 3 * side},
		{"open", (&path.Data{}).MoveTo(vec.Vec2{Y: 2 * side}).
			LineTo(vec.Vec2{}).LineTo(vec.Vec2{X: 2 * side}), 2 * side},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := setup()
			r.DashPhase = phase
			got := renderGrid(t, r, func(emit func(int, int, []float32)) { r.Stroke(tc.path.Iter(), emit) })

			r = setup()
			r.DashPhase = phase + tc.corner - delta
			want := renderGrid(t, r, func(emit func(int, int, []float32)) { r.Stroke(ref.Iter(), emit) })

			compareGrids(t, want, got)
		})
	}
}
