// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package opus

import (
	"math"
	"math/bits"
)

// celtLog2FracTable holds ceil(log2(i+1) * 8) for i = 0..23 (RFC 6716 Section 4.3.3).
var celtLog2FracTable = [24]uint8{
	0, 8, 13, 16, 19, 21, 23, 24,
	26, 27, 28, 29, 30, 31, 32, 32,
	33, 34, 34, 35, 36, 36, 37, 37,
}

// celtExp2Table8 holds round(16384 * 2^(i/8)) for i = 0..7.
var celtExp2Table8 = [8]int{
	16384, 17866, 19483, 21247, 23170, 25267, 27554, 30048,
}

// celtOrderyTable holds the Hadamard/Haar reordering indices for stride = 2, 4, 8, 16 (RFC 6716 Section 4.3.4).
var celtOrderyTable = [30]int{
	1, 0,
	3, 0, 2, 1,
	7, 0, 4, 3, 6, 1, 5, 2,
	15, 0, 8, 7, 12, 3, 11, 4, 14, 1, 9, 6, 13, 2, 10, 5,
}

var celtSpreadFactor = [3]int{15, 10, 5}

// celtPRNG advances the RFC 6716 Section 4.3.4.5 linear congruential generator.
func celtPRNG(seed uint32) uint32 {
	return seed*1664525 + 1013904223
}

// celtISqrt32 computes floor(sqrt(val)) for uint32 matching libopus isqrt32.
func celtISqrt32(val uint32) uint32 {
	var b, g uint32
	bshift := (bits.Len32(val) - 1) >> 1
	if bshift < 0 {
		return 0
	}
	b = 1 << bshift
	for bshift >= 0 {
		t := ((g << 1) + b) << bshift
		if t <= val {
			g += b
			val -= t
		}
		b >>= 1
		bshift--
	}
	return g
}

// celtFracMul16 computes (16384 + a*b) >> 15 matching libopus FRAC_MUL16.
func celtFracMul16(a, b int) int {
	return (16384 + a*b) >> 15
}

// celtBitexactCos computes round(32767 * cos(pi/2 * x / 16384)) matching libopus bitexact_cos.
func celtBitexactCos(x int) int {
	tmp := (4096 + x*x) >> 13
	x2 := tmp
	x2 = (32767 - x2) + celtFracMul16(x2, -7651+celtFracMul16(x2, 8277+celtFracMul16(-626, x2)))
	return 1 + x2
}

// celtBitexactLog2Tan computes log2(isin / icos) in Q11 matching libopus bitexact_log2tan.
func celtBitexactLog2Tan(isin, icos int) int {
	lc := bits.Len32(uint32(icos))
	ls := bits.Len32(uint32(isin))
	if lc <= 15 {
		icos <<= 15 - lc
	} else {
		icos >>= lc - 15
	}
	if ls <= 15 {
		isin <<= 15 - ls
	} else {
		isin >>= ls - 15
	}
	return (ls-lc)*(1<<11) +
		celtFracMul16(isin, celtFracMul16(isin, -2597)+7932) -
		celtFracMul16(icos, celtFracMul16(icos, -2597)+7932)
}

// celtInitCaps computes the per-band bit caps for (lm, cCount).
func celtInitCaps(capOut *[celtBands]int, lm, cCount int) {
	row := &celtCacheCaps[2*lm+cCount-1]
	for i := range celtBands {
		n := (celtEBands[i+1] - celtEBands[i]) << lm
		capOut[i] = (int(row[i]) + 64) * cCount * n >> 2
	}
}

// celtBits2Pulses maps a 1/8-bit budget to a pseudo-pulse index in [0..cache[0]].
func celtBits2Pulses(band, lm, b int) int {
	idx := celtCacheIndex[(lm+1)*celtBands+band]
	if idx < 0 {
		return 0
	}
	cache := celtCacheBits[idx:]
	var lo int
	hi := int(cache[0])
	b--
	for range celtLogMaxPs {
		mid := (lo + hi + 1) >> 1
		if int(cache[mid]) >= b {
			hi = mid
		} else {
			lo = mid
		}
	}
	loBits := -1
	if lo != 0 {
		loBits = int(cache[lo])
	}
	if b-loBits <= int(cache[hi])-b {
		return lo
	}
	return hi
}

