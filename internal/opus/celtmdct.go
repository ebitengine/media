// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package opus

import "math"

// celtIMDCTPlan holds precomputed twiddle factors for one CELT IMDCT size (LM = 0..3).
type celtIMDCTPlan struct {
	n       int          // full IMDCT length: 240, 480, 960, 1920
	n2      int          // n / 2: 120, 240, 480, 960
	n4      int          // n / 4: 60, 120, 240, 480
	factors []int        // mixed-radix FFT factors of n4
	twid    []complex128 // pre/post-rotation twiddles exp(+i * 2*pi*(k+0.125)/n) for k = 0..n4-1
	stageW  [][]complex128
}

var celtIMDCTPlans [4]celtIMDCTPlan

func init() {
	configs := [4]struct {
		n       int
		factors []int
	}{
		{n: 240, factors: []int{4, 3, 5}},
		{n: 480, factors: []int{4, 2, 3, 5}},
		{n: 960, factors: []int{4, 4, 3, 5}},
		{n: 1920, factors: []int{4, 4, 2, 3, 5}},
	}
	for lm, cfg := range configs {
		n := cfg.n
		n2 := n / 2
		n4 := n / 4
		twid := make([]complex128, n4)
		for k := range n4 {
			ang := 2 * math.Pi * (float64(k) + 0.125) / float64(n)
			s, c := math.Sincos(ang)
			twid[k] = complex(c, s)
		}
		stageW := make([][]complex128, len(cfg.factors))
		s := 1
		for st, r := range cfg.factors {
			rs := r * s
			w := make([]complex128, (r-1)*s)
			for j := range s {
				for k := 1; k < r; k++ {
					ang := 2 * math.Pi * float64(k*j) / float64(rs)
					si, co := math.Sincos(ang)
					w[j*(r-1)+(k-1)] = complex(co, si)
				}
			}
			stageW[st] = w
			s = rs
		}
		celtIMDCTPlans[lm] = celtIMDCTPlan{
			n:       n,
			n2:      n2,
			n4:      n4,
			factors: cfg.factors,
			twid:    twid,
			stageW:  stageW,
		}
	}
}

// celtIMDCTScratch holds reusable buffers for zero-allocation IMDCT execution.
type celtIMDCTScratch struct {
	bufA [celtMaxFrame / 2]complex128
	bufB [celtMaxFrame / 2]complex128
	full [2 * celtMaxFrame]float64
}

// ifft computes the unscaled inverse DFT of src[:p.n4] into dst[:p.n4] using Stockham mixed-radix butterflies.
func (p *celtIMDCTPlan) ifft(bufA, bufB []complex128) []complex128 {
	const (
		// exp(+i * 2*pi / 3)
		c3r = -0.5
		c3i = 0.86602540378443864676372317075294 // sqrt(3)/2

		// exp(+i * 2*pi / 5) and exp(+i * 4*pi / 5)
		c5a = 0.30901699437494742410229341718282  // cos(2*pi/5)
		s5a = 0.95105651629515357211643933337938  // sin(2*pi/5)
		c5b = -0.80901699437494742410229341718282 // cos(4*pi/5)
		s5b = 0.58778525229247312916870595463907  // sin(4*pi/5)
	)

	src := bufA[:p.n4]
	dst := bufB[:p.n4]
	s := 1
	m := p.n4

	for st, r := range p.factors {
		m /= r
		rs := r * s
		wStage := p.stageW[st]

		switch r {
		case 2:
			for pIdx := range m {
				in0 := pIdx * s
				in1 := (pIdx + m) * s
				outBase := pIdx * rs
				for j := range s {
					t0 := src[in0+j]
					t1 := src[in1+j] * wStage[j]
					dst[outBase+j] = t0 + t1
					dst[outBase+j+s] = t0 - t1
				}
			}

		case 3:
			for pIdx := range m {
				in0 := pIdx * s
				in1 := (pIdx + m) * s
				in2 := (pIdx + 2*m) * s
				outBase := pIdx * rs
				for j := range s {
					wOff := j * 2
					t0 := src[in0+j]
					t1 := src[in1+j] * wStage[wOff]
					t2 := src[in2+j] * wStage[wOff+1]

					sum := t1 + t2
					diff := t1 - t2
					m1 := t0 + complex(real(sum)*c3r, imag(sum)*c3r)
					m2 := complex(-imag(diff)*c3i, real(diff)*c3i)

					dst[outBase+j] = t0 + sum
					dst[outBase+j+s] = m1 + m2
					dst[outBase+j+2*s] = m1 - m2
				}
			}

		case 4:
			for pIdx := range m {
				in0 := pIdx * s
				in1 := (pIdx + m) * s
				in2 := (pIdx + 2*m) * s
				in3 := (pIdx + 3*m) * s
				outBase := pIdx * rs
				for j := range s {
					wOff := j * 3
					t0 := src[in0+j]
					t1 := src[in1+j] * wStage[wOff]
					t2 := src[in2+j] * wStage[wOff+1]
					t3 := src[in3+j] * wStage[wOff+2]

					a0 := t0 + t2
					a1 := t0 - t2
					b0 := t1 + t3
					b1 := t1 - t3
					// +i * b1 = (-imag(b1), real(b1))
					ib1 := complex(-imag(b1), real(b1))

					dst[outBase+j] = a0 + b0
					dst[outBase+j+s] = a1 + ib1
					dst[outBase+j+2*s] = a0 - b0
					dst[outBase+j+3*s] = a1 - ib1
				}
			}

		case 5:
			for pIdx := range m {
				in0 := pIdx * s
				in1 := (pIdx + m) * s
				in2 := (pIdx + 2*m) * s
				in3 := (pIdx + 3*m) * s
				in4 := (pIdx + 4*m) * s
				outBase := pIdx * rs
				for j := range s {
					wOff := j * 4
					t0 := src[in0+j]
					t1 := src[in1+j] * wStage[wOff]
					t2 := src[in2+j] * wStage[wOff+1]
					t3 := src[in3+j] * wStage[wOff+2]
					t4 := src[in4+j] * wStage[wOff+3]

					s14 := t1 + t4
					d14 := t1 - t4
					s23 := t2 + t3
					d23 := t2 - t3

					// Real-part combinations:
					r1 := t0 + complex(real(s14)*c5a+real(s23)*c5b, imag(s14)*c5a+imag(s23)*c5b)
					r2 := t0 + complex(real(s14)*c5b+real(s23)*c5a, imag(s14)*c5b+imag(s23)*c5a)
					// +i * (s5a*d14 + s5b*d23) and +i * (s5b*d14 - s5a*d23)
					i1 := complex(-(imag(d14)*s5a + imag(d23)*s5b), real(d14)*s5a+real(d23)*s5b)
					i2 := complex(-(imag(d14)*s5b - imag(d23)*s5a), real(d14)*s5b-real(d23)*s5a)

					dst[outBase+j] = t0 + s14 + s23
					dst[outBase+j+s] = r1 + i1
					dst[outBase+j+2*s] = r2 + i2
					dst[outBase+j+3*s] = r2 - i2
					dst[outBase+j+4*s] = r1 - i1
				}
			}
		}

		src, dst = dst, src
		s = rs
	}
	return src
}

