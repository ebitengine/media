// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package opus

import (
	"errors"
	"math"
	"math/bits"
)

const (
	silkMaxFramesPerPacket = 3
	silkMaxNBSubfr         = 4
	silkSubFrameLengthMS   = 5
	silkLTPMemLengthMS     = 20
	silkMaxFsKHz           = 16
	silkMaxSubFrameLength  = silkSubFrameLengthMS * silkMaxFsKHz
	silkMaxFrameLength     = silkMaxNBSubfr * silkMaxSubFrameLength // 320 samples (20 ms @ 16 kHz)
	silkMaxAPIFrameLength  = 960                                    // 20 ms @ 48 kHz
	silkMaxLPCOrder        = 16
	silkMinLPCOrder        = 10
	silkLTPOrder           = 5

	silkTypeNoVoiceActivity = 0
	silkTypeUnvoiced        = 1
	silkTypeVoiced          = 2

	silkCodeIndependently           = 0
	silkCodeIndependentlyNoLTPScale = 1
	silkCodeConditionally           = 2

	silkMinQGainDB        = 2
	silkMaxQGainDB        = 88
	silkNLevelsQGain      = 64
	silkMinDeltaGainQuant = -4
	silkMaxDeltaGainQuant = 36
	silkGainOffset        = (silkMinQGainDB*128)/6 + 16*128
	silkGainInvScaleQ16   = (65536 * (((silkMaxQGainDB - silkMinQGainDB) * 128) / 6)) / (silkNLevelsQGain - 1)

	silkQuantLevelAdjustQ10  = 80
	silkNLSFQuantMaxAmp      = 4
	silkNLSFQuantLevelAdjQ10 = 102 // int(0.1 * 1024 + 0.5)
	silkNLSFWQ               = 2

	silkPitchMinLagMS = 2
	silkPitchMaxLagMS = 18

	silkShellCodecFrameLen = 16
	silkLog2ShellFrameLen  = 4
	silkMaxNBShellBlocks   = silkMaxFrameLength / silkShellCodecFrameLen
	silkNRateLevels        = 10
	silkMaxPulses          = 16

	silkStereoQuantSubSteps = 5
	silkStereoInterpLenMS   = 8

	silkMaxLPCStabilizeIter = 16
	silkMinInvPredGainQ30   = 107374 // int(1.0 / 1e4 * (1 << 30) + 0.5)
)

var errInvalidSILKFrame = errors.New("opus: invalid SILK frame parameters")

type silkSideInfoIndices struct {
	gainsIndices    [silkMaxNBSubfr]int8
	ltpIndex        [silkMaxNBSubfr]int8
	nlsfIndices     [silkMaxLPCOrder + 1]int8
	lagIndex        int16
	contourIndex    int8
	signalType      int8
	quantOffsetType int8
	nlsfInterpQ2    int8
	perIndex        int8
	ltpScaleIndex   int8
	seed            int8
}

type silkDecoderControl struct {
	pitchL      [silkMaxNBSubfr]int
	gainsQ16    [silkMaxNBSubfr]int32
	predCoefQ12 [2][silkMaxLPCOrder]int16
	ltpCoefQ14  [silkLTPOrder * silkMaxNBSubfr]int16
	ltpScaleQ14 int16
}

type silkStereoState struct {
	predPrevQ13 [2]int32
	sSide       [2]int16
	sMid        [2]int16
}

type silkChannelState struct {
	prevGainQ16    int32
	excQ14         [silkMaxFrameLength]int32
	sLPCQ14Buf     [silkMaxLPCOrder]int32
	outBuf         [silkMaxFrameLength + 2*silkMaxSubFrameLength]int16
	lagPrev        int
	lastGainIndex  int8
	fsKHz          int
	nbSubfr        int
	frameLength    int
	subfrLength    int
	ltpMemLength   int
	lpcOrder       int
	prevNLSFQ15    [silkMaxLPCOrder]int16
	firstAfterRst  bool
	vadFlags       [silkMaxFramesPerPacket]int
	lbrrFlag       int
	lbrrFlags      [silkMaxFramesPerPacket]int
	nFramesDecoded int
	nFramesPerPkt  int

	ecPrevLagIndex   int16
	ecPrevSignalType int8

	prevSignalType int8

	nlsfCB         *silkNLSFCB
	pitchLagLowCDF []uint8
	pitchContour   []uint8

	indices   silkSideInfoIndices
	resampler silkResampler
}

func (c *silkChannelState) init() {
	*c = silkChannelState{
		firstAfterRst: true,
		prevGainQ16:   65536,
	}
}

func (c *silkChannelState) setFs(fsKHz int) {
	c.subfrLength = silkSubFrameLengthMS * fsKHz
	frameLen := c.nbSubfr * c.subfrLength

	if c.fsKHz != fsKHz {
		c.resampler.init(fsKHz)
	}

	if c.fsKHz != fsKHz || frameLen != c.frameLength {
		if fsKHz == 8 {
			if c.nbSubfr == silkMaxNBSubfr {
				c.pitchContour = silkPitchContourNBICDF[:]
			} else {
				c.pitchContour = silkPitchContour10msNBICDF[:]
			}
		} else {
			if c.nbSubfr == silkMaxNBSubfr {
				c.pitchContour = silkPitchContourICDF[:]
			} else {
				c.pitchContour = silkPitchContour10msICDF[:]
			}
		}

		if c.fsKHz != fsKHz {
			c.ltpMemLength = silkLTPMemLengthMS * fsKHz
			if fsKHz == 8 || fsKHz == 12 {
				c.lpcOrder = silkMinLPCOrder
				c.nlsfCB = &silkNLSFCBNBMB
			} else {
				c.lpcOrder = silkMaxLPCOrder
				c.nlsfCB = &silkNLSFCBWB
			}
			switch fsKHz {
			case 16:
				c.pitchLagLowCDF = silkUniform8ICDF[:]
			case 12:
				c.pitchLagLowCDF = silkUniform6ICDF[:]
			case 8:
				c.pitchLagLowCDF = silkUniform4ICDF[:]
			}
			c.firstAfterRst = true
			c.lagPrev = 100
			c.lastGainIndex = 10
			c.prevSignalType = silkTypeNoVoiceActivity
			clear(c.outBuf[:])
			clear(c.sLPCQ14Buf[:])
		}

		c.fsKHz = fsKHz
		c.frameLength = frameLen
	}
}

// silkDecoder implements the RFC 6716 Section 4.2 SILK decoder with 48 kHz resampling.
type silkDecoder struct {
	channels          int
	nChannelsAPI      int
	nChannelsInternal int
	prevDecodeOnlyMid bool

	ch     [2]silkChannelState
	stereo silkStereoState

	// Reusable scratch buffers for zero-allocation steady-state decoding.
	samplesOut1 [2][silkMaxFrameLength + 2]int16
	samplesOut2 [silkMaxAPIFrameLength]int16
	pulses      [silkMaxFrameLength]int
	sLTP        [silkMaxFrameLength]int16
	sLTPQ15     [2 * silkMaxFrameLength]int32
	resQ14      [silkMaxSubFrameLength]int32
	sLPCQ14     [silkMaxSubFrameLength + silkMaxLPCOrder]int32
}

