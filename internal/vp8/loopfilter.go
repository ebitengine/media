// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp8

func clampInt8(v int32) int32 {
	if v < -128 {
		return -128
	}
	if v > 127 {
		return 127
	}
	return v
}

func absInt32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}

func u2s(v uint8) int32 {
	return int32(v) - 128
}

func s2u(v int32) uint8 {
	return uint8(clampInt8(v) + 128)
}

// loopFilterParams holds the derived RFC 6386 Section 15.4 thresholds for one macroblock.
type loopFilterParams struct {
	level    int32
	ilimit   int32
	mblimit  int32
	blimit   int32
	hevLimit int32
}

func computeLoopFilterParams(level, sharpness int32, keyFrame bool) loopFilterParams {
	if level <= 0 {
		return loopFilterParams{}
	}
	if level > 63 {
		level = 63
	}
	ilimit := level
	if sharpness > 0 {
		if sharpness > 4 {
			ilimit >>= 2
		} else {
			ilimit >>= 1
		}
		if maxLim := 9 - sharpness; ilimit > maxLim {
			ilimit = maxLim
		}
	}
	if ilimit == 0 {
		ilimit = 1
	}

	var hevLimit int32
	if keyFrame {
		if level >= 40 {
			hevLimit = 2
		} else if level >= 15 {
			hevLimit = 1
		}
	} else {
		if level >= 40 {
			hevLimit = 3
		} else if level >= 20 {
			hevLimit = 2
		} else if level >= 15 {
			hevLimit = 1
		}
	}

	return loopFilterParams{
		level:    level,
		ilimit:   ilimit,
		mblimit:  (level+2)*2 + ilimit,
		blimit:   level*2 + ilimit,
		hevLimit: hevLimit,
	}
}

func commonAdjust(useOuter bool, p1, p0, q0, q1 int32) (newP0, newQ0 uint8, adj int32) {
	var outer int32
	if useOuter {
		outer = clampInt8(p1 - q1)
	}
	a := clampInt8(outer + 3*(q0-p0))
	b := clampInt8(a+3) >> 3
	a = clampInt8(a+4) >> 3
	return s2u(p0 + b), s2u(q0 - a), a
}

func simpleFilterVerticalEdge(buf []byte, stride, x, y, count int, edgeLimit int32) {
	off := y*stride + x
	for range count {
		p1 := u2s(buf[off-2])
		p0 := u2s(buf[off-1])
		q0 := u2s(buf[off])
		q1 := u2s(buf[off+1])
		if absInt32(p0-q0)*2+(absInt32(p1-q1)>>1) <= edgeLimit {
			buf[off-1], buf[off], _ = commonAdjust(true, p1, p0, q0, q1)
		}
		off += stride
	}
}

func simpleFilterHorizontalEdge(buf []byte, stride, x, y, count int, edgeLimit int32) {
	off := y*stride + x
	for range count {
		p1 := u2s(buf[off-2*stride])
		p0 := u2s(buf[off-stride])
		q0 := u2s(buf[off])
		q1 := u2s(buf[off+stride])
		if absInt32(p0-q0)*2+(absInt32(p1-q1)>>1) <= edgeLimit {
			buf[off-stride], buf[off], _ = commonAdjust(true, p1, p0, q0, q1)
		}
		off++
	}
}

func filterYes(ilimit, edgeLimit, p3, p2, p1, p0, q0, q1, q2, q3 int32) bool {
	return absInt32(p0-q0)*2+(absInt32(p1-q1)>>1) <= edgeLimit &&
		absInt32(p3-p2) <= ilimit &&
		absInt32(p2-p1) <= ilimit &&
		absInt32(p1-p0) <= ilimit &&
		absInt32(q3-q2) <= ilimit &&
		absInt32(q2-q1) <= ilimit &&
		absInt32(q1-q0) <= ilimit
}

func isHEV(thresh, p1, p0, q0, q1 int32) bool {
	return absInt32(p1-p0) > thresh || absInt32(q1-q0) > thresh
}

