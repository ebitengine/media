// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp9

func clampQIndex(q int) int {
	if q < 0 {
		return 0
	}
	if q > 255 {
		return 255
	}
	return q
}

func (d *Decoder) getQIndex(segID int) int {
	if d.seg.enabled && d.seg.featureEnabled[segID][segLvlAltQ] {
		data := d.seg.featureData[segID][segLvlAltQ]
		if d.seg.absOrDeltaUpdate {
			return clampQIndex(data)
		}
		return clampQIndex(d.quant.baseQIdx + data)
	}
	return d.quant.baseQIdx
}

func (d *Decoder) getDequant(plane, segID int) (dcQ, acQ int32) {
	qIdx := d.getQIndex(segID)
	if plane == 0 {
		dcQ = int32(dcQLookup[clampQIndex(qIdx+d.quant.deltaQYDC)])
		acQ = int32(acQLookup[qIdx])
	} else {
		dcQ = int32(dcQLookup[clampQIndex(qIdx+d.quant.deltaQUVDC)])
		acQ = int32(acQLookup[clampQIndex(qIdx+d.quant.deltaQUVAC)])
	}
	return dcQ, acQ
}

func getScanAndNB(txSize, txType int) (scan []uint16, nb [][2]uint16) {
	switch txSize {
	case tx4x4:
		switch txType {
		case adstDCT:
			return rowScan4x4[:], rowScan4x4NB[:]
		case dctADST:
			return colScan4x4[:], colScan4x4NB[:]
		default:
			return defaultScan4x4[:], defaultScan4x4NB[:]
		}
	case tx8x8:
		switch txType {
		case adstDCT:
			return rowScan8x8[:], rowScan8x8NB[:]
		case dctADST:
			return colScan8x8[:], colScan8x8NB[:]
		default:
			return defaultScan8x8[:], defaultScan8x8NB[:]
		}
	case tx16x16:
		switch txType {
		case adstDCT:
			return rowScan16x16[:], rowScan16x16NB[:]
		case dctADST:
			return colScan16x16[:], colScan16x16NB[:]
		default:
			return defaultScan16x16[:], defaultScan16x16NB[:]
		}
	default:
		return defaultScan32x32[:], defaultScan32x32NB[:]
	}
}

func readExtraBits(bd *boolDecoder, probs []uint8) int32 {
	var v int32
	for _, p := range probs {
		v <<= 1
		if bd.readBool(p) {
			v |= 1
		}
	}
	return v
}

// decodeTokens decodes a transform block's quantized coefficients into d.coefBuf,
// dequantizes them, and returns the end-of-block index (0 if all coefficients are zero).
func (d *Decoder) decodeTokens(bd *boolDecoder, plane, txSize, txType, segID, isInter, ctx0 int) int {
	n := 4 << txSize
	maxEOB := n * n
	coef := d.coefBuf[:maxEOB]
	clear(coef)

	scan, nb := getScanAndNB(txSize, txType)
	var bandTable []uint8
	if txSize == tx4x4 {
		bandTable = coefBand4x4[:]
	} else {
		bandTable = coefBand8x8Plus[:]
	}

	planeType := 0
	if plane > 0 {
		planeType = 1
	}

	dcQ, acQ := d.getDequant(plane, segID)
	probsBase := &d.fc.coefProbs[txSize][planeType][isInter]
	countsBase := &d.counts.coef[txSize][planeType][isInter]
	eobBranchBase := &d.counts.eobBranch[txSize][planeType][isInter]
	updateCounts := !d.hdr.frameParallelMode && !d.hdr.errorResilientMode

	tokenCache := d.tokenCache[:maxEOB]
	clear(tokenCache)

	ctx := ctx0
	c := 0
	checkEOB := true

	for c < maxEOB {
		band := int(bandTable[c])
		probs := &probsBase[band][ctx]

		if checkEOB {
			if updateCounts {
				eobBranchBase[band][ctx]++
			}
			if !bd.readBool(probs[0]) {
				if updateCounts {
					countsBase[band][ctx][3]++
				}
				break
			}
		}

		if !bd.readBool(probs[1]) {
			if updateCounts {
				countsBase[band][ctx][0]++
			}
			tokenCache[scan[c]] = 0
			c++
			if c < maxEOB {
				nbs := nb[c]
				ctx = int(1+tokenCache[nbs[0]]+tokenCache[nbs[1]]) >> 1
			}
			checkEOB = false
			continue
		}

		var tok int
		var val int32
		if !bd.readBool(probs[2]) {
			if updateCounts {
				countsBase[band][ctx][1]++
			}
			tok = oneToken
			val = 1
		} else {
			if updateCounts {
				countsBase[band][ctx][2]++
			}
			pTail := &paretoTable[probs[2]-1]
			tok = bd.readTree(paretoTailTree, pTail[:])
			switch tok {
			case twoToken:
				val = 2
			case threeToken:
				val = 3
			case fourToken:
				val = 4
			case dctValCat1:
				val = 5 + readExtraBits(bd, cat1Prob)
			case dctValCat2:
				val = 7 + readExtraBits(bd, cat2Prob)
			case dctValCat3:
				val = 11 + readExtraBits(bd, cat3Prob)
			case dctValCat4:
				val = 19 + readExtraBits(bd, cat4Prob)
			case dctValCat5:
				val = 35 + readExtraBits(bd, cat5Prob)
			case dctValCat6:
				val = 67 + readExtraBits(bd, cat6Prob)
			}
		}

		neg := bd.readFlag()

		var dq int32
		if c == 0 {
			dq = dcQ
		} else {
			dq = acQ
		}
		deq := val * dq
		if txSize == tx32x32 {
			deq >>= 1
		}
		if neg {
			deq = -deq
		}

		pos := scan[c]
		coef[pos] = deq
		tokenCache[pos] = ptEnergyClass[tok]

		c++
		if c < maxEOB {
			nbs := nb[c]
			ctx = int(1+tokenCache[nbs[0]]+tokenCache[nbs[1]]) >> 1
		}
		checkEOB = true
	}

	return c
}
