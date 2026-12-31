// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package vorbis

import (
	"errors"
	"fmt"
)

type residueConfig struct {
	residueType     int
	begin           int
	end             int
	partitionSize   int
	classifications int
	classbook       int
	books           [][8]int
}

type residueScratch struct {
	classifications []int // flat: [ch * partitionsToRead]
	res2Buf         []float32
	res2Out         [1][]float32
	res2DoNotDecode [1]bool
}

func parseResidue(br *bitReader, codebooks []codebook) (residueConfig, error) {
	rtU, ok := br.readBits(16)
	if !ok {
		return residueConfig{}, errors.New("vorbis: truncated residue type")
	}
	if rtU > 2 {
		return residueConfig{}, fmt.Errorf("vorbis: invalid residue type %d", rtU)
	}

	beginU, ok := br.readBits(24)
	if !ok {
		return residueConfig{}, errors.New("vorbis: truncated residue begin")
	}
	endU, ok := br.readBits(24)
	if !ok {
		return residueConfig{}, errors.New("vorbis: truncated residue end")
	}
	partSizeU, ok := br.readBits(24)
	if !ok {
		return residueConfig{}, errors.New("vorbis: truncated residue partition size")
	}
	classU, ok := br.readBits(6)
	if !ok {
		return residueConfig{}, errors.New("vorbis: truncated residue classifications")
	}
	classbookU, ok := br.readBits(8)
	if !ok {
		return residueConfig{}, errors.New("vorbis: truncated residue classbook")
	}

	classifications := int(classU) + 1
	classbook := int(classbookU)
	if classbook >= len(codebooks) {
		return residueConfig{}, fmt.Errorf("vorbis: residue classbook %d out of range", classbook)
	}
	if codebooks[classbook].dimensions == 0 {
		return residueConfig{}, errors.New("vorbis: residue classbook has zero dimensions")
	}

	cascade := make([]uint8, classifications)
	for i := range classifications {
		lowBits, ok := br.readBits(3)
		if !ok {
			return residueConfig{}, errors.New("vorbis: truncated residue cascade")
		}
		bitflag, ok := br.readBit()
		if !ok {
			return residueConfig{}, errors.New("vorbis: truncated residue cascade flag")
		}
		var highBits uint32
		if bitflag != 0 {
			highBits, ok = br.readBits(5)
			if !ok {
				return residueConfig{}, errors.New("vorbis: truncated residue cascade high bits")
			}
		}
		cascade[i] = uint8((highBits << 3) | lowBits)
	}

	books := make([][8]int, classifications)
	for i := range classifications {
		for j := range 8 {
			if cascade[i]&(1<<j) != 0 {
				bU, ok := br.readBits(8)
				if !ok {
					return residueConfig{}, errors.New("vorbis: truncated residue book")
				}
				b := int(bU)
				if b >= len(codebooks) {
					return residueConfig{}, fmt.Errorf("vorbis: residue book %d out of range", b)
				}
				if codebooks[b].lookupType == 0 || codebooks[b].dimensions == 0 {
					return residueConfig{}, fmt.Errorf("vorbis: residue book %d is not a VQ codebook", b)
				}
				books[i][j] = b
			} else {
				books[i][j] = -1
			}
		}
	}

	return residueConfig{
		residueType:     int(rtU),
		begin:           int(beginU),
		end:             int(endU),
		partitionSize:   int(partSizeU) + 1,
		classifications: classifications,
		classbook:       classbook,
		books:           books,
	}, nil
}

// decode decodes residue vectors for the submap channels in out (each slice has length n/2).
// Hitting end-of-packet during residue decoding stops cleanly per Vorbis I Section 8.6.2.
func (rc *residueConfig) decode(br *bitReader, codebooks []codebook, halfN int, out [][]float32, doNotDecode []bool, scratch *residueScratch) {
	ch := len(out)
	for c := range ch {
		clear(out[c][:halfN])
	}
	if ch == 0 || halfN == 0 {
		return
	}

	if rc.residueType == 2 {
		var anyActive bool
		for c := range ch {
			if !doNotDecode[c] {
				anyActive = true
				break
			}
		}
		if !anyActive {
			return
		}

		totalLen := ch * halfN
		if cap(scratch.res2Buf) < totalLen {
			scratch.res2Buf = make([]float32, totalLen)
		}
		res2Buf := scratch.res2Buf[:totalLen]
		clear(res2Buf)

		scratch.res2Out[0] = res2Buf
		scratch.res2DoNotDecode[0] = false
		rc.decodeType01(br, codebooks, totalLen, scratch.res2Out[:], scratch.res2DoNotDecode[:], 1, scratch)

		for i := range halfN {
			base := i * ch
			for c := range ch {
				out[c][i] = res2Buf[base+c]
			}
		}
		return
	}

	rc.decodeType01(br, codebooks, halfN, out, doNotDecode, rc.residueType, scratch)
}

func (rc *residueConfig) decodeType01(br *bitReader, codebooks []codebook, actualSize int, out [][]float32, doNotDecode []bool, format int, scratch *residueScratch) {
	limitBegin := min(rc.begin, actualSize)
	limitEnd := min(rc.end, actualSize)
	if limitBegin >= limitEnd {
		return
	}

	nToRead := limitEnd - limitBegin
	partitionsToRead := nToRead / rc.partitionSize
	if partitionsToRead == 0 {
		return
	}

	ch := len(out)
	classbook := &codebooks[rc.classbook]
	classwords := classbook.dimensions

	clsNeed := ch * partitionsToRead
	if cap(scratch.classifications) < clsNeed {
		scratch.classifications = make([]int, clsNeed)
	}
	clsBuf := scratch.classifications[:clsNeed]

	for pass := range 8 {
		var partCount int
		for partCount < partitionsToRead {
			if pass == 0 {
				for j := range ch {
					if doNotDecode[j] {
						continue
					}
					temp, ok := classbook.decodeScalar(br)
					if !ok {
						return
					}
					base := j * partitionsToRead
					for i := classwords - 1; i >= 0; i-- {
						if partCount+i < partitionsToRead {
							clsBuf[base+partCount+i] = int(temp % uint32(rc.classifications))
						}
						temp /= uint32(rc.classifications)
					}
				}
			}

			for i := 0; i < classwords && partCount < partitionsToRead; i, partCount = i+1, partCount+1 {
				offset := limitBegin + partCount*rc.partitionSize
				for j := range ch {
					if doNotDecode[j] {
						continue
					}
					vqClass := clsBuf[j*partitionsToRead+partCount]
					if vqClass >= rc.classifications {
						continue
					}
					vqBook := rc.books[vqClass][pass]
					if vqBook < 0 {
						continue
					}
					cb := &codebooks[vqBook]
					dst := out[j][offset : offset+rc.partitionSize]
					if format == 0 {
						step := rc.partitionSize / cb.dimensions
						for k := range step {
							if !cb.decodeVQAddStrided(br, dst[k:], step) {
								return
							}
						}
					} else {
						for k := 0; k < rc.partitionSize; k += cb.dimensions {
							if !cb.decodeVQAdd(br, dst[k:]) {
								return
							}
						}
					}
				}
			}
		}
	}
}