func newSILKDecoder(channels int) *silkDecoder {
	d := &silkDecoder{
		channels: channels,
	}
	d.reset()
	return d
}

func (d *silkDecoder) reset() {
	d.nChannelsAPI = 0
	d.nChannelsInternal = 0
	d.prevDecodeOnlyMid = false
	d.stereo = silkStereoState{}
	d.ch[0].init()
	d.ch[1].init()
}

// decodePacket decodes one Opus SILK frame (10, 20, 40, or 60 ms) from rd into interleaved 48 kHz int16 samples in out.
func (d *silkDecoder) decodePacket(rd *rangeDecoder, fsInKHz, payloadMS int, codedStereo bool, out []int16) (int, error) {
	var nFramesPerPkt, nbSubfr int
	switch payloadMS {
	case 10:
		nFramesPerPkt = 1
		nbSubfr = 2
	case 20:
		nFramesPerPkt = 1
		nbSubfr = 4
	case 40:
		nFramesPerPkt = 2
		nbSubfr = 4
	case 60:
		nFramesPerPkt = 3
		nbSubfr = 4
	default:
		return 0, errInvalidSILKFrame
	}
	if fsInKHz != 8 && fsInKHz != 12 && fsInKHz != 16 {
		return 0, errInvalidSILKFrame
	}

	frameSize48k := payloadMS * 48
	if len(out) < frameSize48k*d.channels {
		return 0, errInvalidSILKFrame
	}

	nChInt := 1
	if codedStereo {
		nChInt = 2
	}

	for n := range nChInt {
		d.ch[n].nFramesDecoded = 0
	}

	if nChInt > d.nChannelsInternal {
		d.ch[1].init()
	}

	stereoToMono := nChInt == 1 && d.nChannelsInternal == 2 && fsInKHz == d.ch[0].fsKHz

	for n := range nChInt {
		d.ch[n].nFramesPerPkt = nFramesPerPkt
		d.ch[n].nbSubfr = nbSubfr
		d.ch[n].setFs(fsInKHz)
	}

	if d.channels == 2 && nChInt == 2 && (d.nChannelsAPI == 1 || d.nChannelsInternal == 1) {
		d.stereo.predPrevQ13 = [2]int32{}
		d.stereo.sSide = [2]int16{}
		d.ch[1].resampler = d.ch[0].resampler
	}
	d.nChannelsAPI = d.channels
	d.nChannelsInternal = nChInt

	// Decode header VAD and LBRR flags (RFC 6716 Sections 4.2.3 and 4.2.4).
	for n := range nChInt {
		for i := range nFramesPerPkt {
			d.ch[n].vadFlags[i] = rd.decBitLogP(1)
		}
		d.ch[n].lbrrFlag = rd.decBitLogP(1)
	}
	for n := range nChInt {
		d.ch[n].lbrrFlags = [silkMaxFramesPerPacket]int{}
		if d.ch[n].lbrrFlag != 0 {
			if nFramesPerPkt == 1 {
				d.ch[n].lbrrFlags[0] = 1
			} else {
				var icdf []uint8
				if nFramesPerPkt == 2 {
					icdf = silkLBRRFlags2ICDF[:]
				} else {
					icdf = silkLBRRFlags3ICDF[:]
				}
				sym := rd.decICDF(icdf, 8) + 1
				for i := range nFramesPerPkt {
					d.ch[n].lbrrFlags[i] = (sym >> uint(i)) & 1
				}
			}
		}
	}

	// Decode and skip any LBRR frames so rd advances to the primary SILK frame(s).
	var msPredQ13 [2]int32
	for i := range nFramesPerPkt {
		for n := range nChInt {
			if d.ch[n].lbrrFlags[i] != 0 {
				if nChInt == 2 && n == 0 {
					silkStereoDecodePred(rd, &msPredQ13)
					if d.ch[1].lbrrFlags[i] == 0 {
						_ = rd.decICDF(silkStereoOnlyCodeMidICDF[:], 8)
					}
				}
				condCoding := silkCodeIndependently
				if i > 0 && d.ch[n].lbrrFlags[i-1] != 0 {
					condCoding = silkCodeConditionally
				}
				silkDecodeIndices(&d.ch[n], rd, i, true, condCoding)
				silkDecodePulses(rd, d.pulses[:], int(d.ch[n].indices.signalType), int(d.ch[n].indices.quantOffsetType), d.ch[n].frameLength)
			}
		}
	}

	// Decode all regular 10/20 ms SILK frames in this Opus frame.
	decodedSamples := 0
	for range nFramesPerPkt {
		var decodeOnlyMid bool
		msPredQ13 = [2]int32{}
		if nChInt == 2 {
			silkStereoDecodePred(rd, &msPredQ13)
			if d.ch[1].vadFlags[d.ch[0].nFramesDecoded] == 0 {
				decodeOnlyMid = rd.decICDF(silkStereoOnlyCodeMidICDF[:], 8) != 0
			}
		}

		// Reset side channel prediction memory on first frame with side coding.
		if nChInt == 2 && !decodeOnlyMid && d.prevDecodeOnlyMid {
			clear(d.ch[1].outBuf[:])
			clear(d.ch[1].sLPCQ14Buf[:])
			d.ch[1].lagPrev = 100
			d.ch[1].lastGainIndex = 10
			d.ch[1].prevSignalType = silkTypeNoVoiceActivity
			d.ch[1].firstAfterRst = true
		}

		hasSide := !decodeOnlyMid
		var nSamplesDec int
		for n := range nChInt {
			if n == 0 || hasSide {
				frameIdx := d.ch[0].nFramesDecoded - n
				var condCoding int
				switch {
				case frameIdx <= 0:
					condCoding = silkCodeIndependently
				case n > 0 && d.prevDecodeOnlyMid:
					condCoding = silkCodeIndependentlyNoLTPScale
				default:
					condCoding = silkCodeConditionally
				}
				nSamplesDec = d.decodeOneFrame(&d.ch[n], rd, d.samplesOut1[n][2:], condCoding)
			} else {
				clear(d.samplesOut1[n][2 : 2+nSamplesDec])
			}
			d.ch[n].nFramesDecoded++
		}

		if d.channels == 2 && nChInt == 2 {
			silkStereoMSToLR(&d.stereo, d.samplesOut1[0][:], d.samplesOut1[1][:], msPredQ13, d.ch[0].fsKHz, nSamplesDec)
		} else {
			copy(d.samplesOut1[0][:2], d.stereo.sMid[:])
			copy(d.stereo.sMid[:], d.samplesOut1[0][nSamplesDec:nSamplesDec+2])
		}

		nOut48k := (nSamplesDec * 48) / d.ch[0].fsKHz
		outBase := decodedSamples * d.channels

		nResample := min(d.channels, nChInt)
		for n := range nResample {
			if d.channels == 2 {
				d.ch[n].resampler.resample(d.samplesOut2[:nOut48k], d.samplesOut1[n][1:1+nSamplesDec])
				for i := range nOut48k {
					out[outBase+2*i+n] = d.samplesOut2[i]
				}
			} else {
				d.ch[0].resampler.resample(out[outBase:outBase+nOut48k], d.samplesOut1[0][1:1+nSamplesDec])
			}
		}

		if d.channels == 2 && nChInt == 1 {
			if stereoToMono {
				d.ch[1].resampler.resample(d.samplesOut2[:nOut48k], d.samplesOut1[0][1:1+nSamplesDec])
				for i := range nOut48k {
					out[outBase+2*i+1] = d.samplesOut2[i]
				}
			} else {
				for i := range nOut48k {
					out[outBase+2*i+1] = out[outBase+2*i]
				}
			}
		}

		d.prevDecodeOnlyMid = decodeOnlyMid
		decodedSamples += nOut48k
	}

	return decodedSamples, nil
}

