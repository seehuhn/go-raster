// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package raster

import (
	"image"
	"math"
	"testing"

	"seehuhn.de/go/geom/matrix"
	"seehuhn.de/go/geom/path"
	"seehuhn.de/go/geom/vec"
)

// countSegments returns the number of line segments which flattenCurve
// gives for c, counting a culled piece as the three segments of its control
// polygon.
func countSegments(r *Rasterizer, c path.Cubic, reach float64) int {
	count := 0
	r.flattenCurve(c, reach,
		func(from, to vec.Vec2) { count++ },
		func(path.Cubic) { count += 3 })
	return count
}

// TestFlattenCurveThroughClip checks that a curve which the CTM makes far
// larger than the clip rectangle costs only the segments its part near the
// clip rectangle needs.
func TestFlattenCurveThroughClip(t *testing.T) {
	r := NewRasterizer(image.Rect(0, 0, 100, 100))
	r.CTM = matrix.Matrix{1e10, 0, 0, 1e10, 50, 50}

	cases := map[string]path.Cubic{
		"cubic":     {{X: -1, Y: -1}, {X: -1, Y: 2}, {X: 1, Y: -2}, {X: 1, Y: 1}},
		"quadratic": quadToCubic(vec.Vec2{X: -1, Y: 0}, vec.Vec2{X: 0, Y: 1e-8}, vec.Vec2{X: 1, Y: 0}),
	}
	for name, c := range cases {
		if count := countSegments(r, c, 0); count > 1000 {
			t.Errorf("%s: flattened into %d segments", name, count)
		}
	}
}

// TestFlattenCurveOutsideClip checks that a large curve which stays away
// from the clip rectangle costs only a few segments.
func TestFlattenCurveOutsideClip(t *testing.T) {
	r := NewRasterizer(image.Rect(0, 0, 100, 100))
	r.CTM = matrix.Matrix{1e10, 0, 0, 1e10, 0, 0}

	c := path.Cubic{{X: 1, Y: 1}, {X: 1, Y: 2}, {X: 2, Y: 1}, {X: 2, Y: 2}}
	if count := countSegments(r, c, 0); count > 10 {
		t.Errorf("flattened into %d segments", count)
	}
}

// TestFlattenCurveBudget checks that the segments for a single curve stay
// close to maxFlattenSegments where nothing can be culled.
func TestFlattenCurveBudget(t *testing.T) {
	r := NewRasterizer(image.Rect(0, 0, 100, 100))
	r.CTM = matrix.Matrix{1e10, 0, 0, 1e10, 0, 0}

	c := path.Cubic{{X: 0, Y: 0}, {X: 0, Y: 1}, {X: 1, Y: 0}, {X: 1, Y: 1}}
	limit := maxFlattenSegments + 3*(maxSubdivisionDepth+1)
	if count := countSegments(r, c, math.Inf(1)); count > limit {
		t.Errorf("flattened into %d segments, want at most %d", count, limit)
	}
}

// TestFlattenCurveAccuracy checks that the parts of a halved curve inside
// the clip rectangle keep within the flatness tolerance of the curve.
func TestFlattenCurveAccuracy(t *testing.T) {
	r := NewRasterizer(image.Rect(0, 0, 200, 200))
	r.CTM = matrix.Matrix{1e5, 0, 0, 1e5, 100, 100}

	// a quarter circle, centred on the clip rectangle's centre in device
	// space and passing through it
	const k = 0.5522847498
	c := path.Cubic{{X: -1, Y: 0}, {X: -1, Y: k}, {X: -k, Y: 1}, {X: 0, Y: 1}}
	for i := range c {
		c[i] = c[i].Add(vec.Vec2{X: 1, Y: -1}.Mul(math.Sqrt2 / 2))
	}

	var segs [][2]vec.Vec2
	r.flattenCurve(c, 0,
		func(from, to vec.Vec2) { segs = append(segs, [2]vec.Vec2{from, to}) },
		func(c path.Cubic) {
			for i := range 3 {
				segs = append(segs, [2]vec.Vec2{c[i], c[i+1]})
			}
		})
	if segs[0][0] != c[0] || segs[len(segs)-1][1] != c[3] {
		t.Fatalf("segments do not run from the start to the end of the curve")
	}
	for i := 1; i < len(segs); i++ {
		if segs[i][0] != segs[i-1][1] {
			t.Fatalf("segment %d does not start where segment %d ends", i, i-1)
		}
	}

	clip := r.Clip
	const samples = 100000
	checked := 0
	for i := range samples + 1 {
		q := r.CTM.Apply(c.At(float64(i) / samples))
		if q.X < float64(clip.Min.X) || q.X > float64(clip.Max.X) ||
			q.Y < float64(clip.Min.Y) || q.Y > float64(clip.Max.Y) {
			continue
		}
		checked++
		best := math.Inf(1)
		for _, s := range segs {
			best = min(best, distToSegment(q, r.CTM.Apply(s[0]), r.CTM.Apply(s[1])))
		}
		if best > r.Flatness*(1+1e-6) {
			t.Fatalf("point %v of the curve is %g pixels from the segments", q, best)
		}
	}
	if checked == 0 {
		t.Fatal("the curve does not pass through the clip rectangle")
	}
}

