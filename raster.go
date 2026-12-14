// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package raster

import (
	"image"
	"math"
	"slices"

	"seehuhn.de/go/geom/matrix"
	"seehuhn.de/go/geom/path"
	"seehuhn.de/go/geom/vec"
)

// Rasterizer converts vector paths to pixel coverage fractions. Coverage
// fractions are represented by float32 values in the range from 0 (outside) to
// 1 (inside).
//
// All exported fields are user-settable graphics parameters. Drawing
// operations are adjusted by setting these fields before calling one of the
// drawing methods.
//
// A Rasterizer is not safe for concurrent use.
type Rasterizer struct {
	// CTM transforms from user space to device space. Must be non-singular.
	CTM matrix.Matrix

	// Clip bounds output to this half-open rectangle of device pixels.
	// If the rectangle is empty it produces no output.
	Clip image.Rectangle

	// ClipPlanes, if not empty, restricts the output further, to the
	// intersection of these half-planes, which is convex.  Only the part of
	// each pixel inside this region counts towards its coverage, for fills
	// and strokes alike.  Where the shape does not overlap itself, the
	// coverage of a pixel is the area of its part inside both the shape and
	// the region, so shapes drawn into regions which do not overlap add up
	// exactly where a pixel is split between two regions.  See [ConvexClip]
	// for a convex polygon.
	ClipPlanes []HalfPlane

	// Flatness controls curve approximation accuracy in device pixels.
	// Typical values: 0.25–1.0. Must be positive.
	Flatness float64

	// Width sets stroke thickness in user-space units.
	// Must be positive for stroke operations.
	Width float64

	// Cap sets the style for stroke endpoints (butt, round, or square).
	Cap path.CapStyle

	// Join sets the style for stroke corners (miter, round, or bevel).
	Join path.JoinStyle

	// MiterLimit caps miter join length. Must be at least 1.0.
	MiterLimit float64

	// Dash specifies alternating on/off lengths in user-space units.
	// All elements must be finite and non-negative, at least one must be
	// positive, and their sum must be finite.
	// Nil means solid (no dashing).
	Dash []float64

	// DashPhase offsets into the dash pattern in user-space units.
	// Can be any finite value (positive, negative, or zero).
	DashPhase float64

	// smallPathThreshold is the maximum bounding box area (in pixels) for
	// using 2D buffers (Approach A). Paths with larger bounding boxes use
	// the active edge list (Approach B).
	smallPathThreshold int

	// Internal buffers (reused across calls)
	cover         []float32  // coverage accumulation: cover change per pixel; reused as output
	area          []float32  // coverage accumulation: area within pixel
	edges         []edge     // edge list for current path (device coordinates)
	activeIdx     []int      // indices of active edges
	bucketHead    []int32    // per-scanline chain heads (edge index or -1)
	bucketNext    []int32    // next edge in the same scanline bucket
	rowHasEdges   []bool     // per-scanline flag: true if any edge contributes
	stroke        []vec.Vec2 // stroke outline vertices (all subpaths contiguous)
	strokeOffsets []int      // start index of each stroke polygon in stroke[]

	// Flattening buffers (for stroke path processing)
	segs             []strokeSegment // all segments from all subpaths, contiguous
	segsOffsets      []int           // start index of each subpath in segments
	subpathClosed    []bool          // whether each subpath is closed
	degeneratePoints []vec.Vec2      // degenerate subpaths (no orientation)

	// Edge collection state (used by collectPathEdges, collectStrokeEdges and addEdge)
	planes        []clipPlane // the clip half-planes, see preparePlanes
	edgeBBoxFirst bool        // true if no edges added yet
	edgeDevXMin   float64     // bounding box in device space
	edgeDevXMax   float64
	edgeDevYMin   float64
	edgeDevYMax   float64

	// Dash pattern output buffers
	dashedSegs        []strokeSegment // all dashed segments, contiguous
	dashedSegsOffsets []int           // start index of each dashed subpath
	dashedClosed      []bool          // whether each dashed subpath is closed
	dashCum           []float64       // arc length at each vertex of the subpath being dashed
	dashStarts        []float64       // start of each dash pattern element within a period
	dashRanges        []float64       // arc length intervals of the subpath near the clip, in pairs

	// arcBudget is the number of halvings still allowed for measuring the
	// culled pieces of the curve being flattened, see flattenCurve.
	arcBudget int

	// ctmSigmaMax is the largest singular value of CTM's linear part,
	// computed once per Stroke call and used to bound device-space scaling
	// for join folding and arc segment counts.
	ctmSigmaMax float64
}

