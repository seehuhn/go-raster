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

// An attacker-controlled CTM scale must not let a single curve flatten into an
// unbounded number of segments.

func TestFlattenCubicSegmentCap(t *testing.T) {
	r := NewRasterizer(image.Rect(0, 0, 100, 100))
	r.CTM = matrix.Matrix{1e10, 0, 0, 1e10, 0, 0}

	c := path.Cubic{{X: 0, Y: 0}, {X: 0, Y: 1}, {X: 1, Y: 0}, {X: 1, Y: 1}}
	if count := countSegments(r, c, 0); count > maxFlattenSegments {
		t.Errorf("cubic flattened into %d segments, want <= %d", count, maxFlattenSegments)
	}
}

func TestArcSegmentCap(t *testing.T) {
	r := NewRasterizer(image.Rect(0, 0, 100, 100))
	r.CTM = matrix.Matrix{1e10, 0, 0, 1e10, 0, 0}
	r.Width = 1

	r.stroke = r.stroke[:0]
	r.addArc(vec.Vec2{X: 0, Y: 0}, 1, vec.Vec2{X: 1, Y: 0}, 2*math.Pi)
	if len(r.stroke) > maxFlattenSegments+1 {
		t.Errorf("arc generated %d vertices, want <= %d", len(r.stroke), maxFlattenSegments+1)
	}
}

// The cap must not perturb flattening at ordinary scales.

func TestFlattenNormalScaleUnaffected(t *testing.T) {
	r := NewRasterizer(image.Rect(0, 0, 100, 100))
	r.CTM = matrix.Identity

	c := path.Cubic{{X: 0, Y: 0}, {X: 0, Y: 50}, {X: 50, Y: 0}, {X: 50, Y: 50}}
	if count := countSegments(r, c, 0); count == 0 || count > 1000 {
		t.Errorf("cubic at scale 1 flattened into %d segments, want a small positive number", count)
	}
}

// A non-finite or extreme CTM must not panic, hang, or produce out-of-range
// device coordinates; the result is a safely-clipped (empty) raster.

func TestFillExtremeCTM(t *testing.T) {
	p := path.Data{}
	p.MoveTo(vec.Vec2{X: 0, Y: 0})
	p.CubeTo(vec.Vec2{X: 0, Y: 1}, vec.Vec2{X: 1, Y: 0}, vec.Vec2{X: 1, Y: 1})
	p.Close()
	pth := p.Iter()

	scales := []float64{1e18, 1e150, 1e300, math.Inf(1), math.NaN()}
	for _, s := range scales {
		r := NewRasterizer(image.Rect(0, 0, 100, 100))
		r.CTM = matrix.Matrix{s, 0, 0, s, 0, 0}
		// must complete without panic or hang
		r.FillNonZero(pth, func(y, xMin int, coverage []float32) {})
	}
}

// Stroking shares the extreme-CTM hazard: the stroke outline is built in user
// space and only transformed to device coordinates when its edges are
// collected, so the same non-finite/out-of-range bounds must be handled there.

func TestStrokeExtremeCTM(t *testing.T) {
	p := path.Data{}
	p.MoveTo(vec.Vec2{X: 0, Y: 0})
	p.CubeTo(vec.Vec2{X: 0, Y: 1}, vec.Vec2{X: 1, Y: 0}, vec.Vec2{X: 1, Y: 1})
	p.Close()
	pth := p.Iter()

	scales := []float64{1e18, 1e150, 1e300, math.Inf(1), math.NaN()}
	for _, s := range scales {
		r := NewRasterizer(image.Rect(0, 0, 100, 100))
		r.CTM = matrix.Matrix{s, 0, 0, s, 0, 0}
		r.Width = 1
		// must complete without panic or hang
		r.Stroke(pth, func(y, xMin int, coverage []float32) {})
	}
}

// An attacker-controlled dash array must not hang the rasterizer: a pattern
// too fine to dash within the budget is stroked solid instead.

