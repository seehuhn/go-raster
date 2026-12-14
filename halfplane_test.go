// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package raster

import (
	"image"
	"math"
	"testing"

	"seehuhn.de/go/geom/path"
	"seehuhn.de/go/geom/vec"
)

// clipPolygon returns the part of the convex polygon poly inside h.
func clipPolygon(poly []vec.Vec2, h HalfPlane) []vec.Vec2 {
	var out []vec.Vec2
	for i, a := range poly {
		b := poly[(i+1)%len(poly)]
		sa, sb := h.N.Dot(a)-h.C, h.N.Dot(b)-h.C
		if sa <= 0 {
			out = append(out, a)
		}
		if (sa < 0 && sb > 0) || (sa > 0 && sb < 0) {
			out = append(out, a.Add(b.Sub(a).Mul(sa/(sa-sb))))
		}
	}
	return out
}

// polygonArea returns the unsigned area of poly.
func polygonArea(poly []vec.Vec2) float64 {
	var a float64
	for i, p := range poly {
		a += p.Cross(poly[(i+1)%len(poly)])
	}
	return math.Abs(a) / 2
}

// pixelArea returns the area of the part of pixel (x, y) inside every
// half-plane of each list.
func pixelArea(x, y int, lists ...[]HalfPlane) float64 {
	fx, fy := float64(x), float64(y)
	poly := []vec.Vec2{{X: fx, Y: fy}, {X: fx + 1, Y: fy}, {X: fx + 1, Y: fy + 1}, {X: fx, Y: fy + 1}}
	for _, planes := range lists {
		for _, h := range planes {
			poly = clipPolygon(poly, h)
		}
	}
	if len(poly) < 3 {
		return 0
	}
	return polygonArea(poly)
}

func polygonPath(vertices ...vec.Vec2) *path.Data {
	p := (&path.Data{}).MoveTo(vertices[0])
	for _, v := range vertices[1:] {
		p.LineTo(v)
	}
	return p.Close()
}

// complement returns the closed half-plane opposite to h.
func complement(h HalfPlane) HalfPlane {
	return HalfPlane{N: h.N.Neg(), C: -h.C}
}

// TestClipPlanesConvexShapes checks the coverage of convex shapes, fills and
// strokes, against the exact area of their intersection with each pixel and
// the clip region.
func TestClipPlanesConvexShapes(t *testing.T) {
	diag := HalfPlane{N: vec.Vec2{X: 1, Y: 1}, C: 6}
	tilted := HalfPlane{N: vec.Vec2{X: 1, Y: 0.4}, C: 5.3}

	type shape struct {
		name   string
		draw   func(r *Rasterizer, emit func(y, xMin int, cov []float32))
		region []vec.Vec2 // the shape, as a convex polygon
	}
	fill := func(vertices ...vec.Vec2) func(r *Rasterizer, emit func(y, xMin int, cov []float32)) {
		return func(r *Rasterizer, emit func(y, xMin int, cov []float32)) {
			r.FillNonZero(polygonPath(vertices...).Iter(), emit)
		}
	}
	lower := []vec.Vec2{{X: 0, Y: 0}, {X: 6, Y: 0}, {X: 0, Y: 6}}
	upper := []vec.Vec2{{X: 6, Y: 0}, {X: 6, Y: 6}, {X: 0, Y: 6}}
	bar := []vec.Vec2{{X: 0, Y: 2}, {X: 9, Y: 2}, {X: 9, Y: 2.3}, {X: 0, Y: 2.3}}
	shapes := []shape{
		// edges on the boundary of diag
		{"lower triangle", fill(lower...), lower},
		{"upper triangle", fill(upper...), upper},
		{"thin bar", fill(bar...), bar},
		{"stroke", func(r *Rasterizer, emit func(y, xMin int, cov []float32)) {
			r.Width = 0.5
			r.Cap = path.CapButt
			p := (&path.Data{}).MoveTo(vec.Vec2{X: 0.5, Y: 4}).LineTo(vec.Vec2{X: 9.5, Y: 7})
			r.Stroke(p.Iter(), emit)
		}, strokeRect(vec.Vec2{X: 0.5, Y: 4}, vec.Vec2{X: 9.5, Y: 7}, 0.25)},
	}

	for name, threshold := range thresholds {
		for _, s := range shapes {
			for _, h := range []HalfPlane{diag, complement(diag), tilted, complement(tilted)} {
				r := NewRasterizer(image.Rect(0, 0, 10, 10))
				r.smallPathThreshold = threshold
				r.ClipPlanes = []HalfPlane{h}
				grid := renderGrid(t, r, func(emit func(y, xMin int, cov []float32)) {
					s.draw(r, emit)
				})
				for y := range 10 {
					for x := range 10 {
						want := pixelArea(x, y, ConvexClip(s.region...), r.ClipPlanes)
						if got := float64(grid[y][x]); math.Abs(got-want) > 1e-5 {
							t.Errorf("%s, %s, %v: pixel (%d, %d) = %g, want %g",
								name, s.name, h, x, y, got, want)
						}
					}
				}
			}
		}
	}
}