// celtComputeAllocation runs RFC 6716 Section 4.3.3 bit allocation and returns
// (codedBands, intensity, dualStereo, balance).
func celtComputeAllocation(
	start, end, total, trim int,
	offsets, capArr *[celtBands]int,
	cCount, lm int,
	rd *rangeDecoder,
	pulses, ebits, finePriority *[celtBands]int,
) (codedBands, intensity, dualStereo, balance int) {
	if total < 0 {
		total = 0
	}
	skipStart := start
	var skipRsv int
	if total >= 1<<celtBitRes {
		skipRsv = 1 << celtBitRes
	}
	total -= skipRsv

	var intensityRsv int
	var dualStereoRsv int
	if cCount == 2 {
		intensityRsv = int(celtLog2FracTable[end-start])
		if intensityRsv > total {
			intensityRsv = 0
		} else {
			total -= intensityRsv
			if total >= 1<<celtBitRes {
				dualStereoRsv = 1 << celtBitRes
			}
			total -= dualStereoRsv
		}
	}

	var thresh, trimOffset, bits1, bits2, bArr [celtBands]int
	for j := start; j < end; j++ {
		n := celtEBands[j+1] - celtEBands[j]
		thresh[j] = max(cCount<<celtBitRes, (3*n<<lm<<celtBitRes)>>4)
		trimOffset[j] = cCount * n * (trim - 5 - lm) * (end - j - 1) * (1 << (lm + celtBitRes)) >> 6
		if (n << lm) == 1 {
			trimOffset[j] -= cCount << celtBitRes
		}
	}

	lo := 1
	hi := 10
	for lo <= hi {
		var done int
		var psum int
		mid := (lo + hi) >> 1
		for j := end - 1; j >= start; j-- {
			n := celtEBands[j+1] - celtEBands[j]
			bitsj := cCount * n * int(celtAllocVectors[mid][j]) << lm >> 2
			if bitsj > 0 {
				bitsj = max(0, bitsj+trimOffset[j])
			}
			bitsj += offsets[j]
			if bitsj >= thresh[j] || done != 0 {
				done = 1
				psum += min(bitsj, capArr[j])
			} else if bitsj >= cCount<<celtBitRes {
				psum += cCount << celtBitRes
			}
		}
		if psum > total {
			hi = mid - 1
		} else {
			lo = mid + 1
		}
	}
	hi = lo
	lo--

	for j := start; j < end; j++ {
		n := celtEBands[j+1] - celtEBands[j]
		bits1[j] = cCount * n * int(celtAllocVectors[lo][j]) << lm >> 2
		bits2[j] = capArr[j]
		if hi < 11 {
			bits2[j] = cCount * n * int(celtAllocVectors[hi][j]) << lm >> 2
		}
		if bits1[j] > 0 {
			bits1[j] = max(0, bits1[j]+trimOffset[j])
		}
		if bits2[j] > 0 {
			bits2[j] = max(0, bits2[j]+trimOffset[j])
		}
		if lo > 0 {
			bits1[j] += offsets[j]
		}
		bits2[j] += offsets[j]
		if offsets[j] > 0 {
			skipStart = j
		}
		bits2[j] = max(0, bits2[j]-bits1[j])
	}

	// interp_bits2pulses
	allocFloor := cCount << celtBitRes
	lo = 0
	hi = 1 << 6
	for range 6 {
		mid := (lo + hi) >> 1
		var psum int
		var done int
		for j := end - 1; j >= start; j-- {
			tmp := bits1[j] + (mid * bits2[j] >> 6)
			if tmp >= thresh[j] || done != 0 {
				done = 1
				psum += min(tmp, capArr[j])
			} else if tmp >= allocFloor {
				psum += allocFloor
			}
		}
		if psum > total {
			hi = mid
		} else {
			lo = mid
		}
	}

	var psum int
	var done int
	for j := end - 1; j >= start; j-- {
		tmp := bits1[j] + (lo * bits2[j] >> 6)
		if tmp < thresh[j] && done == 0 {
			if tmp >= allocFloor {
				tmp = allocFloor
			} else {
				tmp = 0
			}
		} else {
			done = 1
		}
		tmp = min(tmp, capArr[j])
		bArr[j] = tmp
		psum += tmp
	}

	codedBands = end
	for {
		j := codedBands - 1
		if j <= skipStart {
			total += skipRsv
			break
		}
		left := total - psum
		percoeff := left / (celtEBands[codedBands] - celtEBands[start])
		left -= (celtEBands[codedBands] - celtEBands[start]) * percoeff
		rem := max(left-(celtEBands[j]-celtEBands[start]), 0)
		bandWidth := celtEBands[codedBands] - celtEBands[j]
		bandBits := bArr[j] + percoeff*bandWidth + rem
		if bandBits >= max(thresh[j], allocFloor+(1<<celtBitRes)) {
			if rd.decBitLogP(1) == 1 {
				break
			}
			psum += 1 << celtBitRes
			bandBits -= 1 << celtBitRes
		}
		psum -= bArr[j] + intensityRsv
		if intensityRsv > 0 {
			intensityRsv = int(celtLog2FracTable[j-start])
		}
		psum += intensityRsv
		if bandBits >= allocFloor {
			psum += allocFloor
			bArr[j] = allocFloor
		} else {
			bArr[j] = 0
		}
		codedBands--
	}

	intensity = codedBands
	dualStereo = 0
	if intensityRsv > 0 {
		intensity = start + int(rd.decUint(uint32(codedBands+1-start)))
	}
	if intensity <= start {
		total += dualStereoRsv
		dualStereoRsv = 0
	}
	if dualStereoRsv > 0 {
		dualStereo = rd.decBitLogP(1)
	}

	left := total - psum
	percoeff := left / (celtEBands[codedBands] - celtEBands[start])
	left -= (celtEBands[codedBands] - celtEBands[start]) * percoeff
	for j := start; j < codedBands; j++ {
		bArr[j] += percoeff * (celtEBands[j+1] - celtEBands[j])
	}
	for j := start; j < codedBands; j++ {
		tmp := min(left, celtEBands[j+1]-celtEBands[j])
		bArr[j] += tmp
		left -= tmp
	}

	balance = 0
	for j := start; j < codedBands; j++ {
		n0 := celtEBands[j+1] - celtEBands[j]
		n := n0 << lm
		bit := bArr[j] + balance
		var excess int
		if n > 1 {
			excess = max(bit-capArr[j], 0)
			bArr[j] = bit - excess
			den := cCount * n
			if cCount == 2 && n > 2 && dualStereo == 0 && j < intensity {
				den++
			}
			ncLogN := den * (celtLogN[j] + (lm << celtBitRes))
			offset := (ncLogN >> 1) - den*celtFineOffset
			if n == 2 {
				offset += den << celtBitRes >> 2
			}
			if bArr[j]+offset < den*2<<celtBitRes {
				offset += ncLogN >> 2
			} else if bArr[j]+offset < den*3<<celtBitRes {
				offset += ncLogN >> 3
			}
			eb := max(0, bArr[j]+offset+(den<<(celtBitRes-1)))
			eb = (eb / den) >> celtBitRes
			if cCount*eb > (bArr[j] >> celtBitRes) {
				eb = bArr[j] / (cCount << celtBitRes)
			}
			eb = min(eb, celtMaxFine)
			ebits[j] = eb
			if eb*(den<<celtBitRes) >= bArr[j]+offset {
				finePriority[j] = 1
			} else {
				finePriority[j] = 0
			}
			bArr[j] -= cCount * eb << celtBitRes
		} else {
			excess = max(0, bit-(cCount<<celtBitRes))
			bArr[j] = bit - excess
			ebits[j] = 0
			finePriority[j] = 1
		}
		if excess > 0 {
			extraFine := min(excess/(cCount<<celtBitRes), celtMaxFine-ebits[j])
			ebits[j] += extraFine
			extraBits := extraFine * cCount << celtBitRes
			if extraBits >= excess-balance {
				finePriority[j] = 1
			} else {
				finePriority[j] = 0
			}
			excess -= extraBits
		}
		balance = excess
		pulses[j] = bArr[j]
	}

	stereoShift := cCount - 1
	for j := codedBands; j < end; j++ {
		ebits[j] = bArr[j] >> stereoShift >> celtBitRes
		pulses[j] = 0
		finePriority[j] = 1
	}
	return codedBands, intensity, dualStereo, balance
}

