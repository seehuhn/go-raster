// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package raster

import (
	"fmt"
	"image"
	"math"
	"math/rand"
	"testing"

	"seehuhn.de/go/geom/matrix"
	"seehuhn.de/go/geom/path"
	"seehuhn.de/go/geom/rect"
	"seehuhn.de/go/geom/vec"
)

const (
	// bboxFlatness is the flattening tolerance used for the strokes.  Arcs
	// and folded joins make the drawn stroke fall short of the ideal one by
	// at most this much.
	bboxFlatness = 0.05

	// bboxNoise is the coverage below which a pixel counts as empty,
	// allowing for rounding in the float32 coverage accumulation.
	bboxNoise = 1e-4

	// bboxReachTol is how far short of a box edge the drawn stroke may stop.
	// Beyond the flatness allowance, the narrowest feature a stroke can reach
	// a box edge with is a miter tip, whose interior angle phi has
	// sin(phi/2) >= 1/MiterLimit.  With a miter limit of at most 10, a tip
	// reaching 0.1 pixel past a pixel boundary covers more than 5e-4 of a
	// pixel there, well above bboxNoise.
	bboxReachTol = bboxFlatness + 0.1

	// bboxMaxMiterLimit is the largest miter limit the test uses; see
	// bboxReachTol.
	bboxMaxMiterLimit = 10
)

// strokeBBoxCase is a set of polylines together with the stroke parameters
// they are drawn with.
type strokeBBoxCase struct {
	subpaths [][]vec.Vec2
	closed   bool
	opt      path.StrokeOptions

	// the dash pattern the rasterizer draws with, if opt.Dashed is set
	dash  []float64
	phase float64
}

func (c *strokeBBoxCase) String() string {
	return fmt.Sprintf("subpaths=%v closed=%v width=%g cap=%v join=%v miterLimit=%g dash=%v phase=%g",
		c.subpaths, c.closed, c.opt.Width, c.opt.Cap, c.opt.Join, c.opt.MiterLimit, c.dash, c.phase)
}

// TestPolylineStrokeBBox checks the boxes computed by
// [path.PolylineStrokeBBox] against the pixels the rasterizer covers when it
// strokes the same polylines under the identity CTM.
//
// The documented contract is that the box is the smallest one containing
// the stroke, and that there is none where the stroke draws nothing.  Both
// halves are checked on every side of the box: the stroke stays inside it,
// and reaches it.
//
// Pixels resolve a position only to within one pixel, so each check first
// shifts the polylines to put the box edge it tests on a pixel boundary.  A
// stroke crossing that edge then covers part of the first pixel beyond it,
// and a stroke reaching the edge covers part of the last pixel before it.
func TestPolylineStrokeBBox(t *testing.T) {
	const trials = 150
	for _, closed := range []bool{false, true} {
		for _, join := range []path.JoinStyle{path.JoinMiter, path.JoinRound, path.JoinBevel} {
			for _, lineCap := range []path.CapStyle{path.CapButt, path.CapRound, path.CapSquare} {
				name := fmt.Sprintf("closed=%v/%v/%v", closed, join, lineCap)
				t.Run(name, func(t *testing.T) {
					rng := rand.New(rand.NewSource(1))
					drawn := 0
					for range trials {
						c := randomStrokeBBoxCase(rng, closed, join, lineCap)
						if checkStrokeBBox(t, c) {
							drawn++
						}
						if t.Failed() {
							return
						}
					}

					// guard against a generator which leaves the checks
					// with nothing to test
					if drawn < trials*3/4 {
						t.Errorf("only %d of %d trials drew anything", drawn, trials)
					}
				})
			}
		}
	}
}

