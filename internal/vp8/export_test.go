// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp8

// BoolDecoder exposes boolDecoder for unit tests.
type BoolDecoder struct {
	d boolDecoder
}

func (b *BoolDecoder) Init(data []byte) error {
	return b.d.init(data)
}

func (b *BoolDecoder) ReadBool(prob uint8) bool {
	return b.d.readBool(prob)
}

func (b *BoolDecoder) ReadLit(n uint) uint32 {
	return b.d.readLit(n)
}

func (b *BoolDecoder) ReadSigned(n uint) int32 {
	return b.d.readSigned(n)
}

func InverseWHT4x4(in *[16]int16, out *[16]int16) {
	inverseWHT4x4(in, out)
}

func InverseDCT4x4Add(in *[16]int16, dst []byte, stride int) {
	inverseDCT4x4Add(in, dst, stride)
}

var (
	ErrTruncated         = errTruncated
	ErrNoKeyframe        = errNoKeyframe
	ErrInvalidStartCode  = errInvalidStartCode
	ErrInvalidDimensions = errInvalidDimensions
	ErrInvalidPartition  = errInvalidPartition
	ErrInvalidVersion    = errInvalidVersion
)