func (d *silkDecoder) decodeOneFrame(ch *silkChannelState, rd *rangeDecoder, out []int16, condCoding int) int {
	silkDecodeIndices(ch, rd, ch.nFramesDecoded, false, condCoding)
	silkDecodePulses(rd, d.pulses[:], int(ch.indices.signalType), int(ch.indices.quantOffsetType), ch.frameLength)

	var ctrl silkDecoderControl
	silkDecodeParameters(ch, &ctrl, condCoding)

	d.decodeCore(ch, &ctrl, out, d.pulses[:])

	ch.prevSignalType = ch.indices.signalType
	ch.firstAfterRst = false

	// Shift LTP output history buffer.
	mvLen := ch.ltpMemLength - ch.frameLength
	copy(ch.outBuf[:mvLen], ch.outBuf[ch.frameLength:ch.ltpMemLength])
	copy(ch.outBuf[mvLen:ch.ltpMemLength], out[:ch.frameLength])

	ch.lagPrev = ctrl.pitchL[ch.nbSubfr-1]
	return ch.frameLength
}

func silkStereoDecodePred(rd *rangeDecoder, predQ13 *[2]int32) {
	var ix [2][3]int
	n := rd.decICDF(silkStereoPredJointICDF[:], 8)
	ix[0][2] = n / 5
	ix[1][2] = n - 5*ix[0][2]
	for k := range 2 {
		ix[k][0] = rd.decICDF(silkUniform3ICDF[:], 8)
		ix[k][1] = rd.decICDF(silkUniform5ICDF[:], 8)
	}
	for k := range 2 {
		ix[k][0] += 3 * ix[k][2]
		lowQ13 := int32(silkStereoPredQuantQ13[ix[k][0]])
		const subStepQ16 = int16(6554) // round((0.5 / 5) * 65536)
		stepQ13 := silkSMULWB(int32(silkStereoPredQuantQ13[ix[k][0]+1])-lowQ13, subStepQ16)
		predQ13[k] = lowQ13 + int32(int16(stepQ13))*int32(2*ix[k][1]+1)
	}
	predQ13[0] -= predQ13[1]
}

func silkStereoMSToLR(state *silkStereoState, x1, x2 []int16, predQ13 [2]int32, fsKHz, frameLen int) {
	copy(x1[:2], state.sMid[:])
	copy(x2[:2], state.sSide[:])
	copy(state.sMid[:], x1[frameLen:frameLen+2])
	copy(state.sSide[:], x2[frameLen:frameLen+2])

	pred0Q13 := state.predPrevQ13[0]
	pred1Q13 := state.predPrevQ13[1]
	interpLen := silkStereoInterpLenMS * fsKHz
	denomQ16 := int32(1<<16) / int32(interpLen)
	delta0Q13 := silkRShiftRound(int32(int16(predQ13[0]-state.predPrevQ13[0]))*int32(int16(denomQ16)), 16)
	delta1Q13 := silkRShiftRound(int32(int16(predQ13[1]-state.predPrevQ13[1]))*int32(int16(denomQ16)), 16)

	for n := range interpLen {
		pred0Q13 += delta0Q13
		pred1Q13 += delta1Q13
		sum := ((int32(x1[n]) + int32(x1[n+2])) + (int32(x1[n+1]) << 1)) << 9
		sum = silkSMLAWB(int32(x2[n+1])<<8, sum, int16(pred0Q13))
		sum = silkSMLAWB(sum, int32(x1[n+1])<<11, int16(pred1Q13))
		x2[n+1] = silkSat16(silkRShiftRound(sum, 8))
	}
	pred0Q13 = predQ13[0]
	pred1Q13 = predQ13[1]
	for n := interpLen; n < frameLen; n++ {
		sum := ((int32(x1[n]) + int32(x1[n+2])) + (int32(x1[n+1]) << 1)) << 9
		sum = silkSMLAWB(int32(x2[n+1])<<8, sum, int16(pred0Q13))
		sum = silkSMLAWB(sum, int32(x1[n+1])<<11, int16(pred1Q13))
		x2[n+1] = silkSat16(silkRShiftRound(sum, 8))
	}
	state.predPrevQ13 = predQ13

	for n := range frameLen {
		m := int32(x1[n+1])
		s := int32(x2[n+1])
		x1[n+1] = silkSat16(m + s)
		x2[n+1] = silkSat16(m - s)
	}
}

func silkDecodeIndices(ch *silkChannelState, rd *rangeDecoder, frameIdx int, decodeLBRR bool, condCoding int) {
	var ix int
	if decodeLBRR || ch.vadFlags[frameIdx] != 0 {
		ix = rd.decICDF(silkTypeOffsetVADICDF[:], 8) + 2
	} else {
		ix = rd.decICDF(silkTypeOffsetNoVADICDF[:], 8)
	}
	ch.indices.signalType = int8(ix >> 1)
	ch.indices.quantOffsetType = int8(ix & 1)

	// Subframe gains.
	if condCoding == silkCodeConditionally {
		ch.indices.gainsIndices[0] = int8(rd.decICDF(silkDeltaGainICDF[:], 8))
	} else {
		msb := rd.decICDF(silkGainICDF[ch.indices.signalType][:], 8)
		lsb := rd.decICDF(silkUniform8ICDF[:], 8)
		ch.indices.gainsIndices[0] = int8((msb << 3) + lsb)
	}
	for i := 1; i < ch.nbSubfr; i++ {
		ch.indices.gainsIndices[i] = int8(rd.decICDF(silkDeltaGainICDF[:], 8))
	}

	// NLSF indices.
	cb := ch.nlsfCB
	cb1Offset := int(ch.indices.signalType>>1) * cb.nVectors
	cb1Idx := rd.decICDF(cb.cb1ICDF[cb1Offset:cb1Offset+cb.nVectors], 8)
	ch.indices.nlsfIndices[0] = int8(cb1Idx)

	var ecIx [silkMaxLPCOrder]int16
	var predQ8 [silkMaxLPCOrder]uint8
	silkNLSFUnpack(&ecIx, &predQ8, cb, cb1Idx)
	for i := range cb.order {
		v := rd.decICDF(cb.ecICDF[ecIx[i]:], 8)
		if v == 0 {
			v -= rd.decICDF(silkNLSFExtICDF[:], 8)
		} else if v == 2*silkNLSFQuantMaxAmp {
			v += rd.decICDF(silkNLSFExtICDF[:], 8)
		}
		ch.indices.nlsfIndices[i+1] = int8(v - silkNLSFQuantMaxAmp)
	}

	// NLSF interpolation factor.
	if ch.nbSubfr == silkMaxNBSubfr {
		ch.indices.nlsfInterpQ2 = int8(rd.decICDF(silkNLSFInterpolationFactorICDF[:], 8))
	} else {
		ch.indices.nlsfInterpQ2 = 4
	}

	if ch.indices.signalType == silkTypeVoiced {
		decodeAbsLag := true
		if condCoding == silkCodeConditionally && ch.ecPrevSignalType == silkTypeVoiced {
			delta := rd.decICDF(silkPitchDeltaICDF[:], 8)
			if delta > 0 {
				ch.indices.lagIndex = ch.ecPrevLagIndex + int16(delta-9)
				decodeAbsLag = false
			}
		}
		if decodeAbsLag {
			high := rd.decICDF(silkPitchLagICDF[:], 8) * (ch.fsKHz >> 1)
			low := rd.decICDF(ch.pitchLagLowCDF, 8)
			ch.indices.lagIndex = int16(high + low)
		}
		ch.ecPrevLagIndex = ch.indices.lagIndex
		ch.indices.contourIndex = int8(rd.decICDF(ch.pitchContour, 8))

		ch.indices.perIndex = int8(rd.decICDF(silkLTPPerIndexICDF[:], 8))
		for k := range ch.nbSubfr {
			ch.indices.ltpIndex[k] = int8(rd.decICDF(silkLTPGainICDFPtrs[ch.indices.perIndex], 8))
		}
		if condCoding == silkCodeIndependently {
			ch.indices.ltpScaleIndex = int8(rd.decICDF(silkLTPScaleICDF[:], 8))
		} else {
			ch.indices.ltpScaleIndex = 0
		}
	}
	ch.ecPrevSignalType = ch.indices.signalType
	ch.indices.seed = int8(rd.decICDF(silkUniform4ICDF[:], 8))
}

