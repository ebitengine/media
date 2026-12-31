// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package opus_test

import (
	"math/bits"
	"math/rand/v2"
	"testing"

	"github.com/ebitengine/media/internal/opus"
)

// refRangeEncoder is a minimal RFC 6716 Section 4.1 range encoder used for round-trip testing.
type refRangeEncoder struct {
	buf        []byte
	offs       int
	endOffs    int
	endWindow  uint32
	nEndBits   uint
	nbitsTotal int
	rng        uint32
	val        uint32
	rem        int
	ext        uint32
}

func newRefRangeEncoder(size int) *refRangeEncoder {
	return &refRangeEncoder{
		buf:        make([]byte, size),
		nbitsTotal: 33,
		rng:        1 << 31,
		rem:        -1,
	}
}

func (e *refRangeEncoder) writeByte(b byte) {
	if e.offs < len(e.buf) {
		e.buf[e.offs] = b
		e.offs++
	}
}

func (e *refRangeEncoder) writeByteAtEnd(b byte) {
	if e.endOffs < len(e.buf) {
		e.endOffs++
		e.buf[len(e.buf)-e.endOffs] = b
	}
}

func (e *refRangeEncoder) carryOut(c int) {
	if c != 0xff {
		carry := c >> 8
		if e.rem >= 0 {
			e.writeByte(byte(e.rem + carry))
		}
		if e.ext > 0 {
			sym := byte((0xff + carry) & 0xff)
			for ; e.ext > 0; e.ext-- {
				e.writeByte(sym)
			}
		}
		e.rem = c & 0xff
	} else {
		e.ext++
	}
}

func (e *refRangeEncoder) normalize() {
	for e.rng <= 1<<23 {
		e.carryOut(int(e.val >> 23))
		e.val = (e.val << 8) & (1<<31 - 1)
		e.rng <<= 8
		e.nbitsTotal += 8
	}
}

func (e *refRangeEncoder) encode(fl, fh, ft uint32) {
	r := e.rng / ft
	if fl > 0 {
		e.val += e.rng - r*(ft-fl)
		e.rng = r * (fh - fl)
	} else {
		e.rng -= r * (ft - fh)
	}
	e.normalize()
}

func (e *refRangeEncoder) encodeBin(fl, fh uint32, b uint) {
	r := e.rng >> b
	ft := uint32(1) << b
	if fl > 0 {
		e.val += e.rng - r*(ft-fl)
		e.rng = r * (fh - fl)
	} else {
		e.rng -= r * (ft - fh)
	}
	e.normalize()
}

func (e *refRangeEncoder) encBitLogP(val int, logp uint) {
	r := e.rng
	l := e.val
	s := r >> logp
	r -= s
	if val != 0 {
		l += r
		e.rng = s
	} else {
		e.rng = r
	}
	e.val = l
	e.normalize()
}

func (e *refRangeEncoder) encICDF(s int, icdf []uint8, ftb uint) {
	r := e.rng >> ftb
	if s > 0 {
		e.val += e.rng - r*uint32(icdf[s-1])
		e.rng = r * uint32(icdf[s-1]-icdf[s])
	} else {
		e.rng -= r * uint32(icdf[s])
	}
	e.normalize()
}

func (e *refRangeEncoder) encICDF16(s int, icdf []uint16, ftb uint) {
	r := e.rng >> ftb
	if s > 0 {
		e.val += e.rng - r*uint32(icdf[s-1])
		e.rng = r * uint32(icdf[s-1]-icdf[s])
	} else {
		e.rng -= r * uint32(icdf[s])
	}
	e.normalize()
}

func (e *refRangeEncoder) encRawBits(fl uint32, n uint) {
	window := e.endWindow
	used := e.nEndBits
	if used+n > 32 {
		for used >= 8 {
			e.writeByteAtEnd(byte(window & 0xff))
			window >>= 8
			used -= 8
		}
	}
	window |= (fl & ((uint32(1) << n) - 1)) << used
	used += n
	e.endWindow = window
	e.nEndBits = used
	e.nbitsTotal += int(n)
}

func (e *refRangeEncoder) encUint(fl, ft uint32) {
	ft--
	ftb := bits.Len32(ft)
	if ftb > 8 {
		ftb -= 8
		highFT := (ft >> ftb) + 1
		high := fl >> ftb
		e.encode(high, high+1, highFT)
		e.encRawBits(fl&((uint32(1)<<ftb)-1), uint(ftb))
	} else {
		e.encode(fl, fl+1, ft+1)
	}
}

func (e *refRangeEncoder) tell() int {
	return e.nbitsTotal - bits.Len32(e.rng)
}