// celtCWRSDecodeRow computes U(n, 0..k+1) into u (where V(n, k) = U(n, k) + U(n, k+1)).
func celtCWRSDecodeRow(n, k int, u []uint32) {
	u[0] = 0
	for m := 1; m <= k+1; m++ {
		u[m] = 1
	}
	for i := 2; i <= n; i++ {
		u[0] = 0
		u[1] = 1
		prevUp := uint32(1) // U(i-1, 1)
		curr := uint32(1)   // U(i, 1)
		for m := 2; m <= k+1; m++ {
			up := u[m]
			curr = up + curr + prevUp
			prevUp = up
			u[m] = curr
		}
	}
}

// celtCWRSI decodes a CWRS index idx in [0, V(n, k)) into pulse vector y[:n] without heap allocations.
func celtCWRSI(n, k int, idx uint32, y []int, u []uint32) {
	for j := range n - 1 {
		p := u[k+1]
		var s int
		if idx >= p {
			s = -1
			idx -= p
		}
		// Find m in [0..k] such that u[m] <= idx < u[m+1].
		m := k
		for m > 0 && u[m] > idx {
			m--
		}
		idx -= u[m]
		v := k - m
		if s < 0 {
			v = -v
		}
		y[j] = v
		k = m

		// Step u[] down from U(remN, 0..k+1) to U(remN-1, 0..k+1).
		if j < n-2 {
			u[0] = 0
			u[1] = 1
			prevOld := uint32(1) // U(remN, 1)
			prevNew := uint32(1) // U(remN-1, 1)
			for r := 2; r <= k+1; r++ {
				curOld := u[r]
				curNew := curOld - prevOld - prevNew
				prevOld = curOld
				prevNew = curNew
				u[r] = curNew
			}
		}
	}
	if k == 0 {
		y[n-1] = 0
	} else if idx == 0 {
		y[n-1] = k
	} else {
		y[n-1] = -k
	}
}

// celtDecodePulses decodes k pulses in n dimensions from rd into y[:n] (RFC 6716 Section 4.3.4.2).
func celtDecodePulses(y []int, n, k int, rd *rangeDecoder) {
	var u [celtMaxPulses + 2]uint32
	celtCWRSDecodeRow(n, k, u[:k+2])
	nc := u[k] + u[k+1]
	idx := rd.decUint(nc)
	celtCWRSI(n, k, idx, y, u[:k+2])
}

// celtNormaliseResidual normalizes integer pulse vector y[:n] to unit L2 norm in x[:n].
func celtNormaliseResidual(y []int, x []float64, n int) {
	var yy float64
	for i := range n {
		v := float64(y[i])
		yy += v * v
	}
	if yy == 0 {
		clear(x[:n])
		return
	}
	g := 1.0 / math.Sqrt(yy)
	for i := range n {
		x[i] = float64(y[i]) * g
	}
}

func celtExpRotation1(x []float64, length, stride int, c, s float64) {
	ms := -s
	for i := 0; i < length-stride; i++ {
		x1 := x[i]
		x2 := x[i+stride]
		x[i+stride] = c*x2 + s*x1
		x[i] = c*x1 + ms*x2
	}
	for i := length - 2*stride - 1; i >= 0; i-- {
		x1 := x[i]
		x2 := x[i+stride]
		x[i+stride] = c*x2 + s*x1
		x[i] = c*x1 + ms*x2
	}
}

// celtExpRotation applies inverse (decoder) time/frequency spreading (RFC 6716 Section 4.3.4.3).
func celtExpRotation(x []float64, length, b, k, spread int) {
	if 2*k >= length || spread == 0 {
		return
	}
	factor := celtSpreadFactor[spread-1]
	gain := float64(length) / float64(length+factor*k)
	theta := 0.5 * gain * gain
	s, c := math.Sincos(0.5 * math.Pi * theta)

	var stride2 int
	if length >= 8*b {
		stride2 = 1
		for (stride2*stride2+stride2)*b+(b>>2) < length {
			stride2++
		}
	}
	subLen := length / b
	for i := range b {
		sub := x[i*subLen : (i+1)*subLen]
		if stride2 > 0 {
			celtExpRotation1(sub, subLen, stride2, s, c)
		}
		celtExpRotation1(sub, subLen, 1, c, s)
	}
}