// NewRasterizer returns a Rasterizer with the given clip rectangle and
// PDF default values for other parameters.
func NewRasterizer(clip image.Rectangle) *Rasterizer {
	return &Rasterizer{
		CTM:        matrix.Identity,
		Clip:       clip,
		Flatness:   DefaultFlatness,
		Width:      1.0,
		Cap:        path.CapButt,
		Join:       path.JoinMiter,
		MiterLimit: path.DefaultMiterLimit,

		smallPathThreshold: smallPathThreshold,
	}
}

// transformLinear applies only the 2×2 linear part of CTM to a vector.
// Used for CTM-aware tolerance checking where translation is irrelevant.
func (r *Rasterizer) transformLinear(v vec.Vec2) vec.Vec2 {
	return vec.Vec2{
		X: r.CTM[0]*v.X + r.CTM[2]*v.Y,
		Y: r.CTM[1]*v.X + r.CTM[3]*v.Y,
	}
}

// FillNonZero fills the path using the nonzero winding rule. The emit
// callback receives coverage row-by-row; its slice argument is valid only
// during the call.
func (r *Rasterizer) FillNonZero(p path.Path, emit func(y, xMin int, coverage []float32)) {
	r.fill(p, fillNonZero, emit)
}

// FillEvenOdd fills the path using the even-odd rule. The emit callback
// receives coverage row-by-row; its slice argument is valid only during
// the call.
func (r *Rasterizer) FillEvenOdd(p path.Path, emit func(y, xMin int, coverage []float32)) {
	r.fill(p, fillEvenOdd, emit)
}

// fillRule identifies which fill rule to apply.
type fillRule int

const (
	fillNonZero fillRule = iota
	fillEvenOdd
)

// fill is the internal implementation shared by FillNonZero and FillEvenOdd.
func (r *Rasterizer) fill(p path.Path, rule fillRule, emit func(y, xMin int, coverage []float32)) {
	if r.Clip.Empty() || !r.preparePlanes() {
		return // skip flattening and edge collection when nothing can be emitted
	}

	// Collect edges from path (returns bounding box clamped to clip)
	xMin, xMax, yMin, yMax, ok := r.collectPathEdges(p)
	if !ok {
		return // empty or degenerate path
	}

	r.rasterizeEdges(xMin, xMax, yMin, yMax, rule, emit)
}

// rasterizeEdges rasterises the edges collected in r.edges within the given
// bounding box, choosing the small-path (2D buffer) or large-path (active
// edge list) approach by its pixel area.
func (r *Rasterizer) rasterizeEdges(xMin, xMax, yMin, yMax int, rule fillRule, emit func(y, xMin int, coverage []float32)) {
	width := xMax - xMin
	height := yMax - yMin

	if width*height < r.smallPathThreshold {
		r.fillSmallPath(xMin, xMax, yMin, yMax, rule, emit)
	} else {
		r.fillLargePath(xMin, xMax, yMin, yMax, rule, emit)
	}
}

