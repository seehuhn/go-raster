// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package raster

import (
	"math"

	"seehuhn.de/go/geom/vec"
)

// HalfPlane is the closed half-plane of the device-space points p with
// N·p ≤ C.  N must be non-zero.
type HalfPlane struct {
	N vec.Vec2
	C float64
}

// ConvexClip returns the half-planes whose intersection is the convex
// polygon with the given device-space vertices.  The vertices are listed in
// order around the polygon, in either direction, and there must be at least
// one.  For a polygon which collapses to a line segment or a point, the
// intersection is a line, which covers no area.
func ConvexClip(vertices ...vec.Vec2) []HalfPlane {
	n := len(vertices)

	// The cross products are taken relative to the first vertex, so that a
	// polygon far from the origin does not lose its orientation to
	// cancellation.
	v0 := vertices[0]
	var area float64
	for i := 1; i < n-1; i++ {
		area += vertices[i].Sub(v0).Cross(vertices[i+1].Sub(v0))
	}

	planes := make([]HalfPlane, 0, n)
	for i, a := range vertices {
		d := vertices[(i+1)%n].Sub(a)
		if d == (vec.Vec2{}) {
			continue
		}
		// the interior lies left of a counter-clockwise edge
		normal := vec.Vec2{X: d.Y, Y: -d.X}
		if area < 0 {
			normal = normal.Neg()
		}
		planes = append(planes, HalfPlane{N: normal, C: normal.Dot(a)})
	}
	if len(planes) == 0 {
		// all vertices coincide: the vertical line through them
		planes = append(planes,
			HalfPlane{N: vec.Vec2{X: 1}, C: v0.X},
			HalfPlane{N: vec.Vec2{X: -1}, C: -v0.X},
		)
	}
	return planes
}

// planeKind distinguishes general clip planes from axis-aligned ones.
type planeKind uint8

const (
	planeGeneral planeKind = iota
	planeX                 // boundary x = at
	planeY                 // boundary y = at
)

// clipPlane is a half-plane prepared for clipping edges, see
// [Rasterizer.addPlaneClippedEdge].
//
// A general plane is the half-plane n·p ≤ c, with n a unit vector.  An
// axis-aligned plane is the half-plane sign·(p.X − at) ≤ 0, or the same
// with p.Y, where sign is ±1.  It is handled in a form exact for any finite
// coordinates.
type clipPlane struct {
	kind planeKind
	n    vec.Vec2
	c    float64
	sign float64
	at   float64
}

// dist returns the signed distance of (x, y) from the boundary line,
// positive outside the half-plane.
func (pl *clipPlane) dist(x, y float64) float64 {
	switch pl.kind {
	case planeX:
		return pl.sign * (x - pl.at)
	case planeY:
		return pl.sign * (y - pl.at)
	}
	return pl.n.X*x + pl.n.Y*y - pl.c
}

// project returns the orthogonal projection of (x, y), at signed distance s,
// onto the boundary line.
func (pl *clipPlane) project(x, y, s float64) (float64, float64) {
	switch pl.kind {
	case planeX:
		return pl.at, y
	case planeY:
		return x, pl.at
	}
	return x - s*pl.n.X, y - s*pl.n.Y
}

// crossing returns the point where the edge from (x0, y0) to (x1, y1), at
// signed distances s0 and s1 of opposite signs, meets the boundary line.
func (pl *clipPlane) crossing(x0, y0, x1, y1, s0, s1 float64) (float64, float64) {
	switch pl.kind {
	case planeX:
		return pl.at, lineAt(x0, y0, x1, y1, pl.at)
	case planeY:
		return lineAt(y0, x0, y1, x1, pl.at), pl.at
	}
	// evaluated from the closer endpoint, to keep the step short
	if math.Abs(s0) > math.Abs(s1) {
		x0, y0, x1, y1, s0, s1 = x1, y1, x0, y0, s1, s0
	}
	t := s0 / (s0 - s1)
	return x0 + t*(x1-x0), y0 + t*(y1-y0)
}

// preparePlanes sets up r.planes for the edges of one drawing operation.
// It reports false if the clip region misses the clip rectangle, grown by a
// pixel, so that nothing is to be drawn.
//
// Ahead of ClipPlanes come the four sides of the grown clip rectangle.  This
// keeps the coordinates the general planes see within a small multiple of
// the clip size, so that these planes can use plain float64 arithmetic; see
// "Clip Half-Planes" in §2.6 of the specification.
func (r *Rasterizer) preparePlanes() bool {
	r.planes = r.planes[:0]
	if len(r.ClipPlanes) == 0 {
		return true
	}

	xLo, xHi := float64(r.Clip.Min.X)-1, float64(r.Clip.Max.X)+1
	yLo, yHi := float64(r.Clip.Min.Y)-1, float64(r.Clip.Max.Y)+1
	r.planes = append(r.planes,
		clipPlane{kind: planeX, sign: -1, at: xLo},
		clipPlane{kind: planeX, sign: 1, at: xHi},
		clipPlane{kind: planeY, sign: -1, at: yLo},
		clipPlane{kind: planeY, sign: 1, at: yHi},
	)
	for _, h := range r.ClipPlanes {
		l := h.N.Length()
		pl := clipPlane{n: vec.Vec2{X: h.N.X / l, Y: h.N.Y / l}, c: h.C / l}
		if pl.dist(xLo, yLo) > 0 && pl.dist(xHi, yLo) > 0 &&
			pl.dist(xLo, yHi) > 0 && pl.dist(xHi, yHi) > 0 {
			return false
		}
		r.planes = append(r.planes, pl)
	}
	return true
}

// addPlaneClippedEdge clips the device-space edge from (x0, y0) to
// (x1, y1) against r.planes[k:] in turn and passes the result to
// [Rasterizer.addDeviceEdge].
//
// The part of the edge outside a half-plane is not dropped but replaced by
// its orthogonal projection onto the boundary line.  This keeps the winding
// number about every point inside the half-plane and leaves none outside;
// see "Clip Half-Planes" in §2.6 of the specification.
func (r *Rasterizer) addPlaneClippedEdge(x0, y0, x1, y1 float64, k int) {
	for ; k < len(r.planes); k++ {
		pl := &r.planes[k]
		s0, s1 := pl.dist(x0, y0), pl.dist(x1, y1)
		switch {
		case s0 <= 0 && s1 <= 0:
			// inside
		case s0 >= 0 && s1 >= 0:
			x0, y0 = pl.project(x0, y0, s0)
			x1, y1 = pl.project(x1, y1, s1)
		default:
			xm, ym := pl.crossing(x0, y0, x1, y1, s0, s1)
			if s0 > 0 {
				px, py := pl.project(x0, y0, s0)
				r.addPlaneClippedEdge(px, py, xm, ym, k+1)
				x0, y0 = xm, ym
			} else {
				px, py := pl.project(x1, y1, s1)
				r.addPlaneClippedEdge(xm, ym, px, py, k+1)
				x1, y1 = xm, ym
			}
		}
	}
	r.addDeviceEdge(x0, y0, x1, y1)
}