// TestArcLength checks the length of culled pieces against a fine polyline,
// for a smooth curve and for a curve with a cusp.
func TestArcLength(t *testing.T) {
	r := NewRasterizer(image.Rect(0, 0, 100, 100))
	r.CTM = matrix.Matrix{1000, 0, 0, 1000, 0, 0}
	_, r.ctmSigmaMax = r.CTM.SingularValues()

	cases := map[string]path.Cubic{
		"smooth": {{X: 0, Y: 0}, {X: 1, Y: 2}, {X: 3, Y: 2}, {X: 4, Y: 0}},
		"cusp":   {{X: 0, Y: 0}, {X: 1, Y: 1}, {X: 0, Y: 1}, {X: 1, Y: 0}},
	}
	for name, c := range cases {
		const n = 1 << 20
		want := 0.0
		prev := c[0]
		for i := 1; i <= n; i++ {
			p := c.At(float64(i) / n)
			want += p.Sub(prev).Length()
			prev = p
		}

		r.arcBudget = maxArcLengthNodes
		got := r.arcLength(c)
		if tol := r.Flatness / r.ctmSigmaMax; math.Abs(got-want) > tol {
			t.Errorf("%s: got %g, want %g within %g", name, got, want, tol)
		}
	}
}

// cullingCase describes a drawing whose coverage inside a small window must
// not depend on how much of the surrounding area the clip rectangle
// includes.
type cullingCase struct {
	name  string
	setup func(r *Rasterizer)
	draw  func(r *Rasterizer, emit func(y, xMin int, cov []float32))
}