func silkNLSFUnpack(ecIx *[silkMaxLPCOrder]int16, predQ8 *[silkMaxLPCOrder]uint8, cb *silkNLSFCB, cb1Idx int) {
	selOff := cb1Idx * (cb.order / 2)
	for i := 0; i < cb.order; i += 2 {
		entry := cb.ecSel[selOff]
		selOff++
		ecIx[i] = int16(((entry >> 1) & 7) * (2*silkNLSFQuantMaxAmp + 1))
		predQ8[i] = cb.predQ8[i+int(entry&1)*(cb.order-1)]
		ecIx[i+1] = int16(((entry >> 5) & 7) * (2*silkNLSFQuantMaxAmp + 1))
		predQ8[i+1] = cb.predQ8[i+int((entry>>4)&1)*(cb.order-1)+1]
	}
}

func silkDecodePulses(rd *rangeDecoder, pulses []int, signalType, quantOffsetType, frameLen int) {
	rateLevel := rd.decICDF(silkRateLevelsICDF[signalType>>1][:], 8)

	iter := frameLen >> silkLog2ShellFrameLen
	if iter*silkShellCodecFrameLen < frameLen {
		iter++
	}

	var sumPulses [silkMaxNBShellBlocks]int
	var nLShifts [silkMaxNBShellBlocks]int

	cdf := silkPulsesPerBlockICDF[rateLevel][:]
	for i := range iter {
		sp := rd.decICDF(cdf, 8)
		for sp == silkMaxPulses+1 {
			nLShifts[i]++
			off := 0
			if nLShifts[i] == 10 {
				off = 1
			}
			sp = rd.decICDF(silkPulsesPerBlockICDF[silkNRateLevels-1][off:], 8)
		}
		sumPulses[i] = sp
	}

	for i := range iter {
		base := i * silkShellCodecFrameLen
		if sumPulses[i] > 0 {
			silkShellDecoder(pulses[base:base+silkShellCodecFrameLen], rd, sumPulses[i])
		} else {
			clear(pulses[base : base+silkShellCodecFrameLen])
		}
	}

	for i := range iter {
		if nLShifts[i] > 0 {
			nLS := nLShifts[i]
			base := i * silkShellCodecFrameLen
			for k := range silkShellCodecFrameLen {
				absQ := pulses[base+k]
				for range nLS {
					absQ = (absQ << 1) + rd.decICDF(silkLSBICDF[:], 8)
				}
				pulses[base+k] = absQ
			}
			sumPulses[i] |= nLS << 5
		}
	}

	silkDecodeSigns(rd, pulses, frameLen, signalType, quantOffsetType, &sumPulses)
}

func silkDecodeSplit(rd *rangeDecoder, p int, table []uint8) (int, int) {
	if p <= 0 {
		return 0, 0
	}
	c1 := rd.decICDF(table[silkShellCodeTableOffsets[p]:], 8)
	return c1, p - c1
}

func silkShellDecoder(pulses0 []int, rd *rangeDecoder, pulses4 int) {
	var pulses3 [2]int
	var pulses2 [4]int
	var pulses1 [8]int

	pulses3[0], pulses3[1] = silkDecodeSplit(rd, pulses4, silkShellCodeTable3[:])

	pulses2[0], pulses2[1] = silkDecodeSplit(rd, pulses3[0], silkShellCodeTable2[:])

	pulses1[0], pulses1[1] = silkDecodeSplit(rd, pulses2[0], silkShellCodeTable1[:])
	pulses0[0], pulses0[1] = silkDecodeSplit(rd, pulses1[0], silkShellCodeTable0[:])
	pulses0[2], pulses0[3] = silkDecodeSplit(rd, pulses1[1], silkShellCodeTable0[:])

	pulses1[2], pulses1[3] = silkDecodeSplit(rd, pulses2[1], silkShellCodeTable1[:])
	pulses0[4], pulses0[5] = silkDecodeSplit(rd, pulses1[2], silkShellCodeTable0[:])
	pulses0[6], pulses0[7] = silkDecodeSplit(rd, pulses1[3], silkShellCodeTable0[:])

	pulses2[2], pulses2[3] = silkDecodeSplit(rd, pulses3[1], silkShellCodeTable2[:])

	pulses1[4], pulses1[5] = silkDecodeSplit(rd, pulses2[2], silkShellCodeTable1[:])
	pulses0[8], pulses0[9] = silkDecodeSplit(rd, pulses1[4], silkShellCodeTable0[:])
	pulses0[10], pulses0[11] = silkDecodeSplit(rd, pulses1[5], silkShellCodeTable0[:])

	pulses1[6], pulses1[7] = silkDecodeSplit(rd, pulses2[3], silkShellCodeTable1[:])
	pulses0[12], pulses0[13] = silkDecodeSplit(rd, pulses1[6], silkShellCodeTable0[:])
	pulses0[14], pulses0[15] = silkDecodeSplit(rd, pulses1[7], silkShellCodeTable0[:])
}

func silkDecodeSigns(rd *rangeDecoder, pulses []int, length, signalType, quantOffsetType int, sumPulses *[silkMaxNBShellBlocks]int) {
	var icdf [2]uint8
	baseIdx := 7 * (quantOffsetType + (signalType << 1))
	nBlocks := (length + silkShellCodecFrameLen/2) >> silkLog2ShellFrameLen
	for i := range nBlocks {
		p := sumPulses[i]
		if p > 0 {
			icdf[0] = silkSignICDF[baseIdx+min(p&0x1f, 6)]
			off := i * silkShellCodecFrameLen
			for j := range silkShellCodecFrameLen {
				if pulses[off+j] > 0 {
					if rd.decICDF(icdf[:], 8) == 0 {
						pulses[off+j] = -pulses[off+j]
					}
				}
			}
		}
	}
}