func normalFilterMBVertical(buf []byte, stride, x, y, count int, p loopFilterParams) {
	off := y*stride + x
	for range count {
		p3 := u2s(buf[off-4])
		p2 := u2s(buf[off-3])
		p1 := u2s(buf[off-2])
		p0 := u2s(buf[off-1])
		q0 := u2s(buf[off])
		q1 := u2s(buf[off+1])
		q2 := u2s(buf[off+2])
		q3 := u2s(buf[off+3])

		if filterYes(p.ilimit, p.mblimit, p3, p2, p1, p0, q0, q1, q2, q3) {
			if isHEV(p.hevLimit, p1, p0, q0, q1) {
				buf[off-1], buf[off], _ = commonAdjust(true, p1, p0, q0, q1)
			} else {
				w := clampInt8(clampInt8(p1-q1) + 3*(q0-p0))
				a := clampInt8((27*w + 63) >> 7)
				buf[off] = s2u(q0 - a)
				buf[off-1] = s2u(p0 + a)
				a = clampInt8((18*w + 63) >> 7)
				buf[off+1] = s2u(q1 - a)
				buf[off-2] = s2u(p1 + a)
				a = clampInt8((9*w + 63) >> 7)
				buf[off+2] = s2u(q2 - a)
				buf[off-3] = s2u(p2 + a)
			}
		}
		off += stride
	}
}

func normalFilterMBHorizontal(buf []byte, stride, x, y, count int, p loopFilterParams) {
	off := y*stride + x
	s2 := 2 * stride
	s3 := 3 * stride
	s4 := 4 * stride
	for range count {
		p3 := u2s(buf[off-s4])
		p2 := u2s(buf[off-s3])
		p1 := u2s(buf[off-s2])
		p0 := u2s(buf[off-stride])
		q0 := u2s(buf[off])
		q1 := u2s(buf[off+stride])
		q2 := u2s(buf[off+s2])
		q3 := u2s(buf[off+s3])

		if filterYes(p.ilimit, p.mblimit, p3, p2, p1, p0, q0, q1, q2, q3) {
			if isHEV(p.hevLimit, p1, p0, q0, q1) {
				buf[off-stride], buf[off], _ = commonAdjust(true, p1, p0, q0, q1)
			} else {
				w := clampInt8(clampInt8(p1-q1) + 3*(q0-p0))
				a := clampInt8((27*w + 63) >> 7)
				buf[off] = s2u(q0 - a)
				buf[off-stride] = s2u(p0 + a)
				a = clampInt8((18*w + 63) >> 7)
				buf[off+stride] = s2u(q1 - a)
				buf[off-s2] = s2u(p1 + a)
				a = clampInt8((9*w + 63) >> 7)
				buf[off+s2] = s2u(q2 - a)
				buf[off-s3] = s2u(p2 + a)
			}
		}
		off++
	}
}

func normalFilterSubVertical(buf []byte, stride, x, y, count int, p loopFilterParams) {
	off := y*stride + x
	for range count {
		p3 := u2s(buf[off-4])
		p2 := u2s(buf[off-3])
		p1 := u2s(buf[off-2])
		p0 := u2s(buf[off-1])
		q0 := u2s(buf[off])
		q1 := u2s(buf[off+1])
		q2 := u2s(buf[off+2])
		q3 := u2s(buf[off+3])

		if filterYes(p.ilimit, p.blimit, p3, p2, p1, p0, q0, q1, q2, q3) {
			hv := isHEV(p.hevLimit, p1, p0, q0, q1)
			var adj int32
			buf[off-1], buf[off], adj = commonAdjust(hv, p1, p0, q0, q1)
			if !hv {
				a := (adj + 1) >> 1
				buf[off+1] = s2u(q1 - a)
				buf[off-2] = s2u(p1 + a)
			}
		}
		off += stride
	}
}

func normalFilterSubHorizontal(buf []byte, stride, x, y, count int, p loopFilterParams) {
	off := y*stride + x
	s2 := 2 * stride
	s3 := 3 * stride
	s4 := 4 * stride
	for range count {
		p3 := u2s(buf[off-s4])
		p2 := u2s(buf[off-s3])
		p1 := u2s(buf[off-s2])
		p0 := u2s(buf[off-stride])
		q0 := u2s(buf[off])
		q1 := u2s(buf[off+stride])
		q2 := u2s(buf[off+s2])
		q3 := u2s(buf[off+s3])

		if filterYes(p.ilimit, p.blimit, p3, p2, p1, p0, q0, q1, q2, q3) {
			hv := isHEV(p.hevLimit, p1, p0, q0, q1)
			var adj int32
			buf[off-stride], buf[off], adj = commonAdjust(hv, p1, p0, q0, q1)
			if !hv {
				a := (adj + 1) >> 1
				buf[off+stride] = s2u(q1 - a)
				buf[off-s2] = s2u(p1 + a)
			}
		}
		off++
	}
}