// TestCullingInvariant checks that culling the pieces of a curve away from
// the clip rectangle does not change the coverage inside it.  The same
// drawing is rendered with a small clip rectangle and with a larger one
// around it, which culls less, and the coverage must agree on the small one.
// Each curve needs more than directFlattenSegments segments, so that culling
// applies.
func TestCullingInvariant(t *testing.T) {
	// a circle of radius 1e5 pixels, of which the window shows a short arc
	// along its top, starting at the given angle and running clockwise
	circle := func(ctr vec.Vec2, start float64) *path.Data {
		const k = 0.5522847498
		const radius = 1e5
		p := &path.Data{}
		dir := vec.Vec2{X: math.Cos(start), Y: math.Sin(start)}
		at := func(v vec.Vec2) vec.Vec2 {
			// v in the frame of dir and its normal
			n := vec.Vec2{X: -dir.Y, Y: dir.X}
			return ctr.Add(dir.Mul(v.X * radius)).Add(n.Mul(-v.Y * radius))
		}
		p.MoveTo(at(vec.Vec2{X: 1, Y: 0}))
		for range 4 {
			p.CubeTo(at(vec.Vec2{X: 1, Y: k}), at(vec.Vec2{X: k, Y: 1}), at(vec.Vec2{X: 0, Y: 1}))
			dir = vec.Vec2{X: dir.Y, Y: -dir.X}
		}
		return p
	}
	top := vec.Vec2{X: 50, Y: 50 + 1e5}

	// a sharp corner just left of the window, pointing into it, whose miter
	// reaches into the window although both curves stay outside it
	corner := &path.Data{}
	cx, cy := -6.0, 50.0
	corner.MoveTo(vec.Vec2{X: cx - 1e5, Y: cy - 1e5})
	corner.CubeTo(vec.Vec2{X: cx - 1e5, Y: cy - 2e4}, vec.Vec2{X: cx - 4e4, Y: cy - 1e4}, vec.Vec2{X: cx, Y: cy})
	corner.CubeTo(vec.Vec2{X: cx - 4e4, Y: cy + 1e4}, vec.Vec2{X: cx - 1e5, Y: cy + 2e4}, vec.Vec2{X: cx - 1e5, Y: cy + 1e5})

	fill := func(p *path.Data) func(r *Rasterizer, emit func(int, int, []float32)) {
		return func(r *Rasterizer, emit func(int, int, []float32)) { r.FillNonZero(p.Iter(), emit) }
	}
	stroke := func(p *path.Data) func(r *Rasterizer, emit func(int, int, []float32)) {
		return func(r *Rasterizer, emit func(int, int, []float32)) { r.Stroke(p.Iter(), emit) }
	}
	cases := []cullingCase{
		{"fill", func(r *Rasterizer) {}, fill(circle(top, -math.Pi/2))},
		{"stroke across", func(r *Rasterizer) { r.Width = 8 }, stroke(circle(top, -math.Pi/2))},
		// the rightmost point of the circle lies 3 pixels left of the window
		{"stroke alongside", func(r *Rasterizer) { r.Width = 8; r.Join = path.JoinRound },
			stroke(circle(vec.Vec2{X: -3 - 1e5, Y: 50}, math.Pi/2))},
		{"miter", func(r *Rasterizer) { r.Width = 4; r.MiterLimit = 10 }, stroke(corner)},
		// starting on the far side, so that the visible arc lies after a
		// long culled stretch of the path
		{"dashed", func(r *Rasterizer) { r.Width = 4; r.Dash = []float64{70, 50} },
			stroke(circle(top, math.Pi/2))},
	}

	window := image.Rect(0, 0, 100, 100)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			small := NewRasterizer(window)
			c.setup(small)
			got := renderGrid(t, small, func(emit func(int, int, []float32)) { c.draw(small, emit) })

			large := NewRasterizer(image.Rect(-300, -300, 400, 400))
			c.setup(large)
			full := renderGrid(t, large, func(emit func(int, int, []float32)) { c.draw(large, emit) })

			painted, blank := false, false
			for y := range got {
				for x := range got[y] {
					want := full[y-large.Clip.Min.Y][x-large.Clip.Min.X]
					if math.Abs(float64(got[y][x]-want)) > 1e-3 {
						t.Fatalf("pixel (%d,%d): coverage %g, want %g", x, y, got[y][x], want)
					}
					painted = painted || want > 0
					blank = blank || want == 0
				}
			}
			if !painted || !blank {
				t.Fatal("the drawing does not cross the window")
			}
		})
	}
}

// TestCulledDashLength checks that, in a dashed stroke, the segments which
// stand in for a curve carry its arc length, culled pieces included, so that
// the dash pattern continues beyond the curve as it would along it.
func TestCulledDashLength(t *testing.T) {
	// a large arc which passes through the window at its far end
	c := path.Cubic{{X: 50 - 3e5, Y: 50 + 2e5}, {X: 50 - 2e5, Y: 50}, {X: 50 - 1e5, Y: 50}, {X: 50, Y: 50}}

	const n = 1 << 20
	want := 0.0
	prev := c[0]
	for i := 1; i <= n; i++ {
		p := c.At(float64(i) / n)
		want += p.Sub(prev).Length()
		prev = p
	}

	r := NewRasterizer(image.Rect(0, 0, 100, 100))
	r.Width = 2
	r.Dash = []float64{70, 50}
	_, r.ctmSigmaMax = r.CTM.SingularValues()
	p := &path.Data{}
	p.MoveTo(c[0])
	p.CubeTo(c[1], c[2], c[3])
	r.flattenPath(p.Iter())

	got := 0.0
	for _, s := range r.segs {
		got += s.Len
	}
	if len(r.segs) > 1000 {
		t.Errorf("curve flattened into %d segments", len(r.segs))
	}
	if math.Abs(got-want) > 0.5 {
		t.Errorf("segments carry length %g, want %g", got, want)
	}
}
