// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package vorbis

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
)

const (
	codebookSync       = 0x564342
	huffmanFastBits    = 10
	huffmanFastSize    = 1 << huffmanFastBits
	maxCodebookEntries = 1 << 20
	maxLookupValues    = 1 << 22
	maxPrecomputedVQ   = 1 << 18
)

type huffmanNode struct {
	children [2]int32 // >= 0: child node index; < 0: -(symbol+1); 0: unassigned (root is index 0)
}

type codebook struct {
	dimensions int
	entries    int
	usedCount  int

	// Fast lookup table for codewords with length <= huffmanFastBits.
	// Entry layout: (symbol << 5) | length. Zero means not in fast table.
	fastTable []uint32
	// Binary tree for decoding codewords longer than huffmanFastBits (or when fastTable misses).
	nodes []huffmanNode

	lookupType    int
	minVal        float32
	deltaVal      float32
	sequenceP     bool
	lookupValues  int
	multiplicands []uint16
	vqTable       []float32 // optional pre-unpacked table of length entries*dimensions
}

func parseCodebook(br *bitReader) (codebook, error) {
	sync, ok := br.readBits(24)
	if !ok || sync != codebookSync {
		return codebook{}, errors.New("vorbis: invalid codebook sync pattern")
	}

	dimsU, ok := br.readBits(16)
	if !ok {
		return codebook{}, errors.New("vorbis: truncated codebook dimensions")
	}
	entriesU, ok := br.readBits(24)
	if !ok {
		return codebook{}, errors.New("vorbis: truncated codebook entries")
	}

	dims := int(dimsU)
	entries := int(entriesU)
	if entries > maxCodebookEntries {
		return codebook{}, fmt.Errorf("vorbis: codebook entries %d exceeds limit", entries)
	}

	ordered, ok := br.readBit()
	if !ok {
		return codebook{}, errors.New("vorbis: truncated codebook ordered flag")
	}

	var lengths []uint8
	var usedCount int
	if ordered == 0 {
		sparse, ok := br.readBit()
		if !ok {
			return codebook{}, errors.New("vorbis: truncated codebook sparse flag")
		}
		// Each unordered entry consumes at least 1 bit (sparse) or 5 bits (non-sparse).
		minBitsPerEntry := uint64(5)
		if sparse != 0 {
			minBitsPerEntry = 1
		}
		if uint64(entries)*minBitsPerEntry > br.remainingBits() {
			return codebook{}, errors.New("vorbis: codebook entries exceed remaining packet data")
		}
		lengths = make([]uint8, entries)
		for i := range entries {
			if sparse != 0 {
				flag, ok := br.readBit()
				if !ok {
					return codebook{}, errors.New("vorbis: truncated sparse codebook")
				}
				if flag == 0 {
					continue
				}
			}
			l, ok := br.readBits(5)
			if !ok {
				return codebook{}, errors.New("vorbis: truncated codebook length")
			}
			lengths[i] = uint8(l + 1)
			usedCount++
		}
	} else {
		curLenU, ok := br.readBits(5)
		if !ok {
			return codebook{}, errors.New("vorbis: truncated ordered codebook length")
		}
		curLen := int(curLenU) + 1
		lengths = make([]uint8, entries)
		var curEntry int
		for curEntry < entries {
			if curLen > 32 {
				return codebook{}, errors.New("vorbis: codebook codeword length exceeds 32")
			}
			numBits := uint(ilog(entries - curEntry))
			num, ok := br.readBits(numBits)
			if !ok {
				return codebook{}, errors.New("vorbis: truncated ordered codebook count")
			}
			if int(num) > entries-curEntry {
				return codebook{}, errors.New("vorbis: ordered codebook count exceeds entries")
			}
			for j := range int(num) {
				lengths[curEntry+j] = uint8(curLen)
			}
			curEntry += int(num)
			usedCount += int(num)
			curLen++
		}
	}

	cb := codebook{
		dimensions: dims,
		entries:    entries,
		usedCount:  usedCount,
	}
	if err := cb.buildHuffman(lengths); err != nil {
		return codebook{}, err
	}

	lookupTypeU, ok := br.readBits(4)
	if !ok {
		return codebook{}, errors.New("vorbis: truncated codebook lookup type")
	}
	cb.lookupType = int(lookupTypeU)
	switch cb.lookupType {
	case 0:
		// Scalar codebook, no VQ values.
	case 1, 2:
		if dims == 0 {
			return codebook{}, errors.New("vorbis: VQ codebook has zero dimensions")
		}
		minU, ok := br.readBits(32)
		if !ok {
			return codebook{}, errors.New("vorbis: truncated codebook min value")
		}
		deltaU, ok := br.readBits(32)
		if !ok {
			return codebook{}, errors.New("vorbis: truncated codebook delta value")
		}
		valBitsU, ok := br.readBits(4)
		if !ok {
			return codebook{}, errors.New("vorbis: truncated codebook value bits")
		}
		seqP, ok := br.readBit()
		if !ok {
			return codebook{}, errors.New("vorbis: truncated codebook sequence flag")
		}

		cb.minVal = float32Unpack(minU)
		cb.deltaVal = float32Unpack(deltaU)
		valBits := uint(valBitsU) + 1
		cb.sequenceP = seqP != 0

		var lookupVals int
		if cb.lookupType == 1 {
			lookupVals = lookup1Values(entries, dims)
		} else {
			if uint64(entries)*uint64(dims) > maxLookupValues {
				return codebook{}, errors.New("vorbis: codebook lookup values exceed limit")
			}
			lookupVals = entries * dims
		}
		if lookupVals > maxLookupValues {
			return codebook{}, errors.New("vorbis: codebook lookup values exceed limit")
		}
		if uint64(lookupVals)*uint64(valBits) > br.remainingBits() {
			return codebook{}, errors.New("vorbis: codebook multiplicands exceed remaining packet data")
		}

		cb.lookupValues = lookupVals
		cb.multiplicands = make([]uint16, lookupVals)
		for i := range lookupVals {
			m, ok := br.readBits(valBits)
			if !ok {
				return codebook{}, errors.New("vorbis: truncated codebook multiplicands")
			}
			cb.multiplicands[i] = uint16(m)
		}

		// Pre-unpack VQ table when small enough to fit comfortably in memory.
		if uint64(entries)*uint64(dims) <= maxPrecomputedVQ && entries > 0 {
			cb.vqTable = make([]float32, entries*dims)
			for e := range entries {
				if lengths[e] == 0 {
					continue
				}
				cb.unpackEntry(e, cb.vqTable[e*dims:(e+1)*dims])
			}
		}
	default:
		return codebook{}, fmt.Errorf("vorbis: invalid codebook lookup type %d", cb.lookupType)
	}

	return cb, nil
}

