// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp8

// mbData stores per-macroblock metadata persisted across the frame for MV prediction,
// segmentation, and in-loop deblocking.
type mbData struct {
	segID     uint8
	skipCoeff bool
	hasCoeffs bool
	refFrame  uint8
	yMode     uint8
	uvMode    uint8
	mv        mv
	subMVs    [16]mv
}

// nzContext tracks non-zero coefficient presence for above/left neighbor contexts.
type nzContext struct {
	y2 uint8
	y  [4]uint8
	u  [2]uint8
	v  [2]uint8
}

func readMVComponent(bd *boolDecoder, probs *[19]uint8) int16 {
	var a int32
	if bd.readBool(probs[0]) { // long (8..1023)
		for i := range 3 {
			if bd.readBool(probs[9+i]) {
				a |= 1 << i
			}
		}
		for i := 9; i >= 4; i-- {
			if bd.readBool(probs[9+i]) {
				a |= 1 << i
			}
		}
		if (a&0xfff0) == 0 || bd.readBool(probs[9+3]) {
			a |= 8
		}
	} else { // short (0..7)
		a = int32(bd.readTree(smallMVTree[:], probs[2:9]))
	}
	if a != 0 && bd.readBool(probs[1]) {
		a = -a
	}
	return int16(a)
}

func (d *Decoder) readMV() mv {
	return mv{
		row: readMVComponent(&d.part0, &d.entropy.mvProbs[0]),
		col: readMVComponent(&d.part0, &d.entropy.mvProbs[1]),
	}
}

// decodeCoeffBlock decodes one 4x4 coefficient block from bd, dequantizes into out,
// and returns (eob, hasNonZero). eob is 1+highest scan index written (0 if all zero).
func (d *Decoder) decodeCoeffBlock(bd *boolDecoder, plane, firstCoeff int, ctx int, dcQ, acQ int32, out *[16]int16) (int, uint8) {
	*out = [16]int16{}
	probs := &d.entropy.coeffProbs[plane]
	prevZero := false
	eob := 0

	for i := firstCoeff; i < 16; i++ {
		p := &probs[coeffBands[i]][ctx]

		// Inline tree decode for speed (RFC 6386 Section 13.2).
		if !prevZero {
			if !bd.readBool(p[0]) {
				break // dctEOB
			}
		}
		if !bd.readBool(p[1]) {
			// dct0
			ctx = 0
			prevZero = true
			continue
		}
		prevZero = false

		var val int32
		if !bd.readBool(p[2]) {
			val = 1
			ctx = 1
		} else {
			ctx = 2
			if !bd.readBool(p[3]) {
				if !bd.readBool(p[4]) {
					val = 2
				} else if !bd.readBool(p[5]) {
					val = 3
				} else {
					val = 4
				}
			} else {
				var cat int
				if !bd.readBool(p[6]) {
					if !bd.readBool(p[7]) {
						cat = 0
					} else {
						cat = 1
					}
				} else if !bd.readBool(p[8]) {
					if !bd.readBool(p[9]) {
						cat = 2
					} else {
						cat = 3
					}
				} else if !bd.readBool(p[10]) {
					cat = 4
				} else {
					cat = 5
				}
				var extra int32
				for _, ep := range catProbs[cat] {
					extra <<= 1
					if bd.readBool(ep) {
						extra |= 1
					}
				}
				val = catBase[cat] + extra
			}
		}

		if bd.readFlag() {
			val = -val
		}
		q := acQ
		if i == 0 {
			q = dcQ
		}
		out[zigzag[i]] = int16(val * q)
		eob = i + 1
	}

	if eob > 0 {
		return eob, 1
	}
	return 0, 0
}

func yModeToBMode(yMode uint8) uint8 {
	switch yMode {
	case modeV:
		return bModeVE
	case modeH:
		return bModeHE
	case modeTM:
		return bModeTM
	default:
		return bModeDC
	}
}

