// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package opus

import "errors"

// errInvalidCELTFrame is returned when CELT frame parameters are invalid.
var errInvalidCELTFrame = errors.New("opus: invalid CELT frame parameters")

// celtDecoder implements the RFC 6716 Section 4.3 48 kHz CELT decoder.
type celtDecoder struct {
	channels int

	rng uint32

	oldBandE [2][celtBands]float64
	oldLogE  [2][celtBands]float64
	oldLogE2 [2][celtBands]float64

	postfilterPeriod    int
	postfilterPeriodOld int
	postfilterGain      float64
	postfilterGainOld   float64
	postfilterTapset    int
	postfilterTapsetOld int

	overlap    [2][celtOverlap]float64
	outSyn     [2][celtCombMaxPer + celtMaxFrame]float64
	preemphMem [2]float64

	// Reusable scratch buffers for zero-allocation steady-state decoding.
	x              [2][celtMaxFrame]float64
	freq           [2][celtMaxFrame]float64
	norm           [2][celtMaxFrame]float64
	lowbandScratch [celtMaxFrame]float64
	tmp            [celtMaxFrame]float64
	iy             [celtMaxFrame]int
	imdctScratch   celtIMDCTScratch
}

// newCELTDecoder creates a CELT decoder for 1 or 2 output channels.
func newCELTDecoder(channels int) *celtDecoder {
	d := &celtDecoder{
		channels: channels,
	}
	d.reset()
	return d
}

// reset restores d to its initial clean decoder state.
func (d *celtDecoder) reset() {
	d.rng = 0
	for c := range 2 {
		for i := range celtBands {
			d.oldBandE[c][i] = 0
			d.oldLogE[c][i] = -28.0
			d.oldLogE2[c][i] = -28.0
		}
		clear(d.overlap[c][:])
		clear(d.outSyn[c][:])
		d.preemphMem[c] = 0
	}
	d.postfilterPeriod = 0
	d.postfilterPeriodOld = 0
	d.postfilterGain = 0
	d.postfilterGainOld = 0
	d.postfilterTapset = 0
	d.postfilterTapsetOld = 0
}

func celtFrameSizeToLM(frameSize int) (int, bool) {
	switch frameSize {
	case 120:
		return 0, true
	case 240:
		return 1, true
	case 480:
		return 2, true
	case 960:
		return 3, true
	default:
		return 0, false
	}
}

