// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package opus

import "math/bits"

const (
	ecSymBits    = 8
	ecCodeBits   = 32
	ecSymMax     = (1 << ecSymBits) - 1
	ecCodeTop    = uint32(1) << (ecCodeBits - 1)
	ecCodeBot    = ecCodeTop >> ecSymBits
	ecCodeExtra  = (ecCodeBits-2)%ecSymBits + 1
	ecWindowSize = 32
	ecUintBits   = 8
)

// rangeDecoder implements the RFC 6716 Section 4.1 entropy decoder.
type rangeDecoder struct {
	buf        []byte
	offs       int
	endOffs    int
	endWindow  uint32
	nEndBits   uint
	nbitsTotal int
	rng        uint32
	val        uint32
	ext        uint32
	rem        int
	err        bool
}

// init resets d to decode from buf without allocating.
func (d *rangeDecoder) init(buf []byte) {
	d.buf = buf
	d.offs = 0
	d.endOffs = 0
	d.endWindow = 0
	d.nEndBits = 0
	d.ext = 0
	d.err = false

	b0 := d.readByte()
	d.rem = int(b0 & 1)
	d.rng = 1 << ecCodeExtra
	d.val = d.rng - 1 - uint32(b0>>(ecSymBits-ecCodeExtra))
	d.nbitsTotal = ecCodeBits + 1 - ((ecCodeBits-ecCodeExtra)/ecSymBits)*ecSymBits
	d.normalize()
}

func (d *rangeDecoder) readByte() byte {
	if d.offs < len(d.buf) {
		b := d.buf[d.offs]
		d.offs++
		return b
	}
	return 0
}

func (d *rangeDecoder) readByteFromEnd() byte {
	if d.endOffs < len(d.buf) {
		d.endOffs++
		return d.buf[len(d.buf)-d.endOffs]
	}
	return 0
}

func (d *rangeDecoder) normalize() {
	for d.rng <= ecCodeBot {
		d.nbitsTotal += ecSymBits
		d.rng <<= ecSymBits
		b := d.readByte()
		sym := uint32((d.rem<<(ecSymBits-1))|int(b>>1)) & ecSymMax
		d.rem = int(b & 1)
		d.val = ((d.val << ecSymBits) + (ecSymMax - sym)) & (ecCodeTop - 1)
	}
}

// decode returns the cumulative frequency value in [0, ft) for a symbol with total frequency ft.
// Callers must follow decode with update before any other range decoder operation.
func (d *rangeDecoder) decode(ft uint32) uint32 {
	d.ext = d.rng / ft
	s := d.val / d.ext
	return ft - min(s+1, ft)
}

// decodeBin returns the cumulative frequency value in [0, 1<<bits) for a power-of-two total frequency.
// Callers must follow decodeBin with update before any other range decoder operation.
func (d *rangeDecoder) decodeBin(bits uint) uint32 {
	ft := uint32(1) << bits
	d.ext = d.rng >> bits
	s := d.val / d.ext
	return ft - min(s+1, ft)
}

// update advances the range decoder state after decode or decodeBin for the interval [fl, fh) of [0, ft).
func (d *rangeDecoder) update(fl, fh, ft uint32) {
	s := d.ext * (ft - fh)
	d.val -= s
	if fl > 0 {
		d.rng = d.ext * (fh - fl)
	} else {
		d.rng -= s
	}
	d.normalize()
}

// decBitLogP decodes a binary symbol where 1 has probability 1/(1<<logp).
func (d *rangeDecoder) decBitLogP(logp uint) int {
	r := d.rng
	v := d.val
	s := r >> logp
	if v < s {
		d.rng = s
		d.normalize()
		return 1
	}
	d.val = v - s
	d.rng = r - s
	d.normalize()
	return 0
}

// decICDF decodes a symbol using an 8-bit inverse CDF table with total frequency 1<<ftb.
func (d *rangeDecoder) decICDF(icdf []uint8, ftb uint) int {
	s := d.rng
	v := d.val
	r := s >> ftb
	var t uint32
	ret := -1
	for {
		ret++
		t = s
		if ret < len(icdf) {
			s = r * uint32(icdf[ret])
		} else {
			s = 0
		}
		if v >= s {
			break
		}
	}
	d.val = v - s
	d.rng = t - s
	d.normalize()
	return ret
}

// decICDF16 decodes a symbol using a 16-bit inverse CDF table with total frequency 1<<ftb.
func (d *rangeDecoder) decICDF16(icdf []uint16, ftb uint) int {
	s := d.rng
	v := d.val
	r := s >> ftb
	var t uint32
	ret := -1
	for {
		ret++
		t = s
		if ret < len(icdf) {
			s = r * uint32(icdf[ret])
		} else {
			s = 0
		}
		if v >= s {
			break
		}
	}
	d.val = v - s
	d.rng = t - s
	d.normalize()
	return ret
}

// decRawBits reads n (0..25) LSB-first raw bits from the tail of the packet buffer.
func (d *rangeDecoder) decRawBits(n uint) uint32 {
	window := d.endWindow
	avail := d.nEndBits
	if avail < n {
		for avail <= ecWindowSize-ecSymBits {
			window |= uint32(d.readByteFromEnd()) << avail
			avail += ecSymBits
		}
	}
	ret := window & ((uint32(1) << n) - 1)
	d.endWindow = window >> n
	d.nEndBits = avail - n
	d.nbitsTotal += int(n)
	return ret
}

// decUint decodes a uniformly distributed integer in [0, ft).
func (d *rangeDecoder) decUint(ft uint32) uint32 {
	if ft <= 1 {
		return 0
	}
	ft--
	ftb := bits.Len32(ft)
	if ftb > ecUintBits {
		ftb -= ecUintBits
		highFT := (ft >> ftb) + 1
		s := d.decode(highFT)
		d.update(s, s+1, highFT)
		t := (s << ftb) | d.decRawBits(uint(ftb))
		if t <= ft {
			return t
		}
		d.err = true
		return ft
	}
	origFT := ft + 1
	s := d.decode(origFT)
	d.update(s, s+1, origFT)
	return s
}

// tell returns the integer number of bits consumed so far.
func (d *rangeDecoder) tell() int {
	return d.nbitsTotal - bits.Len32(d.rng)
}

// tellFrac returns the number of bits consumed so far in 1/8-bit units.
func (d *rangeDecoder) tellFrac() int {
	nbits := d.nbitsTotal << 3
	l := bits.Len32(d.rng)
	if l == 0 {
		return nbits
	}
	var r uint32
	if l >= 16 {
		r = d.rng >> (l - 16)
	} else {
		r = d.rng << (16 - l)
	}
	for range 3 {
		r = (r * r) >> 15
		b := int(r >> 16)
		l = (l << 1) | b
		r >>= b
	}
	return nbits - l
}
