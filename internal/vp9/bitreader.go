// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp9

import "errors"

var errTruncated = errors.New("vp9: truncated data")

// bitReader reads big-endian bits from the VP9 uncompressed header.
type bitReader struct {
	data   []byte
	bitPos int
	err    error
}

func (r *bitReader) init(data []byte) {
	r.data = data
	r.bitPos = 0
	r.err = nil
}

func (r *bitReader) readBit() uint32 {
	if r.err != nil {
		return 0
	}
	byteIdx := r.bitPos >> 3
	if byteIdx >= len(r.data) {
		r.err = errTruncated
		return 0
	}
	shift := uint(7 - (r.bitPos & 7))
	r.bitPos++
	return uint32((r.data[byteIdx] >> shift) & 1)
}

func (r *bitReader) readBool() bool {
	return r.readBit() != 0
}

func (r *bitReader) readLiteral(n int) uint32 {
	var v uint32
	for range n {
		v = (v << 1) | r.readBit()
	}
	return v
}

func (r *bitReader) readSignedLiteral(n int) int32 {
	v := int32(r.readLiteral(n))
	if r.readBit() != 0 {
		return -v
	}
	return v
}

func (r *bitReader) byteAlign() {
	if rem := r.bitPos & 7; rem != 0 {
		r.bitPos += 8 - rem
	}
	if r.err == nil && (r.bitPos>>3) > len(r.data) {
		r.err = errTruncated
	}
}

func (r *bitReader) byteOffset() int {
	return r.bitPos >> 3
}
