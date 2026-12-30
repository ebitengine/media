// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package pcm_test

import (
	"encoding/binary"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/ebitengine/media"
	"github.com/ebitengine/media/codec"
	"github.com/ebitengine/media/codec/pcm"
)

func TestDecodeBigEndianFormats(t *testing.T) {
	tests := []struct {
		name  string
		codec codec.ID
		data  []byte
		want  []float32
		eps   float64
	}{
		{
			name:  "PCM_S16BE",
			codec: codec.PCM_S16BE,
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
			name:  "PCM_S24BE",
			codec: codec.PCM_S24BE,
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
			name:  "PCM_S32BE",
			codec: codec.PCM_S32BE,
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
			name:  "PCM_F32BE",
			codec: codec.PCM_F32BE,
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
			name:  "PCM_F64BE",
			codec: codec.PCM_F64BE,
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
			dec, err := pcm.NewDecoder(&media.StreamInfo{
				Type:       media.MediaTypeAudio,
				Codec:      tc.codec,
				SampleRate: 48000,
				Channels:   2,
			})
			if err != nil {
				t.Fatalf("NewDecoder failed: %v", err)
			}

			pts := 250 * time.Millisecond
			frame, err := dec.Decode(media.Packet{
				Data: tc.data,
				PTS:  pts,
			})
			if err != nil {
				t.Fatalf("Decode failed: %v", err)
			}
			if frame.SampleRate != 48000 {
				t.Errorf("SampleRate = %d, want 48000", frame.SampleRate)
			}
			if frame.Channels != 2 {
				t.Errorf("Channels = %d, want 2", frame.Channels)
			}
			if frame.PTS != pts {
				t.Errorf("PTS = %v, want %v", frame.PTS, pts)
			}
			if len(frame.Samples) != len(tc.want) {
				t.Fatalf("len(Samples) = %d, want %d", len(frame.Samples), len(tc.want))
			}
			for i, w := range tc.want {
				if diff := math.Abs(float64(frame.Samples[i] - w)); diff > tc.eps {
					t.Errorf("Samples[%d] = %v, want %v (diff %v > %v)", i, frame.Samples[i], w, diff, tc.eps)
				}
			}
		})
	}
}

func TestDecodeEmptyAndMisaligned(t *testing.T) {
	dec, err := pcm.NewDecoder(&media.StreamInfo{
		Type:       media.MediaTypeAudio,
		Codec:      codec.PCM_S16LE,
		SampleRate: 44100,
		Channels:   2,
	})
	if err != nil {
		t.Fatalf("NewDecoder failed: %v", err)
	}

	// Empty packet
	frame, err := dec.Decode(media.Packet{
		PTS: time.Second,
	})
	if err != nil {
		t.Fatalf("Decode(empty) failed: %v", err)
	}
	if len(frame.Samples) != 0 {
		t.Errorf("len(Samples) = %d, want 0", len(frame.Samples))
	}
	if frame.SampleRate != 44100 || frame.Channels != 2 || frame.PTS != time.Second {
		t.Errorf("unexpected metadata: %+v", frame)
	}

	// Misaligned packet (2 bytes for 2-channel 16-bit = 4 bytes/frame)
	if _, err := dec.Decode(media.Packet{
		Data: []byte{0, 0},
	}); err == nil {
		t.Errorf("Decode(misaligned) succeeded, want error")
	}

	// Reset leaves decoder usable
	dec.Reset()
	frame, err = dec.Decode(media.Packet{
		Data: []byte{0, 0, 0, 0x40},
	})
	if err != nil {
		t.Fatalf("Decode after Reset failed: %v", err)
	}
	if len(frame.Samples) != 2 || frame.Samples[0] != 0 || frame.Samples[1] != 0.5 {
		t.Errorf("Samples after Reset = %v, want [0 0.5]", frame.Samples)
	}
}

func TestDecodeBufferReuse(t *testing.T) {
	dec, err := pcm.NewDecoder(&media.StreamInfo{
		Type:       media.MediaTypeAudio,
		Codec:      codec.PCM_S16LE,
		SampleRate: 48000,
		Channels:   2,
	})
	if err != nil {
		t.Fatalf("NewDecoder failed: %v", err)
	}

	pkt := media.Packet{
		Data: make([]byte, 1024*4),
	}
	// Warm up internal buffer
	if _, err := dec.Decode(pkt); err != nil {
		t.Fatalf("warm-up Decode failed: %v", err)
	}

	allocs := testing.AllocsPerRun(100, func() {
		if _, err := dec.Decode(pkt); err != nil {
			t.Fatalf("Decode failed: %v", err)
		}
	})
	if allocs != 0 {
		t.Errorf("AllocsPerRun = %v, want 0", allocs)
	}
}

func TestNewDecoderErrors(t *testing.T) {
	if _, err := pcm.NewDecoder(nil); err == nil {
		t.Errorf("NewDecoder(nil) succeeded, want error")
	}
	if _, err := pcm.NewDecoder(&media.StreamInfo{
		Codec:      codec.ID("unknown"),
		SampleRate: 44100,
		Channels:   1,
	}); !errors.Is(err, media.ErrCodec) {
		t.Errorf("NewDecoder(unknown) err = %v, want media.ErrCodec", err)
	}
	if _, err := pcm.NewDecoder(&media.StreamInfo{
		Codec:      codec.PCM_S16LE,
		SampleRate: 44100,
		Channels:   0,
	}); err == nil {
		t.Errorf("NewDecoder(channels=0) succeeded, want error")
	}
	if _, err := pcm.NewDecoder(&media.StreamInfo{
		Codec:      codec.PCM_S16LE,
		SampleRate: 0,
		Channels:   1,
	}); err == nil {
		t.Errorf("NewDecoder(sampleRate=0) succeeded, want error")
	}
}
