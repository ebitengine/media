// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp8

import (
	"errors"
	"math/bits"
)

var errTruncated = errors.New("vp8: truncated data")

// boolDecoder implements the RFC 6386 Section 7 boolean arithmetic decoder.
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

func (d *boolDecoder) readLit(n uint) uint32 {
	var v uint32
	for range n {
		v <<= 1
		if d.readBool(128) {
			v |= 1
		}
	}
	return v
}

func (d *boolDecoder) readSigned(n uint) int32 {
	v := int32(d.readLit(n))
	if d.readBool(128) {
		v = -v
	}
	return v
}

func (d *boolDecoder) readTree(tree []int8, probs []uint8) int8 {
	var i int8
	for {
		var b int8
		if d.readBool(probs[i>>1]) {
			b = 1
		}
		i = tree[i+b]
		if i <= 0 {
			return -i
		}
	}
}
