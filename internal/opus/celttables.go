// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package opus

import (
	"math"
	"math/bits"
)

const (
	celtBands      = 21
	celtOverlap    = 120
	celtMaxFrame   = 960
	celtBitRes     = 3
	celtMaxPulses  = 128
	celtMaxPseudo  = 40
	celtLogMaxPs   = 6
	celtMaxFine    = 8
	celtFineOffset = 21
	celtQThetaOff  = 4
	celtQThetaTW   = 16
	celtCombMinPer = 16
	celtCombMaxPer = 1024
	celtDeemphCoef = 0.850006103515625 // 27853 / 32768
	celtSigScale   = 32768.0
)

// celtEBands are the 21 Bark critical band edges in 2.5 ms bin units (RFC 6716 Table 55).
var celtEBands = [celtBands + 1]int{
	0, 1, 2, 3, 4, 5, 6, 7, 8, 10, 12, 14, 16, 20, 24, 28, 34, 40, 48, 60, 78, 100,
}

// celtEMeans are the mean coarse energies (in 6 dB / log2 units) per band (RFC 6716 Section 4.3.2.1).
var celtEMeans = [celtBands]float64{
	6.4375, 6.25, 5.75, 5.3125, 5.0625,
	4.8125, 4.5, 4.375, 4.875, 4.6875,
	4.5625, 4.4375, 4.875, 4.625, 4.3125,
	4.5, 4.375, 4.625, 4.75, 4.4375,
	3.75,
}

// celtPredCoef are the inter-frame coarse energy prediction coefficients alpha for LM = 0..3.
var celtPredCoef = [4]float64{
	29440.0 / 32768.0,
	26112.0 / 32768.0,
	21248.0 / 32768.0,
	16384.0 / 32768.0,
}

// celtBetaCoef are the inter-frame frequency prediction coefficients beta for LM = 0..3.
var celtBetaCoef = [4]float64{
	30147.0 / 32768.0,
	22282.0 / 32768.0,
	12124.0 / 32768.0,
	6554.0 / 32768.0,
}

const celtBetaIntra = 4915.0 / 32768.0

// celtEProbModel holds the Laplace probability models [LM][intra][2*band + {0:p0, 1:decay}] (RFC 6716 Table 56).
var celtEProbModel = [4][2][2 * celtBands]uint8{
	// LM = 0 (2.5 ms)
	{
		{
			72, 127, 65, 129, 66, 128, 65, 128, 64, 128, 62, 128, 64, 128,
			64, 128, 92, 78, 92, 79, 92, 78, 90, 79, 116, 41, 115, 40,
			114, 40, 132, 26, 132, 26, 145, 17, 161, 12, 176, 10, 177, 11,
		},
		{
			24, 179, 48, 138, 54, 135, 54, 132, 53, 134, 56, 133, 55, 132,
			55, 132, 61, 114, 70, 96, 74, 88, 75, 88, 87, 74, 89, 66,
			91, 67, 100, 59, 108, 50, 120, 40, 122, 37, 97, 43, 78, 50,
		},
	},
	// LM = 1 (5 ms)
	{
		{
			83, 78, 84, 81, 88, 75, 86, 74, 87, 71, 90, 73, 93, 74,
			93, 74, 109, 40, 114, 36, 117, 34, 117, 34, 143, 17, 145, 18,
			146, 19, 162, 12, 165, 10, 178, 7, 189, 6, 190, 8, 177, 9,
		},
		{
			23, 178, 54, 115, 63, 102, 66, 98, 69, 99, 74, 89, 71, 91,
			73, 91, 78, 89, 86, 80, 92, 66, 93, 64, 102, 59, 103, 60,
			104, 60, 117, 52, 123, 44, 138, 35, 133, 31, 97, 38, 77, 45,
		},
	},
	// LM = 2 (10 ms)
	{
		{
			61, 90, 93, 60, 105, 42, 107, 41, 110, 45, 116, 38, 113, 38,
			112, 38, 124, 26, 132, 27, 136, 19, 140, 20, 155, 14, 159, 16,
			158, 18, 170, 13, 177, 10, 187, 8, 192, 6, 175, 9, 159, 10,
		},
		{
			21, 178, 59, 110, 71, 86, 75, 85, 84, 83, 91, 66, 88, 73,
			87, 72, 92, 75, 98, 72, 105, 58, 107, 54, 115, 52, 114, 55,
			112, 56, 129, 51, 132, 40, 150, 33, 140, 29, 98, 35, 77, 42,
		},
	},
	// LM = 3 (20 ms)
	{
		{
			42, 121, 96, 66, 108, 43, 111, 40, 117, 44, 123, 32, 120, 36,
			119, 33, 127, 33, 134, 34, 139, 21, 147, 23, 152, 20, 158, 25,
			154, 26, 166, 21, 173, 16, 184, 13, 184, 10, 150, 13, 139, 15,
		},
		{
			22, 178, 63, 114, 74, 82, 84, 83, 92, 82, 103, 62, 96, 72,
			96, 67, 101, 73, 107, 72, 113, 55, 118, 52, 125, 52, 118, 52,
			117, 55, 135, 49, 137, 39, 157, 32, 145, 29, 97, 33, 77, 40,
		},
	},
}

