// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp9

import "math/bits"

// boolDecoder implements the VP9 Section 9.2 boolean arithmetic decoder.
type boolDecoder struct {
	buf      []byte
	pos      int
	value    uint32
	rangeVal uint32
	bitCount int
}

func (d *boolDecoder) init(data []byte) error {
	if len(data) == 0 {
		return errTruncated
	}
	d.buf = data
	if len(data) >= 2 {
		d.value = uint32(data[0])<<8 | uint32(data[1])
		d.pos = 2
	} else {
		d.value = uint32(data[0]) << 8
		d.pos = 1
	}
	d.rangeVal = 255
	d.bitCount = 0
	// VP9 spec Section 9.2.1: consume the initial marker bit.
	d.readBool(128)
	return nil
}

func (d *boolDecoder) readBool(prob uint8) bool {
	split := 1 + (((d.rangeVal - 1) * uint32(prob)) >> 8)
	bigSplit := split << 8

	var bit bool
	if d.value >= bigSplit {
		bit = true
		d.rangeVal -= split
		d.value -= bigSplit
	} else {
		d.rangeVal = split
	}

	if d.rangeVal < 128 {
		shift := bits.LeadingZeros8(uint8(d.rangeVal))
		d.rangeVal <<= shift
		if d.bitCount+shift < 8 {
			d.value <<= shift
			d.bitCount += shift
		} else {
			rem := 8 - d.bitCount
			d.value <<= rem
			if d.pos < len(d.buf) {
				d.value |= uint32(d.buf[d.pos])
				d.pos++
			}
			left := shift - rem
			d.value <<= left
			d.bitCount = left
		}
	}
	return bit
}

func (d *boolDecoder) readFlag() bool {
	return d.readBool(128)
}

func (d *boolDecoder) readLit(n int) uint32 {
	var v uint32
	for range n {
		v <<= 1
		if d.readBool(128) {
			v |= 1
		}
	}
	return v
}

func (d *boolDecoder) readTree(tree []int8, probs []uint8) int {
	var i int
	for {
		var b int
		if d.readBool(probs[i>>1]) {
			b = 1
		}
		next := int(tree[i+b])
		if next <= 0 {
			return -next
		}
		i = next
	}
}

func (d *boolDecoder) readTreeWithProb(tree []int8, prob uint8) int {
	var i int
	for {
		var b int
		if d.readBool(prob) {
			b = 1
		}
		next := int(tree[i+b])
		if next <= 0 {
			return -next
		}
		i = next
	}
}

// decodeTermSubexp implements VP9 Section 6.3.18 decode_term_subexp.
func (d *boolDecoder) decodeTermSubexp() int {
	if !d.readBool(128) {
		return int(d.readLit(4))
	}
	if !d.readBool(128) {
		return int(d.readLit(4)) + 16
	}
	if !d.readBool(128) {
		return int(d.readLit(5)) + 32
	}
	v := int(d.readLit(7))
	if v < 65 {
		return v + 64
	}
	return (v << 1) - 1 + int(d.readLit(1))
}

func invRecenterNonneg(v, m int) int {
	if v > 2*m {
		return v
	}
	if v&1 == 0 {
		return m + (v >> 1)
	}
	return m - ((v + 1) >> 1)
}

func invRemapProb(deltaProb int, prob uint8) uint8 {
	m := int(prob) - 1
	v := int(invMapTable[deltaProb])
	if (m << 1) <= 255 {
		return uint8(1 + invRecenterNonneg(v, m))
	}
	return uint8(255 - invRecenterNonneg(v, 254-m))
}

func (d *boolDecoder) readDiffUpdateProb(prob uint8) uint8 {
	if !d.readBool(252) {
		return prob
	}
	delta := d.decodeTermSubexp()
	return invRemapProb(delta, prob)
}

func mergeProb(preProb uint8, ct0, ct1 uint32) uint8 {
	den := ct0 + ct1
	if den == 0 {
		return preProb
	}
	prob := uint32(1)
	if ct0 > 0 {
		prob = (ct0*256 + (den >> 1)) / den
		if prob < 1 {
			prob = 1
		} else if prob > 255 {
			prob = 255
		}
	}
	count := min(den, 20)
	factor := (128 * count) / 20
	return uint8((int(preProb)*(256-int(factor)) + int(prob)*int(factor) + 128) >> 8)
}

func adaptProb(preProb uint8, ct0, ct1 uint32, maxWeight uint32) uint8 {
	den := ct0 + ct1
	if den == 0 {
		return preProb
	}
	prob := (ct0*256 + (den >> 1)) / den
	if prob < 1 {
		prob = 1
	} else if prob > 255 {
		prob = 255
	}
	count := min(den, 20)
	factor := (maxWeight * count) / 20
	return uint8((int(preProb)*(256-int(factor)) + int(prob)*int(factor) + 128) >> 8)
}
