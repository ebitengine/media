// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp8_test

import (
	"errors"
	"testing"

	"github.com/ebitengine/media/internal/vp8"
)

// boolEncoder is a minimal RFC 6386 Section 7 boolean arithmetic encoder for unit testing.
type boolEncoder struct {
	low      uint32
	rangeVal uint32
	count    int
	out      []byte
}

func newBoolEncoder() *boolEncoder {
	return &boolEncoder{
		rangeVal: 255,
		count:    -24,
	}
}

func (e *boolEncoder) writeBool(bit bool, prob uint8) {
	split := 1 + (((e.rangeVal - 1) * uint32(prob)) >> 8)
	if bit {
		e.low += split
		e.rangeVal -= split
	} else {
		e.rangeVal = split
	}
	for e.rangeVal < 128 {
		e.rangeVal <<= 1
		if e.low&(1<<31) != 0 {
			for i := len(e.out) - 1; i >= 0; i-- {
				e.out[i]++
				if e.out[i] != 0 {
					break
				}
			}
		}
		e.low <<= 1
		e.count++
		if e.count == 0 {
			e.out = append(e.out, byte(e.low>>24))
			e.low &= (1 << 24) - 1
			e.count = -8
		}
	}
}

func (e *boolEncoder) writeLit(v uint32, n uint) {
	for i := int(n) - 1; i >= 0; i-- {
		e.writeBool((v>>i)&1 != 0, 128)
	}
}

func (e *boolEncoder) writeSigned(v int32, n uint) {
	neg := v < 0
	if neg {
		v = -v
	}
	e.writeLit(uint32(v), n)
	e.writeBool(neg, 128)
}

func (e *boolEncoder) finish() []byte {
	for range 32 {
		e.writeBool(false, 128)
	}
	return e.out
}

func TestBoolDecoder(t *testing.T) {
	var bd vp8.BoolDecoder
	if err := bd.Init(nil); !errors.Is(err, vp8.ErrTruncated) {
		t.Errorf("Init(nil) err = %v, want %v", err, vp8.ErrTruncated)
	}

	enc := newBoolEncoder()
	bools := []struct {
		bit  bool
		prob uint8
	}{
		{bit: true, prob: 1},
		{bit: false, prob: 64},
		{bit: true, prob: 128},
		{bit: false, prob: 200},
		{bit: true, prob: 255},
		{bit: false, prob: 128},
	}
	for _, b := range bools {
		enc.writeBool(b.bit, b.prob)
	}
	enc.writeLit(0b10110100, 8)
	enc.writeLit(0b0110, 4)
	enc.writeSigned(-9, 4)
	enc.writeSigned(12, 4)
	data := enc.finish()

	if err := bd.Init(data); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	for i, b := range bools {
		if got := bd.ReadBool(b.prob); got != b.bit {
			t.Errorf("ReadBool[%d](prob=%d) = %v, want %v", i, b.prob, got, b.bit)
		}
	}
	if got, want := bd.ReadLit(8), uint32(0b10110100); got != want {
		t.Errorf("ReadLit(8) = %08b, want %08b", got, want)
	}
	if got, want := bd.ReadLit(4), uint32(0b0110); got != want {
		t.Errorf("ReadLit(4) = %04b, want %04b", got, want)
	}
	if got, want := bd.ReadSigned(4), int32(-9); got != want {
		t.Errorf("ReadSigned(4) = %d, want %d", got, want)
	}
	if got, want := bd.ReadSigned(4), int32(12); got != want {
		t.Errorf("ReadSigned(4) = %d, want %d", got, want)
	}
}

func TestInverseTransforms(t *testing.T) {
	// WHT of a pure DC block: (dc + 3) >> 3 across all 16 entries.
	var in, out [16]int16
	in[0] = 80
	vp8.InverseWHT4x4(&in, &out)
	for i, got := range out {
		if got != 10 {
			t.Errorf("WHT out[%d] = %d, want 10", i, got)
		}
	}

	// IDCT of a pure DC block: adds (dc + 4) >> 3 and clamps to [0, 255].
	var dctIn [16]int16
	dctIn[0] = 160 // (160 + 4) >> 3 = 20
	dst := make([]byte, 16)
	for i := range dst {
		dst[i] = 240
	}
	vp8.InverseDCT4x4Add(&dctIn, dst, 4)
	for i, got := range dst {
		if got != 255 {
			t.Errorf("IDCT dst[%d] = %d, want 255 (clamped)", i, got)
		}
	}
}

func TestMalformedInputs(t *testing.T) {
	tests := []struct {
		name    string
		pkt     []byte
		wantErr error
	}{
		{
			name:    "empty",
			pkt:     nil,
			wantErr: vp8.ErrTruncated,
		},
		{
			name:    "short_tag",
			pkt:     []byte{0x00, 0x01},
			wantErr: vp8.ErrTruncated,
		},
		{
			name:    "inter_before_keyframe",
			pkt:     []byte{0x01, 0x00, 0x00, 0x00},
			wantErr: vp8.ErrNoKeyframe,
		},
		{
			name:    "invalid_version",
			pkt:     []byte{0x08, 0x00, 0x00, 0x9d, 0x01, 0x2a, 0x10, 0x00, 0x10, 0x00},
			wantErr: vp8.ErrInvalidVersion,
		},
		{
			name:    "truncated_keyframe_header",
			pkt:     []byte{0x10, 0x00, 0x00, 0x9d, 0x01},
			wantErr: vp8.ErrTruncated,
		},
		{
			name:    "bad_start_code",
			pkt:     []byte{0x30, 0x00, 0x00, 0x00, 0x00, 0x00, 0x10, 0x00, 0x10, 0x00, 0x00},
			wantErr: vp8.ErrInvalidStartCode,
		},
		{
			name:    "zero_dimensions",
			pkt:     []byte{0x30, 0x00, 0x00, 0x9d, 0x01, 0x2a, 0x00, 0x00, 0x10, 0x00, 0x00},
			wantErr: vp8.ErrInvalidDimensions,
		},
		{
			name:    "oversized_partition",
			pkt:     []byte{0xf0, 0xff, 0x00, 0x9d, 0x01, 0x2a, 0x10, 0x00, 0x10, 0x00, 0x00},
			wantErr: vp8.ErrInvalidPartition,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := vp8.NewDecoder()
			_, _, err := d.Decode(tc.pkt)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("Decode() err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}