func TestDashSegmentCap(t *testing.T) {
	p := path.Data{}
	p.MoveTo(vec.Vec2{X: 0, Y: 50})
	p.LineTo(vec.Vec2{X: 1e6, Y: 50})

	r := NewRasterizer(image.Rect(0, 0, 100, 100))
	r.Width = 4
	r.Dash = []float64{0.001}
	row := strokeRow(r, &p, 50)

	for x, c := range row {
		if c < 0.99 {
			t.Fatalf("coverage at x=%d is %g, want a solid stroke", x, c)
		}
	}
}

// A pattern dominated by zero-length elements has a short period but many
// elements per period; the budget must count the elements, not the periods.

func TestDashZeroPaddedCap(t *testing.T) {
	dash := make([]float64, 1000)
	dash[0] = 5
	dash[1] = 5
	// 998 trailing zeros: 1000 elements in every 10 units of length

	p := path.Data{}
	p.MoveTo(vec.Vec2{X: 0, Y: 50})
	p.LineTo(vec.Vec2{X: 1e6, Y: 50})

	r := NewRasterizer(image.Rect(0, 0, 1000, 100))
	r.Width = 4
	r.Dash = dash
	row := strokeRow(r, &p, 50)

	// dashed, x = 7 would lie in a gap
	if row == nil || row[2] < 0.99 || row[7] < 0.99 {
		t.Fatalf("pattern beyond the budget not stroked solid: %v", row[:10])
	}
}

// strokeRow strokes p and returns the coverage of row y of the clip
// rectangle, or nil if nothing is painted there.
func strokeRow(r *Rasterizer, p *path.Data, y int) []float32 {
	var row []float32
	r.Stroke(p.Iter(), func(yy, xMin int, coverage []float32) {
		if yy == y {
			row = make([]float32, r.Clip.Dx())
			copy(row[xMin-r.Clip.Min.X:], coverage)
		}
	})
	return row
}

// The budget must not collapse an ordinary dash pattern into a solid stroke.

func TestDashNormalUnaffected(t *testing.T) {
	p := path.Data{}
	p.MoveTo(vec.Vec2{X: 0, Y: 0})
	p.LineTo(vec.Vec2{X: 50, Y: 0})

	r := NewRasterizer(image.Rect(0, 0, 100, 100))
	r.Width = 1
	r.Dash = []float64{5, 3}
	r.Stroke(p.Iter(), func(y, xMin int, coverage []float32) {})

	if len(r.dashedSegsOffsets) <= 1 {
		t.Errorf("normal dash pattern produced %d dashes, want > 1", len(r.dashedSegsOffsets))
	}
}

// A long path with a coarse pattern must be dashed near the clip rectangle:
// the budget must not mistake its length for fineness and collapse it to solid.

func TestDashLongSparseUnaffected(t *testing.T) {
	p := path.Data{}
	p.MoveTo(vec.Vec2{X: 0, Y: 50})
	p.LineTo(vec.Vec2{X: 70000, Y: 50})

	r := NewRasterizer(image.Rect(0, 0, 100, 100))
	r.Width = 4
	r.Dash = []float64{10, 90}
	row := strokeRow(r, &p, 50)

	// the dash covers [0, 10), the gap [10, 100)
	if row == nil || row[5] < 0.99 || row[50] > 0.01 || row[95] > 0.01 {
		t.Fatalf("no dash pattern on the centre row: %v", row)
	}
}

// A dashed path far longer than maxDashSegments dash periods, of which only a
// short stretch passes the clip rectangle, must be dashed within the budget
// rather than drawn solid.

func TestDashLongPathBudget(t *testing.T) {
	p := path.Data{}
	p.MoveTo(vec.Vec2{X: -1e7, Y: 50})
	p.LineTo(vec.Vec2{X: 1e7, Y: 50})

	r := NewRasterizer(image.Rect(0, 0, 100, 100))
	r.Width = 4
	r.Dash = []float64{5, 5}
	row := strokeRow(r, &p, 50)

	// the dashes cover [10k, 10k+5), the gaps [10k+5, 10k+10)
	for x := 0; x < 100; x += 10 {
		if row == nil || row[x+2] < 0.99 || row[x+7] > 0.01 {
			t.Fatalf("no dash pattern on the centre row: %v", row)
		}
	}
}