// TestPolylineStrokeBBoxZeroLength checks zero-length lines, which only round
// caps draw, as a disc of the line width.
//
// An open sub-path with a single vertex is left out: the polyline stands for
// a zero-length line, but the rasterizer is given a lone MoveTo, which draws
// nothing whatever the caps.
func TestPolylineStrokeBBoxZeroLength(t *testing.T) {
	p := vec.Vec2{X: 10.3, Y: 20.6}
	line := []vec.Vec2{{X: 0, Y: 0}, {X: 15, Y: 5}}
	for _, closed := range []bool{false, true} {
		shapes := [][][]vec.Vec2{
			{{p, p}},
			{{p, p, p}},
			{line, {p, p}},
		}
		if closed {
			shapes = append(shapes, [][]vec.Vec2{{p}})
		}
		for _, lineCap := range []path.CapStyle{path.CapButt, path.CapRound, path.CapSquare} {
			for _, subpaths := range shapes {
				c := &strokeBBoxCase{
					subpaths: subpaths,
					closed:   closed,
					opt: path.StrokeOptions{
						Width:      7,
						Cap:        lineCap,
						Join:       path.JoinMiter,
						MiterLimit: bboxMaxMiterLimit,
					},
				}
				drawn := checkStrokeBBox(t, c)
				if wantDrawn := lineCap == path.CapRound || len(subpaths) > 1; drawn != wantDrawn {
					t.Errorf("%v: drawn = %v, want %v", c, drawn, wantDrawn)
				}
			}
		}
	}
}

// TestPolylineStrokeBBoxDashed checks the boxes computed for dashed strokes,
// which have to hold the stroke whatever the dash pattern.
func TestPolylineStrokeBBoxDashed(t *testing.T) {
	const trials = 100
	for _, closed := range []bool{false, true} {
		for _, join := range []path.JoinStyle{path.JoinMiter, path.JoinRound, path.JoinBevel} {
			for _, lineCap := range []path.CapStyle{path.CapButt, path.CapRound, path.CapSquare} {
				name := fmt.Sprintf("closed=%v/%v/%v", closed, join, lineCap)
				t.Run(name, func(t *testing.T) {
					rng := rand.New(rand.NewSource(1))
					for range trials {
						c := randomStrokeBBoxCase(rng, closed, join, lineCap)
						c.opt.Dashed = true
						c.dash = make([]float64, 1+rng.Intn(4))
						for i := range c.dash {
							if rng.Float64() < 0.2 {
								continue // a zero-length dash or gap
							}
							c.dash[i] = c.opt.Width * math.Exp(math.Log(0.05)+rng.Float64()*math.Log(100))
						}
						c.dash[0] += c.opt.Width // not all zero
						c.phase = 10 * c.opt.Width * rng.Float64()

						bbox, ok := path.PolylineStrokeBBox(c.subpaths, c.closed, c.opt)
						if !ok {
							continue
						}
						checkBBoxContains(t, c, bbox)
						if t.Failed() {
							return
						}
					}
				})
			}
		}
	}

	// A dash ending on a bevelled sharp corner, with a square cap pointing
	// on along the first segment, reaches the box, and beyond the box of the
	// undashed stroke.
	pts := []vec.Vec2{{X: 100, Y: 30}, {X: 0, Y: 0}, {X: 100, Y: -30}}
	c := &strokeBBoxCase{
		subpaths: [][]vec.Vec2{pts},
		opt: path.StrokeOptions{
			Width: 8, Cap: path.CapSquare, Join: path.JoinBevel, Dashed: true,
		},
		dash: []float64{math.Hypot(100, 30), 1000},
	}
	bbox, _ := path.PolylineStrokeBBox(c.subpaths, c.closed, c.opt)
	if !checkBBoxContains(t, c, bbox) {
		t.Fatalf("%v: no pixels are covered", c)
	}
	const tol = bboxReachTol
	ext, b := c.extent(vec.Vec2{X: bbox.LLx + tol, Y: bbox.LLy + tol})
	if ext.Min.X >= gridLine(b.LLx+tol) {
		t.Errorf("%v: pixels %v stop short of the left edge of %v", c, ext, b)
	}
	c.opt.Dashed = false
	undashed, _ := path.PolylineStrokeBBox(c.subpaths, c.closed, c.opt)
	if undashed.LLx <= bbox.LLx+1 {
		t.Errorf("undashed bbox %v reaches as far as the dashed one %v", undashed, bbox)
	}
}