// celtAlgUnquant decodes a PVQ vector of n dimensions and k pulses into x[:n],
// applies inverse spreading, and returns the collapse bitmask for b blocks.
func celtAlgUnquant(x []float64, n, k, spread, b int, rd *rangeDecoder, iy []int) uint32 {
	celtDecodePulses(iy[:n], n, k, rd)
	celtNormaliseResidual(iy[:n], x, n)
	celtExpRotation(x, n, b, k, spread)

	if b <= 1 {
		return 1
	}
	var mask uint32
	n0 := n / b
	for i := range b {
		for j := range n0 {
			if iy[i*n0+j] != 0 {
				mask |= 1 << i
				break
			}
		}
	}
	return mask
}

// celtRenormaliseVector scales x[:n] to unit L2 norm (or leaves zeros if norm is 0).
func celtRenormaliseVector(x []float64, n int) {
	var e float64
	for i := range n {
		e += x[i] * x[i]
	}
	if e <= 0 {
		return
	}
	g := 1.0 / math.Sqrt(e)
	for i := range n {
		x[i] *= g
	}
}

// celtHaar1 performs a 1-level orthogonal Haar transform on x (RFC 6716 Section 4.3.4).
func celtHaar1(x []float64, n0, stride int) {
	const invSqrt2 = 0.70710678118654752440084436210485
	n0 >>= 1
	for i := range stride {
		for j := range n0 {
			tmp1 := invSqrt2 * x[stride*(2*j)+i]
			tmp2 := invSqrt2 * x[stride*(2*j+1)+i]
			x[stride*(2*j)+i] = tmp1 + tmp2
			x[stride*(2*j+1)+i] = tmp1 - tmp2
		}
	}
}

// celtDeinterleaveHadamard separates stride interleaved blocks of length n0 into contiguous blocks.
func celtDeinterleaveHadamard(x []float64, n0, stride int, hadamard bool, tmp []float64) {
	n := n0 * stride
	if hadamard {
		ordery := celtOrderyTable[stride-2:]
		for i := range stride {
			for j := range n0 {
				tmp[ordery[i]*n0+j] = x[j*stride+i]
			}
		}
	} else {
		for i := range stride {
			for j := range n0 {
				tmp[i*n0+j] = x[j*stride+i]
			}
		}
	}
	copy(x[:n], tmp[:n])
}

// celtInterleaveHadamard interleaves stride contiguous blocks of length n0.
func celtInterleaveHadamard(x []float64, n0, stride int, hadamard bool, tmp []float64) {
	n := n0 * stride
	if hadamard {
		ordery := celtOrderyTable[stride-2:]
		for i := range stride {
			for j := range n0 {
				tmp[j*stride+i] = x[ordery[i]*n0+j]
			}
		}
	} else {
		for i := range stride {
			for j := range n0 {
				tmp[j*stride+i] = x[i*n0+j]
			}
		}
	}
	copy(x[:n], tmp[:n])
}

// celtStereoMerge merges scaled mid (x) and side (y) into unit-norm L (x) and R (y).
func celtStereoMerge(x, y []float64, mid float64, n int) {
	var xp, side float64
	for i := range n {
		xp += x[i] * y[i]
		side += y[i] * y[i]
	}
	xp *= mid
	mid2 := mid * mid
	el := mid2 + side - 2*xp
	er := mid2 + side + 2*xp
	if er < 6e-4 || el < 6e-4 {
		copy(y[:n], x[:n])
		return
	}
	lgain := 1.0 / math.Sqrt(el)
	rgain := 1.0 / math.Sqrt(er)
	for i := range n {
		l := mid * x[i]
		r := y[i]
		x[i] = lgain * (l - r)
		y[i] = rgain * (l + r)
	}
}

// celtBandCtx holds per-frame state shared across recursive quantBand / quantPartition calls.
type celtBandCtx struct {
	rd            *rangeDecoder
	band          int
	intensity     int
	spread        int
	remainingBits int
	seed          uint32
	iy            *[celtMaxFrame]int
	tmp           *[celtMaxFrame]float64
}

type celtSplitCtx struct {
	inv    int
	imid   int
	iside  int
	delta  int
	itheta int
	qalloc int
}

// celtComputeQN computes the theta quantization resolution qn (RFC 6716 Section 4.3.4.1).
func celtComputeQN(n, b, offset, pulseCap int, stereo bool) int {
	n2 := 2*n - 1
	if stereo && n == 2 {
		n2--
	}
	qb := (b + n2*offset) / n2
	qb = min(b-pulseCap-(4<<celtBitRes), qb)
	qb = min(8<<celtBitRes, qb)
	if qb < (1 << celtBitRes >> 1) {
		return 1
	}
	qn := celtExp2Table8[qb&0x7] >> (14 - (qb >> 3))
	qn = ((qn + 1) >> 1) << 1
	return min(256, qn)
}