// celtAllocVectors are the 11 static bit-allocation envelopes (RFC 6716 Table 57).
var celtAllocVectors = [11][celtBands]uint8{
	{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
	{90, 80, 75, 69, 63, 56, 49, 40, 34, 29, 20, 18, 10, 0, 0, 0, 0, 0, 0, 0, 0},
	{110, 100, 90, 84, 78, 71, 65, 58, 51, 45, 39, 32, 26, 20, 12, 0, 0, 0, 0, 0, 0},
	{118, 110, 103, 93, 86, 80, 75, 70, 65, 59, 53, 47, 40, 31, 23, 15, 4, 0, 0, 0, 0},
	{126, 119, 112, 104, 95, 89, 83, 78, 72, 66, 60, 54, 47, 39, 32, 25, 17, 12, 1, 0, 0},
	{134, 127, 120, 114, 103, 97, 91, 85, 78, 72, 66, 60, 54, 47, 41, 35, 29, 23, 16, 10, 1},
	{144, 137, 130, 124, 113, 107, 101, 95, 88, 82, 76, 70, 64, 57, 51, 45, 39, 33, 26, 15, 1},
	{152, 145, 138, 132, 123, 117, 111, 105, 98, 92, 86, 80, 74, 67, 61, 55, 49, 43, 36, 20, 1},
	{162, 155, 148, 142, 133, 127, 121, 115, 108, 102, 96, 90, 84, 77, 71, 65, 59, 53, 46, 30, 1},
	{172, 165, 158, 152, 143, 137, 131, 125, 118, 112, 106, 100, 94, 87, 81, 75, 69, 63, 56, 45, 20},
	{200, 200, 200, 200, 200, 200, 200, 200, 198, 193, 188, 183, 178, 173, 168, 163, 158, 153, 148, 129, 104},
}

// celtLogN holds round(log2(eBands[i+1] - eBands[i]) * 8) for each band.
var celtLogN = [celtBands]int{
	0, 0, 0, 0, 0, 0, 0, 0, 8, 8, 8, 8, 16, 16, 16, 21, 21, 24, 29, 34, 36,
}

// celtTFSelectTable maps [LM][transient][tfSelect][tfChanged] to tf resolution offset (RFC 6716 Table 59).
var celtTFSelectTable = [4][8]int{
	{0, -1, 0, -1, 0, -1, 0, -1},
	{0, -1, 0, -2, 1, 0, 1, -1},
	{0, -2, 0, -3, 2, 0, 1, -1},
	{0, -2, 0, -3, 3, 0, 1, -1},
}

// celtSpreadICDF is the inverse CDF for the band spreading mode (ftb = 5).
var celtSpreadICDF = []uint8{25, 23, 2, 0}

// celtTrimICDF is the inverse CDF for the allocation tilt/trim parameter (ftb = 7).
var celtTrimICDF = []uint8{126, 124, 119, 109, 87, 41, 19, 9, 4, 2, 0}

// celtTapsetICDF is the inverse CDF for the postfilter tapset index (ftb = 2).
var celtTapsetICDF = []uint8{2, 1, 0}

// celtPostfilterGains holds the 3 tapset weight triplets [tapset][0..2] (RFC 6716 Section 4.3.7.2).
var celtPostfilterGains = [3][3]float64{
	{0.3066406250, 0.2170410156, 0.1296386719},
	{0.4638671875, 0.2680664062, 0.0},
	{0.7998046875, 0.1000976562, 0.0},
}

// celtWindow is the 120-sample CELT overlap-add window (RFC 6716 Section 4.3.7).
// w[n] = sin((pi/2) * sin^2((pi/2) * (n + 0.5) / 120))
var celtWindow [celtOverlap]float64

// celtCacheIndex maps (lm+1)*celtBands + band (lm = -1..3) to an offset in celtCacheBits, or -1 if unused.
var celtCacheIndex [5 * celtBands]int16

// celtCacheBits stores the PVQ pulse-to-bit lookup tables for all unique (N, lm) pairs.
var celtCacheBits []uint8

// celtCacheCaps stores the RFC 6716 per-band bit allocation caps for [2*LM + C - 1][band].
var celtCacheCaps = [8][celtBands]uint8{
	// LM=0, C=1
	{224, 224, 224, 224, 224, 224, 224, 224, 160, 160, 160, 160, 185, 185, 185, 178, 178, 168, 134, 61, 37},
	// LM=0, C=2
	{224, 224, 224, 224, 224, 224, 224, 224, 240, 240, 240, 240, 207, 207, 207, 198, 198, 183, 144, 66, 40},
	// LM=1, C=1
	{160, 160, 160, 160, 160, 160, 160, 160, 185, 185, 185, 185, 193, 193, 193, 183, 183, 172, 138, 64, 38},
	// LM=1, C=2
	{240, 240, 240, 240, 240, 240, 240, 240, 207, 207, 207, 207, 204, 204, 204, 193, 193, 180, 143, 66, 40},
	// LM=2, C=1
	{185, 185, 185, 185, 185, 185, 185, 185, 193, 193, 193, 193, 193, 193, 193, 183, 183, 172, 138, 65, 39},
	// LM=2, C=2
	{207, 207, 207, 207, 207, 207, 207, 207, 204, 204, 204, 204, 201, 201, 201, 188, 188, 176, 141, 66, 40},
	// LM=3, C=1
	{193, 193, 193, 193, 193, 193, 193, 193, 193, 193, 193, 193, 194, 194, 194, 184, 184, 173, 139, 65, 39},
	// LM=3, C=2
	{204, 204, 204, 204, 204, 204, 204, 204, 201, 201, 201, 201, 198, 198, 198, 187, 187, 175, 140, 66, 40},
}

func init() {
	// Initialize the 120-sample CELT overlap window.
	for i := range celtOverlap {
		s := math.Sin(0.5 * math.Pi * (float64(i) + 0.5) / float64(celtOverlap))
		celtWindow[i] = math.Sin(0.5 * math.Pi * s * s)
	}
	initCELTPulseCache()
}

// celtBandwidthEndBand maps Opus Bandwidth to the CELT endBand (RFC 6716 Section 4.3).
func celtBandwidthEndBand(bw Bandwidth) int {
	switch bw {
	case BandwidthNB:
		return 13
	case BandwidthMB, BandwidthWB:
		return 17
	case BandwidthSWB:
		return 19
	default:
		return 21
	}
}

// celtGetPulses maps a pseudo-pulse index (0..40) to the actual PVQ pulse count K (RFC 6716 Section 4.3.4.2).
func celtGetPulses(i int) int {
	if i < 8 {
		return i
	}
	return (8 + (i & 7)) << ((i >> 3) - 1)
}

// celtLog2FracExact computes log2(val) in 1/(1<<frac) units matching libopus celt/cwrs.c log2_frac.
func celtLog2FracExact(val uint32, frac int) int {
	l := bits.Len32(val)
	if val&(val-1) == 0 {
		return (l - 1) << frac
	}
	// Normalize val into [2^15, 2^16] with upward rounding (ceiling).
	var v uint64
	if l > 16 {
		v = uint64(((val - 1) >> (l - 16)) + 1)
	} else {
		v = uint64(val) << (16 - l)
	}
	res := (l - 1) << frac
	for {
		b := int(v >> 16)
		res += b << frac
		v = (v + uint64(b)) >> b
		v = (v*v + 0x7FFF) >> 15
		if frac <= 0 {
			break
		}
		frac--
	}
	if v > 0x8000 {
		res++
	}
	return res
}

// initCELTPulseCache builds celtCacheIndex, celtCacheBits, and celtCacheCaps
// matching libopus celt/rate.c compute_pulse_cache for the 48 kHz mode.
func initCELTPulseCache() {
	// Collect unique N values and build direct PVQ bit tables for each (lm, band).
	var index [5 * celtBands]int16
	for i := range index {
		index[i] = -1
	}

	// Map N -> offset in celtCacheBits for direct PVQ tables (since cache_bits for a given N is identical).
	type cacheKey struct {
		n  int
		lm int
	}
	seen := make(map[cacheKey]int16)
	var bitsBuf []uint8

	for j := range 5 {
		lm := j - 1
		for i := range celtBands {
			n0 := celtEBands[i+1] - celtEBands[i]
			var n int
			if lm == -1 {
				if n0&1 != 0 {
					continue
				}
				n = n0 >> 1
			} else {
				n = n0 << lm
			}
			if n < 1 {
				continue
			}

			key := cacheKey{
				n:  n,
				lm: lm,
			}
			if off, ok := seen[key]; ok {
				index[j*celtBands+i] = off
				continue
			}

			// Compute required bits for K = 0..celtMaxPulses using V(N, K).
			var row [celtMaxPulses + 1]uint32
			maxDirectK := celtNCWRSURow(n, celtMaxPulses, row[:])

			var entry [celtMaxPseudo + 1]uint8
			var maxPs int
			for p := 1; p <= celtMaxPseudo; p++ {
				k := celtGetPulses(p)
				if k > maxDirectK {
					break
				}
				b := celtLog2FracExact(row[k], celtBitRes)
				if b > 256 {
					break
				}
				entry[p] = uint8(b - 1)
				maxPs = p
			}
			if maxPs == 0 {
				continue
			}
			entry[0] = uint8(maxPs)

			off := int16(len(bitsBuf))
			bitsBuf = append(bitsBuf, entry[:maxPs+1]...)
			seen[key] = off
			index[j*celtBands+i] = off
		}
	}

	celtCacheIndex = index
	celtCacheBits = bitsBuf
}

// celtNCWRSURow computes u[k] = V(n, k) for k = 0..kMax, stopping before uint32 overflow,
// and returns the largest k that fits in uint32 (RFC 6716 Section 4.3.4.2).
func celtNCWRSURow(n, kMax int, u []uint32) int {
	u[0] = 1
	if n == 0 {
		return 0
	}
	if n == 1 {
		for k := 1; k <= kMax; k++ {
			u[k] = 2
		}
		return kMax
	}
	if n == 2 {
		for k := 1; k <= kMax; k++ {
			u[k] = uint32(4 * k)
		}
		return kMax
	}
	// Start from V(1, k): V(1, 0) = 1, V(1, k>=1) = 2.
	// Actually use U(n, k) recurrence where V(n, k) = U(n, k) + U(n, k+1):
	// U(n, 0) = 0, U(n, 1) = 1 for all n >= 1;
	// U(n, k) = U(n-1, k) + U(n, k-1) + U(n-1, k-1).
	// Equivalently for V(n, k) directly:
	// V(1, 0) = 1, V(1, k) = 2 (k >= 1);
	// V(n, 0) = 1, V(n, k) = V(n-1, k) + V(n, k-1) + V(n-1, k-1).
	for k := 1; k <= kMax; k++ {
		u[k] = 2
	}
	validMax := kMax
	for i := 2; i <= n; i++ {
		prev := uint32(1) // V(i-1, 0)
		curr := uint32(1) // V(i, 0)
		for k := 1; k <= validMax; k++ {
			up := u[k] // V(i-1, k)
			sum := uint64(up) + uint64(curr) + uint64(prev)
			if sum > math.MaxUint32 {
				validMax = k - 1
				break
			}
			prev = up
			curr = uint32(sum)
			u[k] = curr
		}
	}
	return validMax
}