// decodeFrame decodes one CELT frame from rd into interleaved float32 samples in out.
func (d *celtDecoder) decodeFrame(rd *rangeDecoder, frameSize int, codedStereo bool, startBand, endBand int, out []float32) error {
	lm, ok := celtFrameSizeToLM(frameSize)
	if !ok || startBand < 0 || endBand > celtBands || startBand >= endBand {
		return errInvalidCELTFrame
	}
	if len(out) < frameSize*d.channels {
		return errInvalidCELTFrame
	}

	codedC := 1
	if codedStereo {
		codedC = 2
	}

	nbBytes := len(rd.buf)
	totalBits := nbBytes * 8
	tell := rd.tell()

	var silence bool
	if tell >= totalBits {
		silence = true
	} else if startBand == 0 && tell+16 <= totalBits {
		silence = rd.decBitLogP(15) == 1
	}

	var (
		postfilterPeriod int
		postfilterGain   float64
		postfilterTapset int
	)
	if !silence && startBand == 0 && totalBits-rd.tell() >= 16 {
		if rd.decBitLogP(1) == 1 {
			octave := int(rd.decUint(6))
			postfilterPeriod = (16 << octave) + int(rd.decRawBits(uint(4+octave))) - 1
			qg := int(rd.decRawBits(3))
			if rd.tell()+2 <= totalBits {
				postfilterTapset = rd.decICDF(celtTapsetICDF, 2)
			}
			postfilterGain = 0.09375 * float64(qg+1)
		}
	}

	tell = rd.tell()
	var isTransient bool
	if !silence && lm > 0 && tell+3 <= totalBits {
		isTransient = rd.decBitLogP(3) == 1
		tell = rd.tell()
	}

	shortBlocks := 1
	if isTransient {
		shortBlocks = 1 << lm
	}

	var intra bool
	if !silence && tell+3 <= totalBits {
		intra = rd.decBitLogP(3) == 1
	}

	if silence {
		for c := range codedC {
			for i := startBand; i < endBand; i++ {
				d.oldBandE[c][i] = -28.0
			}
			clear(d.x[c][:frameSize])
		}
	} else {
		// Coarse energy decoding.
		celtUnquantCoarseEnergy(startBand, endBand, &d.oldBandE, intra, rd, codedC, lm, nbBytes)

		// Time-frequency resolution decoding.
		var tfRes [celtBands]int
		celtDecodeTF(rd, startBand, endBand, isTransient, lm, totalBits, &tfRes)

		// Spreading mode.
		spread := 2 // SPREAD_NORMAL
		if rd.tell()+4 <= totalBits {
			spread = rd.decICDF(celtSpreadICDF, 5)
		}

		// Allocation caps and dynamic allocation boosts.
		var capArr [celtBands]int
		celtInitCaps(&capArr, lm, codedC)

		var offsets [celtBands]int
		totalBitsFrac := totalBits << celtBitRes
		var totalBoost int
		tellFrac := rd.tellFrac()
		dynallocLogP := uint(6)
		for i := startBand; i < endBand; i++ {
			width := codedC * (celtEBands[i+1] - celtEBands[i]) << lm
			quanta := min(width<<celtBitRes, max(6<<celtBitRes, width))
			dynallocLoopLogP := dynallocLogP
			var boost int
			for {
				var v int
				if tellFrac+(int(dynallocLoopLogP)<<celtBitRes) < totalBitsFrac-totalBoost && boost < capArr[i] {
					v = rd.decBitLogP(dynallocLoopLogP)
					tellFrac = rd.tellFrac()
				}
				if v == 0 {
					break
				}
				boost += quanta
				totalBoost += quanta
				dynallocLoopLogP = 1
			}
			if boost > 0 && dynallocLogP > 2 {
				dynallocLogP--
			}
			offsets[i] = boost
		}

		// Allocation trim.
		allocTrim := 5
		if tellFrac+(6<<celtBitRes) <= totalBitsFrac-totalBoost {
			allocTrim = rd.decICDF(celtTrimICDF, 7)
			tellFrac = rd.tellFrac()
		}

		// Reserve anti-collapse bit if eligible.
		bitsAvail := (totalBitsFrac - tellFrac) - 1
		var antiCollapseRsv int
		if isTransient && lm >= 2 && bitsAvail >= ((lm+2)<<celtBitRes) {
			antiCollapseRsv = 1 << celtBitRes
		}
		bitsAvail -= antiCollapseRsv

		var pulses, fineQuant, finePriority [celtBands]int
		codedBands, intensity, dualStereo, balance := celtComputeAllocation(
			startBand, endBand, bitsAvail, allocTrim,
			&offsets, &capArr, codedC, lm, rd,
			&pulses, &fineQuant, &finePriority,
		)

		// Fine energy bits.
		celtUnquantFineEnergy(startBand, endBand, &d.oldBandE, &fineQuant, rd, codedC)

		// PVQ band decoding.
		var collapseMasks [2 * celtBands]uint8
		var ySlice []float64
		if codedC == 2 {
			ySlice = d.x[1][:frameSize]
		}
		celtQuantAllBands(
			startBand, endBand,
			d.x[0][:frameSize], ySlice,
			&collapseMasks, &pulses,
			shortBlocks, spread, dualStereo, intensity,
			&tfRes, totalBitsFrac-antiCollapseRsv, balance,
			rd, lm, codedBands, &d.rng,
			&d.norm, &d.lowbandScratch, &d.iy, &d.tmp,
		)

		var antiCollapseOn int
		if antiCollapseRsv > 0 {
			antiCollapseOn = int(rd.decRawBits(1))
		}

		// Finalise fine energy with leftover bits.
		celtUnquantEnergyFinalise(startBand, endBand, &d.oldBandE, &fineQuant, &finePriority, totalBits-rd.tell(), rd, codedC)

		if antiCollapseOn != 0 {
			d.rng = celtAntiCollapse(&d.x, &collapseMasks, lm, codedC, startBand, endBand, &d.oldBandE, &d.oldLogE, &d.oldLogE2, &pulses, d.rng)
		}
	}

	// Update energy history.
	for c := range 2 {
		srcC := c
		if codedC == 1 {
			srcC = 0
		}
		for i := range celtBands {
			d.oldLogE2[c][i] = d.oldLogE[c][i]
			d.oldLogE[c][i] = d.oldBandE[srcC][i]
		}
	}

	// Denormalize, IMDCT + overlap-add, comb postfilter.
	for c := range codedC {
		celtDenormaliseBands(startBand, endBand, lm, frameSize, d.x[c][:frameSize], d.freq[c][:frameSize], &d.oldBandE[c])
		syn := d.outSyn[c][celtCombMaxPer : celtCombMaxPer+frameSize]
		celtIMDCTOverlapAdd(lm, shortBlocks, d.freq[c][:frameSize], d.overlap[c][:], syn, &d.imdctScratch)
		if startBand == 0 {
			celtCombFilter(d.outSyn[c][:], celtCombMaxPer, celtOverlap, d.postfilterPeriodOld, d.postfilterPeriod, d.postfilterGainOld, d.postfilterGain, d.postfilterTapsetOld, d.postfilterTapset)
			if frameSize > celtOverlap {
				celtCombFilter(d.outSyn[c][:], celtCombMaxPer+celtOverlap, frameSize-celtOverlap, d.postfilterPeriod, postfilterPeriod, d.postfilterGain, postfilterGain, d.postfilterTapset, postfilterTapset)
			}
		}
	}

	if frameSize > celtOverlap {
		d.postfilterPeriodOld = postfilterPeriod
		d.postfilterGainOld = postfilterGain
		d.postfilterTapsetOld = postfilterTapset
	} else {
		d.postfilterPeriodOld = d.postfilterPeriod
		d.postfilterGainOld = d.postfilterGain
		d.postfilterTapsetOld = d.postfilterTapset
	}
	d.postfilterPeriod = postfilterPeriod
	d.postfilterGain = postfilterGain
	d.postfilterTapset = postfilterTapset

	// De-emphasis and interleaved output conversion.
	const invScale = 1.0 / celtSigScale
	switch {
	case codedC == 1 && d.channels == 1:
		syn := d.outSyn[0][celtCombMaxPer : celtCombMaxPer+frameSize]
		mem := d.preemphMem[0]
		for i := range frameSize {
			v := syn[i] + celtDeemphCoef*mem
			mem = v
			out[i] = float32(v * invScale)
		}
		d.preemphMem[0] = mem

	case codedC == 2 && d.channels == 2:
		syn0 := d.outSyn[0][celtCombMaxPer : celtCombMaxPer+frameSize]
		syn1 := d.outSyn[1][celtCombMaxPer : celtCombMaxPer+frameSize]
		mem0 := d.preemphMem[0]
		mem1 := d.preemphMem[1]
		for i := range frameSize {
			v0 := syn0[i] + celtDeemphCoef*mem0
			mem0 = v0
			v1 := syn1[i] + celtDeemphCoef*mem1
			mem1 = v1
			out[2*i] = float32(v0 * invScale)
			out[2*i+1] = float32(v1 * invScale)
		}
		d.preemphMem[0] = mem0
		d.preemphMem[1] = mem1

	case codedC == 1 && d.channels == 2:
		syn := d.outSyn[0][celtCombMaxPer : celtCombMaxPer+frameSize]
		mem := d.preemphMem[0]
		for i := range frameSize {
			v := syn[i] + celtDeemphCoef*mem
			mem = v
			s := float32(v * invScale)
			out[2*i] = s
			out[2*i+1] = s
		}
		d.preemphMem[0] = mem
		d.preemphMem[1] = mem

	case codedC == 2 && d.channels == 1:
		syn0 := d.outSyn[0][celtCombMaxPer : celtCombMaxPer+frameSize]
		syn1 := d.outSyn[1][celtCombMaxPer : celtCombMaxPer+frameSize]
		mem0 := d.preemphMem[0]
		mem1 := d.preemphMem[1]
		for i := range frameSize {
			v0 := syn0[i] + celtDeemphCoef*mem0
			mem0 = v0
			v1 := syn1[i] + celtDeemphCoef*mem1
			mem1 = v1
			out[i] = float32(0.5 * (v0 + v1) * invScale)
		}
		d.preemphMem[0] = mem0
		d.preemphMem[1] = mem1
	}

	// Shift postfilter history buffer for next frame.
	for c := range codedC {
		copy(d.outSyn[c][:celtCombMaxPer], d.outSyn[c][frameSize:frameSize+celtCombMaxPer])
	}
	if codedC == 1 {
		copy(d.outSyn[1][:celtCombMaxPer], d.outSyn[0][:celtCombMaxPer])
	}

	d.rng = rd.rng
	return nil
}