// celtComputeTheta decodes the split or mid/side angle itheta and computes imid, iside, and delta.
func celtComputeTheta(ctx *celtBandCtx, sctx *celtSplitCtx, n, b, bBlocks, b0, lm int, stereo bool, fill *int) {
	pulseCap := celtLogN[ctx.band] + lm*(1<<celtBitRes)
	offset := pulseCap >> 1
	if stereo && n == 2 {
		offset -= celtQThetaTW
	} else {
		offset -= celtQThetaOff
	}
	qn := 1
	if !stereo || ctx.band < ctx.intensity {
		qn = celtComputeQN(n, b, offset, pulseCap, stereo)
	}

	tell := ctx.rd.tellFrac()
	var itheta int
	var inv int
	if qn != 1 {
		if stereo && n > 2 {
			p0 := uint32(3)
			x0 := uint32(qn / 2)
			ft := p0*(x0+1) + x0
			fm := ctx.rd.decode(ft)
			if fm < p0*(x0+1) {
				itheta = int(fm / p0)
				ctx.rd.update(uint32(itheta)*p0, uint32(itheta+1)*p0, ft)
			} else {
				itheta = int(x0 + 1 + (fm - p0*(x0+1)))
				ctx.rd.update(fm, fm+1, ft)
			}
		} else if b0 > 1 || stereo {
			itheta = int(ctx.rd.decUint(uint32(qn + 1)))
		} else {
			// Triangular PDF for frequency splits (B0 == 1 && !stereo).
			half := qn >> 1
			ft := uint32((half + 1) * (half + 1))
			fm := ctx.rd.decode(ft)
			var fl, fs uint32
			if fm < uint32(half*(half+1)>>1) {
				itheta = int((celtISqrt32(8*fm+1) - 1) >> 1)
				fs = uint32(itheta + 1)
				fl = uint32(itheta * (itheta + 1) >> 1)
			} else {
				itheta = int((uint32(2*(qn+1)) - celtISqrt32(8*(ft-fm-1)+1)) >> 1)
				fs = uint32(qn + 1 - itheta)
				fl = ft - uint32((qn+1-itheta)*(qn+2-itheta)>>1)
			}
			ctx.rd.update(fl, fl+fs, ft)
		}
		itheta = (itheta * 16384) / qn
	} else if stereo {
		if b > 2<<celtBitRes && ctx.remainingBits > 2<<celtBitRes {
			inv = ctx.rd.decBitLogP(2)
		}
		itheta = 0
	}

	sctx.qalloc = ctx.rd.tellFrac() - tell
	sctx.inv = inv
	sctx.itheta = itheta

	if itheta == 0 {
		sctx.imid = 32767
		sctx.iside = 0
		*fill &= (1 << bBlocks) - 1
		sctx.delta = -16384
	} else if itheta == 16384 {
		sctx.imid = 0
		sctx.iside = 32767
		*fill &= ((1 << bBlocks) - 1) << bBlocks
		sctx.delta = 16384
	} else {
		sctx.imid = celtBitexactCos(itheta)
		sctx.iside = celtBitexactCos(16384 - itheta)
		sctx.delta = celtFracMul16((n-1)<<7, celtBitexactLog2Tan(sctx.iside, sctx.imid))
	}
}

// celtQuantBandN1 decodes a 1-bin band (sign bit only).
func celtQuantBandN1(ctx *celtBandCtx, x, y []float64, b int) uint32 {
	cCount := 1
	if y != nil {
		cCount = 2
	}
	for c := range cCount {
		var dst []float64
		if c == 0 {
			dst = x
		} else {
			dst = y
		}
		var sign int
		if ctx.remainingBits >= 1<<celtBitRes {
			sign = int(ctx.rd.decRawBits(1))
			ctx.remainingBits -= 1 << celtBitRes
		}
		if sign != 0 {
			dst[0] = -1.0
		} else {
			dst[0] = 1.0
		}
	}
	return 1
}

// celtQuantPartition recursively decodes a single-channel band or sub-band (RFC 6716 Section 4.3.4).
func celtQuantPartition(ctx *celtBandCtx, x []float64, n, b, bBlocks int, lowband []float64, lm int, gain float64, fill int) uint32 {
	cacheIdx := celtCacheIndex[(lm+1)*celtBands+ctx.band]
	var maxCacheBits int
	if cacheIdx >= 0 {
		cache := celtCacheBits[cacheIdx:]
		maxCacheBits = int(cache[cache[0]])
	}

	if lm != -1 && b > maxCacheBits+12 && n > 2 {
		// Split band into two halves of size n/2.
		n >>= 1
		y := x[n:]
		lm--
		if bBlocks == 1 {
			fill = (fill & 1) | (fill << 1)
		}
		b0 := bBlocks
		bBlocks = (bBlocks + 1) >> 1

		var sctx celtSplitCtx
		celtComputeTheta(ctx, &sctx, n, b, bBlocks, b0, lm, false, &fill)
		mid := float64(sctx.imid) / 32768.0
		side := float64(sctx.iside) / 32768.0
		b -= sctx.qalloc
		ctx.remainingBits -= sctx.qalloc

		if b0 > 1 && (sctx.itheta&0x3fff) != 0 {
			if sctx.itheta > 8192 {
				sctx.delta -= sctx.delta >> (4 - lm)
			} else {
				sctx.delta = min(0, sctx.delta+(n<<celtBitRes>>(5-lm)))
			}
		}

		mbits := max(0, min(b, (b-sctx.delta)/2))
		sbits := b - mbits

		var lowband2 []float64
		if lowband != nil {
			lowband2 = lowband[n:]
		}

		var cm uint32
		cmShift := b0 >> 1
		rebalance := ctx.remainingBits
		if mbits >= sbits {
			cm = celtQuantPartition(ctx, x, n, mbits, bBlocks, lowband, lm, gain*mid, fill)
			rebalance = mbits - (rebalance - ctx.remainingBits)
			if rebalance > 3<<celtBitRes && sctx.itheta != 0 {
				sbits += rebalance - (3 << celtBitRes)
			}
			cm |= celtQuantPartition(ctx, y, n, sbits, bBlocks, lowband2, lm, gain*side, fill>>bBlocks) << cmShift
		} else {
			cm = celtQuantPartition(ctx, y, n, sbits, bBlocks, lowband2, lm, gain*side, fill>>bBlocks) << cmShift
			rebalance = sbits - (rebalance - ctx.remainingBits)
			if rebalance > 3<<celtBitRes && sctx.itheta != 16384 {
				mbits += rebalance - (3 << celtBitRes)
			}
			cm |= celtQuantPartition(ctx, x, n, mbits, bBlocks, lowband, lm, gain*mid, fill)
		}
		return cm
	}

	// Base case: decode PVQ pulses or fold from lowband.
	q := celtBits2Pulses(ctx.band, lm, b)
	var currBits int
	if q > 0 && cacheIdx >= 0 {
		currBits = int(celtCacheBits[int(cacheIdx)+q]) + 1
	}
	ctx.remainingBits -= currBits
	for ctx.remainingBits < 0 && q > 0 {
		ctx.remainingBits += currBits
		q--
		currBits = 0
		if q > 0 && cacheIdx >= 0 {
			currBits = int(celtCacheBits[int(cacheIdx)+q]) + 1
		}
		ctx.remainingBits -= currBits
	}

	var cm uint32
	if q != 0 {
		k := celtGetPulses(q)
		cm = celtAlgUnquant(x, n, k, ctx.spread, bBlocks, ctx.rd, ctx.iy[:])
	} else {
		// Low-bitrate folding or PRNG noise fill.
		cm = 0
		if fill == 0 {
			clear(x[:n])
		} else if lowband == nil {
			for i := range n {
				ctx.seed = celtPRNG(ctx.seed)
				x[i] = float64(int32(ctx.seed) >> 20)
			}
			cm = (1 << bBlocks) - 1
			celtRenormaliseVector(x, n)
		} else {
			for i := range n {
				ctx.seed = celtPRNG(ctx.seed)
				tmp := 1.0 / 256.0
				if (ctx.seed & 0x8000) == 0 {
					tmp = -tmp
				}
				x[i] = lowband[i] + tmp
			}
			cm = uint32(fill & ((1 << bBlocks) - 1))
			celtRenormaliseVector(x, n)
		}
	}

	if gain != 1.0 {
		for i := range n {
			x[i] *= gain
		}
	}
	return cm
}