// strokeRect returns the outline of the butt-capped stroke of half width hw
// from a to b.
func strokeRect(a, b vec.Vec2, hw float64) []vec.Vec2 {
	n := b.Sub(a).Normalize().Rot90().Mul(hw)
	return []vec.Vec2{a.Add(n), b.Add(n), b.Sub(n), a.Sub(n)}
}

// TestClipPlanesFillRules checks both fill rules for a path whose two
// contours overlap, where the clip region has a diagonal boundary.  The
// contours follow pixel boundaries, so that each pixel has a single winding
// number w.  The clip leaves the signed area of the pixel inside the region
// at w times the area a of that part, which the fill rule then folds, as for
// any pixel: the coverage of a pixel with w = 2 is min(2a, 1) under the
// non-zero rule.
func TestClipPlanesFillRules(t *testing.T) {
	p := polygonPath(vec.Vec2{X: 1, Y: 1}, vec.Vec2{X: 6, Y: 1}, vec.Vec2{X: 6, Y: 6}, vec.Vec2{X: 1, Y: 6})
	p.MoveTo(vec.Vec2{X: 3, Y: 3}).LineTo(vec.Vec2{X: 9, Y: 3}).LineTo(vec.Vec2{X: 9, Y: 9}).LineTo(vec.Vec2{X: 3, Y: 9}).Close()
	winding := func(x, y int) int {
		w := 0
		if x >= 1 && x < 6 && y >= 1 && y < 6 {
			w++
		}
		if x >= 3 && x < 9 && y >= 3 && y < 9 {
			w++
		}
		return w
	}
	planes := []HalfPlane{{N: vec.Vec2{X: 1, Y: -0.7}, C: 2.2}}

	for name, threshold := range thresholds {
		for _, evenOdd := range []bool{false, true} {
			r := NewRasterizer(image.Rect(0, 0, 10, 10))
			r.smallPathThreshold = threshold
			r.ClipPlanes = planes
			grid := renderGrid(t, r, func(emit func(y, xMin int, cov []float32)) {
				if evenOdd {
					r.FillEvenOdd(p.Iter(), emit)
				} else {
					r.FillNonZero(p.Iter(), emit)
				}
			})
			for y := range 10 {
				for x := range 10 {
					raw := float32(float64(winding(x, y)) * pixelArea(x, y, planes))
					want := float64(nonZeroCoverage(raw))
					if evenOdd {
						want = float64(evenOddCoverage(raw))
					}
					if got := float64(grid[y][x]); math.Abs(got-want) > 1e-5 {
						t.Errorf("%s, even-odd %t: pixel (%d, %d) = %g, want %g",
							name, evenOdd, x, y, got, want)
					}
				}
			}
		}
	}
}

// TestClipPlanesParallelogram checks a shape far larger than the clip
// rectangle, clipped to a parallelogram which sticks out of the clip
// rectangle: the coverage is that of the parallelogram.
func TestClipPlanesParallelogram(t *testing.T) {
	huge := 1e30
	p := polygonPath(vec.Vec2{X: -huge, Y: -huge}, vec.Vec2{X: huge, Y: -huge}, vec.Vec2{X: 0, Y: huge})
	// clockwise, to check that the orientation does not matter
	region := []vec.Vec2{{X: 2.3, Y: -3}, {X: -1, Y: 6.5}, {X: 7.1, Y: 12}, {X: 10.4, Y: 2.5}}
	planes := ConvexClip(region...)
	if len(planes) != 4 {
		t.Fatalf("got %d half-planes, want 4", len(planes))
	}

	for name, threshold := range thresholds {
		r := NewRasterizer(image.Rect(0, 0, 10, 10))
		r.smallPathThreshold = threshold
		r.ClipPlanes = planes
		grid := renderGrid(t, r, func(emit func(y, xMin int, cov []float32)) {
			r.FillNonZero(p.Iter(), emit)
		})
		for y := range 10 {
			for x := range 10 {
				want := pixelArea(x, y, planes)
				if got := float64(grid[y][x]); math.Abs(got-want) > 1e-5 {
					t.Errorf("%s: pixel (%d, %d) = %g, want %g", name, x, y, got, want)
				}
			}
		}
	}
}

