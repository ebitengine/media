// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp8

// mv represents a motion vector in quarter-pixel luma units (eighth-pixel chroma units).
type mv struct {
	row int16
	col int16
}

func (m mv) isZero() bool {
	return m.row == 0 && m.col == 0
}

type mvClampBounds struct {
	toLeft   int32
	toRight  int32
	toTop    int32
	toBottom int32
}

func clampMV(m mv, b mvClampBounds) mv {
	r := int32(m.row)
	c := int32(m.col)
	if c < b.toLeft {
		c = b.toLeft
	} else if c > b.toRight {
		c = b.toRight
	}
	if r < b.toTop {
		r = b.toTop
	} else if r > b.toBottom {
		r = b.toBottom
	}
	return mv{row: int16(r), col: int16(c)}
}

// mvBias flips the sign of neighbor's MV when its reference frame has a different sign bias.
func mvBias(m mv, neighborRef, curRef uint8, signBias [4]bool) mv {
	if signBias[neighborRef] != signBias[curRef] {
		return mv{row: -m.row, col: -m.col}
	}
	return m
}

// findMVRefs implements RFC 6386 Section 16.3 vp8_find_near_mvs.
func findMVRefs(above, left, aboveLeft *mbData, curRef uint8, signBias [4]bool, bounds mvClampBounds) (nearest, near, best mv, cnt [4]uint8) {
	var nearMVs [4]mv
	idx := 0

	// Process above (weight 2).
	if above != nil && above.refFrame != refIntra {
		if !above.mv.isZero() {
			idx++
			nearMVs[idx] = mvBias(above.mv, above.refFrame, curRef, signBias)
		}
		cnt[idx] += 2
	}

	// Process left (weight 2).
	if left != nil && left.refFrame != refIntra {
		if !left.mv.isZero() {
			thisMV := mvBias(left.mv, left.refFrame, curRef, signBias)
			if thisMV != nearMVs[idx] {
				idx++
				nearMVs[idx] = thisMV
			}
			cnt[idx] += 2
		} else {
			cnt[0] += 2
		}
	}

	// Process above-left (weight 1).
	if aboveLeft != nil && aboveLeft.refFrame != refIntra {
		if !aboveLeft.mv.isZero() {
			thisMV := mvBias(aboveLeft.mv, aboveLeft.refFrame, curRef, signBias)
			if thisMV != nearMVs[idx] {
				idx++
				nearMVs[idx] = thisMV
			}
			cnt[idx] += 1
		} else {
			cnt[0] += 1
		}
	}

	// If three distinct non-zero MVs were seen, check if above-left matches nearest.
	if cnt[3] != 0 {
		if nearMVs[idx] == nearMVs[1] {
			cnt[1] += 1
		}
	}

	var splitCnt uint8
	if above != nil && above.yMode == modeSplit {
		splitCnt += 2
	}
	if left != nil && left.yMode == modeSplit {
		splitCnt += 2
	}
	if aboveLeft != nil && aboveLeft.yMode == modeSplit {
		splitCnt += 1
	}
	cnt[3] = splitCnt

	// Swap near and nearest if near has higher score.
	if cnt[2] > cnt[1] {
		cnt[1], cnt[2] = cnt[2], cnt[1]
		nearMVs[1], nearMVs[2] = nearMVs[2], nearMVs[1]
	}

	if cnt[1] >= cnt[0] {
		nearMVs[0] = nearMVs[1]
	}

	best = clampMV(nearMVs[0], bounds)
	nearest = clampMV(nearMVs[1], bounds)
	near = clampMV(nearMVs[2], bounds)
	return nearest, near, best, cnt
}

// subMVContext returns the RFC 6386 Section 16.4 subblock MV context index (0..4).
func subMVContext(left, above mv) int {
	lez := left.isZero()
	aez := above.isZero()
	lea := left == above
	if lea && lez {
		return 4
	}
	if lea {
		return 3
	}
	if aez {
		return 2
	}
	if lez {
		return 1
	}
	return 0
}

// avgChromaMV averages 4 quarter-pel luma MVs into an eighth-pel chroma MV (RFC 6386 Section 18.1).
func avgChromaMV(m0, m1, m2, m3 mv, fullPixel bool) mv {
	sr := int32(m0.row) + int32(m1.row) + int32(m2.row) + int32(m3.row)
	sc := int32(m0.col) + int32(m1.col) + int32(m2.col) + int32(m3.col)

	var r, c int32
	if sr >= 0 {
		r = (sr + 2) >> 2
	} else {
		r = -((-sr + 2) >> 2)
	}
	if sc >= 0 {
		c = (sc + 2) >> 2
	} else {
		c = -((-sc + 2) >> 2)
	}
	if fullPixel {
		r &^= 7
		c &^= 7
	}
	return mv{row: int16(r), col: int16(c)}
}