// celtQuantBand decodes a single-channel band (or one channel of dual stereo).
func celtQuantBand(ctx *celtBandCtx, x []float64, n, b, bBlocks int, lowband []float64, lm int, lowbandOut []float64, gain float64, lowbandScratch []float64, fill int) uint32 {
	if n == 1 {
		cm := celtQuantBandN1(ctx, x, nil, b)
		if lowbandOut != nil {
			lowbandOut[0] = x[0]
		}
		if gain != 1.0 {
			x[0] *= gain
		}
		return cm
	}

	if lowband != nil {
		// Copy lowband into scratch if needed to avoid aliasing.
		copy(lowbandScratch[:n], lowband[:n])
		lowband = lowbandScratch[:n]
	}

	cm := celtQuantPartition(ctx, x, n, b, bBlocks, lowband, lm, gain, fill)

	if lowbandOut != nil {
		g := math.Sqrt(float64(n))
		for i := range n {
			lowbandOut[i] = x[i] * g
		}
	}
	return cm
}

// celtQuantBandStereo decodes a mid/side stereo band (RFC 6716 Section 4.3.4.4).
func celtQuantBandStereo(ctx *celtBandCtx, x, y []float64, n, b, bBlocks int, lowband []float64, lm int, lowbandOut []float64, lowbandScratch []float64, fill int) uint32 {
	if n == 1 {
		cm := celtQuantBandN1(ctx, x, y, b)
		if lowbandOut != nil {
			lowbandOut[0] = x[0]
		}
		return cm
	}

	var sctx celtSplitCtx
	celtComputeTheta(ctx, &sctx, n, b, bBlocks, bBlocks, lm, true, &fill)
	mid := float64(sctx.imid) / 32768.0
	side := float64(sctx.iside) / 32768.0
	b -= sctx.qalloc
	ctx.remainingBits -= sctx.qalloc

	// Check for two-phase N == 2 stereo special case vs general mid/side.
	if n == 2 {
		// For N == 2, mid and side are decoded as 2D vectors.
		mbits := b
		var sbits int
		if sctx.itheta != 0 && sctx.itheta != 16384 {
			sbits = 1 << celtBitRes
		}
		mbits -= sbits
		var c int
		if sctx.itheta > 8192 {
			c = 1
		}
		ctx.remainingBits -= sbits
		var x2, y2 []float64
		if c == 0 {
			x2, y2 = x, y
		} else {
			x2, y2 = y, x
		}
		var sign int
		if sbits != 0 {
			sign = int(ctx.rd.decRawBits(1))
		}
		cm := celtQuantBand(ctx, x2, n, mbits, bBlocks, lowband, lm, lowbandOut, 1.0, lowbandScratch, fill)
		// Construct orthogonal y2 from x2:
		if sign != 0 {
			y2[0] = -x2[1]
			y2[1] = x2[0]
		} else {
			y2[0] = x2[1]
			y2[1] = -x2[0]
		}
		y[0] *= side
		y[1] *= side
		celtStereoMerge(x, y, mid, n)
		if sctx.inv != 0 {
			y[0] = -y[0]
			y[1] = -y[1]
		}
		return cm
	}

	// General N > 2 mid/side stereo.
	if sctx.itheta == 0 {
		cm := celtQuantBand(ctx, x, n, b, bBlocks, lowband, lm, lowbandOut, 1.0, lowbandScratch, fill)
		if sctx.inv != 0 {
			for i := range n {
				y[i] = -x[i]
			}
		} else {
			copy(y[:n], x[:n])
		}
		return cm
	}

	mbits := max(0, min(b, (b-sctx.delta)/2))
	sbits := b - mbits

	var cm uint32
	rebalance := ctx.remainingBits
	if mbits >= sbits {
		cm = celtQuantBand(ctx, x, n, mbits, bBlocks, lowband, lm, lowbandOut, 1.0, lowbandScratch, fill)
		rebalance = mbits - (rebalance - ctx.remainingBits)
		if rebalance > 3<<celtBitRes && sctx.itheta != 0 {
			sbits += rebalance - (3 << celtBitRes)
		}
		cm |= celtQuantBand(ctx, y, n, sbits, bBlocks, nil, lm, nil, side, lowbandScratch, fill)
	} else {
		cm = celtQuantBand(ctx, y, n, sbits, bBlocks, nil, lm, nil, side, lowbandScratch, fill)
		rebalance = sbits - (rebalance - ctx.remainingBits)
		if rebalance > 3<<celtBitRes && sctx.itheta != 16384 {
			mbits += rebalance - (3 << celtBitRes)
		}
		cm |= celtQuantBand(ctx, x, n, mbits, bBlocks, lowband, lm, lowbandOut, 1.0, lowbandScratch, fill)
	}

	celtStereoMerge(x, y, mid, n)
	if sctx.inv != 0 {
		for i := range n {
			y[i] = -y[i]
		}
	}
	return cm
}