// celtDecodeTF decodes per-band time-frequency resolution switches (RFC 6716 Section 4.3.2.4).
func celtDecodeTF(rd *rangeDecoder, start, end int, isTransient bool, lm, budget int, tfRes *[celtBands]int) {
	tell := rd.tell()
	logp := uint(4)
	if isTransient {
		logp = 2
	}
	tfSelectRsv := lm > 0 && tell+int(logp)+1 <= budget
	if tfSelectRsv {
		budget--
	}
	var curr int
	var tfChanged int
	for i := start; i < end; i++ {
		if tell+int(logp) <= budget {
			curr ^= rd.decBitLogP(logp)
			tell = rd.tell()
			tfChanged |= curr
		}
		tfRes[i] = curr
		if isTransient {
			logp = 4
		} else {
			logp = 5
		}
	}

	var transOff int
	if isTransient {
		transOff = 4
	}
	var tfSelect int
	if tfSelectRsv && celtTFSelectTable[lm][transOff+tfChanged] != celtTFSelectTable[lm][transOff+2+tfChanged] {
		tfSelect = rd.decBitLogP(1)
	}
	for i := start; i < end; i++ {
		tfRes[i] = celtTFSelectTable[lm][transOff+2*tfSelect+tfRes[i]]
	}
}

// celtCombFilter applies the RFC 6716 Section 4.3.7.2 pitch comb postfilter in place on buf[base:base+n],
// crossfading over celtOverlap samples with the squared CELT window.
func celtCombFilter(buf []float64, base, n, t0, t1 int, g0, g1 float64, tapset0, tapset1 int) {
	if g0 == 0 && g1 == 0 {
		return
	}
	if t0 < celtCombMinPer {
		t0 = celtCombMinPer
	}
	if t0 > celtCombMaxPer-2 {
		t0 = celtCombMaxPer - 2
	}
	if t1 < celtCombMinPer {
		t1 = celtCombMinPer
	}
	if t1 > celtCombMaxPer-2 {
		t1 = celtCombMaxPer - 2
	}

	g00 := g0 * celtPostfilterGains[tapset0][0]
	g01 := g0 * celtPostfilterGains[tapset0][1]
	g02 := g0 * celtPostfilterGains[tapset0][2]

	g10 := g1 * celtPostfilterGains[tapset1][0]
	g11 := g1 * celtPostfilterGains[tapset1][1]
	g12 := g1 * celtPostfilterGains[tapset1][2]

	overlap := min(celtOverlap, n)
	for i := range overlap {
		idx := base + i
		f := celtWindow[i] * celtWindow[i]
		omf := 1.0 - f
		x := buf[idx]
		oldTerm := g00*buf[idx-t0] + g01*(buf[idx-t0+1]+buf[idx-t0-1]) + g02*(buf[idx-t0+2]+buf[idx-t0-2])
		newTerm := g10*buf[idx-t1] + g11*(buf[idx-t1+1]+buf[idx-t1-1]) + g12*(buf[idx-t1+2]+buf[idx-t1-2])
		buf[idx] = x + omf*oldTerm + f*newTerm
	}
	if g1 == 0 {
		return
	}
	for i := overlap; i < n; i++ {
		idx := base + i
		buf[idx] += g10*buf[idx-t1] + g11*(buf[idx-t1+1]+buf[idx-t1-1]) + g12*(buf[idx-t1+2]+buf[idx-t1-2])
	}
}