func clampCoord(v, limit int) int {
	if v < 0 {
		return 0
	}
	if v >= limit {
		return limit - 1
	}
	return v
}

// copyBlockWithBorder copies a (w x h) region starting at (sx, sy) from src into dst
// with border clamping to [0, planeW-1] x [0, planeH-1].
func copyBlockWithBorder(dst []byte, dstStride int, src []byte, srcStride, planeW, planeH, sx, sy, w, h int) {
	for r := range h {
		ry := clampCoord(sy+r, planeH)
		srcRow := src[ry*srcStride:]
		dstRow := dst[r*dstStride : r*dstStride+w]
		if sx >= 0 && sx+w <= planeW {
			copy(dstRow, srcRow[sx:sx+w])
			continue
		}
		for c := range w {
			dstRow[c] = srcRow[clampCoord(sx+c, planeW)]
		}
	}
}

// predictInterBlock performs motion compensation for a w x h block (w, h <= 16)
// at (dstX, dstY) in dst using motion vector (mvRow, mvCol) in eighth-pixel units.
func predictInterBlock(
	dst []byte, dstStride, dstX, dstY int,
	ref []byte, refStride, planeW, planeH int,
	w, h int,
	mvRow8, mvCol8 int,
	bicubic bool,
) {
	ix := dstX + (mvCol8 >> 3)
	iy := dstY + (mvRow8 >> 3)
	fx := mvCol8 & 7
	fy := mvRow8 & 7

	dstOff := dstY*dstStride + dstX

	// Whole-pixel copy fast path.
	if fx == 0 && fy == 0 {
		if ix >= 0 && ix+w <= planeW && iy >= 0 && iy+h <= planeH {
			srcOff := iy*refStride + ix
			for range h {
				copy(dst[dstOff:dstOff+w], ref[srcOff:srcOff+w])
				dstOff += dstStride
				srcOff += refStride
			}
			return
		}
		copyBlockWithBorder(dst[dstOff:], dstStride, ref, refStride, planeW, planeH, ix, iy, w, h)
		return
	}

	if !bicubic {
		predictBilinearBlock(dst[dstOff:], dstStride, ref, refStride, planeW, planeH, ix, iy, w, h, fx, fy)
		return
	}
	predictSixTapBlock(dst[dstOff:], dstStride, ref, refStride, planeW, planeH, ix, iy, w, h, fx, fy)
}

func predictBilinearBlock(
	dst []byte, dstStride int,
	ref []byte, refStride, planeW, planeH int,
	ix, iy, w, h, fx, fy int,
) {
	// Source footprint needed: [ix .. ix+w] x [iy .. iy+h] (at most 17x17).
	var pad [17 * 17]byte
	var src []byte
	var sStride int

	needW := w
	if fx != 0 {
		needW++
	}
	needH := h
	if fy != 0 {
		needH++
	}

	if ix >= 0 && ix+needW <= planeW && iy >= 0 && iy+needH <= planeH {
		src = ref[iy*refStride+ix:]
		sStride = refStride
	} else {
		copyBlockWithBorder(pad[:], needW, ref, refStride, planeW, planeH, ix, iy, needW, needH)
		src = pad[:]
		sStride = needW
	}

	if fy == 0 {
		// Horizontal bilinear only.
		w0 := int32(8 - fx)
		w1 := int32(fx)
		for r := range h {
			sRow := src[r*sStride:]
			dRow := dst[r*dstStride : r*dstStride+w]
			for c := range w {
				dRow[c] = uint8((int32(sRow[c])*w0 + int32(sRow[c+1])*w1 + 4) >> 3)
			}
		}
		return
	}

	if fx == 0 {
		// Vertical bilinear only.
		w0 := int32(8 - fy)
		w1 := int32(fy)
		for r := range h {
			s0 := src[r*sStride:]
			s1 := src[(r+1)*sStride:]
			dRow := dst[r*dstStride : r*dstStride+w]
			for c := range w {
				dRow[c] = uint8((int32(s0[c])*w0 + int32(s1[c])*w1 + 4) >> 3)
			}
		}
		return
	}

	// 2D bilinear: horizontal into temp (h+1 rows of w), then vertical.
	var tmp [17 * 16]byte
	hx0 := int32(8 - fx)
	hx1 := int32(fx)
	for r := range h + 1 {
		sRow := src[r*sStride:]
		tRow := tmp[r*w : r*w+w]
		for c := range w {
			tRow[c] = uint8((int32(sRow[c])*hx0 + int32(sRow[c+1])*hx1 + 4) >> 3)
		}
	}
	vy0 := int32(8 - fy)
	vy1 := int32(fy)
	for r := range h {
		t0 := tmp[r*w:]
		t1 := tmp[(r+1)*w:]
		dRow := dst[r*dstStride : r*dstStride+w]
		for c := range w {
			dRow[c] = uint8((int32(t0[c])*vy0 + int32(t1[c])*vy1 + 4) >> 3)
		}
	}
}