func (d *Decoder) applyLoopFilter(img *frameBuf) {
	if d.hdr.lfLevel == 0 {
		return
	}

	// Precompute per-segment baseline loop filter level.
	var segLevel [4]int32
	if d.seg.enabled {
		for s := range 4 {
			if d.seg.absMode {
				segLevel[s] = int32(d.seg.lfLevel[s])
			} else {
				segLevel[s] = int32(d.hdr.lfLevel) + int32(d.seg.lfLevel[s])
			}
		}
	} else {
		segLevel[0] = int32(d.hdr.lfLevel)
	}

	yPlane := img.img.Y
	cbPlane := img.img.Cb
	crPlane := img.img.Cr
	yStride := img.img.YStride
	cStride := img.img.CStride
	sharpness := int32(d.hdr.sharpness)
	simple := d.hdr.filterType == 1
	keyFrame := d.hdr.keyFrame

	for mbRow := range d.mbRows {
		rowBase := mbRow * d.mbCols
		y := mbRow * 16
		cy := mbRow * 8
		for mbCol := range d.mbCols {
			mb := &d.mbInfo[rowBase+mbCol]
			lvl := segLevel[mb.segID]

			if d.lfDelta.enabled {
				if mb.refFrame == refIntra {
					lvl += int32(d.lfDelta.refDelta[0])
					if mb.yMode == modeBPred {
						lvl += int32(d.lfDelta.modeDelta[0])
					}
				} else {
					lvl += int32(d.lfDelta.refDelta[mb.refFrame])
					switch mb.yMode {
					case modeZeroMV:
						lvl += int32(d.lfDelta.modeDelta[1])
					case modeSplit:
						lvl += int32(d.lfDelta.modeDelta[3])
					default:
						lvl += int32(d.lfDelta.modeDelta[2])
					}
				}
			}

			if lvl <= 0 {
				continue
			}
			p := computeLoopFilterParams(lvl, sharpness, keyFrame)
			x := mbCol * 16
			cx := mbCol * 8
			filterSub := mb.hasCoeffs || mb.yMode == modeBPred || mb.yMode == modeSplit

			if simple {
				if mbCol > 0 {
					simpleFilterVerticalEdge(yPlane, yStride, x, y, 16, p.mblimit)
				}
				if filterSub {
					simpleFilterVerticalEdge(yPlane, yStride, x+4, y, 16, p.blimit)
					simpleFilterVerticalEdge(yPlane, yStride, x+8, y, 16, p.blimit)
					simpleFilterVerticalEdge(yPlane, yStride, x+12, y, 16, p.blimit)
				}
				if mbRow > 0 {
					simpleFilterHorizontalEdge(yPlane, yStride, x, y, 16, p.mblimit)
				}
				if filterSub {
					simpleFilterHorizontalEdge(yPlane, yStride, x, y+4, 16, p.blimit)
					simpleFilterHorizontalEdge(yPlane, yStride, x, y+8, 16, p.blimit)
					simpleFilterHorizontalEdge(yPlane, yStride, x, y+12, 16, p.blimit)
				}
			} else {
				if mbCol > 0 {
					normalFilterMBVertical(yPlane, yStride, x, y, 16, p)
					normalFilterMBVertical(cbPlane, cStride, cx, cy, 8, p)
					normalFilterMBVertical(crPlane, cStride, cx, cy, 8, p)
				}
				if filterSub {
					normalFilterSubVertical(yPlane, yStride, x+4, y, 16, p)
					normalFilterSubVertical(yPlane, yStride, x+8, y, 16, p)
					normalFilterSubVertical(yPlane, yStride, x+12, y, 16, p)
					normalFilterSubVertical(cbPlane, cStride, cx+4, cy, 8, p)
					normalFilterSubVertical(crPlane, cStride, cx+4, cy, 8, p)
				}
				if mbRow > 0 {
					normalFilterMBHorizontal(yPlane, yStride, x, y, 16, p)
					normalFilterMBHorizontal(cbPlane, cStride, cx, cy, 8, p)
					normalFilterMBHorizontal(crPlane, cStride, cx, cy, 8, p)
				}
				if filterSub {
					normalFilterSubHorizontal(yPlane, yStride, x, y+4, 16, p)
					normalFilterSubHorizontal(yPlane, yStride, x, y+8, 16, p)
					normalFilterSubHorizontal(yPlane, yStride, x, y+12, 16, p)
					normalFilterSubHorizontal(cbPlane, cStride, cx, cy+4, 8, p)
					normalFilterSubHorizontal(crPlane, cStride, cx, cy+4, 8, p)
				}
			}
		}
	}
}
