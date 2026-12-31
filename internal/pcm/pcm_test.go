// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package pcm_test

import (
	"encoding/binary"
	"math"
	"testing"

	"github.com/ebitengine/media/internal/pcm"
)

func TestDecodeBigEndianFormats(t *testing.T) {
	tests := []struct {
		name   string
		format pcm.Format
		data   []byte
		want   []float32
		eps    float64
	}{
		{
			name:   "S16BE",
			format: pcm.FormatS16BE,
			data: func() []byte {
				vals := []int16{-32768, 0, 16384, 32767}
				b := make([]byte, len(vals)*2)
				for i, v := range vals {
					binary.BigEndian.PutUint16(b[i*2:], uint16(v))
				}
				return b
			}(),
			want: []float32{-1.0, 0.0, 0.5, 32767.0 / 32768.0},
			eps:  1e-6,
		},
		{
			name:   "S24BE",
			format: pcm.FormatS24BE,
			data: []byte{
				0x80, 0x00, 0x00, // -8388608
				0x00, 0x00, 0x00, // 0
				0x40, 0x00, 0x00, // +4194304
				0x7F, 0xFF, 0xFF, // +8388607
			},
			want: []float32{-1.0, 0.0, 0.5, 8388607.0 / 8388608.0},
			eps:  1e-7,
		},
		{
			name:   "S32BE",
			format: pcm.FormatS32BE,
			data: func() []byte {
				vals := []int32{math.MinInt32, 0, 1 << 30, math.MaxInt32}
				b := make([]byte, len(vals)*4)
				for i, v := range vals {
					binary.BigEndian.PutUint32(b[i*4:], uint32(v))
				}
				return b
			}(),
			want: []float32{-1.0, 0.0, 0.5, float32(float64(math.MaxInt32) / 2147483648.0)},
			eps:  1e-7,
		},
		{
			name:   "F32BE",
			format: pcm.FormatF32BE,
			data: func() []byte {
				vals := []float32{-1.0, -0.25, 0.0, 0.75}
				b := make([]byte, len(vals)*4)
				for i, v := range vals {
					binary.BigEndian.PutUint32(b[i*4:], math.Float32bits(v))
				}
				return b
			}(),
			want: []float32{-1.0, -0.25, 0.0, 0.75},
			eps:  0,
		},
		{
			name:   "F64BE",
			format: pcm.FormatF64BE,
			data: func() []byte {
				vals := []float64{-1.0, -0.125, 0.0, 0.875}
				b := make([]byte, len(vals)*8)
				for i, v := range vals {
					binary.BigEndian.PutUint64(b[i*8:], math.Float64bits(v))
				}
				return b
			}(),
			want: []float32{-1.0, -0.125, 0.0, 0.875},
			eps:  0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dec, err := pcm.NewDecoder(tc.format, 2)
			if err != nil {
				t.Fatalf("NewDecoder failed: %v", err)
			}

			samples, err := dec.Decode(tc.data)
			if err != nil {
				t.Fatalf("Decode failed: %v", err)
			}
			if len(samples) != len(tc.want) {
				t.Fatalf("len(samples) = %d, want %d", len(samples), len(tc.want))
			}
			for i, w := range tc.want {
				if diff := math.Abs(float64(samples[i] - w)); diff > tc.eps {
					t.Errorf("samples[%d] = %v, want %v (diff %v > %v)", i, samples[i], w, diff, tc.eps)
				}
			}
		})
	}
}

func TestDecodeEmptyAndMisaligned(t *testing.T) {
	dec, err := pcm.NewDecoder(pcm.FormatS16LE, 2)
	if err != nil {
		t.Fatalf("NewDecoder failed: %v", err)
	}

	// Empty input
	samples, err := dec.Decode(nil)
	if err != nil {
		t.Fatalf("Decode(nil) failed: %v", err)
	}
	if len(samples) != 0 {
		t.Errorf("len(samples) = %d, want 0", len(samples))
	}

	// Misaligned input (2 bytes for 2-channel 16-bit = 4 bytes/frame)
	if _, err := dec.Decode([]byte{0, 0}); err == nil {
		t.Errorf("Decode(misaligned) succeeded, want error")
	}

	// Subsequent valid input still decodes cleanly
	samples, err = dec.Decode([]byte{0, 0, 0, 0x40})
	if err != nil {
		t.Fatalf("Decode after error failed: %v", err)
	}
	if len(samples) != 2 || samples[0] != 0 || samples[1] != 0.5 {
		t.Errorf("samples = %v, want [0 0.5]", samples)
	}
}

func TestDecodeBufferReuse(t *testing.T) {
	dec, err := pcm.NewDecoder(pcm.FormatS16LE, 2)
	if err != nil {
		t.Fatalf("NewDecoder failed: %v", err)
	}

	data := make([]byte, 1024*4)
	// Warm up internal buffer
	if _, err := dec.Decode(data); err != nil {
		t.Fatalf("warm-up Decode failed: %v", err)
	}

	allocs := testing.AllocsPerRun(100, func() {
		if _, err := dec.Decode(data); err != nil {
			t.Fatalf("Decode failed: %v", err)
		}
	})
	if allocs != 0 {
		t.Errorf("AllocsPerRun = %v, want 0", allocs)
	}
}

func TestNewDecoderErrors(t *testing.T) {
	if _, err := pcm.NewDecoder(pcm.FormatUnknown, 1); err == nil {
		t.Errorf("NewDecoder(FormatUnknown) succeeded, want error")
	}
	if _, err := pcm.NewDecoder(pcm.FormatS16LE, 0); err == nil {
		t.Errorf("NewDecoder(channels=0) succeeded, want error")
	}
}
