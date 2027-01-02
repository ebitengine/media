// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp9

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func clampS8(v int) int {
	if v < -128 {
		return -128
	}
	if v > 127 {
		return 127
	}
	return v
}

func clampLevel(v int) int {
	if v < 0 {
		return 0
	}
	if v > 63 {
		return 63
	}
	return v
}

func (d *Decoder) blockFilterLevel(mi *modeInfo) int {
	lvl := d.lf.level
	segID := int(mi.segID)
	if d.seg.enabled && d.seg.featureEnabled[segID][segLvlAltL] {
		data := d.seg.featureData[segID][segLvlAltL]
		if d.seg.absOrDeltaUpdate {
			lvl = clampLevel(data)
		} else {
			lvl = clampLevel(lvl + data)
		}
	}
	if d.lf.deltaEnabled {
		shift := lvl >> 5
		lvl += d.lf.refDeltas[mi.refFrame] << shift
		if mi.refFrame != intraFrame {
			modeDeltaIdx := 0
			if mi.yMode != zeroMV {
				modeDeltaIdx = 1
			}
			lvl += d.lf.modeDeltas[modeDeltaIdx] << shift
		}
		lvl = clampLevel(lvl)
	}
	return lvl
}

func (d *Decoder) filterThresholds(lvl int) (limit, blimit, thresh int) {
	sharpness := d.lf.sharpness
	limit = lvl
	if sharpness > 0 {
		if sharpness <= 4 {
			limit >>= 1
		} else {
			limit >>= 2
		}
		if maxLim := 9 - sharpness; limit > maxLim {
			limit = maxLim
		}
	}
	if limit < 1 {
		limit = 1
	}
	blimit = 2*(lvl+2) + limit
	thresh = lvl >> 4
	return limit, blimit, thresh
}

func filterMask(limit, blimit, p3, p2, p1, p0, q0, q1, q2, q3 int) bool {
	return absInt(p3-p2) <= limit &&
		absInt(p2-p1) <= limit &&
		absInt(p1-p0) <= limit &&
		absInt(q1-q0) <= limit &&
		absInt(q2-q1) <= limit &&
		absInt(q3-q2) <= limit &&
		absInt(p0-q0)*2+(absInt(p1-q1)>>1) <= blimit
}

func isHEV(thresh, p1, p0, q0, q1 int) bool {
	return absInt(p1-p0) > thresh || absInt(q1-q0) > thresh
}

func flatMask4(p3, p2, p1, p0, q0, q1, q2, q3 int) bool {
	return absInt(p1-p0) <= 1 &&
		absInt(p2-p0) <= 1 &&
		absInt(p3-p0) <= 1 &&
		absInt(q1-q0) <= 1 &&
		absInt(q2-q0) <= 1 &&
		absInt(q3-q0) <= 1
}

func flatMask5(p7, p6, p5, p4, p0, q0, q4, q5, q6, q7 int) bool {
	return absInt(p4-p0) <= 1 &&
		absInt(p5-p0) <= 1 &&
		absInt(p6-p0) <= 1 &&
		absInt(p7-p0) <= 1 &&
		absInt(q4-q0) <= 1 &&
		absInt(q5-q0) <= 1 &&
		absInt(q6-q0) <= 1 &&
		absInt(q7-q0) <= 1
}

// filter4 applies the VP9 4-tap filter to a single line perpendicular to the edge.
// step is 1 for vertical edges (horizontal samples) and stride for horizontal edges.
func filter4(buf []byte, off, step, limit, blimit, thresh int) {
	p3 := int(buf[off-4*step])
	p2 := int(buf[off-3*step])
	p1 := int(buf[off-2*step])
	p0 := int(buf[off-step])
	q0 := int(buf[off])
	q1 := int(buf[off+step])
	q2 := int(buf[off+2*step])
	q3 := int(buf[off+3*step])

	if !filterMask(limit, blimit, p3, p2, p1, p0, q0, q1, q2, q3) {
		return
	}

	hev := isHEV(thresh, p1, p0, q0, q1)
	ps1 := p1 - 128
	ps0 := p0 - 128
	qs0 := q0 - 128
	qs1 := q1 - 128

	var f int
	if hev {
		f = clampS8(ps1 - qs1)
	}
	f = clampS8(f + 3*(qs0-ps0))
	f1 := clampS8(f+4) >> 3
	f2 := clampS8(f+3) >> 3

	buf[off] = uint8(clampS8(qs0-f1) + 128)
	buf[off-step] = uint8(clampS8(ps0+f2) + 128)
	if !hev {
		f = (f1 + 1) >> 1
		buf[off+step] = uint8(clampS8(qs1-f) + 128)
		buf[off-2*step] = uint8(clampS8(ps1+f) + 128)
	}
}

