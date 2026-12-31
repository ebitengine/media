// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package vorbis

import (
	"math"
	"math/bits"
)

// imdctPlan holds precomputed twiddle tables and scratch buffers for an O(N log N) IMDCT.
type imdctPlan struct {
	n int // block size (power of 2, 64..8192)
	l int // FFT size = n / 4

	// Pre/post-rotation twiddles for angle 2*pi/n * (k + 1/8).
	rotCos []float64
	rotSin []float64

	// Radix-2 FFT bit-reversal permutation and twiddle factors.
	bitRev []int
	fftCos []float64
	fftSin []float64

	// Reusable scratch buffers for zero-allocation transforms.
	re []float64
	im []float64
	z  []float64
}

func newIMDCTPlan(n int) imdctPlan {
	l := n / 4
	logL := bits.TrailingZeros(uint(l))

	rotCos := make([]float64, l)
	rotSin := make([]float64, l)
	for k := range l {
		angle := 2.0 * math.Pi * (float64(k) + 0.125) / float64(n)
		rotCos[k] = math.Cos(angle)
		rotSin[k] = math.Sin(angle)
	}

	bitRev := make([]int, l)
	for i := range l {
		bitRev[i] = int(bits.Reverse(uint(i)) >> (bits.UintSize - logL))
	}

	fftCos := make([]float64, l/2)
	fftSin := make([]float64, l/2)
	for k := range l / 2 {
		angle := -2.0 * math.Pi * float64(k) / float64(l)
		fftCos[k] = math.Cos(angle)
		fftSin[k] = math.Sin(angle)
	}

	return imdctPlan{
		n:      n,
		l:      l,
		rotCos: rotCos,
		rotSin: rotSin,
		bitRev: bitRev,
		fftCos: fftCos,
		fftSin: fftSin,
		re:     make([]float64, l),
		im:     make([]float64, l),
		z:      make([]float64, n/2),
	}
}

// backward computes the Vorbis I inverse MDCT of in (len n/2) into out (len n):
//
//	out[i] = sum_{k=0}^{n/2-1} in[k] * cos(2*pi/n * (i + 1/2 + n/4) * (k + 1/2))
//
// in and out may alias (e.g. in == out[:n/2]).
func (p *imdctPlan) backward(in []float32, out []float32) {
	n := p.n
	m := n / 2
	l := p.l

	// Step 1: Pre-rotate into complex buffer in bit-reversed order for the radix-2 FFT.
	for k := range l {
		a := float64(in[2*k])
		b := float64(in[m-1-2*k])
		c := p.rotCos[k]
		s := p.rotSin[k]
		idx := p.bitRev[k]
		p.re[idx] = a*c + b*s
		p.im[idx] = b*c - a*s
	}

	// Step 2: In-place radix-2 Cooley-Tukey FFT of length L = n/4.
	re := p.re
	im := p.im
	for size := 2; size <= l; size <<= 1 {
		half := size >> 1
		step := l / size
		for start := 0; start < l; start += size {
			for k := range half {
				tw := k * step
				wr := p.fftCos[tw]
				wi := p.fftSin[tw]
				i0 := start + k
				i1 := i0 + half
				tr := wr*re[i1] - wi*im[i1]
				ti := wr*im[i1] + wi*re[i1]
				re[i1] = re[i0] - tr
				im[i1] = im[i0] - ti
				re[i0] += tr
				im[i0] += ti
			}
		}
	}

	// Step 3: Post-rotate to obtain DCT-IV coefficients z[0..m-1].
	z := p.z
	for k := range l {
		r := re[k]
		i := im[k]
		c := p.rotCos[k]
		s := p.rotSin[k]
		z[2*k] = r*c + i*s
		z[m-1-2*k] = r*s - i*c
	}

	// Step 4: Unfold DCT-IV into the four quarters of the IMDCT output.
	for i := range l {
		v0 := float32(z[i+l])
		out[i] = v0
		out[m-1-i] = -v0
		v1 := -float32(z[l-1-i])
		out[m+i] = v1
		out[n-1-i] = v1
	}
}

// vorbisSlope precomputes the rising half of a Vorbis slope window of length halfN (Vorbis I Section 4.3.1).
func vorbisSlope(halfN int) []float32 {
	w := make([]float32, halfN)
	for i := range halfN {
		s := math.Sin((float64(i) + 0.5) / float64(halfN) * (math.Pi / 2.0))
		w[i] = float32(math.Sin((math.Pi / 2.0) * s * s))
	}
	return w
}