func (e *refRangeEncoder) done() []byte {
	l := 32 - bits.Len32(e.rng)
	msk := (uint32(1)<<31 - 1) >> l
	end := (e.val + msk) &^ msk
	if (end | msk) >= e.val+e.rng {
		l++
		msk >>= 1
		end = (e.val + msk) &^ msk
	}
	for l > 0 {
		e.carryOut(int(end >> 23))
		end = (end << 8) & (1<<31 - 1)
		l -= 8
	}
	if e.rem >= 0 || e.ext > 0 {
		e.carryOut(0)
	}
	window := e.endWindow
	used := e.nEndBits
	for used >= 8 {
		e.writeByteAtEnd(byte(window & 0xff))
		window >>= 8
		used -= 8
	}
	if used > 0 && e.endOffs < len(e.buf) {
		e.buf[len(e.buf)-e.endOffs-1] |= byte(window)
	}
	return e.buf
}

func TestRangeDecoderRoundTrip(t *testing.T) {
	type opKind int
	const (
		opBitLogP opKind = iota
		opICDF8
		opICDF16
		opUint
		opRawBits
		opDecodeUpdate
		opDecodeBinUpdate
	)
	type op struct {
		kind   opKind
		param  uint32
		fl     uint32
		fh     uint32
		ft     uint32
		icdf8  []uint8
		icdf16 []uint16
		want   uint32
	}

	icdf8 := []uint8{224, 160, 96, 32, 8, 0}
	icdf16 := []uint16{60000, 45000, 20000, 5000, 500, 0}
	cdfCustom := []uint32{0, 3, 10, 25, 41, 100}
	cdfBin := []uint32{0, 5, 19, 64, 128}

	rng := rand.New(rand.NewPCG(42, 1337))
	ops := make([]op, 0, 200)
	enc := newRefRangeEncoder(2048)

	for range 200 {
		switch rng.IntN(7) {
		case 0:
			logp := uint(rng.IntN(8) + 1)
			v := rng.IntN(2)
			enc.encBitLogP(v, logp)
			ops = append(ops, op{
				kind:  opBitLogP,
				param: uint32(logp),
				want:  uint32(v),
			})
		case 1:
			sym := rng.IntN(len(icdf8))
			enc.encICDF(sym, icdf8, 8)
			ops = append(ops, op{
				kind:  opICDF8,
				param: 8,
				icdf8: icdf8,
				want:  uint32(sym),
			})
		case 2:
			sym := rng.IntN(len(icdf16))
			enc.encICDF16(sym, icdf16, 16)
			ops = append(ops, op{
				kind:   opICDF16,
				param:  16,
				icdf16: icdf16,
				want:   uint32(sym),
			})
		case 3:
			// Exercise both ft <= 256 and ft > 256 paths, including exact boundaries 2, 256, 257.
			var ft uint32
			switch rng.IntN(5) {
			case 0:
				ft = 2
			case 1:
				ft = 256
			case 2:
				ft = 257
			case 3:
				ft = uint32(rng.IntN(254) + 2)
			default:
				ft = uint32(rng.IntN(1<<20) + 257)
			}
			v := uint32(rng.IntN(int(ft)))
			enc.encUint(v, ft)
			ops = append(ops, op{
				kind: opUint,
				ft:   ft,
				want: v,
			})
		case 4:
			// Raw bits from 0 to 25 inclusive.
			n := uint(rng.IntN(26))
			var v uint32
			if n > 0 {
				v = rng.Uint32() & ((uint32(1) << n) - 1)
			}
			enc.encRawBits(v, n)
			ops = append(ops, op{
				kind:  opRawBits,
				param: uint32(n),
				want:  v,
			})
		case 5:
			idx := rng.IntN(len(cdfCustom) - 1)
			fl := cdfCustom[idx]
			fh := cdfCustom[idx+1]
			ft := cdfCustom[len(cdfCustom)-1]
			enc.encode(fl, fh, ft)
			ops = append(ops, op{
				kind: opDecodeUpdate,
				fl:   fl,
				fh:   fh,
				ft:   ft,
				want: uint32(idx),
			})
		case 6:
			idx := rng.IntN(len(cdfBin) - 1)
			fl := cdfBin[idx]
			fh := cdfBin[idx+1]
			enc.encodeBin(fl, fh, 7)
			ops = append(ops, op{
				kind:  opDecodeBinUpdate,
				param: 7,
				fl:    fl,
				fh:    fh,
				ft:    128,
				want:  uint32(idx),
			})
		}
	}

	wantTell := enc.tell()
	data := enc.done()

	var dec opus.RangeDecoder
	dec.Init(data)

	for i, o := range ops {
		switch o.kind {
		case opBitLogP:
			got := uint32(dec.DecBitLogP(uint(o.param)))
			if got != o.want {
				t.Errorf("op %d (bitLogP %d): got %d, want %d", i, o.param, got, o.want)
			}
		case opICDF8:
			got := uint32(dec.DecICDF(o.icdf8, uint(o.param)))
			if got != o.want {
				t.Errorf("op %d (icdf8): got %d, want %d", i, got, o.want)
			}
		case opICDF16:
			got := uint32(dec.DecICDF16(o.icdf16, uint(o.param)))
			if got != o.want {
				t.Errorf("op %d (icdf16): got %d, want %d", i, got, o.want)
			}
		case opUint:
			got := dec.DecUint(o.ft)
			if got != o.want {
				t.Errorf("op %d (uint ft=%d): got %d, want %d", i, o.ft, got, o.want)
			}
		case opRawBits:
			got := dec.DecRawBits(uint(o.param))
			if got != o.want {
				t.Errorf("op %d (rawBits n=%d): got %#x, want %#x", i, o.param, got, o.want)
			}
		case opDecodeUpdate:
			sym := dec.Decode(o.ft)
			if sym < o.fl || sym >= o.fh {
				t.Errorf("op %d (decode ft=%d): sym %d not in [%d, %d)", i, o.ft, sym, o.fl, o.fh)
			}
			dec.Update(o.fl, o.fh, o.ft)
		case opDecodeBinUpdate:
			sym := dec.DecodeBin(uint(o.param))
			if sym < o.fl || sym >= o.fh {
				t.Errorf("op %d (decodeBin bits=%d): sym %d not in [%d, %d)", i, o.param, sym, o.fl, o.fh)
			}
			dec.Update(o.fl, o.fh, o.ft)
		}
	}

	if dec.Err() {
		t.Errorf("unexpected decoder error flag after valid stream")
	}
	if got := dec.Tell(); got != wantTell {
		t.Errorf("Tell() = %d, want %d", got, wantTell)
	}
}