// TestClipPlanesMissClip checks that a clip region which misses the clip
// rectangle leaves every pixel uncovered, for fills and strokes.  The first
// half-plane misses the clip rectangle by a long way, and the second,
// opposite to it, crosses the clip rectangle.  Every case thus takes the
// early exit for a half-plane missing the clip; without it, edges projected
// onto the distant boundary of the first would come back as coverage.
func TestClipPlanesMissClip(t *testing.T) {
	tri := polygonPath(vec.Vec2{X: 0, Y: 0}, vec.Vec2{X: 10, Y: 1}, vec.Vec2{X: 3, Y: 10})
	n := vec.Vec2{X: 1, Y: 0.37}

	for name, threshold := range thresholds {
		for _, far := range []float64{1e8, 1e12, 1e16, 1e17} {
			for _, stroke := range []bool{false, true} {
				r := NewRasterizer(image.Rect(0, 0, 10, 10))
				r.smallPathThreshold = threshold
				r.ClipPlanes = []HalfPlane{
					{N: n, C: -far},
					{N: n.Neg(), C: -5.3},
				}
				grid := renderGrid(t, r, func(emit func(y, xMin int, cov []float32)) {
					if stroke {
						r.Width = 2
						r.Stroke(tri.Iter(), emit)
					} else {
						r.FillNonZero(tri.Iter(), emit)
					}
				})
				for y := range 10 {
					for x := range 10 {
						if got := grid[y][x]; got != 0 {
							t.Errorf("%s, far=%g, stroke %t: pixel (%d, %d) = %g, want 0",
								name, far, stroke, x, y, got)
						}
					}
				}
			}
		}
	}
}

// TestConvexClipDegenerate checks that a polygon collapsed to a point or a
// line segment gives a clip region of zero area.
func TestConvexClipDegenerate(t *testing.T) {
	p := vec.Vec2{X: 4.5, Y: 4.5}
	cases := map[string][]vec.Vec2{
		"point":           {p},
		"repeated point":  {p, p, p},
		"segment":         {{X: 2, Y: 3}, {X: 8, Y: 6}},
		"collinear":       {{X: 2, Y: 3}, {X: 5, Y: 4.5}, {X: 8, Y: 6}},
		"collinear, back": {{X: 8, Y: 6}, {X: 5, Y: 4.5}, {X: 2, Y: 3}},
	}
	sq := polygonPath(vec.Vec2{X: 0, Y: 0}, vec.Vec2{X: 10, Y: 0}, vec.Vec2{X: 10, Y: 10}, vec.Vec2{X: 0, Y: 10})

	for name, vertices := range cases {
		r := NewRasterizer(image.Rect(0, 0, 10, 10))
		r.ClipPlanes = ConvexClip(vertices...)
		grid := renderGrid(t, r, func(emit func(y, xMin int, cov []float32)) {
			r.FillNonZero(sq.Iter(), emit)
		})
		for y := range 10 {
			for x := range 10 {
				if got := grid[y][x]; math.Abs(float64(got)) > 1e-5 {
					t.Errorf("%s: pixel (%d, %d) = %g, want 0", name, x, y, got)
				}
			}
		}
	}
}

// TestConvexClipFarFromOrigin checks the orientation of the half-planes
// for a thin triangle far from the origin, whose orientation is lost when
// summing cross products of the absolute coordinates.  For each edge, the
// opposite vertex must lie strictly inside the half-plane bounded by the
// edge's line.  The test works in coordinates relative to the edge, since
// C has a rounding error comparable to the height of the triangle.
func TestConvexClipFarFromOrigin(t *testing.T) {
	u := math.Ldexp(1, -23) // spacing of float64 values near 1e9
	a := vec.Vec2{X: 1000000333, Y: 1000000706}
	tri := []vec.Vec2{a, a.Add(vec.Vec2{X: 4, Y: 2 * u}), a.Add(vec.Vec2{X: 1, Y: u})}

	for _, vertices := range [][]vec.Vec2{tri, {tri[2], tri[1], tri[0]}} {
		planes := ConvexClip(vertices...)
		for i, p := range vertices {
			q, opp := vertices[(i+1)%3], vertices[(i+2)%3]
			found := false
			for _, h := range planes {
				if h.N.Dot(q.Sub(p)) != 0 {
					continue
				}
				found = true
				if h.N.Dot(opp.Sub(p)) >= 0 {
					t.Errorf("%v: vertex %v not inside %v", vertices, opp, h)
				}
			}
			if !found {
				t.Errorf("%v: no half-plane for edge %v-%v", vertices, p, q)
			}
		}
	}
}
