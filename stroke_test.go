// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package raster

import (
	"slices"
	"testing"

	"seehuhn.de/go/geom/path"
	"seehuhn.de/go/geom/vec"
)

// TestStrokeImplicitStart checks that a drawing command without a preceding
// CmdMoveTo is stroked from the current point, which is the origin at the
// start of the path and the start of the closed sub-path after a CmdClose.
func TestStrokeImplicitStart(t *testing.T) {
	a := vec.Vec2{X: 10, Y: 10}
	b := vec.Vec2{X: 30, Y: 10}
	c := vec.Vec2{X: 25, Y: 30}
	cases := []struct {
		name               string
		implicit, explicit *path.Data
	}{
		{
			"at the start",
			(&path.Data{}).LineTo(a).QuadTo(b, c),
			(&path.Data{}).MoveTo(vec.Vec2{}).LineTo(a).QuadTo(b, c),
		},
		{
			"after close",
			(&path.Data{}).MoveTo(a).LineTo(b).Close().CubeTo(c, b, c),
			(&path.Data{}).MoveTo(a).LineTo(b).Close().MoveTo(a).CubeTo(c, b, c),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := strokeCoverage(tc.implicit.Iter())
			want := strokeCoverage(tc.explicit.Iter())
			if !slices.Equal(got, want) {
				t.Error("stroke differs from the stroke with an explicit move")
			}
		})
	}
}

// strokeCoverage strokes p into a coverageSize×coverageSize pixel image and
// returns the coverage values.
func strokeCoverage(p path.Path) []float32 {
	return coverage(func(r *Rasterizer, emit func(y, xMin int, coverage []float32)) {
		r.Width = 3
		r.Cap = path.CapRound
		r.Join = path.JoinRound
		r.Stroke(p, emit)
	})
}