func silkDecodeParameters(ch *silkChannelState, ctrl *silkDecoderControl, condCoding int) {
	silkGainsDequant(&ctrl.gainsQ16, &ch.indices.gainsIndices, &ch.lastGainIndex, condCoding == silkCodeConditionally, ch.nbSubfr)

	var nlsfQ15 [silkMaxLPCOrder]int16
	var nlsf0Q15 [silkMaxLPCOrder]int16
	silkNLSFDecode(nlsfQ15[:ch.lpcOrder], ch.indices.nlsfIndices[:], ch.nlsfCB)
	silkNLSF2A(ctrl.predCoefQ12[1][:ch.lpcOrder], nlsfQ15[:ch.lpcOrder], ch.lpcOrder)

	if ch.firstAfterRst {
		ch.indices.nlsfInterpQ2 = 4
	}

	if ch.indices.nlsfInterpQ2 < 4 {
		interp := int32(ch.indices.nlsfInterpQ2)
		for i := range ch.lpcOrder {
			nlsf0Q15[i] = ch.prevNLSFQ15[i] + int16((interp*int32(nlsfQ15[i]-ch.prevNLSFQ15[i]))>>2)
		}
		silkNLSF2A(ctrl.predCoefQ12[0][:ch.lpcOrder], nlsf0Q15[:ch.lpcOrder], ch.lpcOrder)
	} else {
		copy(ctrl.predCoefQ12[0][:ch.lpcOrder], ctrl.predCoefQ12[1][:ch.lpcOrder])
	}
	copy(ch.prevNLSFQ15[:ch.lpcOrder], nlsfQ15[:ch.lpcOrder])

	if ch.indices.signalType == silkTypeVoiced {
		silkDecodePitch(ch.indices.lagIndex, ch.indices.contourIndex, ctrl.pitchL[:ch.nbSubfr], ch.fsKHz, ch.nbSubfr)
		cbk := silkLTPGainVQPtrs[ch.indices.perIndex]
		for k := range ch.nbSubfr {
			ix := int(ch.indices.ltpIndex[k])
			for i := range silkLTPOrder {
				ctrl.ltpCoefQ14[k*silkLTPOrder+i] = int16(cbk[ix][i]) << 7
			}
		}
		ctrl.ltpScaleQ14 = silkLTPScalesQ14[ch.indices.ltpScaleIndex]
	} else {
		clear(ctrl.pitchL[:])
		clear(ctrl.ltpCoefQ14[:])
		ch.indices.perIndex = 0
		ctrl.ltpScaleQ14 = 0
	}
}

func silkGainsDequant(gainQ16 *[silkMaxNBSubfr]int32, ind *[silkMaxNBSubfr]int8, prevInd *int8, conditional bool, nbSubfr int) {
	for k := range nbSubfr {
		if k == 0 && !conditional {
			*prevInd = int8(max(int(ind[k]), int(*prevInd)-16))
		} else {
			indTmp := int(ind[k]) + silkMinDeltaGainQuant
			doubleStepThresh := 2*silkMaxDeltaGainQuant - silkNLevelsQGain + int(*prevInd)
			if indTmp > doubleStepThresh {
				*prevInd = int8(int(*prevInd) + (indTmp << 1) - doubleStepThresh)
			} else {
				*prevInd = int8(int(*prevInd) + indTmp)
			}
		}
		*prevInd = int8(min(max(int(*prevInd), 0), silkNLevelsQGain-1))
		logVal := min(silkSMULWB(silkGainInvScaleQ16, int16(*prevInd))+silkGainOffset, 3967)
		gainQ16[k] = silkLog2Lin(logVal)
	}
}

func silkNLSFDecode(nlsfQ15 []int16, indices []int8, cb *silkNLSFCB) {
	order := cb.order
	cb1Idx := int(indices[0])
	base := cb1Idx * order
	for i := range order {
		nlsfQ15[i] = int16(cb.cb1NLSFQ8[base+i]) << 7
	}

	var ecIx [silkMaxLPCOrder]int16
	var predQ8 [silkMaxLPCOrder]uint8
	silkNLSFUnpack(&ecIx, &predQ8, cb, cb1Idx)

	var resQ10 [silkMaxLPCOrder]int16
	var outQ10 int32
	for i := order - 1; i >= 0; i-- {
		predQ10 := (int32(int16(outQ10)) * int32(predQ8[i])) >> 8
		outQ10 = int32(indices[i+1]) << 10
		if outQ10 > 0 {
			outQ10 -= silkNLSFQuantLevelAdjQ10
		} else if outQ10 < 0 {
			outQ10 += silkNLSFQuantLevelAdjQ10
		}
		outQ10 = silkSMLAWB(predQ10, outQ10, int16(cb.quantStepSizeQ16))
		resQ10[i] = int16(outQ10)
	}

	var wQW [silkMaxLPCOrder]int16
	silkNLSFVQWeightsLaroia(wQW[:order], nlsfQ15[:order], order)

	for i := range order {
		wQ9 := silkSqrtApprox(int32(wQW[i]) << (18 - silkNLSFWQ))
		tmp := int32(nlsfQ15[i]) + (int32(resQ10[i])<<14)/wQ9
		nlsfQ15[i] = int16(min(max(tmp, 0), 32767))
	}

	silkNLSFStabilize(nlsfQ15[:order], cb.deltaMinQ15, order)
}

func silkNLSFVQWeightsLaroia(wOut, nlsfQ15 []int16, d int) {
	const num = int32(1 << (15 + silkNLSFWQ))
	tmp1 := num / max(int32(nlsfQ15[0]), 1)
	tmp2 := num / max(int32(nlsfQ15[1])-int32(nlsfQ15[0]), 1)
	wOut[0] = int16(min(tmp1+tmp2, math.MaxInt16))

	for k := 1; k < d-1; k += 2 {
		tmp1 = num / max(int32(nlsfQ15[k+1])-int32(nlsfQ15[k]), 1)
		wOut[k] = int16(min(tmp1+tmp2, math.MaxInt16))

		tmp2 = num / max(int32(nlsfQ15[k+2])-int32(nlsfQ15[k+1]), 1)
		wOut[k+1] = int16(min(tmp1+tmp2, math.MaxInt16))
	}

	tmp1 = num / max(int32(1<<15)-int32(nlsfQ15[d-1]), 1)
	wOut[d-1] = int16(min(tmp1+tmp2, math.MaxInt16))
}