// randomStrokeBBoxCase returns one to three random walks with the given
// stroke style.  Step lengths range from a small fraction of the line width
// to several line widths, some steps repeat the previous vertex, and many
// run at multiples of 45 degrees, so that stroke edges line up with the
// box edges.  Some sub-paths are degenerate, with all vertices coinciding.
func randomStrokeBBoxCase(rng *rand.Rand, closed bool, join path.JoinStyle, lineCap path.CapStyle) *strokeBBoxCase {
	limits := []float64{1, 1.5, 2, 4, bboxMaxMiterLimit}
	c := &strokeBBoxCase{
		closed: closed,
		opt: path.StrokeOptions{
			Width:      4 + 26*rng.Float64(),
			Cap:        lineCap,
			Join:       join,
			MiterLimit: limits[rng.Intn(len(limits))],
		},
	}

	for range 1 + rng.Intn(3) {
		p := vec.Vec2{X: 100 * rng.Float64(), Y: 100 * rng.Float64()}
		pts := []vec.Vec2{p}
		degenerate := rng.Float64() < 0.1
		for range 1 + rng.Intn(5) {
			if !degenerate && rng.Float64() >= 0.1 {
				length := c.opt.Width * math.Exp(math.Log(0.05)+rng.Float64()*math.Log(120))
				angle := 2 * math.Pi * rng.Float64()
				if rng.Float64() < 0.3 {
					angle = float64(rng.Intn(8)) * math.Pi / 4
				}
				p = p.Add(vec.Vec2{X: math.Cos(angle), Y: math.Sin(angle)}.Mul(length))
			}
			pts = append(pts, p)
		}
		c.subpaths = append(c.subpaths, pts)
	}
	return c
}

// checkStrokeBBox checks the box for c on all four sides, and reports
// whether the stroke covers any pixels.
func checkStrokeBBox(t *testing.T, c *strokeBBoxCase) (drawn bool) {
	t.Helper()

	bbox, ok := path.PolylineStrokeBBox(c.subpaths, c.closed, c.opt)
	if !ok {
		if ext, _ := c.extent(vec.Vec2{}); !ext.Empty() {
			t.Errorf("%v: no bounding box, but pixels %v are covered", c, ext)
		}
		return false
	}

	if !checkBBoxContains(t, c, bbox) {
		t.Errorf("%v: bounding box %v, but no pixels are covered", c, bbox)
		return false
	}
	checkBBoxReaches(t, c, bbox)
	return true
}

// strokeSubject is a path whose stroke is checked against its stroke box.
type strokeSubject interface {
	fmt.Stringer

	// extent shifts the path so that the point target lands on a pixel
	// corner, strokes it, and returns the smallest rectangle of pixels
	// holding all covered pixels, together with the stroke box of the
	// shifted path.
	extent(target vec.Vec2) (image.Rectangle, rect.Rect)
}

// checkBBoxContains checks that the stroke of s stays within bbox, the box
// of the unshifted path, and reports whether it covers any pixels.
func checkBBoxContains(t *testing.T, s strokeSubject, bbox rect.Rect) (drawn bool) {
	t.Helper()

	ext, b := s.extent(vec.Vec2{X: bbox.URx, Y: bbox.URy})
	if ext.Empty() {
		return false
	}
	if ext.Max.X > gridLine(b.URx) || ext.Max.Y > gridLine(b.URy) {
		t.Errorf("%v: pixels %v reach beyond the upper edges of %v", s, ext, b)
	}
	ext, b = s.extent(vec.Vec2{X: bbox.LLx, Y: bbox.LLy})
	if ext.Min.X < gridLine(b.LLx) || ext.Min.Y < gridLine(b.LLy) {
		t.Errorf("%v: pixels %v reach beyond the lower edges of %v", s, ext, b)
	}
	return true
}