// imdctFull computes the raw unwindowed IMDCT of stride-spaced input X into y[:p.n]:
// y[n] = sum_{k=0}^{n/2-1} X[k*stride] * cos(2*pi/n * (n + 0.5 + n/4) * (k + 0.5)).
func (p *celtIMDCTPlan) imdctFull(x []float64, stride int, y []float64, sc *celtIMDCTScratch) {
	n2 := p.n2
	n4 := p.n4
	halfN4 := n4 / 2

	// Pre-rotate: Z[j] = (X[2*j] - i*X[n2-1-2*j]) * exp(+i*2*pi*(j+0.125)/n)
	for j := range n4 {
		xe := x[(2*j)*stride]
		xo := x[(n2-1-2*j)*stride]
		sc.bufA[j] = complex(xe, -xo) * p.twid[j]
	}

	// N4-point complex IFFT.
	w := p.ifft(sc.bufA[:], sc.bufB[:])

	// Post-rotate and unpack even indices.
	for idx := range n4 {
		u := w[idx] * p.twid[idx]
		y[n4+2*idx] = -imag(u)
		if idx >= halfN4 {
			y[2*idx-n4] = real(u)
		} else {
			y[2*idx+3*n4] = -real(u)
		}
	}

	// Fill odd indices by IMDCT symmetry:
	// First half: y[n2-1-n] = -y[n]
	// Second half: y[2*n2-1-n] = y[n]
	for m := 0; m < n2; m += 2 {
		y[n2-1-m] = -y[m]
		y[p.n-1-m] = y[n2+m]
	}
}

// imdctOverlapAdd computes the CELT IMDCT (long block or shortBlocks interleaved N=240 blocks)
// and performs overlap-add using prevOverlap (length 120), writing frameSize samples into out
// and updating prevOverlap in place.
func celtIMDCTOverlapAdd(lm int, shortBlocks int, x []float64, prevOverlap []float64, out []float64, sc *celtIMDCTScratch) {
	frameSize := celtOverlap << lm
	if shortBlocks <= 1 {
		plan := &celtIMDCTPlans[lm]
		y := sc.full[:plan.n]
		plan.imdctFull(x, 1, y, sc)

		offset := (frameSize - celtOverlap) / 2
		// Rising window + previous overlap.
		for i := range celtOverlap {
			out[i] = prevOverlap[i] + y[offset+i]*celtWindow[i]
		}
		// Flat-top center (window = 1.0).
		for i := celtOverlap; i < frameSize; i++ {
			out[i] = y[offset+i]
		}
		// Falling window -> next frame's overlap.
		fallBase := offset + frameSize
		for i := range celtOverlap {
			prevOverlap[i] = y[fallBase+i] * celtWindow[celtOverlap-1-i]
		}
		return
	}

	// Transient short blocks: M = shortBlocks interleaved N=240 IMDCTs.
	plan := &celtIMDCTPlans[0]
	y := sc.full[:plan.n]

	// Initialize output with previous overlap followed by zeros.
	copy(out[:celtOverlap], prevOverlap[:celtOverlap])
	clear(out[celtOverlap:frameSize])
	var nextOverlap [celtOverlap]float64

	for b := range shortBlocks {
		plan.imdctFull(x[b:], shortBlocks, y, sc)
		base := b * celtOverlap
		// Rising half (length 120) always lands inside out[0..frameSize-1].
		for i := range celtOverlap {
			out[base+i] += y[i] * celtWindow[i]
		}
		// Falling half (length 120) lands in out for b < shortBlocks-1, or nextOverlap for the last block.
		if b < shortBlocks-1 {
			fallBase := base + celtOverlap
			for i := range celtOverlap {
				out[fallBase+i] += y[celtOverlap+i] * celtWindow[celtOverlap-1-i]
			}
		} else {
			for i := range celtOverlap {
				nextOverlap[i] = y[celtOverlap+i] * celtWindow[celtOverlap-1-i]
			}
		}
	}
	copy(prevOverlap[:celtOverlap], nextOverlap[:])
}