func silkNLSFStabilize(nlsfQ15 []int16, deltaMinQ15 []int16, l int) {
	const maxLoops = 20
	for range maxLoops {
		minDiff := int32(nlsfQ15[0]) - int32(deltaMinQ15[0])
		idx := 0
		for i := 1; i < l; i++ {
			diff := int32(nlsfQ15[i]) - (int32(nlsfQ15[i-1]) + int32(deltaMinQ15[i]))
			if diff < minDiff {
				minDiff = diff
				idx = i
			}
		}
		diffLast := int32(1<<15) - (int32(nlsfQ15[l-1]) + int32(deltaMinQ15[l]))
		if diffLast < minDiff {
			minDiff = diffLast
			idx = l
		}

		if minDiff >= 0 {
			return
		}

		switch idx {
		case 0:
			nlsfQ15[0] = deltaMinQ15[0]
		case l:
			nlsfQ15[l-1] = int16((1 << 15) - int32(deltaMinQ15[l]))
		default:
			var minCenter int32
			for k := range idx {
				minCenter += int32(deltaMinQ15[k])
			}
			minCenter += int32(deltaMinQ15[idx]) >> 1

			maxCenter := int32(1 << 15)
			for k := l; k > idx; k-- {
				maxCenter -= int32(deltaMinQ15[k])
			}
			maxCenter -= int32(deltaMinQ15[idx]) >> 1

			avg := silkRShiftRound(int32(nlsfQ15[idx-1])+int32(nlsfQ15[idx]), 1)
			center := int16(min(max(avg, minCenter), maxCenter))
			nlsfQ15[idx-1] = center - (deltaMinQ15[idx] >> 1)
			nlsfQ15[idx] = nlsfQ15[idx-1] + deltaMinQ15[idx]
		}
	}

	// Fallback insertion sort + bidirectional clamp.
	for i := 1; i < l; i++ {
		val := nlsfQ15[i]
		j := i - 1
		for j >= 0 && nlsfQ15[j] > val {
			nlsfQ15[j+1] = nlsfQ15[j]
			j--
		}
		nlsfQ15[j+1] = val
	}
	if nlsfQ15[0] < deltaMinQ15[0] {
		nlsfQ15[0] = deltaMinQ15[0]
	}
	for i := 1; i < l; i++ {
		if v := nlsfQ15[i-1] + deltaMinQ15[i]; nlsfQ15[i] < v {
			nlsfQ15[i] = v
		}
	}
	if hi := int16((1 << 15) - int32(deltaMinQ15[l])); nlsfQ15[l-1] > hi {
		nlsfQ15[l-1] = hi
	}
	for i := l - 2; i >= 0; i-- {
		if v := nlsfQ15[i+1] - deltaMinQ15[i+1]; nlsfQ15[i] > v {
			nlsfQ15[i] = v
		}
	}
}

var (
	silkNLSFOrdering16 = [16]uint8{0, 15, 8, 7, 4, 11, 12, 3, 2, 13, 10, 5, 6, 9, 14, 1}
	silkNLSFOrdering10 = [10]uint8{0, 9, 6, 3, 4, 5, 8, 1, 2, 7}
)

func silkNLSF2AFindPoly(out []int32, cLSF []int32, dd int) {
	const qa = 16
	out[0] = 1 << qa
	out[1] = -cLSF[0]
	for k := 1; k < dd; k++ {
		ftmp := cLSF[2*k]
		out[k+1] = (out[k-1] << 1) - int32(silkRShiftRound64(int64(ftmp)*int64(out[k]), qa))
		for n := k; n > 1; n-- {
			out[n] += out[n-2] - int32(silkRShiftRound64(int64(ftmp)*int64(out[n-1]), qa))
		}
		out[1] -= ftmp
	}
}

func silkNLSF2A(aQ12 []int16, nlsf []int16, d int) {
	const qa = 16
	var ordering []uint8
	if d == 16 {
		ordering = silkNLSFOrdering16[:]
	} else {
		ordering = silkNLSFOrdering10[:]
	}

	var cosLSF [silkMaxLPCOrder]int32
	for k := range d {
		fInt := int(nlsf[k] >> 8)
		fFrac := int32(nlsf[k]) - int32(fInt<<8)
		cosVal := int32(silkLSFCosTabFixQ12[fInt])
		delta := int32(silkLSFCosTabFixQ12[fInt+1]) - cosVal
		cosLSF[ordering[k]] = silkRShiftRound((cosVal<<8)+delta*fFrac, 20-qa)
	}

	dd := d >> 1
	var p [silkMaxLPCOrder/2 + 1]int32
	var q [silkMaxLPCOrder/2 + 1]int32
	silkNLSF2AFindPoly(p[:], cosLSF[0:], dd)
	silkNLSF2AFindPoly(q[:], cosLSF[1:], dd)

	var a32 [silkMaxLPCOrder]int32
	for k := range dd {
		pTmp := p[k+1] + p[k]
		qTmp := q[k+1] - q[k]
		a32[k] = -qTmp - pTmp
		a32[d-k-1] = qTmp - pTmp
	}

	// Limit maximum coefficient magnitude so coefficients fit in int16.
	iter := 0
	for ; iter < 10; iter++ {
		var maxAbs int32
		idx := 0
		for k := range d {
			v := silkAbs32(a32[k])
			if v > maxAbs {
				maxAbs = v
				idx = k
			}
		}
		maxAbs = silkRShiftRound(maxAbs, qa+1-12)
		if maxAbs > math.MaxInt16 {
			maxAbs = min(maxAbs, 163838)
			const scBaseQ16 = int32(65470) // round(0.999 * 65536)
			scQ16 := scBaseQ16 - ((maxAbs-math.MaxInt16)<<14)/((maxAbs*int32(idx+1))>>2)
			silkBWExpander32(a32[:d], scQ16)
		} else {
			break
		}
	}

	if iter == 10 {
		for k := range d {
			aQ12[k] = silkSat16(silkRShiftRound(a32[k], qa+1-12))
			a32[k] = int32(aQ12[k]) << (qa + 1 - 12)
		}
	} else {
		for k := range d {
			aQ12[k] = int16(silkRShiftRound(a32[k], qa+1-12))
		}
	}

	for i := range silkMaxLPCStabilizeIter {
		if silkLPCInversePredGain(aQ12[:d], d) < silkMinInvPredGainQ30 {
			silkBWExpander32(a32[:d], 65536-(int32(2)<<uint(i)))
			for k := range d {
				aQ12[k] = int16(silkRShiftRound(a32[k], qa+1-12))
			}
		} else {
			break
		}
	}
}

func silkBWExpander32(ar []int32, chirpQ16 int32) {
	chirpMinusOneQ16 := chirpQ16 - 65536
	for i := 0; i < len(ar)-1; i++ {
		ar[i] = silkSMULWW(chirpQ16, ar[i])
		chirpQ16 += silkRShiftRound(chirpQ16*chirpMinusOneQ16, 16)
	}
	ar[len(ar)-1] = silkSMULWW(chirpQ16, ar[len(ar)-1])
}

func silkLPCInversePredGain(aQ12 []int16, order int) int32 {
	const (
		qa     = 24
		aLimit = int32(16773022) // round(0.99975 * (1 << 24))
	)
	var aQA [2][silkMaxLPCOrder]int32
	aNew := &aQA[order&1]
	var dcResp int32
	for k := range order {
		dcResp += int32(aQ12[k])
		aNew[k] = int32(aQ12[k]) << (qa - 12)
	}
	if dcResp >= 4096 {
		return 0
	}

	invGainQ30 := int32(1 << 30)
	for k := order - 1; k > 0; k-- {
		if aNew[k] > aLimit || aNew[k] < -aLimit {
			return 0
		}
		rcQ31 := -(aNew[k] << (31 - qa))
		rcMult1Q30 := int32(1<<30) - silkSMMUL(rcQ31, rcQ31)
		mult2Q := 32 - silkCLZ32(silkAbs32(rcMult1Q30))
		rcMult2 := silkInverse32VarQ(rcMult1Q30, mult2Q+30)
		invGainQ30 = silkSMMUL(invGainQ30, rcMult1Q30) << 2

		aOld := aNew
		aNew = &aQA[k&1]
		for n := range k {
			tmpQA := aOld[n] - int32(silkRShiftRound64(int64(aOld[k-n-1])*int64(rcQ31), 31))
			aNew[n] = int32(silkRShiftRound64(int64(tmpQA)*int64(rcMult2), uint(mult2Q)))
		}
	}

	if aNew[0] > aLimit || aNew[0] < -aLimit {
		return 0
	}
	rcQ31 := -(aNew[0] << (31 - qa))
	rcMult1Q30 := int32(1<<30) - silkSMMUL(rcQ31, rcQ31)
	return silkSMMUL(invGainQ30, rcMult1Q30) << 2
}

