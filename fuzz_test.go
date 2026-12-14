// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package raster

import (
	"image"
	"testing"

	"seehuhn.de/go/geom/path"
	"seehuhn.de/go/geom/vec"
)

// buildFuzzPath turns arbitrary bytes into a path. Drawing commands before a
// MoveTo (or after a Close) are dropped, matching path-builder semantics.
func buildFuzzPath(data []byte) *path.Data {
	p := &path.Data{}
	i := 0
	readF := func() float64 {
		if i >= len(data) {
			return 0
		}
		b := data[i]
		i++
		return float64(b)/255*300 - 50 // [-50, 250]
	}
	readPt := func() vec.Vec2 { return vec.Vec2{X: readF(), Y: readF()} }

	started := false
	for i < len(data) {
		cmd := data[i] % 5
		i++
		switch cmd {
		case 0:
			p.MoveTo(readPt())
			started = true
		case 1:
			if started {
				p.LineTo(readPt())
			}
		case 2:
			if started {
				p.QuadTo(readPt(), readPt())
			}
		case 3:
			if started {
				p.CubeTo(readPt(), readPt(), readPt())
			}
		case 4:
			if started {
				p.Close()
				started = false
			}
		}
	}
	return p
}

// FuzzRasterize feeds arbitrary paths to every operation with valid parameters
// and checks that the rasteriser neither panics nor produces out-of-range
// coverage. Coordinates are bounded so degenerate inputs cannot legitimately
// blow up the segment count, distinguishing a genuine hang from slow input.
func FuzzRasterize(f *testing.F) {
	f.Add([]byte{0, 10, 10, 1, 200, 10, 1, 200, 200, 4})
	f.Add([]byte{0, 50, 50, 3, 100, 0, 0, 100, 200, 200})
	f.Add([]byte{0, 30, 30, 1, 30, 30, 2, 100, 100, 200, 30})

	clip := image.Rect(0, 0, 200, 200)

	f.Fuzz(func(t *testing.T, data []byte) {
		p := buildFuzzPath(data)
		iter := p.Iter()

		emit := func(y, xMin int, coverage []float32) {
			for _, c := range coverage {
				if c < 0 || c > 1 {
					t.Fatalf("coverage out of range: %v", c)
				}
			}
		}

		r := NewRasterizer(clip)
		r.FillNonZero(iter, emit)
		r.FillEvenOdd(iter, emit)

		// stroke with a few parameter combinations derived from the input
		var width float64 = 1
		var capStyle path.CapStyle
		var joinStyle path.JoinStyle
		var dash []float64
		var phase float64
		if len(data) > 0 {
			width = float64(data[0])/255*20 + 0.1 // [0.1, 20.1]
			capStyle = path.CapStyle(data[0] % 3)
			joinStyle = path.JoinStyle(data[0] % 3)
			if data[0]%2 == 1 {
				dash = []float64{5, 3}
				phase = float64(data[0])
			}
		}
		r.Width = width
		r.Cap = capStyle
		r.Join = joinStyle
		r.Dash = dash
		r.DashPhase = phase
		r.Stroke(iter, emit)

		// again, clipped to a triangle taken from the end of the input
		if len(data) >= 6 {
			coord := func(b byte) float64 { return float64(b)/255*300 - 50 }
			tail := data[len(data)-6:]
			r.ClipPlanes = ConvexClip(
				vec.Vec2{X: coord(tail[0]), Y: coord(tail[1])},
				vec.Vec2{X: coord(tail[2]), Y: coord(tail[3])},
				vec.Vec2{X: coord(tail[4]), Y: coord(tail[5])},
			)
			r.FillNonZero(iter, emit)
			r.FillEvenOdd(iter, emit)
			r.Stroke(iter, emit)
		}
	})
}
