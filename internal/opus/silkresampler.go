// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package opus

const (
	silkResamplerOrderFIR12      = 8
	silkResamplerMaxBatchSizeMS  = 10
	silkResamplerMaxInKHz        = 16
	silkResamplerOutKHz          = 48
	silkResamplerOutHz           = 48000
	silkResamplerMaxBatchSamples = silkResamplerMaxInKHz * silkResamplerMaxBatchSizeMS
)

// High-quality 2x allpass upsampler coefficients (RFC 6716 / silk_resampler_up2_hq).
var silkResamplerUp2HQ0 = [3]int16{1746, 14986, 39083 - 65536}
var silkResamplerUp2HQ1 = [3]int16{6854, 25769, 55542 - 65536}

// 12-phase 8-tap symmetric fractional FIR interpolation coefficients.
var silkResamplerFracFIR12 = [12][4]int16{
	{189, -600, 617, 30567},
	{117, -159, -1070, 29704},
	{52, 221, -2392, 28276},
	{-4, 529, -3350, 26341},
	{-48, 758, -3956, 23973},
	{-80, 905, -4235, 21254},
	{-99, 972, -4222, 18278},
	{-107, 967, -3957, 15143},
	{-103, 896, -3487, 11950},
	{-91, 773, -2865, 8798},
	{-71, 611, -2143, 5784},
	{-46, 425, -1375, 2996},
}

// silkResampler upsamples 8, 12, or 16 kHz SILK PCM to 48 kHz with RFC 6716 delay alignment.
type silkResampler struct {
	sIIR        [6]int32
	sFIR        [silkResamplerOrderFIR12]int16
	delayBuf    [silkResamplerMaxInKHz]int16
	fsInKHz     int
	batchSize   int
	inputDelay  int
	invRatioQ16 int32

	// Reusable scratch buffer for zero-allocation resampling.
	buf [2*silkResamplerMaxBatchSamples + silkResamplerOrderFIR12]int16
}

// init resets r for upsampling from fsInKHz (8, 12, or 16) to 48 kHz.
func (r *silkResampler) init(fsInKHz int) {
	*r = silkResampler{}
	r.fsInKHz = fsInKHz
	r.batchSize = fsInKHz * silkResamplerMaxBatchSizeMS

	switch fsInKHz {
	case 8:
		r.inputDelay = 0
	case 12:
		r.inputDelay = 4
	case 16:
		r.inputDelay = 7
	}

	fsInHz := int32(fsInKHz * 1000)
	// Ratio of 2x-upsampled input samples to 48 kHz output samples in Q16, rounded up.
	invRatio := ((fsInHz << 15) / silkResamplerOutHz) << 2
	for silkSMULWW(invRatio, silkResamplerOutHz) < (fsInHz << 1) {
		invRatio++
	}
	r.invRatioQ16 = invRatio
}

// resample upsamples in (at fsInKHz) into out (at 48 kHz).
// len(in) must be at least fsInKHz and len(out) must be at least len(in) * 48 / fsInKHz.
func (r *silkResampler) resample(out, in []int16) {
	inLen := len(in)
	nSamples := r.fsInKHz - r.inputDelay

	copy(r.delayBuf[r.inputDelay:r.fsInKHz], in[:nSamples])
	r.iirFIR(out[:silkResamplerOutKHz], r.delayBuf[:r.fsInKHz])
	if inLen > r.fsInKHz {
		r.iirFIR(out[silkResamplerOutKHz:], in[nSamples:inLen-r.inputDelay])
	}
	copy(r.delayBuf[:r.inputDelay], in[inLen-r.inputDelay:])
}

func (r *silkResampler) iirFIR(out, in []int16) {
	copy(r.buf[:silkResamplerOrderFIR12], r.sFIR[:])
	incQ16 := r.invRatioQ16
	outPos := 0
	inPos := 0
	inLen := len(in)

	for inLen > 0 {
		n := min(inLen, r.batchSize)
		silkResamplerUp2HQ(&r.sIIR, r.buf[silkResamplerOrderFIR12:silkResamplerOrderFIR12+2*n], in[inPos:inPos+n])

		maxIndexQ16 := int32(n) << 17
		outPos = silkResamplerIIRFIRInterpol(out, outPos, r.buf[:], maxIndexQ16, incQ16)

		inPos += n
		inLen -= n
		if inLen > 0 {
			copy(r.buf[:silkResamplerOrderFIR12], r.buf[2*n:2*n+silkResamplerOrderFIR12])
		} else {
			copy(r.sFIR[:], r.buf[2*n:2*n+silkResamplerOrderFIR12])
		}
	}
}

func silkResamplerUp2HQ(s *[6]int32, out, in []int16) {
	s0, s1, s2 := s[0], s[1], s[2]
	s3, s4, s5 := s[3], s[4], s[5]
	c00, c01, c02 := silkResamplerUp2HQ0[0], silkResamplerUp2HQ0[1], silkResamplerUp2HQ0[2]
	c10, c11, c12 := silkResamplerUp2HQ1[0], silkResamplerUp2HQ1[1], silkResamplerUp2HQ1[2]

	for k, sample := range in {
		in32 := int32(sample) << 10

		// Even output sample: 3 cascaded first-order allpass sections.
		y := in32 - s0
		x := silkSMULWB(y, c00)
		out1 := s0 + x
		s0 = in32 + x

		y = out1 - s1
		x = silkSMULWB(y, c01)
		out2 := s1 + x
		s1 = out1 + x

		y = out2 - s2
		x = silkSMLAWB(y, y, c02)
		out1 = s2 + x
		s2 = out2 + x

		out[2*k] = silkSat16(silkRShiftRound(out1, 10))

		// Odd output sample: 3 cascaded first-order allpass sections.
		y = in32 - s3
		x = silkSMULWB(y, c10)
		out1 = s3 + x
		s3 = in32 + x

		y = out1 - s4
		x = silkSMULWB(y, c11)
		out2 = s4 + x
		s4 = out1 + x

		y = out2 - s5
		x = silkSMLAWB(y, y, c12)
		out1 = s5 + x
		s5 = out2 + x

		out[2*k+1] = silkSat16(silkRShiftRound(out1, 10))
	}

	s[0], s[1], s[2] = s0, s1, s2
	s[3], s[4], s[5] = s3, s4, s5
}

func silkResamplerIIRFIRInterpol(out []int16, outPos int, buf []int16, maxIndexQ16, incQ16 int32) int {
	for idxQ16 := int32(0); idxQ16 < maxIndexQ16; idxQ16 += incQ16 {
		tableIdx := silkSMULWB(idxQ16&0xffff, 12)
		base := int(idxQ16 >> 16)
		cFwd := &silkResamplerFracFIR12[tableIdx]
		cRev := &silkResamplerFracFIR12[11-tableIdx]

		resQ15 := int32(buf[base+0]) * int32(cFwd[0])
		resQ15 += int32(buf[base+1]) * int32(cFwd[1])
		resQ15 += int32(buf[base+2]) * int32(cFwd[2])
		resQ15 += int32(buf[base+3]) * int32(cFwd[3])
		resQ15 += int32(buf[base+4]) * int32(cRev[3])
		resQ15 += int32(buf[base+5]) * int32(cRev[2])
		resQ15 += int32(buf[base+6]) * int32(cRev[1])
		resQ15 += int32(buf[base+7]) * int32(cRev[0])

		out[outPos] = silkSat16(silkRShiftRound(resQ15, 15))
		outPos++
	}
	return outPos
}