// filter8 applies the VP9 8-tap filter (falling back to 4-tap when not flat).
func filter8(buf []byte, off, step, limit, blimit, thresh int) {
	p3 := int(buf[off-4*step])
	p2 := int(buf[off-3*step])
	p1 := int(buf[off-2*step])
	p0 := int(buf[off-step])
	q0 := int(buf[off])
	q1 := int(buf[off+step])
	q2 := int(buf[off+2*step])
	q3 := int(buf[off+3*step])

	if !filterMask(limit, blimit, p3, p2, p1, p0, q0, q1, q2, q3) {
		return
	}

	if flatMask4(p3, p2, p1, p0, q0, q1, q2, q3) {
		buf[off-3*step] = uint8((p3*3 + p2*2 + p1 + p0 + q0 + 4) >> 3)
		buf[off-2*step] = uint8((p3*2 + p2 + p1*2 + p0 + q0 + q1 + 4) >> 3)
		buf[off-step] = uint8((p3 + p2 + p1 + p0*2 + q0 + q1 + q2 + 4) >> 3)
		buf[off] = uint8((p2 + p1 + p0 + q0*2 + q1 + q2 + q3 + 4) >> 3)
		buf[off+step] = uint8((p1 + p0 + q0 + q1*2 + q2 + q3*2 + 4) >> 3)
		buf[off+2*step] = uint8((p0 + q0 + q1 + q2*2 + q3*3 + 4) >> 3)
		return
	}

	hev := isHEV(thresh, p1, p0, q0, q1)

	ps1 := p1 - 128
	ps0 := p0 - 128
	qs0 := q0 - 128
	qs1 := q1 - 128
	var f int
	if hev {
		f = clampS8(ps1 - qs1)
	}
	f = clampS8(f + 3*(qs0-ps0))
	f1 := clampS8(f+4) >> 3
	f2 := clampS8(f+3) >> 3
	buf[off] = uint8(clampS8(qs0-f1) + 128)
	buf[off-step] = uint8(clampS8(ps0+f2) + 128)
	if !hev {
		f = (f1 + 1) >> 1
		buf[off+step] = uint8(clampS8(qs1-f) + 128)
		buf[off-2*step] = uint8(clampS8(ps1+f) + 128)
	}
}