// celtQuantAllBands decodes all normalized MDCT bands [start..end) (RFC 6716 Section 4.3.4).
func celtQuantAllBands(
	start, end int,
	x, y []float64,
	collapseMasks *[2 * celtBands]uint8,
	pulses *[celtBands]int,
	shortBlocks, spread, dualStereo, intensity int,
	tfRes *[celtBands]int,
	totalBits, balance int,
	rd *rangeDecoder,
	lm, codedBands int,
	seed *uint32,
	norm *[2][celtMaxFrame]float64,
	lowbandScratch *[celtMaxFrame]float64,
	iy *[celtMaxFrame]int,
	tmp *[celtMaxFrame]float64,
) {
	cCount := 1
	if y != nil {
		cCount = 2
	}
	normOffset := celtEBands[start] << lm
	var lowbandOffset int
	updateLowband := true

	ctx := celtBandCtx{
		rd:        rd,
		intensity: intensity,
		spread:    spread,
		seed:      *seed,
		iy:        iy,
		tmp:       tmp,
	}

	for i := start; i < end; i++ {
		ctx.band = i
		tell := rd.tellFrac()
		if i != start {
			balance -= tell
		}
		remainingBits := totalBits - tell - 1
		ctx.remainingBits = remainingBits
		var b int
		if i <= codedBands-1 {
			currBalance := balance / min(3, codedBands-i)
			b = max(0, min(16383, min(remainingBits+1, pulses[i]+currBalance)))
		}

		lo := celtEBands[i] << lm
		n := (celtEBands[i+1] - celtEBands[i]) << lm

		if lo-n >= normOffset && (updateLowband || lowbandOffset == 0) {
			lowbandOffset = i
		}

		// Time/frequency resolution change for band i.
		bBlocks := shortBlocks
		nB := n / bBlocks
		var recombine int
		var timeDivide int
		longBlocks := shortBlocks == 1
		tfChange := tfRes[i]
		if tfChange > 0 {
			recombine = tfChange
		}

		// Determine lowband folding source.
		var lowbandX, lowbandY []float64
		effectiveLowband := -1
		if lowbandOffset != 0 && (spread != 0 || shortBlocks > 1 || b == 0) {
			effectiveLowband = max(0, (celtEBands[lowbandOffset]<<lm)-normOffset-n)
			lowbandX = norm[0][effectiveLowband : effectiveLowband+n]
			if cCount == 2 {
				lowbandY = norm[1][effectiveLowband : effectiveLowband+n]
			}
		}

		// Compute fill bitmask from collapseMasks of folded bands.
		var fillX int
		var fillY int
		if effectiveLowband >= 0 {
			foldStart := effectiveLowband + normOffset
			foldEnd := foldStart + n
			for k := start; k < i; k++ {
				kLo := celtEBands[k] << lm
				kHi := celtEBands[k+1] << lm
				if kHi > foldStart && kLo < foldEnd {
					fillX |= int(collapseMasks[k*cCount])
					if cCount == 2 {
						fillY |= int(collapseMasks[k*cCount+1])
					}
				}
			}
		}

		// Apply recombine and time_divide to lowbandX and fillX.
		bitInterleaveTable := [16]int{0, 1, 1, 1, 2, 3, 3, 3, 2, 3, 3, 3, 2, 3, 3, 3}
		bitDeinterleaveTable := [16]uint32{
			0x00, 0x03, 0x0C, 0x0F, 0x30, 0x33, 0x3C, 0x3F,
			0xC0, 0xC3, 0xCC, 0xCF, 0xF0, 0xF3, 0xFC, 0xFF,
		}
		if lowbandX != nil && (recombine > 0 || tfChange < 0 || shortBlocks > 1) {
			copy(lowbandScratch[:n], lowbandX[:n])
			lowbandX = lowbandScratch[:n]
		}
		for k := range recombine {
			if lowbandX != nil {
				celtHaar1(lowbandX, n>>k, 1<<k)
			}
			fillX = bitInterleaveTable[fillX&0xF] | (bitInterleaveTable[fillX>>4] << 2)
			fillY = bitInterleaveTable[fillY&0xF] | (bitInterleaveTable[fillY>>4] << 2)
		}
		bBlocks >>= recombine
		nB <<= recombine

		for (nB&1) == 0 && tfChange < 0 {
			if lowbandX != nil {
				celtHaar1(lowbandX, nB, bBlocks)
			}
			fillX |= fillX << bBlocks
			fillY |= fillY << bBlocks
			bBlocks <<= 1
			nB >>= 1
			timeDivide++
			tfChange++
		}
		b0 := bBlocks
		nB0 := nB

		if b0 > 1 && lowbandX != nil {
			celtDeinterleaveHadamard(lowbandX, nB>>recombine, b0<<recombine, longBlocks, tmp[:])
		}

		normOut := norm[0][lo-normOffset : lo-normOffset+n]
		var normOutY []float64
		if cCount == 2 {
			normOutY = norm[1][lo-normOffset : lo-normOffset+n]
		}

		if dualStereo != 0 && i == intensity {
			dualStereo = 0
			for j := 0; j < lo-normOffset; j++ {
				norm[0][j] = 0.5 * (norm[0][j] + norm[1][j])
			}
		}

		xBand := x[lo : lo+n]
		var cmX, cmY uint32
		if cCount == 1 {
			cmX = celtQuantBand(&ctx, xBand, n, b, b0, lowbandX, lm, normOut, 1.0, lowbandScratch[:], fillX)
		} else {
			yBand := y[lo : lo+n]
			if dualStereo != 0 {
				cmX = celtQuantBand(&ctx, xBand, n, b/2, b0, lowbandX, lm, normOut, 1.0, lowbandScratch[:], fillX)
				if lowbandY != nil && (recombine > 0 || timeDivide > 0 || shortBlocks > 1) {
					copy(lowbandScratch[:n], lowbandY[:n])
					lowbandY = lowbandScratch[:n]
					for k := range recombine {
						celtHaar1(lowbandY, n>>k, 1<<k)
					}
					nBTmp := nB0 << timeDivide
					bTmp := b0 >> timeDivide
					for range timeDivide {
						celtHaar1(lowbandY, nBTmp, bTmp)
						bTmp <<= 1
						nBTmp >>= 1
					}
					if b0 > 1 {
						celtDeinterleaveHadamard(lowbandY, nB>>recombine, b0<<recombine, longBlocks, tmp[:])
					}
				}
				cmY = celtQuantBand(&ctx, yBand, n, b/2, b0, lowbandY, lm, normOutY, 1.0, lowbandScratch[:], fillY)
			} else {
				fillStereo := fillX | (fillY << b0)
				cmX = celtQuantBandStereo(&ctx, xBand, yBand, n, b, b0, lowbandX, lm, normOut, lowbandScratch[:], fillStereo)
				cmY = cmX
				copy(normOutY, normOut)
			}
		}

		// Undo deinterleave_hadamard and Haar transforms on X, Y, and normOut.
		undoTF := func(band []float64) {
			if b0 > 1 {
				celtInterleaveHadamard(band, nB>>recombine, b0<<recombine, longBlocks, tmp[:])
			}
			nBTmp := nB0
			bTmp := b0
			for range timeDivide {
				bTmp >>= 1
				nBTmp <<= 1
				celtHaar1(band, nBTmp, bTmp)
			}
			for k := range recombine {
				celtHaar1(band, n>>k, 1<<k)
			}
		}
		undoTF(xBand)
		undoTF(normOut)
		if cCount == 2 {
			undoTF(y[lo : lo+n])
			if dualStereo != 0 {
				undoTF(normOutY)
			} else {
				copy(normOutY, normOut)
			}
		}

		// Undo time_divide and recombine on collapse masks.
		undoCM := func(cm uint32) uint8 {
			bTmp := b0
			for range timeDivide {
				bTmp >>= 1
				cm |= cm >> bTmp
			}
			for range recombine {
				cm = bitDeinterleaveTable[cm&0xF]
			}
			return uint8(cm & ((1 << shortBlocks) - 1))
		}
		collapseMasks[i*cCount] = undoCM(cmX)
		if cCount == 2 {
			collapseMasks[i*cCount+1] = undoCM(cmY)
		}

		// Update balance and lowband tracking.
		balance += pulses[i] + tell
		updateLowband = b > (n << celtBitRes)
	}

	*seed = ctx.seed
}