func silkDecodePitch(lagIndex int16, contourIndex int8, pitchLags []int, fsKHz, nbSubfr int) {
	minLag := silkPitchMinLagMS * fsKHz
	maxLag := silkPitchMaxLagMS * fsKHz
	lag := minLag + int(lagIndex)
	ci := int(contourIndex)

	for k := range nbSubfr {
		var delta int
		if fsKHz == 8 {
			if nbSubfr == silkMaxNBSubfr {
				delta = int(silkCBLagsStage2[k][ci])
			} else {
				delta = int(silkCBLagsStage2_10ms[k][ci])
			}
		} else {
			if nbSubfr == silkMaxNBSubfr {
				delta = int(silkCBLagsStage3[k][ci])
			} else {
				delta = int(silkCBLagsStage3_10ms[k][ci])
			}
		}
		pitchLags[k] = min(max(lag+delta, minLag), maxLag)
	}
}

func silkLPCAnalysisFilter(out, in, b []int16, length, d int) {
	for ix := d; ix < length; ix++ {
		outQ12 := int32(in[ix-1]) * int32(b[0])
		outQ12 += int32(in[ix-2]) * int32(b[1])
		outQ12 += int32(in[ix-3]) * int32(b[2])
		outQ12 += int32(in[ix-4]) * int32(b[3])
		outQ12 += int32(in[ix-5]) * int32(b[4])
		outQ12 += int32(in[ix-6]) * int32(b[5])
		for j := 6; j < d; j += 2 {
			outQ12 += int32(in[ix-1-j]) * int32(b[j])
			outQ12 += int32(in[ix-2-j]) * int32(b[j+1])
		}
		outQ12 = (int32(in[ix]) << 12) - outQ12
		out[ix] = silkSat16(silkRShiftRound(outQ12, 12))
	}
	clear(out[:d])
}

func (d *silkDecoder) decodeCore(ch *silkChannelState, ctrl *silkDecoderControl, xq []int16, pulses []int) {
	offsetQ10 := int32(silkQuantizationOffsetsQ10[ch.indices.signalType>>1][ch.indices.quantOffsetType])
	nlsfInterp := ch.indices.nlsfInterpQ2 < 4

	// Excitation dequantization with PRNG dither.
	randSeed := int32(ch.indices.seed)
	for i := range ch.frameLength {
		randSeed = silkRand(randSeed)
		exc := int32(pulses[i]) << 14
		if exc > 0 {
			exc -= silkQuantLevelAdjustQ10 << 4
		} else if exc < 0 {
			exc += silkQuantLevelAdjustQ10 << 4
		}
		exc += offsetQ10 << 4
		if randSeed < 0 {
			exc = -exc
		}
		ch.excQ14[i] = exc
		randSeed += int32(pulses[i])
	}

	sLPC := d.sLPCQ14[:]
	copy(sLPC[:silkMaxLPCOrder], ch.sLPCQ14Buf[:])

	sLTPBufIdx := ch.ltpMemLength
	var lag int

	for k := range ch.nbSubfr {
		aQ12 := ctrl.predCoefQ12[k>>1][:ch.lpcOrder]
		bQ14 := ctrl.ltpCoefQ14[k*silkLTPOrder : (k+1)*silkLTPOrder]
		sigType := ch.indices.signalType

		gainQ16 := ctrl.gainsQ16[k]
		gainQ10 := gainQ16 >> 6
		invGainQ31 := silkInverse32VarQ(gainQ16, 47)

		var gainAdjQ16 int32 = 1 << 16
		if gainQ16 != ch.prevGainQ16 {
			gainAdjQ16 = silkDiv32VarQ(ch.prevGainQ16, gainQ16, 16)
			for i := range silkMaxLPCOrder {
				sLPC[i] = silkSMULWW(gainAdjQ16, sLPC[i])
			}
		}
		ch.prevGainQ16 = gainQ16

		if sigType == silkTypeVoiced {
			lag = ctrl.pitchL[k]
			if k == 0 || (k == 2 && nlsfInterp) {
				startIdx := ch.ltpMemLength - lag - ch.lpcOrder - silkLTPOrder/2
				if k == 2 {
					copy(ch.outBuf[ch.ltpMemLength:ch.ltpMemLength+2*ch.subfrLength], xq[:2*ch.subfrLength])
				}
				silkLPCAnalysisFilter(
					d.sLTP[startIdx:ch.ltpMemLength],
					ch.outBuf[startIdx+k*ch.subfrLength:ch.ltpMemLength+k*ch.subfrLength],
					aQ12,
					ch.ltpMemLength-startIdx,
					ch.lpcOrder,
				)
				if k == 0 {
					invGainQ31 = silkSMULWB(invGainQ31, ctrl.ltpScaleQ14) << 2
				}
				for i := range lag + silkLTPOrder/2 {
					d.sLTPQ15[sLTPBufIdx-i-1] = silkSMULWB(invGainQ31, d.sLTP[ch.ltpMemLength-i-1])
				}
			} else if gainAdjQ16 != 1<<16 {
				for i := range lag + silkLTPOrder/2 {
					d.sLTPQ15[sLTPBufIdx-i-1] = silkSMULWW(gainAdjQ16, d.sLTPQ15[sLTPBufIdx-i-1])
				}
			}
		}

		pExc := ch.excQ14[k*ch.subfrLength : (k+1)*ch.subfrLength]
		var presQ14 []int32
		if sigType == silkTypeVoiced {
			presQ14 = d.resQ14[:ch.subfrLength]
			predIdx := sLTPBufIdx - lag + silkLTPOrder/2
			for i := range ch.subfrLength {
				ltpPredQ13 := int32(2)
				ltpPredQ13 = silkSMLAWB(ltpPredQ13, d.sLTPQ15[predIdx], bQ14[0])
				ltpPredQ13 = silkSMLAWB(ltpPredQ13, d.sLTPQ15[predIdx-1], bQ14[1])
				ltpPredQ13 = silkSMLAWB(ltpPredQ13, d.sLTPQ15[predIdx-2], bQ14[2])
				ltpPredQ13 = silkSMLAWB(ltpPredQ13, d.sLTPQ15[predIdx-3], bQ14[3])
				ltpPredQ13 = silkSMLAWB(ltpPredQ13, d.sLTPQ15[predIdx-4], bQ14[4])
				predIdx++

				presQ14[i] = pExc[i] + (ltpPredQ13 << 1)
				d.sLTPQ15[sLTPBufIdx] = presQ14[i] << 1
				sLTPBufIdx++
			}
		} else {
			presQ14 = pExc
		}

		pxq := xq[k*ch.subfrLength : (k+1)*ch.subfrLength]
		for i := range ch.subfrLength {
			base := silkMaxLPCOrder + i
			lpcPredQ10 := int32(ch.lpcOrder >> 1)
			lpcPredQ10 = silkSMLAWB(lpcPredQ10, sLPC[base-1], aQ12[0])
			lpcPredQ10 = silkSMLAWB(lpcPredQ10, sLPC[base-2], aQ12[1])
			lpcPredQ10 = silkSMLAWB(lpcPredQ10, sLPC[base-3], aQ12[2])
			lpcPredQ10 = silkSMLAWB(lpcPredQ10, sLPC[base-4], aQ12[3])
			lpcPredQ10 = silkSMLAWB(lpcPredQ10, sLPC[base-5], aQ12[4])
			lpcPredQ10 = silkSMLAWB(lpcPredQ10, sLPC[base-6], aQ12[5])
			lpcPredQ10 = silkSMLAWB(lpcPredQ10, sLPC[base-7], aQ12[6])
			lpcPredQ10 = silkSMLAWB(lpcPredQ10, sLPC[base-8], aQ12[7])
			lpcPredQ10 = silkSMLAWB(lpcPredQ10, sLPC[base-9], aQ12[8])
			lpcPredQ10 = silkSMLAWB(lpcPredQ10, sLPC[base-10], aQ12[9])
			if ch.lpcOrder == 16 {
				lpcPredQ10 = silkSMLAWB(lpcPredQ10, sLPC[base-11], aQ12[10])
				lpcPredQ10 = silkSMLAWB(lpcPredQ10, sLPC[base-12], aQ12[11])
				lpcPredQ10 = silkSMLAWB(lpcPredQ10, sLPC[base-13], aQ12[12])
				lpcPredQ10 = silkSMLAWB(lpcPredQ10, sLPC[base-14], aQ12[13])
				lpcPredQ10 = silkSMLAWB(lpcPredQ10, sLPC[base-15], aQ12[14])
				lpcPredQ10 = silkSMLAWB(lpcPredQ10, sLPC[base-16], aQ12[15])
			}

			sLPC[base] = presQ14[i] + (lpcPredQ10 << 4)
			pxq[i] = silkSat16(silkRShiftRound(silkSMULWW(sLPC[base], gainQ10), 8))
		}

		copy(sLPC[:silkMaxLPCOrder], sLPC[ch.subfrLength:ch.subfrLength+silkMaxLPCOrder])
	}

	copy(ch.sLPCQ14Buf[:], sLPC[:silkMaxLPCOrder])
}

