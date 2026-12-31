// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package opus

// Exported bridges for black-box unit tests in package opus_test.

type RangeDecoder struct {
	d rangeDecoder
}

func (r *RangeDecoder) Init(buf []byte) {
	r.d.init(buf)
}

func (r *RangeDecoder) Decode(ft uint32) uint32 {
	return r.d.decode(ft)
}

func (r *RangeDecoder) DecodeBin(bits uint) uint32 {
	return r.d.decodeBin(bits)
}

func (r *RangeDecoder) Update(fl, fh, ft uint32) {
	r.d.update(fl, fh, ft)
}

func (r *RangeDecoder) DecBitLogP(logp uint) int {
	return r.d.decBitLogP(logp)
}

func (r *RangeDecoder) DecICDF(icdf []uint8, ftb uint) int {
	return r.d.decICDF(icdf, ftb)
}

func (r *RangeDecoder) DecICDF16(icdf []uint16, ftb uint) int {
	return r.d.decICDF16(icdf, ftb)
}

func (r *RangeDecoder) DecRawBits(n uint) uint32 {
	return r.d.decRawBits(n)
}

func (r *RangeDecoder) DecUint(ft uint32) uint32 {
	return r.d.decUint(ft)
}

func (r *RangeDecoder) Tell() int {
	return r.d.tell()
}

func (r *RangeDecoder) TellFrac() int {
	return r.d.tellFrac()
}

func (r *RangeDecoder) Err() bool {
	return r.d.err
}

func (r *RangeDecoder) Rng() uint32 {
	return r.d.rng
}

func (r *RangeDecoder) SetStateForTellFrac(rng uint32, nbitsTotal int) {
	r.d.rng = rng
	r.d.nbitsTotal = nbitsTotal
}