// checkBBoxReaches checks that the stroke of s comes within bboxReachTol of
// every side of bbox, the box of the unshifted path.
func checkBBoxReaches(t *testing.T, s strokeSubject, bbox rect.Rect) {
	t.Helper()

	const tol = bboxReachTol
	ext, b := s.extent(vec.Vec2{X: bbox.URx - tol, Y: bbox.URy - tol})
	if ext.Max.X <= gridLine(b.URx-tol) || ext.Max.Y <= gridLine(b.URy-tol) {
		t.Errorf("%v: pixels %v stop short of the upper edges of %v", s, ext, b)
	}
	ext, b = s.extent(vec.Vec2{X: bbox.LLx + tol, Y: bbox.LLy + tol})
	if ext.Min.X >= gridLine(b.LLx+tol) || ext.Min.Y >= gridLine(b.LLy+tol) {
		t.Errorf("%v: pixels %v stop short of the lower edges of %v", s, ext, b)
	}
}

// extent implements [strokeSubject], with the box of the shifted polylines
// computed by [path.PolylineStrokeBBox].
func (c *strokeBBoxCase) extent(target vec.Vec2) (image.Rectangle, rect.Rect) {
	var vertices rect.Rect
	for i, pts := range c.subpaths {
		for j, p := range pts {
			if i == 0 && j == 0 {
				vertices = rect.Rect{LLx: p.X, LLy: p.Y, URx: p.X, URy: p.Y}
			} else {
				vertices.Add(p.X, p.Y)
			}
		}
	}
	return strokeShifted(vertices, c.opt, c.dash, c.phase, target,
		func(shift vec.Vec2) (path.Path, rect.Rect) {
			shifted := make([][]vec.Vec2, len(c.subpaths))
			p := &path.Data{}
			for i, pts := range c.subpaths {
				shifted[i] = make([]vec.Vec2, len(pts))
				for j, q := range pts {
					shifted[i][j] = q.Add(shift)
				}
				p.MoveTo(shifted[i][0])
				for _, q := range shifted[i][1:] {
					p.LineTo(q)
				}
				if c.closed {
					p.Close()
				}
			}
			bbox, _ := path.PolylineStrokeBBox(shifted, c.closed, c.opt)
			return p.Iter(), bbox
		})
}

// strokeShifted strokes the path returned by build, which is shifted so
// that the point target lands on a pixel corner, and returns the smallest
// rectangle of pixels holding all covered pixels, together with the stroke
// box which build returns.  The rectangle hull must contain all points of
// the unshifted path, counting the control points of curves.  The dash
// pattern and phase are used where opt.Dashed is set.
func strokeShifted(hull rect.Rect, opt path.StrokeOptions, dash []float64, phase float64,
	target vec.Vec2, build func(shift vec.Vec2) (path.Path, rect.Rect)) (image.Rectangle, rect.Rect) {
	// A bound on the stroke which does not rely on the box under test: the
	// path lies within the hull of its points, and no part of the stroke
	// lies further from these than a miter tip or the corner of a square
	// cap.
	reach := opt.Width/2*max(opt.MiterLimit, math.Sqrt2) + 1
	const margin = 4
	base := vec.Vec2{X: margin - hull.LLx + reach, Y: margin - hull.LLy + reach}
	shift := vec.Vec2{
		X: math.Ceil(target.X+base.X) - target.X,
		Y: math.Ceil(target.Y+base.Y) - target.Y,
	}
	clip := image.Rect(0, 0,
		int(math.Ceil(hull.Dx()+2*reach))+2*margin+1,
		int(math.Ceil(hull.Dy()+2*reach))+2*margin+1)

	p, bbox := build(shift)

	r := NewRasterizer(clip)
	r.Flatness = bboxFlatness
	r.Width = opt.Width
	r.Cap = opt.Cap
	r.Join = opt.Join
	r.MiterLimit = opt.MiterLimit
	if opt.Dashed {
		r.Dash = dash
		r.DashPhase = phase
	}

	var ext image.Rectangle
	r.Stroke(p, func(y, xMin int, coverage []float32) {
		for k, cov := range coverage {
			if cov > bboxNoise {
				ext = ext.Union(image.Rect(xMin+k, y, xMin+k+1, y+1))
			}
		}
	})
	return ext, bbox
}