// buildHuffman constructs the Vorbis canonical Huffman tree and fast lookup table.
func (cb *codebook) buildHuffman(lengths []uint8) error {
	if cb.usedCount == 0 {
		return nil
	}

	if cb.usedCount == 1 {
		var onlySym int
		var onlyLen uint8
		for i, l := range lengths {
			if l != 0 {
				onlySym = i
				onlyLen = l
				break
			}
		}
		if onlyLen != 1 {
			return errors.New("vorbis: single-entry codebook must have codeword length 1")
		}
		cb.fastTable = make([]uint32, huffmanFastSize)
		val := (uint32(onlySym) << 5) | 1
		// Codeword is a single 0 bit; populate all even indices in fastTable.
		for idx := 0; idx < huffmanFastSize; idx += 2 {
			cb.fastTable[idx] = val
		}
		cb.nodes = []huffmanNode{
			{
				children: [2]int32{-int32(onlySym + 1), 0},
			},
		}
		return nil
	}

	// Assign codewords in entry order per Vorbis I Section 3.2.1.
	var marker [33]uint64
	codewords := make([]uint32, len(lengths))

	for i, l := range lengths {
		if l == 0 {
			continue
		}
		entry := marker[l]
		if (entry >> l) != 0 {
			return errors.New("vorbis: oversubscribed Huffman tree")
		}
		// Bit-reverse the l-bit codeword so bit 0 corresponds to the root decision (LSB-first).
		codewords[i] = bits.Reverse32(uint32(entry)) >> (32 - l)

		for j := int(l); j > 0; j-- {
			if marker[j]&1 != 0 {
				if j == 1 {
					marker[1]++
				} else {
					marker[j] = marker[j-1] << 1
				}
				break
			}
			marker[j]++
		}
		for j := int(l) + 1; j <= 32; j++ {
			if (marker[j] >> 1) == entry {
				entry = marker[j]
				marker[j] = marker[j-1] << 1
			} else {
				break
			}
		}
	}

	// Reject underpopulated trees.
	for j := 1; j <= 32; j++ {
		if marker[j]&((uint64(1)<<j)-1) != 0 {
			return errors.New("vorbis: underpopulated Huffman tree")
		}
	}

	cb.fastTable = make([]uint32, huffmanFastSize)
	var hasLong bool
	for i, l := range lengths {
		if l == 0 {
			continue
		}
		if l <= huffmanFastBits {
			cw := int(codewords[i])
			step := 1 << l
			val := (uint32(i) << 5) | uint32(l)
			for idx := cw; idx < huffmanFastSize; idx += step {
				cb.fastTable[idx] = val
			}
		} else {
			hasLong = true
		}
	}

	if hasLong {
		cb.nodes = make([]huffmanNode, 1, cb.usedCount)
		for i, l := range lengths {
			if l == 0 {
				continue
			}
			cw := codewords[i]
			nodeIdx := int32(0)
			for b := range int(l) - 1 {
				bit := (cw >> b) & 1
				next := cb.nodes[nodeIdx].children[bit]
				if next == 0 {
					next = int32(len(cb.nodes))
					cb.nodes[nodeIdx].children[bit] = next
					cb.nodes = append(cb.nodes, huffmanNode{})
				} else if next < 0 {
					return errors.New("vorbis: conflicting Huffman codeword")
				}
				nodeIdx = next
			}
			lastBit := (cw >> (l - 1)) & 1
			if cb.nodes[nodeIdx].children[lastBit] != 0 {
				return errors.New("vorbis: duplicate Huffman codeword")
			}
			cb.nodes[nodeIdx].children[lastBit] = -int32(i + 1)
		}
	}

	return nil
}

