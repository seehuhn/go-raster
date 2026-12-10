// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package raster

import (
	"math"

	"seehuhn.de/go/geom/path"
	"seehuhn.de/go/geom/vec"
)

// quadToCubic returns the cubic Bézier curve which traces the same points as
// the quadratic Bézier curve with start point p0, control point p1 and end
// point p2.
func quadToCubic(p0, p1, p2 vec.Vec2) path.Cubic {
	return path.Cubic{
		p0,
		{X: p0.X/3 + p1.X*2/3, Y: p0.Y/3 + p1.Y*2/3},
		{X: p1.X*2/3 + p2.X/3, Y: p1.Y*2/3 + p2.Y/3},
		p2,
	}
}

// flattenCurve flattens the cubic Bézier curve c, given in user space, and
// calls emit for each line segment.
//
// A curve which needs at most directFlattenSegments segments is cut at equal
// steps of its parameter.  A larger curve is halved repeatedly.  A piece
// which lies more than reach + cullMargin device pixels outside the clip
// rectangle is passed to cull, which puts its control polygon in its place;
// reach is how far the marks of a segment can extend beyond the segment
// itself.  The other pieces are cut at equal steps once they need at most
// leafFlattenSegments segments.  The work for a curve thus follows the part
// of it near the clip rectangle, however large the CTM makes the curve, and
// it is at most about maxFlattenSegments segments in all cases.
func (r *Rasterizer) flattenCurve(c path.Cubic, reach float64, emit func(from, to vec.Vec2), cull func(path.Cubic)) {
	n := r.flattenSteps(c)
	if n <= directFlattenSegments {
		emitSteps(c, n, emit)
		return
	}
	r.arcBudget = maxArcLengthNodes
	budget := maxFlattenSegments
	r.subdivide(c, n, reach, 0, &budget, emit, cull)
}

// subdivide flattens the piece c of a curve, which needs n segments, as
// described for flattenCurve.  depth is the number of halvings which
// produced the piece, and budget is the number of segments still allowed
// for the curve.
func (r *Rasterizer) subdivide(c path.Cubic, n int, reach float64, depth int, budget *int, emit func(from, to vec.Vec2), cull func(path.Cubic)) {
	switch {
	case r.outsideClip(c, reach):
		cull(c)
		*budget -= 3
	case n <= leafFlattenSegments || depth == maxSubdivisionDepth || *budget <= 0:
		n = max(min(n, *budget), 1)
		emitSteps(c, n, emit)
		*budget -= n
	default:
		head, tail := c.Split(0.5)
		r.subdivide(head, r.flattenSteps(head), reach, depth+1, budget, emit, cull)
		r.subdivide(tail, r.flattenSteps(tail), reach, depth+1, budget, emit, cull)
	}
}

// flattenSteps returns the number of equal parameter steps which keep the
// curve c, given in user space, within the flatness tolerance of its chords
// in device space.  The result is at most maxFlattenSegments.
func (r *Rasterizer) flattenSteps(c path.Cubic) int {
	// Wang's bound: cut into n equal steps, the curve stays within
	// 3/(4n²) times the larger second difference of the control points of
	// its chords.  Only the linear part of the CTM acts on differences.
	d1 := r.transformLinear(c[0].Sub(c[1].Mul(2)).Add(c[2]))
	d2 := r.transformLinear(c[1].Sub(c[2].Mul(2)).Add(c[3]))
	x := 0.75 * max(d1.Length(), d2.Length()) / r.Flatness
	switch {
	case x > maxFlattenSegments*maxFlattenSegments:
		return maxFlattenSegments
	case !(x > 1):
		// also for NaN from a non-finite CTM or coordinate, whose edges
		// addEdge drops
		return 1
	}
	return int(math.Ceil(math.Sqrt(x)))
}

// emitSteps cuts the curve c into n segments at equal steps of its parameter
// and calls emit for each of them.
func emitSteps(c path.Cubic, n int, emit func(from, to vec.Vec2)) {
	prev := c[0]
	for i := 1; i < n; i++ {
		// the Bernstein form, which costs fewer operations than de Casteljau
		t := float64(i) / float64(n)
		s := 1 - t
		p := c[0].Mul(s * s * s).Add(c[1].Mul(3 * s * s * t)).Add(c[2].Mul(3 * s * t * t)).Add(c[3].Mul(t * t * t))
		emit(prev, p)
		prev = p
	}
	emit(prev, c[3])
}

