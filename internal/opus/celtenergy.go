// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package opus

import "math"

const (
	laplaceLogMinP = 0
	laplaceMinP    = 1 << laplaceLogMinP
	laplaceNMin    = 16
	laplaceFT      = 32768
)

var celtSmallEnergyICDF = []uint8{2, 1, 0}

// celtDecLaplace decodes a Laplace-distributed integer per RFC 6716 Section 4.1.4.
func celtDecLaplace(rd *rangeDecoder, fs uint32, decay uint32) int {
	var val int
	fm := rd.decodeBin(15)
	var fl uint32
	if fm >= fs {
		val++
		fl = fs
		fs = ((laplaceFT-laplaceMinP*(2*laplaceNMin)-fs)*(16384-decay))>>15 + laplaceMinP
		for fs > laplaceMinP && fm >= fl+2*fs {
			fs *= 2
			fl += fs
			fs = ((fs-2*laplaceMinP)*decay)>>15 + laplaceMinP
			val++
		}
		if fs <= laplaceMinP {
			di := int((fm - fl) >> (laplaceLogMinP + 1))
			val += di
			fl += uint32(2 * di * laplaceMinP)
		}
		if fm < fl+fs {
			val = -val
		} else {
			fl += fs
		}
	}
	rd.update(fl, min(fl+fs, laplaceFT), laplaceFT)
	return val
}

// celtUnquantCoarseEnergy decodes coarse band energies in 6 dB (log2) units (RFC 6716 Section 4.3.2.1).
func celtUnquantCoarseEnergy(start, end int, oldEBands *[2][celtBands]float64, intra bool, rd *rangeDecoder, cCount, lm, nbBytes int) {
	alpha := celtPredCoef[lm]
	beta := celtBetaCoef[lm]
	var probIdx int
	if intra {
		alpha = 0
		beta = celtBetaIntra
		probIdx = 1
	}
	probModel := &celtEProbModel[lm][probIdx]
	budget := nbBytes * 8
	var prev [2]float64

	for i := start; i < end; i++ {
		for c := range cCount {
			tell := rd.tell()
			var qi int
			if budget-tell >= 15 {
				pi := 2 * min(i, 20)
				qi = celtDecLaplace(rd, uint32(probModel[pi])<<7, uint32(probModel[pi+1])<<6)
			} else if budget-tell >= 2 {
				qi = -rd.decICDF(celtSmallEnergyICDF, 2)
			} else if budget-tell >= 1 {
				qi = -rd.decBitLogP(1)
			} else {
				qi = -1
			}
			q := float64(qi)
			oldE := max(-9.0, oldEBands[c][i])
			oldEBands[c][i] = max(-28.0, alpha*oldE+prev[c]+q)
			prev[c] = prev[c] + q - beta*q
		}
	}
}

// celtUnquantFineEnergy decodes fine energy refinement bits (RFC 6716 Section 4.3.2.2).
func celtUnquantFineEnergy(start, end int, oldEBands *[2][celtBands]float64, fineQuant *[celtBands]int, rd *rangeDecoder, cCount int) {
	for i := start; i < end; i++ {
		fq := fineQuant[i]
		if fq <= 0 {
			continue
		}
		scale := 1.0 / float64(int(1)<<fq)
		for c := range cCount {
			q2 := rd.decRawBits(uint(fq))
			offset := (float64(q2)+0.5)*scale - 0.5
			oldEBands[c][i] += offset
		}
	}
}

// celtUnquantEnergyFinalise decodes leftover energy refinement bits after PVQ decoding (RFC 6716 Section 4.3.2.3).
func celtUnquantEnergyFinalise(start, end int, oldEBands *[2][celtBands]float64, fineQuant *[celtBands]int, finePriority *[celtBands]int, bitsLeft int, rd *rangeDecoder, cCount int) {
	for prio := range 2 {
		for i := start; i < end && bitsLeft >= cCount; i++ {
			if fineQuant[i] >= celtMaxFine || finePriority[i] != prio {
				continue
			}
			scale := 1.0 / float64(int(1)<<(fineQuant[i]+1))
			for c := range cCount {
				q2 := rd.decRawBits(1)
				offset := (float64(q2) - 0.5) * scale
				oldEBands[c][i] += offset
				bitsLeft--
			}
		}
	}
}

// celtDenormaliseBands scales normalized band shapes X by 2^(oldEBands[i] + eMeans[i]) into freq (RFC 6716 Section 4.3.6).
func celtDenormaliseBands(start, end, lm, frameSize int, x []float64, freq []float64, bandLogE *[celtBands]float64) {
	startBin := celtEBands[start] << lm
	clear(freq[:startBin])
	for i := start; i < end; i++ {
		lg := bandLogE[i] + celtEMeans[i]
		g := math.Exp2(min(32.0, lg))
		lo := celtEBands[i] << lm
		hi := celtEBands[i+1] << lm
		for j := lo; j < hi; j++ {
			freq[j] = x[j] * g
		}
	}
	endBin := celtEBands[end] << lm
	if endBin < frameSize {
		clear(freq[endBin:frameSize])
	}
}