// gridLine returns the pixel boundary x, which has been placed within
// rounding error of one.
func gridLine(x float64) int {
	return int(math.Round(x))
}

// TestPathStrokeBBox checks the boxes computed by [path.Path.StrokeBBox] for
// paths with curves against the pixels the rasterizer covers: the stroke
// stays inside the box, and with round caps and joins it reaches every side.
func TestPathStrokeBBox(t *testing.T) {
	const trials = 100
	for _, closed := range []bool{false, true} {
		for _, join := range []path.JoinStyle{path.JoinMiter, path.JoinRound, path.JoinBevel} {
			for _, lineCap := range []path.CapStyle{path.CapButt, path.CapRound, path.CapSquare} {
				name := fmt.Sprintf("closed=%v/%v/%v", closed, join, lineCap)
				t.Run(name, func(t *testing.T) {
					rng := rand.New(rand.NewSource(1))
					for range trials {
						c := randomPathStrokeCase(rng, closed, join, lineCap)
						checkPathStrokeBBox(t, c)
						if t.Failed() {
							return
						}
					}
				})
			}
		}
	}
}

// pathStrokeCase is a path together with the stroke parameters it is drawn
// with.
type pathStrokeCase struct {
	p   *path.Data
	opt path.StrokeOptions
}

func (c *pathStrokeCase) String() string {
	return fmt.Sprintf("path=%v width=%g cap=%v join=%v miterLimit=%g",
		*c.p, c.opt.Width, c.opt.Cap, c.opt.Join, c.opt.MiterLimit)
}

// randomPathStrokeCase returns one or two random sub-paths of lines and
// cubic curves, with the given stroke style.
func randomPathStrokeCase(rng *rand.Rand, closed bool, join path.JoinStyle, lineCap path.CapStyle) *pathStrokeCase {
	limits := []float64{1, 1.5, 2, 4, bboxMaxMiterLimit}
	c := &pathStrokeCase{
		p: &path.Data{},
		opt: path.StrokeOptions{
			Width:      4 + 26*rng.Float64(),
			Cap:        lineCap,
			Join:       join,
			MiterLimit: limits[rng.Intn(len(limits))],
		},
	}
	pt := func() vec.Vec2 { return vec.Vec2{X: 100 * rng.Float64(), Y: 100 * rng.Float64()} }
	for range 1 + rng.Intn(2) {
		c.p.MoveTo(pt())
		for range 1 + rng.Intn(3) {
			if rng.Float64() < 0.3 {
				c.p.LineTo(pt())
			} else {
				c.p.CubeTo(pt(), pt(), pt())
			}
		}
		if closed {
			c.p.Close()
		}
	}
	return c
}

// checkPathStrokeBBox checks the box for c on all four sides.  The stroke
// must reach the box only with round caps and joins, where the box is the
// smallest one containing it.
func checkPathStrokeBBox(t *testing.T, c *pathStrokeCase) {
	t.Helper()

	bbox, ok := c.p.Iter().StrokeBBox(c.opt)
	if !ok {
		t.Fatalf("%v: no bounding box", c)
	}
	if !checkBBoxContains(t, c, bbox) {
		t.Errorf("%v: bounding box %v, but no pixels are covered", c, bbox)
		return
	}
	if c.opt.Cap == path.CapRound && c.opt.Join == path.JoinRound {
		checkBBoxReaches(t, c, bbox)
	}
}

// extent implements [strokeSubject], with the box of the shifted path
// computed by [path.Path.StrokeBBox].
func (c *pathStrokeCase) extent(target vec.Vec2) (image.Rectangle, rect.Rect) {
	hull, _ := c.p.Iter().BBox()
	return strokeShifted(hull, c.opt, nil, 0, target,
		func(shift vec.Vec2) (path.Path, rect.Rect) {
			shifted := c.p.Iter().Transform(matrix.Translate(shift.X, shift.Y))
			bbox, _ := shifted.StrokeBBox(c.opt)
			return shifted, bbox
		})
}