// outsideClip reports whether every point within reach device pixels of the
// curve c, given in user space, lies outside the clip rectangle.  The test
// uses the bounding box of the control points, which contains the curve, and
// keeps a further margin of cullMargin pixels for rounding.
func (r *Rasterizer) outsideClip(c path.Cubic, reach float64) bool {
	p := r.CTM.Apply(c[0])
	xMin, xMax, yMin, yMax := p.X, p.X, p.Y, p.Y
	for _, q := range c[1:] {
		p = r.CTM.Apply(q)
		xMin, xMax = min(xMin, p.X), max(xMax, p.X)
		yMin, yMax = min(yMin, p.Y), max(yMax, p.Y)
	}

	// The comparisons are false for NaN, which keeps such a curve.
	m := reach + cullMargin
	return xMax < float64(r.Clip.Min.X)-m || xMin > float64(r.Clip.Max.X)+m ||
		yMax < float64(r.Clip.Min.Y)-m || yMin > float64(r.Clip.Max.Y)+m
}

// addControlPolygonEdges adds the edges of the control polygon of c in place
// of the curve.  For a piece of a curve which lies outside the clip
// rectangle, this leaves the winding number inside the clip rectangle
// unchanged: the curve and its control polygon together form closed loops
// within the convex hull of the control points.
func (r *Rasterizer) addControlPolygonEdges(c path.Cubic) {
	r.addEdge(c[0], c[1])
	r.addEdge(c[1], c[2])
	r.addEdge(c[2], c[3])
}

// addCulledStrokeSegments adds the control polygon of c in place of the
// curve, as segments of the subpath to stroke.  The stroke of a piece of a
// curve whose marks cannot reach the clip rectangle changes nothing inside
// the clip rectangle when its control polygon replaces it: every piece of
// the stroke outline lies within reach of the vertices it is built from.
//
// The dash pattern continues beyond the piece, though, so for a dashed
// stroke the segments share the arc length of the curve between them.
func (r *Rasterizer) addCulledStrokeSegments(c path.Cubic) {
	start := len(r.segs)
	r.addStrokeSegment(c[0], c[1])
	r.addStrokeSegment(c[1], c[2])
	r.addStrokeSegment(c[2], c[3])
	if len(r.Dash) == 0 {
		return
	}

	added := r.segs[start:]
	total := 0.0
	for _, s := range added {
		total += s.Len
	}
	if total == 0 {
		return
	}
	// The arc length of a Bézier curve is at most the length of its control
	// polygon, which the quadrature estimate can exceed.
	scale := min(r.arcLength(c)/total, 1)
	for i := range added {
		added[i].Len *= scale
	}
}

// strokeReach returns how far, in device pixels, the stroke outline can
// extend beyond the segments it is built from: half the line width, enlarged
// for miter joins and square caps.
func (r *Rasterizer) strokeReach() float64 {
	k := 1.0
	if r.Join == path.JoinMiter {
		k = max(k, r.MiterLimit)
	}
	if r.Cap == path.CapSquare {
		k = max(k, math.Sqrt2)
	}
	return k * r.Width / 2 * r.ctmSigmaMax
}

// arcLength returns the length of the curve c, given in user space.  It
// uses Gauss-Legendre quadrature, halving the curve where the result is not
// yet accurate to the flatness tolerance in device space.  The halvings
// draw on r.arcBudget, shared by all pieces of a curve.
func (r *Rasterizer) arcLength(c path.Cubic) float64 {
	tol := r.Flatness / r.ctmSigmaMax
	return r.arcLengthRec(c, gaussLength(c), tol, 0)
}

// arcLengthRec refines the estimate whole of the length of c, which is to
// be accurate to tol.
func (r *Rasterizer) arcLengthRec(c path.Cubic, whole, tol float64, depth int) float64 {
	head, tail := c.Split(0.5)
	h, t := gaussLength(head), gaussLength(tail)
	r.arcBudget--
	if math.Abs(h+t-whole) <= tol || depth == maxArcLengthDepth || r.arcBudget <= 0 {
		return h + t
	}
	return r.arcLengthRec(head, h, tol/2, depth+1) + r.arcLengthRec(tail, t, tol/2, depth+1)
}

// gaussLength estimates the length of the curve c by five-point
// Gauss-Legendre quadrature of its speed.
func gaussLength(c path.Cubic) float64 {
	sum := 0.0
	for i, x := range gaussNodes {
		sum += gaussWeights[i] * c.Deriv(x).Length()
	}
	return sum
}

// gaussNodes and gaussWeights give five-point Gauss-Legendre quadrature on
// the interval [0, 1].
var (
	gaussNodes = [5]float64{
		0.5 - 0.453089922969332,
		0.5 - 0.2692346550528415,
		0.5,
		0.5 + 0.2692346550528415,
		0.5 + 0.453089922969332,
	}
	gaussWeights = [5]float64{
		0.11846344252809454,
		0.23931433524968324,
		0.28444444444444444,
		0.23931433524968324,
		0.11846344252809454,
	}
)