// filter16 applies the VP9 16-tap filter (falling back to 8-tap or 4-tap).
func filter16(buf []byte, off, step, limit, blimit, thresh int) {
	p3 := int(buf[off-4*step])
	p2 := int(buf[off-3*step])
	p1 := int(buf[off-2*step])
	p0 := int(buf[off-step])
	q0 := int(buf[off])
	q1 := int(buf[off+step])
	q2 := int(buf[off+2*step])
	q3 := int(buf[off+3*step])

	if !filterMask(limit, blimit, p3, p2, p1, p0, q0, q1, q2, q3) {
		return
	}

	if flatMask4(p3, p2, p1, p0, q0, q1, q2, q3) {
		p7 := int(buf[off-8*step])
		p6 := int(buf[off-7*step])
		p5 := int(buf[off-6*step])
		p4 := int(buf[off-5*step])
		q4 := int(buf[off+4*step])
		q5 := int(buf[off+5*step])
		q6 := int(buf[off+6*step])
		q7 := int(buf[off+7*step])

		if flatMask5(p7, p6, p5, p4, p0, q0, q4, q5, q6, q7) {
			buf[off-7*step] = uint8((p7*7 + p6*2 + p5 + p4 + p3 + p2 + p1 + p0 + q0 + 8) >> 4)
			buf[off-6*step] = uint8((p7*6 + p6 + p5*2 + p4 + p3 + p2 + p1 + p0 + q0 + q1 + 8) >> 4)
			buf[off-5*step] = uint8((p7*5 + p6 + p5 + p4*2 + p3 + p2 + p1 + p0 + q0 + q1 + q2 + 8) >> 4)
			buf[off-4*step] = uint8((p7*4 + p6 + p5 + p4 + p3*2 + p2 + p1 + p0 + q0 + q1 + q2 + q3 + 8) >> 4)
			buf[off-3*step] = uint8((p7*3 + p6 + p5 + p4 + p3 + p2*2 + p1 + p0 + q0 + q1 + q2 + q3 + q4 + 8) >> 4)
			buf[off-2*step] = uint8((p7*2 + p6 + p5 + p4 + p3 + p2 + p1*2 + p0 + q0 + q1 + q2 + q3 + q4 + q5 + 8) >> 4)
			buf[off-step] = uint8((p7 + p6 + p5 + p4 + p3 + p2 + p1 + p0*2 + q0 + q1 + q2 + q3 + q4 + q5 + q6 + 8) >> 4)
			buf[off] = uint8((p6 + p5 + p4 + p3 + p2 + p1 + p0 + q0*2 + q1 + q2 + q3 + q4 + q5 + q6 + q7 + 8) >> 4)
			buf[off+step] = uint8((p5 + p4 + p3 + p2 + p1 + p0 + q0 + q1*2 + q2 + q3 + q4 + q5 + q6 + q7*2 + 8) >> 4)
			buf[off+2*step] = uint8((p4 + p3 + p2 + p1 + p0 + q0 + q1 + q2*2 + q3 + q4 + q5 + q6 + q7*3 + 8) >> 4)
			buf[off+3*step] = uint8((p3 + p2 + p1 + p0 + q0 + q1 + q2 + q3*2 + q4 + q5 + q6 + q7*4 + 8) >> 4)
			buf[off+4*step] = uint8((p2 + p1 + p0 + q0 + q1 + q2 + q3 + q4*2 + q5 + q6 + q7*5 + 8) >> 4)
			buf[off+5*step] = uint8((p1 + p0 + q0 + q1 + q2 + q3 + q4 + q5*2 + q6 + q7*6 + 8) >> 4)
			buf[off+6*step] = uint8((p0 + q0 + q1 + q2 + q3 + q4 + q5 + q6*2 + q7*7 + 8) >> 4)
			return
		}

		buf[off-3*step] = uint8((p3*3 + p2*2 + p1 + p0 + q0 + 4) >> 3)
		buf[off-2*step] = uint8((p3*2 + p2 + p1*2 + p0 + q0 + q1 + 4) >> 3)
		buf[off-step] = uint8((p3 + p2 + p1 + p0*2 + q0 + q1 + q2 + 4) >> 3)
		buf[off] = uint8((p2 + p1 + p0 + q0*2 + q1 + q2 + q3 + 4) >> 3)
		buf[off+step] = uint8((p1 + p0 + q0 + q1*2 + q2 + q3*2 + 4) >> 3)
		buf[off+2*step] = uint8((p0 + q0 + q1 + q2*2 + q3*3 + 4) >> 3)
		return
	}

	hev := isHEV(thresh, p1, p0, q0, q1)

	ps1 := p1 - 128
	ps0 := p0 - 128
	qs0 := q0 - 128
	qs1 := q1 - 128
	var f int
	if hev {
		f = clampS8(ps1 - qs1)
	}
	f = clampS8(f + 3*(qs0-ps0))
	f1 := clampS8(f+4) >> 3
	f2 := clampS8(f+3) >> 3
	buf[off] = uint8(clampS8(qs0-f1) + 128)
	buf[off-step] = uint8(clampS8(ps0+f2) + 128)
	if !hev {
		f = (f1 + 1) >> 1
		buf[off+step] = uint8(clampS8(qs1-f) + 128)
		buf[off-2*step] = uint8(clampS8(ps1+f) + 128)
	}
}