// collectPathEdges walks the path, transforms to device space, and builds the edge list.
// Returns the bounding box of all edges in device coordinates (clamped to clip).
func (r *Rasterizer) collectPathEdges(p path.Path) (xMin, xMax, yMin, yMax int, ok bool) {
	r.edges = r.edges[:0]
	r.edgeBBoxFirst = true

	// path state
	var current vec.Vec2 // current point (user space)
	var subpath vec.Vec2 // subpath start (user space)
	hasSubpath := false

	for cmd, pts := range p {
		switch cmd {
		case path.CmdMoveTo:
			// implicitly close previous subpath
			if hasSubpath && current != subpath {
				r.addEdge(current, subpath)
			}
			current = pts[0]
			subpath = current
			hasSubpath = true

		case path.CmdLineTo, path.CmdQuadTo, path.CmdCubeTo:
			// Without a preceding move, the sub-path starts at the current
			// point, which subpath already holds.
			hasSubpath = true
			switch cmd {
			case path.CmdLineTo:
				r.addEdge(current, pts[0])
			case path.CmdQuadTo:
				r.flattenCurve(quadToCubic(current, pts[0], pts[1]), 0, r.addEdge, r.addControlPolygonEdges)
			case path.CmdCubeTo:
				r.flattenCurve(path.Cubic{current, pts[0], pts[1], pts[2]}, 0, r.addEdge, r.addControlPolygonEdges)
			}
			current = pts[len(pts)-1]

		case path.CmdClose:
			if current != subpath {
				r.addEdge(current, subpath)
			}
			current = subpath
			hasSubpath = false
		}
	}

	// implicitly close final subpath
	if hasSubpath && current != subpath {
		r.addEdge(current, subpath)
	}

	if len(r.edges) == 0 {
		return 0, 0, 0, 0, false
	}

	return r.clippedEdgeBounds()
}

// clippedEdgeBounds converts the device-space bounding box accumulated by
// addEdge into a half-open pixel rectangle clamped to Clip.  ok is false if
// nothing is left to rasterise.
func (r *Rasterizer) clippedEdgeBounds() (xMin, xMax, yMin, yMax int, ok bool) {
	// An empty clip admits no pixels.  Returning early also keeps the Max-1
	// below from underflowing, since a non-empty rectangle has Max > Min.
	if r.Clip.Empty() {
		return 0, 0, 0, 0, false
	}

	// The +1 turns the inclusive max pixel into an exclusive upper bound.
	// Clamping to Max-1 first keeps that +1 within the int range even when
	// floorToInt saturates on an extreme CTM.
	xMin = max(floorToInt(r.edgeDevXMin), r.Clip.Min.X)
	xMax = min(floorToInt(r.edgeDevXMax), r.Clip.Max.X-1) + 1
	yMin = max(floorToInt(r.edgeDevYMin), r.Clip.Min.Y)
	yMax = min(floorToInt(r.edgeDevYMax), r.Clip.Max.Y-1) + 1

	if xMin >= xMax || yMin >= yMax {
		return 0, 0, 0, 0, false
	}

	return xMin, xMax, yMin, yMax, true
}

// nonZeroCoverage converts a raw winding value to coverage under the
// nonzero winding rule.
func nonZeroCoverage(raw float32) float32 {
	if raw < 0 {
		raw = -raw
	}
	return min(raw, 1)
}

// evenOddCoverage converts a raw winding value to coverage under the
// even-odd rule.
func evenOddCoverage(raw float32) float32 {
	// 1 - |1 - mod(|raw|, 2)|, which for |raw| ≤ 1 is just |raw|
	if raw < 0 {
		raw = -raw
	}
	if raw <= 1 {
		return raw
	}
	mod := raw - 2*float32(int(raw/2))
	return 1 - abs32(1-mod)
}

// integrateScanlineNonZero converts accumulated cover/area to final coverage
// values using the nonzero winding rule. The cover slice is modified in
// place.  The return value is the winding carried past the end of the slice.
func integrateScanlineNonZero(cover, area []float32) float32 {
	area = area[:len(cover)] // bounds check elimination hint
	var accum float32
	for i := range cover {
		raw := accum + area[i]
		accum += cover[i]
		cover[i] = nonZeroCoverage(raw)
	}
	return accum
}

// integrateScanlineEvenOdd converts accumulated cover/area to final coverage
// values using the even-odd fill rule. The cover slice is modified in place.
// The return value is the winding carried past the end of the slice.
func integrateScanlineEvenOdd(cover, area []float32) float32 {
	area = area[:len(cover)] // bounds check elimination hint
	var accum float32
	for i := range cover {
		raw := accum + area[i]
		accum += cover[i]
		cover[i] = evenOddCoverage(raw)
	}
	return accum
}

