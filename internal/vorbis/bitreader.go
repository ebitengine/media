// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package vorbis

import (
	"math"
	"math/bits"
)

// bitReader reads bits LSB-first from a byte slice without panicking on end-of-packet.
type bitReader struct {
	data    []byte
	bytePos int
	acc     uint64
	avail   uint
	eof     bool
}

func newBitReader(data []byte) bitReader {
	return bitReader{
		data: data,
	}
}

func (r *bitReader) refill() {
	for r.avail <= 56 && r.bytePos < len(r.data) {
		r.acc |= uint64(r.data[r.bytePos]) << r.avail
		r.avail += 8
		r.bytePos++
	}
}

// readBits reads n bits (0..32) LSB-first.
// Reading 0 bits returns 0, true.
func (r *bitReader) readBits(n uint) (uint32, bool) {
	if n == 0 {
		return 0, true
	}
	if n > 32 || r.eof {
		r.eof = true
		return 0, false
	}
	if r.avail < n {
		r.refill()
		if r.avail < n {
			r.eof = true
			return 0, false
		}
	}
	v := uint32(r.acc & ((uint64(1) << n) - 1))
	r.acc >>= n
	r.avail -= n
	return v, true
}

func (r *bitReader) readBit() (uint32, bool) {
	return r.readBits(1)
}

// peekBits returns up to n bits (1..32) without advancing, along with the number of available bits.
func (r *bitReader) peekBits(n uint) (uint32, uint) {
	if r.eof {
		return 0, 0
	}
	if r.avail < n {
		r.refill()
	}
	avail := min(r.avail, n)
	if avail == 0 {
		return 0, 0
	}
	return uint32(r.acc & ((uint64(1) << avail) - 1)), avail
}

func (r *bitReader) consumeBits(n uint) {
	r.acc >>= n
	r.avail -= n
}

func (r *bitReader) remainingBits() uint64 {
	if r.eof {
		return 0
	}
	return uint64(r.avail) + uint64(len(r.data)-r.bytePos)*8
}

// ilog returns the minimum number of bits needed to represent x (0 for x <= 0), per Vorbis I Section 9.2.1.
func ilog(x int) int {
	if x <= 0 {
		return 0
	}
	return bits.Len(uint(x))
}

// float32Unpack decodes a Vorbis 32-bit packed float (Vorbis I Section 9.2.2).
func float32Unpack(x uint32) float32 {
	mantissa := x & 0x1fffff
	sign := x & 0x80000000
	exponent := int((x & 0x7fe00000) >> 21)
	v := float64(mantissa)
	if sign != 0 {
		v = -v
	}
	return float32(math.Ldexp(v, exponent-788))
}