// celtAntiCollapse injects noise into collapsed short blocks of transient frames (RFC 6716 Section 4.3.5).
func celtAntiCollapse(
	x *[2][celtMaxFrame]float64,
	collapseMasks *[2 * celtBands]uint8,
	lm, cCount, start, end int,
	logE, prev1LogE, prev2LogE *[2][celtBands]float64,
	pulses *[celtBands]int,
	seed uint32,
) uint32 {
	m := 1 << lm
	for i := start; i < end; i++ {
		n0 := celtEBands[i+1] - celtEBands[i]
		depth := (1 + pulses[i]) / (n0 << lm)
		thresh := 0.5 * math.Exp2(-0.125*float64(depth))
		sqrt1 := 1.0 / math.Sqrt(float64(n0<<lm))

		for c := range cCount {
			prev1 := prev1LogE[c][i]
			prev2 := prev2LogE[c][i]
			if cCount == 1 {
				prev1 = max(prev1, prev1LogE[1][i])
				prev2 = max(prev2, prev2LogE[1][i])
			}
			ediff := logE[c][i] - min(prev1, prev2)
			ediff = max(0, ediff)
			r := 2.0 * math.Exp2(-ediff)
			if lm == 3 {
				r *= 0.7071067811865475
			}
			r = min(thresh, r)
			r *= sqrt1

			lo := celtEBands[i] << lm
			mask := collapseMasks[i*cCount+c]
			var renorm bool
			for k := range m {
				if (mask & (1 << k)) == 0 {
					for j := range n0 {
						seed = celtPRNG(seed)
						if (seed & 0x8000) != 0 {
							x[c][lo+(j<<lm)+k] = r
						} else {
							x[c][lo+(j<<lm)+k] = -r
						}
					}
					renorm = true
				}
			}
			if renorm {
				celtRenormaliseVector(x[c][lo:lo+(n0<<lm)], n0<<lm)
			}
		}
	}
	return seed
}