// floorToInt floors f and converts it to int, saturating values outside the
// int range to the int extremes and mapping NaN to zero.  Edges are clipped
// to the clip rectangle, so saturation only matters for clips near the int
// extremes.  NaN should not reach here, but Go leaves int(math.Floor(NaN))
// implementation-defined -- it is 0 on arm64 and MinInt on amd64 -- so the
// result is pinned to keep rendering architecture-independent.
func floorToInt(f float64) int {
	switch {
	case math.IsNaN(f):
		return 0
	case f <= float64(math.MinInt):
		return math.MinInt
	case f >= float64(math.MaxInt):
		return math.MaxInt
	default:
		return int(math.Floor(f))
	}
}

// abs32 returns the absolute value of a float32.
func abs32(x float32) float32 {
	if x < 0 {
		return -x
	}
	return x
}

// trimZeros returns the non-zero portion of coverage and its starting offset.
// Returns nil, 0 if coverage is entirely zero.
func trimZeros(coverage []float32) (trimmed []float32, offset int) {
	n := len(coverage)
	lo := 0
	for lo < n && coverage[lo] == 0 {
		lo++
	}
	if lo == n {
		return nil, 0
	}
	hi := n - 1
	for hi > lo && coverage[hi] == 0 {
		hi--
	}
	return coverage[lo : hi+1], lo
}

// fillSmallPath rasterises using 2D buffers (Approach A).
// Used for small paths where width*height < smallPathThreshold.
// xMin, xMax, yMin, yMax define the path's bounding box (already clamped to clip).
func (r *Rasterizer) fillSmallPath(xMin, xMax, yMin, yMax int, rule fillRule, emit func(y, xMin int, coverage []float32)) {
	width := xMax - xMin
	height := yMax - yMin

	// Ensure 2D buffers are large enough and zero them
	size := width * height
	r.cover = slices.Grow(r.cover[:0], size)[:size]
	r.area = slices.Grow(r.area[:0], size)[:size]
	clear(r.cover)
	clear(r.area)

	// Ensure row tracking buffer is large enough and clear it
	r.rowHasEdges = slices.Grow(r.rowHasEdges[:0], height)[:height]
	clear(r.rowHasEdges)

	// Process all edges into 2D buffers
	for i := range r.edges {
		e := &r.edges[i]

		// Determine scanline range for this edge.  Clamping before the +1
		// keeps it in range, as in clippedEdgeBounds.
		edgeYMin := max(floorToInt(e.ymin), yMin)
		edgeYMax := min(floorToInt(e.ymax), yMax-1) + 1

		// Accumulate into each scanline
		for y := edgeYMin; y < edgeYMax; y++ {
			row := y - yMin
			rowOffset := row * width
			r.accumulateEdge(e, y, r.cover[rowOffset:rowOffset+width], r.area[rowOffset:rowOffset+width], xMin, xMax)
			r.rowHasEdges[row] = true
		}
	}

	// Integrate and emit each row
	for row := range height {
		if !r.rowHasEdges[row] {
			continue // no edges touched this row
		}

		y := yMin + row
		rowOffset := row * width

		// Integrate the full width (cover accumulates from left)
		coverage := r.cover[rowOffset : rowOffset+width]
		if rule == fillNonZero {
			integrateScanlineNonZero(coverage, r.area[rowOffset:rowOffset+width])
		} else {
			integrateScanlineEvenOdd(coverage, r.area[rowOffset:rowOffset+width])
		}

		// Emit only the non-zero portion
		if trimmed, offset := trimZeros(coverage); trimmed != nil {
			emit(y, xMin+offset, trimmed)
		}
	}
}