// decodeScalar decodes one Huffman symbol from br.
// Returns (symbol, true) on success, or (0, false) on EOF or invalid codeword.
func (cb *codebook) decodeScalar(br *bitReader) (uint32, bool) {
	if cb.usedCount == 0 {
		br.eof = true
		return 0, false
	}

	peek, avail := br.peekBits(huffmanFastBits)
	if avail == 0 {
		br.eof = true
		return 0, false
	}

	entry := cb.fastTable[peek]
	if entry != 0 {
		clen := uint(entry & 31)
		if avail < clen {
			br.eof = true
			return 0, false
		}
		br.consumeBits(clen)
		return entry >> 5, true
	}

	if len(cb.nodes) == 0 {
		br.eof = true
		return 0, false
	}

	var nodeIdx int32
	for {
		bit, ok := br.readBit()
		if !ok {
			return 0, false
		}
		next := cb.nodes[nodeIdx].children[bit]
		if next < 0 {
			return uint32(-next - 1), true
		}
		if next == 0 {
			br.eof = true
			return 0, false
		}
		nodeIdx = next
	}
}

func (cb *codebook) unpackEntry(entry int, dst []float32) {
	var last float32
	if cb.lookupType == 1 {
		indexDivisor := 1
		lv := cb.lookupValues
		for i := range cb.dimensions {
			off := (entry / indexDivisor) % lv
			val := float32(cb.multiplicands[off])*cb.deltaVal + cb.minVal + last
			dst[i] = val
			if cb.sequenceP {
				last = val
			}
			indexDivisor *= lv
		}
	} else {
		base := entry * cb.dimensions
		for i := range cb.dimensions {
			val := float32(cb.multiplicands[base+i])*cb.deltaVal + cb.minVal + last
			dst[i] = val
			if cb.sequenceP {
				last = val
			}
		}
	}
}