func TestRangeDecoderTellAndTellFrac(t *testing.T) {
	// Freshly initialized decoder reports 1 bit (8 eighth-bits).
	var dec opus.RangeDecoder
	dec.Init([]byte{0x00, 0x00, 0x00, 0x00})
	if got := dec.Tell(); got != 1 {
		t.Errorf("initial Tell() = %d, want 1", got)
	}
	if got := dec.TellFrac(); got != 8 {
		t.Errorf("initial TellFrac() = %d, want 8", got)
	}

	// Decoding 1 equiprobable bit consumes 1.000 bit (8 eighth-bits).
	dec.DecBitLogP(1)
	if got := dec.Tell(); got != 2 {
		t.Errorf("after 1-bit Tell() = %d, want 2", got)
	}
	if got := dec.TellFrac(); got != 16 {
		t.Errorf("after 1-bit TellFrac() = %d, want 16", got)
	}

	// Raw bits increase Tell and TellFrac by exact integer bit counts.
	dec.DecRawBits(5)
	if got := dec.Tell(); got != 7 {
		t.Errorf("after 5 raw bits Tell() = %d, want 7", got)
	}
	if got := dec.TellFrac(); got != 56 {
		t.Errorf("after 5 raw bits TellFrac() = %d, want 56", got)
	}

	// Verify TellFrac matches libopus ec_tell_frac lookup thresholds across all 32768 normalized r values.
	correction := [8]uint32{35733, 38967, 42495, 46340, 50535, 55109, 60097, 65535}
	nbitsTotal := 40
	for r := uint32(32768); r <= 65535; r++ {
		rng := r << 15 // ilog(rng) == 31, rng >> (31 - 16) == r
		dec.SetStateForTellFrac(rng, nbitsTotal)
		got := dec.TellFrac()

		l := 31
		lFrac := (l << 3) + int(r>>12) - 8
		if r > correction[lFrac&7] {
			lFrac++
		}
		want := (nbitsTotal << 3) - lFrac
		if got != want {
			t.Errorf("TellFrac(rng=%#x, r=%d) = %d, want %d", rng, r, got, want)
			break
		}
	}
}

func TestRangeDecoderShortAndEmptySafety(t *testing.T) {
	inputs := [][]byte{
		nil,
		{},
		{0x00},
		{0xff},
		{0xaa, 0x55},
	}
	icdf := []uint8{128, 64, 0}
	icdf16 := []uint16{32768, 16384, 0}

	for _, in := range inputs {
		var dec opus.RangeDecoder
		dec.Init(in)
		for range 32 {
			_ = dec.DecBitLogP(1)
			_ = dec.DecICDF(icdf, 8)
			_ = dec.DecICDF16(icdf16, 16)
			_ = dec.DecUint(1000)
			_ = dec.DecRawBits(25)
			_ = dec.Tell()
			_ = dec.TellFrac()
		}
	}
}

func TestRangeDecoderAllocs(t *testing.T) {
	enc := newRefRangeEncoder(64)
	icdf := []uint8{192, 128, 64, 0}
	enc.encBitLogP(1, 2)
	enc.encICDF(2, icdf, 8)
	enc.encUint(1234, 2000)
	enc.encRawBits(0x15, 5)
	buf := enc.done()

	var dec opus.RangeDecoder
	allocs := testing.AllocsPerRun(100, func() {
		dec.Init(buf)
		_ = dec.DecBitLogP(2)
		_ = dec.DecICDF(icdf, 8)
		_ = dec.DecUint(2000)
		_ = dec.DecRawBits(5)
		_ = dec.Tell()
		_ = dec.TellFrac()
	})
	if allocs != 0 {
		t.Errorf("rangeDecoder allocs/op = %v, want 0", allocs)
	}
}