// fillLargePath rasterises using 1D buffers and an active edge list (Approach B).
// Used for large paths where width*height >= smallPathThreshold.
// xMin, xMax, yMin, yMax define the path's bounding box (already clamped to clip).
func (r *Rasterizer) fillLargePath(xMin, xMax, yMin, yMax int, rule fillRule, emit func(y, xMin int, coverage []float32)) {
	width := xMax - xMin

	// Ensure 1D buffers are large enough and start out zero.  Each row
	// clears only the part it wrote, so the buffers stay zero between rows.
	r.cover = slices.Grow(r.cover[:0], width)[:width]
	r.area = slices.Grow(r.area[:0], width)[:width]
	clear(r.cover)
	clear(r.area)

	// Bucket edges by starting scanline. Order within a scanline does not
	// matter: contributions are additive.
	height := yMax - yMin
	r.bucketHead = slices.Grow(r.bucketHead[:0], height)[:height]
	for i := range r.bucketHead {
		r.bucketHead[i] = -1
	}
	r.bucketNext = slices.Grow(r.bucketNext[:0], len(r.edges))[:len(r.edges)]
	for i := range r.edges {
		b := floorToInt(r.edges[i].ymin) - yMin
		b = max(b, 0)
		b = min(b, height-1)
		r.bucketNext[i] = r.bucketHead[b]
		r.bucketHead[b] = int32(i)
	}

	// Active edge list (indices into r.edges)
	r.activeIdx = r.activeIdx[:0]

	// Process scanlines
	for y := yMin; y < yMax; y++ {
		yf := float64(y)

		// Add edges that start at this scanline
		for idx := r.bucketHead[y-yMin]; idx >= 0; idx = r.bucketNext[idx] {
			r.activeIdx = append(r.activeIdx, int(idx))
		}

		if len(r.activeIdx) == 0 {
			continue
		}

		// Process active edges, tracking the span of buffer cells written.
		lo, hi := width, -1
		for i := 0; i < len(r.activeIdx); {
			e := &r.edges[r.activeIdx[i]]

			// Check if edge ends before this scanline
			if e.ymax <= yf {
				// Remove from active list (swap with last)
				r.activeIdx[i] = r.activeIdx[len(r.activeIdx)-1]
				r.activeIdx = r.activeIdx[:len(r.activeIdx)-1]
				continue
			}

			eLo, eHi := r.accumulateEdge(e, y, r.cover, r.area, xMin, xMax)
			if eLo <= eHi {
				lo = min(lo, eLo)
				hi = max(hi, eHi)
			}

			i++
		}

		if hi < 0 {
			continue // no edges contributed to this scanline
		}

		// Integrate the written span.  Winding carried past its end covers
		// the rest of the row uniformly; a residual below coverEpsilon is
		// float error from cancelling edges and counts as zero.
		span := r.cover[lo : hi+1]
		var carry float32
		if rule == fillNonZero {
			carry = integrateScanlineNonZero(span, r.area[lo:hi+1])
		} else {
			carry = integrateScanlineEvenOdd(span, r.area[lo:hi+1])
		}
		end := hi + 1
		if carry > coverEpsilon || carry < -coverEpsilon {
			var tail float32
			if rule == fillNonZero {
				tail = nonZeroCoverage(carry)
			} else {
				tail = evenOddCoverage(carry)
			}
			end = width
			for i := hi + 1; i < end; i++ {
				r.cover[i] = tail
			}
		}

		// Emit only the non-zero portion
		if trimmed, offset := trimZeros(r.cover[lo:end]); trimmed != nil {
			emit(y, xMin+lo+offset, trimmed)
		}

		// restore the zero state for the next row
		clear(r.cover[lo:end])
		clear(r.area[lo : hi+1])
	}
}

// Default values for rasterizer parameters.
const (
	// DefaultFlatness is the curve flattening tolerance a new Rasterizer
	// starts with, in device pixels. Values of 0.25-1.0 are typical; 0.25 is
	// below the threshold of visual perception.
	DefaultFlatness = 0.25
)