func predictSixTapBlock(
	dst []byte, dstStride int,
	ref []byte, refStride, planeW, planeH int,
	ix, iy, w, h, fx, fy int,
) {
	// Source footprint needed: [ix-2 .. ix+w+2] x [iy-2 .. iy+h+2] (at most 21x21).
	var pad [21 * 21]byte
	var src []byte
	var sStride int

	x0 := ix
	y0 := iy
	needW := w
	needH := h
	if fx != 0 {
		x0 -= 2
		needW += 5
	}
	if fy != 0 {
		y0 -= 2
		needH += 5
	}

	if x0 >= 0 && x0+needW <= planeW && y0 >= 0 && y0+needH <= planeH {
		src = ref[y0*refStride+x0:]
		sStride = refStride
	} else {
		copyBlockWithBorder(pad[:], needW, ref, refStride, planeW, planeH, x0, y0, needW, needH)
		src = pad[:]
		sStride = needW
	}

	if fy == 0 {
		// Horizontal 6-tap only.
		f := sixTapFilters[fx]
		f0, f1, f2, f3, f4, f5 := f[0], f[1], f[2], f[3], f[4], f[5]
		for r := range h {
			sRow := src[r*sStride:]
			dRow := dst[r*dstStride : r*dstStride+w]
			for c := range w {
				s := int32(sRow[c])*f0 + int32(sRow[c+1])*f1 + int32(sRow[c+2])*f2 +
					int32(sRow[c+3])*f3 + int32(sRow[c+4])*f4 + int32(sRow[c+5])*f5
				dRow[c] = clamp255((s + 64) >> 7)
			}
		}
		return
	}

	if fx == 0 {
		// Vertical 6-tap only.
		f := sixTapFilters[fy]
		f0, f1, f2, f3, f4, f5 := f[0], f[1], f[2], f[3], f[4], f[5]
		s2 := 2 * sStride
		s3 := 3 * sStride
		s4 := 4 * sStride
		s5 := 5 * sStride
		for r := range h {
			base := r * sStride
			dRow := dst[r*dstStride : r*dstStride+w]
			for c := range w {
				p := base + c
				s := int32(src[p])*f0 + int32(src[p+sStride])*f1 + int32(src[p+s2])*f2 +
					int32(src[p+s3])*f3 + int32(src[p+s4])*f4 + int32(src[p+s5])*f5
				dRow[c] = clamp255((s + 64) >> 7)
			}
		}
		return
	}

	// 2D 6-tap: horizontal into temp ((h+5) rows of w), then vertical.
	var tmp [21 * 16]byte
	hf := sixTapFilters[fx]
	h0, h1, h2, h3, h4, h5 := hf[0], hf[1], hf[2], hf[3], hf[4], hf[5]
	for r := range h + 5 {
		sRow := src[r*sStride:]
		tRow := tmp[r*w : r*w+w]
		for c := range w {
			s := int32(sRow[c])*h0 + int32(sRow[c+1])*h1 + int32(sRow[c+2])*h2 +
				int32(sRow[c+3])*h3 + int32(sRow[c+4])*h4 + int32(sRow[c+5])*h5
			tRow[c] = clamp255((s + 64) >> 7)
		}
	}

	vf := sixTapFilters[fy]
	v0, v1, v2, v3, v4, v5 := vf[0], vf[1], vf[2], vf[3], vf[4], vf[5]
	w2 := 2 * w
	w3 := 3 * w
	w4 := 4 * w
	w5 := 5 * w
	for r := range h {
		base := r * w
		dRow := dst[r*dstStride : r*dstStride+w]
		for c := range w {
			p := base + c
			s := int32(tmp[p])*v0 + int32(tmp[p+w])*v1 + int32(tmp[p+w2])*v2 +
				int32(tmp[p+w3])*v3 + int32(tmp[p+w4])*v4 + int32(tmp[p+w5])*v5
			dRow[c] = clamp255((s + 64) >> 7)
		}
	}
}