func applyFilterSpan(buf []byte, startOff, lineStep, sampleStep, count, filterSize, limit, blimit, thresh int) {
	switch filterSize {
	case 4:
		for i := range count {
			filter4(buf, startOff+i*lineStep, sampleStep, limit, blimit, thresh)
		}
	case 8:
		for i := range count {
			filter8(buf, startOff+i*lineStep, sampleStep, limit, blimit, thresh)
		}
	case 16:
		for i := range count {
			filter16(buf, startOff+i*lineStep, sampleStep, limit, blimit, thresh)
		}
	}
}

func (d *Decoder) applyLoopFilter(cur *frameBuf) {
	h := &d.hdr
	miStride := d.miStride()
	yStride := cur.img.YStride
	cStride := cur.img.CStride

	// VP9 spec Section 8.8: loop filter runs superblock by superblock (64x64),
	// vertical edges followed by horizontal edges within each superblock.
	for sbRow := 0; sbRow < h.miRows; sbRow += 8 {
		rowEnd := min(sbRow+8, h.miRows)
		for sbCol := 0; sbCol < h.miCols; sbCol += 8 {
			colEnd := min(sbCol+8, h.miCols)

			// Luma vertical edges in this 64x64 superblock.
			for miRow := sbRow; miRow < rowEnd; miRow++ {
				for miCol := sbCol; miCol < colEnd; miCol++ {
					miQ := &d.miGrid[miRow*miStride+miCol]
					lvlQ := d.blockFilterLevel(miQ)
					if lvlQ == 0 {
						continue
					}
					skipQ := miQ.skip && miQ.refFrame != intraFrame
					bsizeQ := int(miQ.bsize)
					txQ := int(miQ.txSize)
					limit, blimit, thresh := d.filterThresholds(lvlQ)

					if miCol > 0 {
						bwQ := num8x8BlocksWide[bsizeQ]
						isPredEdge := (miCol % bwQ) == 0
						isTxEdge := ((miCol * 8) % (4 << txQ)) == 0
						if isPredEdge || (!skipQ && isTxEdge) {
							fSize := 4
							if txQ >= tx16x16 {
								fSize = 16
							} else if txQ == tx8x8 || (miCol&3) == 0 {
								fSize = 8
							}
							applyFilterSpan(cur.img.Y, miRow*8*yStride+miCol*8, yStride, 1, 8, fSize, limit, blimit, thresh)
						}
					}

					if !skipQ && txQ == tx4x4 {
						applyFilterSpan(cur.img.Y, miRow*8*yStride+miCol*8+4, yStride, 1, 8, 4, limit, blimit, thresh)
					}
				}
			}

			// Luma horizontal edges in this 64x64 superblock.
			for miRow := sbRow; miRow < rowEnd; miRow++ {
				for miCol := sbCol; miCol < colEnd; miCol++ {
					miQ := &d.miGrid[miRow*miStride+miCol]
					lvlQ := d.blockFilterLevel(miQ)
					if lvlQ == 0 {
						continue
					}
					skipQ := miQ.skip && miQ.refFrame != intraFrame
					bsizeQ := int(miQ.bsize)
					txQ := int(miQ.txSize)
					limit, blimit, thresh := d.filterThresholds(lvlQ)

					if miRow > 0 {
						bhQ := num8x8BlocksHigh[bsizeQ]
						isPredEdge := (miRow % bhQ) == 0
						isTxEdge := ((miRow * 8) % (4 << txQ)) == 0
						if isPredEdge || (!skipQ && isTxEdge) {
							fSize := 4
							if txQ >= tx16x16 {
								fSize = 16
							} else if txQ == tx8x8 || (miRow&3) == 0 {
								fSize = 8
							}
							applyFilterSpan(cur.img.Y, miRow*8*yStride+miCol*8, 1, yStride, 8, fSize, limit, blimit, thresh)
						}
					}

					if !skipQ && txQ == tx4x4 {
						applyFilterSpan(cur.img.Y, (miRow*8+4)*yStride+miCol*8, 1, yStride, 8, 4, limit, blimit, thresh)
					}
				}
			}

			// Chroma vertical edges in this 64x64 superblock (8x8 chroma = 16x16 luma grid).
			for miRow := sbRow; miRow < rowEnd; miRow += 2 {
				rows := 8
				if miRow+1 >= h.miRows {
					rows = 4
				}
				for miCol := sbCol; miCol < colEnd; miCol += 2 {
					miQ := &d.miGrid[miRow*miStride+miCol]
					lvlQ := d.blockFilterLevel(miQ)
					if lvlQ == 0 {
						continue
					}
					skipQ := miQ.skip && miQ.refFrame != intraFrame
					bsizeQ := int(miQ.bsize)
					uvTxQ := int(miQ.txSize)
					if maxUV := maxUVTxSizeLookup[bsizeQ]; uvTxQ > maxUV {
						uvTxQ = maxUV
					}
					limit, blimit, thresh := d.filterThresholds(lvlQ)

					if miCol > 0 {
						bw16 := max(num8x8BlocksWide[bsizeQ]>>1, 1)
						isPredEdge := ((miCol >> 1) % bw16) == 0
						isTxEdge := ((miCol * 4) % (4 << uvTxQ)) == 0
						if isPredEdge || (!skipQ && isTxEdge) {
							fSize := 4
							if uvTxQ >= tx16x16 && miCol+1 < h.miCols {
								fSize = 16
							} else if uvTxQ >= tx8x8 || (miCol&7) == 0 {
								fSize = 8
							}
							off := miRow*4*cStride + miCol*4
							applyFilterSpan(cur.img.Cb, off, cStride, 1, rows, fSize, limit, blimit, thresh)
							applyFilterSpan(cur.img.Cr, off, cStride, 1, rows, fSize, limit, blimit, thresh)
						}
					}

					if !skipQ && uvTxQ == tx4x4 && miCol+1 < h.miCols {
						off := miRow*4*cStride + miCol*4 + 4
						applyFilterSpan(cur.img.Cb, off, cStride, 1, rows, 4, limit, blimit, thresh)
						applyFilterSpan(cur.img.Cr, off, cStride, 1, rows, 4, limit, blimit, thresh)
					}
				}
			}

			// Chroma horizontal edges in this 64x64 superblock.
			for miRow := sbRow; miRow < rowEnd; miRow += 2 {
				for miCol := sbCol; miCol < colEnd; miCol += 2 {
					cols := 8
					if miCol+1 >= h.miCols {
						cols = 4
					}
					miQ := &d.miGrid[miRow*miStride+miCol]
					lvlQ := d.blockFilterLevel(miQ)
					if lvlQ == 0 {
						continue
					}
					skipQ := miQ.skip && miQ.refFrame != intraFrame
					bsizeQ := int(miQ.bsize)
					uvTxQ := int(miQ.txSize)
					if maxUV := maxUVTxSizeLookup[bsizeQ]; uvTxQ > maxUV {
						uvTxQ = maxUV
					}
					limit, blimit, thresh := d.filterThresholds(lvlQ)

					if miRow > 0 {
						bh16 := max(num8x8BlocksHigh[bsizeQ]>>1, 1)
						isPredEdge := ((miRow >> 1) % bh16) == 0
						isTxEdge := ((miRow * 4) % (4 << uvTxQ)) == 0
						if isPredEdge || (!skipQ && isTxEdge) {
							fSize := 4
							if uvTxQ >= tx16x16 && miRow+1 < h.miRows {
								fSize = 16
							} else if uvTxQ >= tx8x8 || (miRow&7) == 0 {
								fSize = 8
							}
							off := miRow*4*cStride + miCol*4
							applyFilterSpan(cur.img.Cb, off, 1, cStride, cols, fSize, limit, blimit, thresh)
							applyFilterSpan(cur.img.Cr, off, 1, cStride, cols, fSize, limit, blimit, thresh)
						}
					}

					if !skipQ && uvTxQ == tx4x4 && miRow+1 < h.miRows {
						off := (miRow*4+4)*cStride + miCol*4
						applyFilterSpan(cur.img.Cb, off, 1, cStride, cols, 4, limit, blimit, thresh)
						applyFilterSpan(cur.img.Cr, off, 1, cStride, cols, 4, limit, blimit, thresh)
					}
				}
			}
		}
	}
}