// Fixed-point math helpers matching RFC 6716 / SILK SigProc_FIX.

func silkSMULWB(a32 int32, b16 int16) int32 {
	return int32((int64(a32) * int64(b16)) >> 16)
}

func silkSMLAWB(acc, a32 int32, b16 int16) int32 {
	return acc + int32((int64(a32)*int64(b16))>>16)
}

func silkSMULWW(a32, b32 int32) int32 {
	return int32((int64(a32) * int64(b32)) >> 16)
}

func silkSMLAWW(acc, a32, b32 int32) int32 {
	return acc + int32((int64(a32)*int64(b32))>>16)
}

func silkSMMUL(a32, b32 int32) int32 {
	return int32((int64(a32) * int64(b32)) >> 32)
}

func silkRShiftRound(a int32, shift uint) int32 {
	if shift == 1 {
		return (a >> 1) + (a & 1)
	}
	return ((a >> (shift - 1)) + 1) >> 1
}

func silkRShiftRound64(a int64, shift uint) int64 {
	if shift == 1 {
		return (a >> 1) + (a & 1)
	}
	return ((a >> (shift - 1)) + 1) >> 1
}

func silkSat16(a int32) int16 {
	if a > math.MaxInt16 {
		return math.MaxInt16
	}
	if a < math.MinInt16 {
		return math.MinInt16
	}
	return int16(a)
}

func silkLShiftSat32(a int32, shift uint) int32 {
	if shift >= 32 {
		if a > 0 {
			return math.MaxInt32
		}
		if a < 0 {
			return math.MinInt32
		}
		return 0
	}
	v := int64(a) << shift
	if v > math.MaxInt32 {
		return math.MaxInt32
	}
	if v < math.MinInt32 {
		return math.MinInt32
	}
	return int32(v)
}

func silkAbs32(a int32) int32 {
	if a < 0 {
		if a == math.MinInt32 {
			return math.MaxInt32
		}
		return -a
	}
	return a
}

func silkCLZ32(in int32) int {
	return bits.LeadingZeros32(uint32(in))
}

func silkSqrtApprox(x int32) int32 {
	if x <= 0 {
		return 0
	}
	lz := silkCLZ32(x)
	fracQ7 := int32(bits.RotateLeft32(uint32(x), -(24-lz)) & 0x7f)
	var y int32
	if lz&1 != 0 {
		y = 32768
	} else {
		y = 46214
	}
	y >>= uint(lz >> 1)
	return silkSMLAWB(y, y, int16(213*fracQ7))
}

func silkDiv32VarQ(a32, b32 int32, qRes int) int32 {
	if a32 == 0 || b32 == 0 {
		return 0
	}
	aHeadrm := silkCLZ32(silkAbs32(a32)) - 1
	aNrm := a32 << uint(aHeadrm)
	bHeadrm := silkCLZ32(silkAbs32(b32)) - 1
	bNrm := b32 << uint(bHeadrm)

	bInv := (math.MaxInt32 >> 2) / (bNrm >> 16)
	res := silkSMULWB(aNrm, int16(bInv))
	aNrm -= silkSMMUL(bNrm, res) << 3
	res = silkSMLAWB(res, aNrm, int16(bInv))

	lshift := 29 + aHeadrm - bHeadrm - qRes
	if lshift < 0 {
		return silkLShiftSat32(res, uint(-lshift))
	}
	if lshift < 32 {
		return res >> uint(lshift)
	}
	return 0
}

func silkInverse32VarQ(b32 int32, qRes int) int32 {
	if b32 == 0 {
		return 0
	}
	bHeadrm := silkCLZ32(silkAbs32(b32)) - 1
	bNrm := b32 << uint(bHeadrm)
	bInv := (math.MaxInt32 >> 2) / (bNrm >> 16)
	res := bInv << 16
	errQ32 := ((int32(1) << 29) - silkSMULWB(bNrm, int16(bInv))) << 3
	res = silkSMLAWW(res, errQ32, bInv)

	lshift := 61 - bHeadrm - qRes
	if lshift <= 0 {
		return silkLShiftSat32(res, uint(-lshift))
	}
	if lshift < 32 {
		return res >> uint(lshift)
	}
	return 0
}

func silkLog2Lin(inLogQ7 int32) int32 {
	if inLogQ7 < 0 {
		return 0
	}
	out := int32(1) << uint(inLogQ7>>7)
	fracQ7 := inLogQ7 & 0x7f
	poly := silkSMLAWB(fracQ7, fracQ7*(128-fracQ7), -174)
	if inLogQ7 < 2048 {
		return out + ((out * poly) >> 7)
	}
	return out + (out>>7)*poly
}

func silkRand(seed int32) int32 {
	return int32(907633515 + int64(seed)*196314165)
}