func (d *Decoder) decodeMacroblock(cur *frameBuf, mbRow, mbCol int, leftNZ *nzContext, leftBModes *[4]uint8) {
	bd := &d.part0
	mbIdx := mbRow*d.mbCols + mbCol
	mb := &d.mbInfo[mbIdx]

	if d.seg.enabled {
		if d.seg.updateMap {
			mb.segID = uint8(bd.readTree(mbSegmentTree[:], d.seg.treeProbs[:]))
		}
	} else {
		mb.segID = 0
	}

	if d.hdr.mbNoSkipCoeff {
		mb.skipCoeff = bd.readBool(d.hdr.probSkipFalse)
	} else {
		mb.skipCoeff = false
	}

	var bModes [16]uint8
	if d.hdr.keyFrame {
		mb.refFrame = refIntra
		mb.mv = mv{}
		mb.subMVs = [16]mv{}
		mb.yMode = uint8(bd.readTree(kfYModeTree[:], kfYModeProbs[:]))
		if mb.yMode == modeBPred {
			aboveB := d.aboveBModes[mbCol*4 : mbCol*4+4]
			for r := range 4 {
				leftM := leftBModes[r]
				for c := range 4 {
					aboveM := aboveB[c]
					m := uint8(bd.readTree(bModeTree[:], kfBModeProbs[aboveM][leftM][:]))
					bModes[r*4+c] = m
					leftM = m
					aboveB[c] = m
				}
				leftBModes[r] = leftM
			}
		} else {
			bm := yModeToBMode(mb.yMode)
			aboveB := d.aboveBModes[mbCol*4 : mbCol*4+4]
			for i := range 4 {
				aboveB[i] = bm
				leftBModes[i] = bm
			}
		}
		mb.uvMode = uint8(bd.readTree(uvModeTree[:], kfUVModeProbs[:]))
	} else {
		isInter := bd.readBool(d.hdr.probIntra)
		if !isInter {
			mb.refFrame = refIntra
			mb.mv = mv{}
			mb.subMVs = [16]mv{}
			mb.yMode = uint8(bd.readTree(yModeTree[:], d.entropy.yModeProbs[:]))
			if mb.yMode == modeBPred {
				for i := range 16 {
					bModes[i] = uint8(bd.readTree(bModeTree[:], interBModeProbs[:]))
				}
			}
			mb.uvMode = uint8(bd.readTree(uvModeTree[:], d.entropy.uvModeProbs[:]))
		} else {
			if !bd.readBool(d.hdr.probLast) {
				mb.refFrame = refLast
			} else if !bd.readBool(d.hdr.probGolden) {
				mb.refFrame = refGolden
			} else {
				mb.refFrame = refAltRef
			}

			var aboveMB, leftMB, aboveLeftMB *mbData
			if mbRow > 0 {
				aboveMB = &d.mbInfo[(mbRow-1)*d.mbCols+mbCol]
			}
			if mbCol > 0 {
				leftMB = &d.mbInfo[mbRow*d.mbCols+mbCol-1]
			}
			if mbRow > 0 && mbCol > 0 {
				aboveLeftMB = &d.mbInfo[(mbRow-1)*d.mbCols+mbCol-1]
			}

			bounds := mvClampBounds{
				toLeft:   -int32((mbCol + 1) << 6),
				toRight:  int32((d.mbCols - mbCol) << 6),
				toTop:    -int32((mbRow + 1) << 6),
				toBottom: int32((d.mbRows - mbRow) << 6),
			}

			nearest, near, best, cnt := findMVRefs(aboveMB, leftMB, aboveLeftMB, mb.refFrame, d.signBias, bounds)
			var mvProbs [4]uint8
			mvProbs[0] = modeContexts[cnt[0]][0]
			mvProbs[1] = modeContexts[cnt[1]][1]
			mvProbs[2] = modeContexts[cnt[2]][2]
			mvProbs[3] = modeContexts[cnt[3]][3]

			mb.yMode = uint8(bd.readTree(mvRefTree[:], mvProbs[:]))
			switch mb.yMode {
			case modeZeroMV:
				mb.mv = mv{}
				mb.subMVs = [16]mv{}
			case modeNearMV:
				mb.mv = nearest
				for i := range 16 {
					mb.subMVs[i] = nearest
				}
			case modeNear2:
				mb.mv = near
				for i := range 16 {
					mb.subMVs[i] = near
				}
			case modeNewMV:
				delta := d.readMV()
				mb.mv = clampMV(mv{
					row: int16(int32(best.row) + int32(delta.row)),
					col: int16(int32(best.col) + int32(delta.col)),
				}, bounds)
				for i := range 16 {
					mb.subMVs[i] = mb.mv
				}
			case modeSplit:
				partMode := uint8(bd.readTree(splitMVTree[:], splitMVProbs[:]))
				groups := splitPartitions[partMode]
				for _, grp := range groups {
					first := int(grp[0])
					sbRow := first >> 2
					sbCol := first & 3

					var lMV, aMV mv
					if sbCol > 0 {
						lMV = mb.subMVs[first-1]
					} else if leftMB != nil {
						lMV = leftMB.subMVs[sbRow*4+3]
					}
					if sbRow > 0 {
						aMV = mb.subMVs[first-4]
					} else if aboveMB != nil {
						aMV = aboveMB.subMVs[12+sbCol]
					}

					ctx := subMVContext(lMV, aMV)
					subMode := uint8(bd.readTree(subMVRefTree[:], subMVRefProbs[ctx][:]))
					var subMV mv
					switch subMode {
					case subMVLeft:
						subMV = lMV
					case subMVAbove:
						subMV = aMV
					case subMVZero:
						subMV = mv{}
					case subMVNew:
						delta := d.readMV()
						subMV = mv{
							row: int16(int32(best.row) + int32(delta.row)),
							col: int16(int32(best.col) + int32(delta.col)),
						}
					}
					for _, sb := range grp {
						mb.subMVs[sb] = subMV
					}
				}
				mb.mv = mb.subMVs[15]
			}
		}
	}

	// Decode residual coefficients (RFC 6386 Section 13).
	hasY2 := mb.yMode != modeBPred && mb.yMode != modeSplit
	aboveNZ := &d.aboveNZ[mbCol]
	dq := &d.dequant[mb.segID]

	var y2Coeffs [16]int16
	var yCoeffs [16][16]int16
	var yEOB [16]int
	var uCoeffs [4][16]int16
	var uEOB [4]int
	var vCoeffs [4][16]int16
	var vEOB [4]int
	var anyNZ uint8

	if mb.skipCoeff {
		if hasY2 {
			aboveNZ.y2 = 0
			leftNZ.y2 = 0
		}
		aboveNZ.y = [4]uint8{}
		leftNZ.y = [4]uint8{}
		aboveNZ.u = [2]uint8{}
		leftNZ.u = [2]uint8{}
		aboveNZ.v = [2]uint8{}
		leftNZ.v = [2]uint8{}
		mb.hasCoeffs = false
	} else {
		tbd := &d.tokenDec[mbRow&(d.hdr.numPartitions-1)]
		yPlaneType := 3
		yFirstCoeff := 0
		if hasY2 {
			yPlaneType = 0
			yFirstCoeff = 1
			var y2Raw [16]int16
			eob, nz := d.decodeCoeffBlock(tbd, 1, 0, int(aboveNZ.y2+leftNZ.y2), dq.y2DC, dq.y2AC, &y2Raw)
			aboveNZ.y2 = nz
			leftNZ.y2 = nz
			if nz != 0 {
				anyNZ = 1
				if eob == 1 {
					inverseWHT4x4DC(y2Raw[0], &y2Coeffs)
				} else {
					inverseWHT4x4(&y2Raw, &y2Coeffs)
				}
			}
		}

		for r := range 4 {
			for c := range 4 {
				b := r*4 + c
				eob, nz := d.decodeCoeffBlock(tbd, yPlaneType, yFirstCoeff, int(aboveNZ.y[c]+leftNZ.y[r]), dq.y1DC, dq.y1AC, &yCoeffs[b])
				aboveNZ.y[c] = nz
				leftNZ.y[r] = nz
				anyNZ |= nz
				yEOB[b] = eob
				if hasY2 {
					dc := y2Coeffs[b]
					yCoeffs[b][0] = dc
					if dc != 0 && yEOB[b] == 0 {
						yEOB[b] = 1
					}
				}
			}
		}

		for r := range 2 {
			for c := range 2 {
				b := r*2 + c
				eob, nz := d.decodeCoeffBlock(tbd, 2, 0, int(aboveNZ.u[c]+leftNZ.u[r]), dq.uvDC, dq.uvAC, &uCoeffs[b])
				aboveNZ.u[c] = nz
				leftNZ.u[r] = nz
				anyNZ |= nz
				uEOB[b] = eob
			}
		}

		for r := range 2 {
			for c := range 2 {
				b := r*2 + c
				eob, nz := d.decodeCoeffBlock(tbd, 2, 0, int(aboveNZ.v[c]+leftNZ.v[r]), dq.uvDC, dq.uvAC, &vCoeffs[b])
				aboveNZ.v[c] = nz
				leftNZ.v[r] = nz
				anyNZ |= nz
				vEOB[b] = eob
			}
		}
		mb.hasCoeffs = anyNZ != 0
	}

	// Prediction + IDCT reconstruction.
	yPlane := cur.img.Y
	cbPlane := cur.img.Cb
	crPlane := cur.img.Cr
	yStride := cur.img.YStride
	cStride := cur.img.CStride
	mbX := mbCol * 16
	mbY := mbRow * 16
	cbX := mbCol * 8
	cbY := mbRow * 8

	if mb.refFrame == refIntra {
		if mb.yMode == modeBPred {
			// Compute the 4 extra top-right pixels for subblocks 3, 7, 11, 15 (RFC 6386 Section 12.3).
			var topRight [4]byte
			if mbRow == 0 {
				topRight = [4]byte{127, 127, 127, 127}
			} else if mbCol < d.mbCols-1 {
				copy(topRight[:], yPlane[(mbY-1)*yStride+mbX+16:])
			} else {
				edge := yPlane[(mbY-1)*yStride+mbX+15]
				topRight = [4]byte{edge, edge, edge, edge}
			}

			for r := range 4 {
				for c := range 4 {
					b := r*4 + c
					predictIntra4x4(yPlane, yStride, mbRow, mbCol, r, c, topRight, bModes[b])
					if yEOB[b] > 0 {
						dst := yPlane[(mbY+r*4)*yStride+mbX+c*4:]
						if yEOB[b] == 1 {
							inverseDCT4x4DCAdd(yCoeffs[b][0], dst, yStride)
						} else {
							inverseDCT4x4Add(&yCoeffs[b], dst, yStride)
						}
					}
				}
			}
		} else {
			predictIntra16x16(yPlane, yStride, mbRow, mbCol, mb.yMode)
			for r := range 4 {
				for c := range 4 {
					b := r*4 + c
					if yEOB[b] > 0 {
						dst := yPlane[(mbY+r*4)*yStride+mbX+c*4:]
						if yEOB[b] == 1 {
							inverseDCT4x4DCAdd(yCoeffs[b][0], dst, yStride)
						} else {
							inverseDCT4x4Add(&yCoeffs[b], dst, yStride)
						}
					}
				}
			}
		}

		predictIntra8x8(cbPlane, cStride, mbRow, mbCol, mb.uvMode)
		predictIntra8x8(crPlane, cStride, mbRow, mbCol, mb.uvMode)
	} else {
		// Inter prediction.
		var refBuf *frameBuf
		switch mb.refFrame {
		case refLast:
			refBuf = &d.bufs[d.lastIdx]
		case refGolden:
			refBuf = &d.bufs[d.goldenIdx]
		default:
			refBuf = &d.bufs[d.altRefIdx]
		}
		refY := refBuf.img.Y
		refCb := refBuf.img.Cb
		refCr := refBuf.img.Cr
		refYStride := refBuf.img.YStride
		refCStride := refBuf.img.CStride
		planeW := d.mbCols * 16
		planeH := d.mbRows * 16
		cPlaneW := d.mbCols * 8
		cPlaneH := d.mbRows * 8
		bicubic := d.hdr.version == 0
		fullPixel := d.hdr.version == 3

		if mb.yMode == modeSplit {
			for r := range 4 {
				for c := range 4 {
					b := r*4 + c
					smv := mb.subMVs[b]
					predictInterBlock(
						yPlane, yStride, mbX+c*4, mbY+r*4,
						refY, refYStride, planeW, planeH,
						4, 4,
						int(smv.row)<<1, int(smv.col)<<1,
						bicubic,
					)
				}
			}
			// 4 chroma 4x4 subblocks, each averaging 4 luma subblock MVs.
			for r := range 2 {
				for c := range 2 {
					base := r*8 + c*2
					cmv := avgChromaMV(mb.subMVs[base], mb.subMVs[base+1], mb.subMVs[base+4], mb.subMVs[base+5], fullPixel)
					predictInterBlock(
						cbPlane, cStride, cbX+c*4, cbY+r*4,
						refCb, refCStride, cPlaneW, cPlaneH,
						4, 4,
						int(cmv.row), int(cmv.col),
						bicubic,
					)
					predictInterBlock(
						crPlane, cStride, cbX+c*4, cbY+r*4,
						refCr, refCStride, cPlaneW, cPlaneH,
						4, 4,
						int(cmv.row), int(cmv.col),
						bicubic,
					)
				}
			}
		} else {
			predictInterBlock(
				yPlane, yStride, mbX, mbY,
				refY, refYStride, planeW, planeH,
				16, 16,
				int(mb.mv.row)<<1, int(mb.mv.col)<<1,
				bicubic,
			)
			cmvRow := int(mb.mv.row)
			cmvCol := int(mb.mv.col)
			if fullPixel {
				cmvRow &^= 7
				cmvCol &^= 7
			}
			predictInterBlock(
				cbPlane, cStride, cbX, cbY,
				refCb, refCStride, cPlaneW, cPlaneH,
				8, 8,
				cmvRow, cmvCol,
				bicubic,
			)
			predictInterBlock(
				crPlane, cStride, cbX, cbY,
				refCr, refCStride, cPlaneW, cPlaneH,
				8, 8,
				cmvRow, cmvCol,
				bicubic,
			)
		}

		for r := range 4 {
			for c := range 4 {
				b := r*4 + c
				if yEOB[b] > 0 {
					dst := yPlane[(mbY+r*4)*yStride+mbX+c*4:]
					if yEOB[b] == 1 {
						inverseDCT4x4DCAdd(yCoeffs[b][0], dst, yStride)
					} else {
						inverseDCT4x4Add(&yCoeffs[b], dst, yStride)
					}
				}
			}
		}
	}

	// Add chroma residuals for both intra and inter macroblocks.
	for r := range 2 {
		for c := range 2 {
			b := r*2 + c
			if uEOB[b] > 0 {
				dst := cbPlane[(cbY+r*4)*cStride+cbX+c*4:]
				if uEOB[b] == 1 {
					inverseDCT4x4DCAdd(uCoeffs[b][0], dst, cStride)
				} else {
					inverseDCT4x4Add(&uCoeffs[b], dst, cStride)
				}
			}
			if vEOB[b] > 0 {
				dst := crPlane[(cbY+r*4)*cStride+cbX+c*4:]
				if vEOB[b] == 1 {
					inverseDCT4x4DCAdd(vCoeffs[b][0], dst, cStride)
				} else {
					inverseDCT4x4Add(&vCoeffs[b], dst, cStride)
				}
			}
		}
	}
}