// decodeVQ decodes one VQ vector of length cb.dimensions into dst.
func (cb *codebook) decodeVQ(br *bitReader, dst []float32) bool {
	sym, ok := cb.decodeScalar(br)
	if !ok {
		return false
	}
	if cb.vqTable != nil {
		off := int(sym) * cb.dimensions
		copy(dst[:cb.dimensions], cb.vqTable[off:off+cb.dimensions])
		return true
	}
	cb.unpackEntry(int(sym), dst[:cb.dimensions])
	return true
}

// decodeVQAdd decodes one VQ vector and adds it to dst (up to min(len(dst), cb.dimensions)).
func (cb *codebook) decodeVQAdd(br *bitReader, dst []float32) bool {
	sym, ok := cb.decodeScalar(br)
	if !ok {
		return false
	}
	n := min(len(dst), cb.dimensions)
	if cb.vqTable != nil {
		vec := cb.vqTable[int(sym)*cb.dimensions:]
		for i := range n {
			dst[i] += vec[i]
		}
		return true
	}
	var last float32
	if cb.lookupType == 1 {
		indexDivisor := 1
		lv := cb.lookupValues
		for i := range n {
			off := (int(sym) / indexDivisor) % lv
			val := float32(cb.multiplicands[off])*cb.deltaVal + cb.minVal + last
			dst[i] += val
			if cb.sequenceP {
				last = val
			}
			indexDivisor *= lv
		}
	} else {
		base := int(sym) * cb.dimensions
		for i := range n {
			val := float32(cb.multiplicands[base+i])*cb.deltaVal + cb.minVal + last
			dst[i] += val
			if cb.sequenceP {
				last = val
			}
		}
	}
	return true
}

// decodeVQAddStrided decodes one VQ vector and adds element d to dst[d*stride].
func (cb *codebook) decodeVQAddStrided(br *bitReader, dst []float32, stride int) bool {
	sym, ok := cb.decodeScalar(br)
	if !ok {
		return false
	}
	if cb.vqTable != nil {
		vec := cb.vqTable[int(sym)*cb.dimensions:]
		for d := range cb.dimensions {
			dst[d*stride] += vec[d]
		}
		return true
	}
	var last float32
	if cb.lookupType == 1 {
		indexDivisor := 1
		lv := cb.lookupValues
		for d := range cb.dimensions {
			off := (int(sym) / indexDivisor) % lv
			val := float32(cb.multiplicands[off])*cb.deltaVal + cb.minVal + last
			dst[d*stride] += val
			if cb.sequenceP {
				last = val
			}
			indexDivisor *= lv
		}
	} else {
		base := int(sym) * cb.dimensions
		for d := range cb.dimensions {
			val := float32(cb.multiplicands[base+d])*cb.deltaVal + cb.minVal + last
			dst[d*stride] += val
			if cb.sequenceP {
				last = val
			}
		}
	}
	return true
}

// lookup1Values returns the largest integer r such that r^dims <= entries (Vorbis I Section 3.2.1).
func lookup1Values(entries, dims int) int {
	if entries <= 0 || dims <= 0 {
		return 0
	}
	r := max(int(math.Floor(math.Pow(float64(entries), 1.0/float64(dims)))), 1)
	for powLE(r+1, dims, entries) {
		r++
	}
	for r > 0 && !powLE(r, dims, entries) {
		r--
	}
	return r
}

func powLE(base, exp, limit int) bool {
	acc := 1
	for range exp {
		if base > 0 && acc > limit/base {
			return false
		}
		acc *= base
	}
	return acc <= limit
}