// Numerical tolerances for the rasterizer.
const (
	// horizontalEdgeThreshold is the minimum vertical extent for an edge
	// to contribute to coverage. Edges with |y1 - y0| below this threshold
	// are skipped as horizontal.
	horizontalEdgeThreshold = 1e-10

	// smallPathThreshold is the maximum bounding box area (in pixels) for
	// using 2D buffers (Approach A). Paths with larger bounding boxes use
	// the active edge list (Approach B).
	// TODO: tune this threshold based on profiling
	smallPathThreshold = 65536

	// zeroLengthThreshold is the minimum length for a stroke segment.
	// Segments shorter than this are skipped.
	zeroLengthThreshold = 1e-10

	// coverEpsilon is the winding residual below which a row's carried-over
	// winding counts as zero.  The covers of the edges crossing a row cancel
	// exactly for a closed path, up to float32 rounding.
	coverEpsilon = 1e-6

	// collinearityThreshold is the turn angle below which segments count as
	// collinear and no join is needed.
	collinearityThreshold = 1e-6

	// maxStripTurn bounds the accumulated turn angle within a single strip of
	// the stroke outline. Below half a turn all tangents of a strip fit in a
	// quarter-turn cone, which keeps both offset boundaries advancing in one
	// common direction and hence the strip simple.
	maxStripTurn = math.Pi / 2

	// maxFlattenSegments bounds the number of line segments a single curve or
	// arc is flattened into. A curve never needs more segments than there are
	// device pixels along it, so this ceiling cannot affect legitimate output
	// (the segment count stays in the low hundreds even on a large canvas).
	// It stops an attacker-controlled CTM scale from driving the count out of
	// range and hanging the rasterizer.
	maxFlattenSegments = 1 << 16

	// directFlattenSegments is the largest number of segments for which a
	// curve is cut at equal parameter steps in one pass.  Curves which need
	// more are halved, and the pieces away from the clip rectangle are
	// culled.  Below this size, which a curve visible on an ordinary canvas
	// rarely exceeds, culling would save little.
	directFlattenSegments = 256

	// leafFlattenSegments is the number of segments below which a piece of a
	// halved curve is cut at equal parameter steps instead of being halved
	// further.
	leafFlattenSegments = 16

	// maxSubdivisionDepth bounds how often a curve is halved.  Beyond this
	// many halvings, the size of a piece is down to the rounding error of
	// its coordinates.
	maxSubdivisionDepth = 52

	// cullMargin is the distance, in device pixels, by which a piece of a
	// curve must clear the clip rectangle, beyond the reach of its marks,
	// before it is culled.  It absorbs the rounding of the coordinates.
	cullMargin = 1

	// maxArcLengthNodes bounds the halvings spent on measuring the culled
	// pieces of one curve in a dashed stroke, and maxArcLengthDepth the
	// halvings of a single piece.
	maxArcLengthNodes = 256
	maxArcLengthDepth = 24

	// maxDashSegments bounds the number of dash pattern elements visited
	// for a single subpath.  Only the parts of a subpath whose marks can
	// reach the clip rectangle are dashed, so a straight line which crosses
	// the clip rectangle once reaches the bound only where its pattern
	// elements average about a tenth of a pixel, for a clip rectangle of 4096
	// by 4096 pixels.  A subpath which runs a long way inside the clip
	// rectangle or crosses it many times, or a stroke much wider than the
	// clip rectangle, can reach it with coarser dashes.  The subpath is then
	// stroked solid.  The bound stops an attacker-controlled dash array
	// from hanging the rasterizer.
	maxDashSegments = 1 << 16

	// dashSnapTolerance is how close, relative to the length of the subpath,
	// a dash boundary has to come to a vertex to count as lying on it.  The
	// boundaries and the vertex positions are sums of at most a few times
	// maxDashSegments terms, or of the subpath's segment lengths, so their
	// rounding error stays well below this.  The shift is at most this
	// fraction of the subpath's length, invisible at any practical scale.
	dashSnapTolerance = 1e-9

	// dashSnapCoordTolerance is the part of the dash snapping tolerance which
	// scales with the largest coordinate of the subpath, allowing for the
	// rounding of the coordinates a segment length is computed from: a few
	// units in the last place, over a few segments.
	dashSnapCoordTolerance = 64 * 0x1p-52
)
