// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package pcm

import (
	"encoding/binary"
	"fmt"
	"math"
)

// Format identifies a linear PCM sample encoding.
type Format int

const (
	FormatUnknown Format = iota
	FormatU8
	FormatS16LE
	FormatS16BE
	FormatS24LE
	FormatS24BE
	FormatS32LE
	FormatS32BE
	FormatF32LE
	FormatF32BE
	FormatF64LE
	FormatF64BE
)

// BytesPerSample returns the byte width of a single sample in f, or 0 if f is unknown.
func (f Format) BytesPerSample() int {
	switch f {
	case FormatU8:
		return 1
	case FormatS16LE, FormatS16BE:
		return 2
	case FormatS24LE, FormatS24BE:
		return 3
	case FormatS32LE, FormatS32BE, FormatF32LE, FormatF32BE:
		return 4
	case FormatF64LE, FormatF64BE:
		return 8
	default:
		return 0
	}
}

// Decoder converts raw interleaved PCM bytes into normalized float32 samples.
type Decoder struct {
	format         Format
	channels       int
	bytesPerSample int
	buf            []float32
}

// NewDecoder returns a Decoder for format and channels.
func NewDecoder(format Format, channels int) (*Decoder, error) {
	if channels <= 0 {
		return nil, fmt.Errorf("pcm: invalid channel count %d", channels)
	}
	bps := format.BytesPerSample()
	if bps == 0 {
		return nil, fmt.Errorf("pcm: unsupported format %d", format)
	}
	return &Decoder{
		format:         format,
		channels:       channels,
		bytesPerSample: bps,
	}, nil
}

// Decode converts raw interleaved PCM bytes in src to float32 samples normalized to [-1.0, 1.0].
// The returned slice is valid only until the next Decode call.
func (d *Decoder) Decode(src []byte) ([]float32, error) {
	if len(src) == 0 {
		return d.buf[:0], nil
	}

	frameBytes := d.bytesPerSample * d.channels
	if len(src)%frameBytes != 0 {
		return nil, fmt.Errorf("pcm: input size %d is not a multiple of frame size %d", len(src), frameBytes)
	}

	numSamples := len(src) / d.bytesPerSample
	if cap(d.buf) < numSamples {
		d.buf = make([]float32, numSamples)
	} else {
		d.buf = d.buf[:numSamples]
	}

	switch d.format {
	case FormatU8:
		for i, v := range src {
			d.buf[i] = (float32(v) - 128.0) / 128.0
		}
	case FormatS16LE:
		for i := range numSamples {
			v := int16(binary.LittleEndian.Uint16(src[i*2 : i*2+2]))
			d.buf[i] = float32(v) / 32768.0
		}
	case FormatS16BE:
		for i := range numSamples {
			v := int16(binary.BigEndian.Uint16(src[i*2 : i*2+2]))
			d.buf[i] = float32(v) / 32768.0
		}
	case FormatS24LE:
		for i := range numSamples {
			off := i * 3
			v := int32(uint32(src[off])<<8|uint32(src[off+1])<<16|uint32(src[off+2])<<24) >> 8
			d.buf[i] = float32(v) / 8388608.0
		}
	case FormatS24BE:
		for i := range numSamples {
			off := i * 3
			v := int32(uint32(src[off])<<24|uint32(src[off+1])<<16|uint32(src[off+2])<<8) >> 8
			d.buf[i] = float32(v) / 8388608.0
		}
	case FormatS32LE:
		for i := range numSamples {
			v := int32(binary.LittleEndian.Uint32(src[i*4 : i*4+4]))
			d.buf[i] = float32(float64(v) / 2147483648.0)
		}
	case FormatS32BE:
		for i := range numSamples {
			v := int32(binary.BigEndian.Uint32(src[i*4 : i*4+4]))
			d.buf[i] = float32(float64(v) / 2147483648.0)
		}
	case FormatF32LE:
		for i := range numSamples {
			d.buf[i] = math.Float32frombits(binary.LittleEndian.Uint32(src[i*4 : i*4+4]))
		}
	case FormatF32BE:
		for i := range numSamples {
			d.buf[i] = math.Float32frombits(binary.BigEndian.Uint32(src[i*4 : i*4+4]))
		}
	case FormatF64LE:
		for i := range numSamples {
			d.buf[i] = float32(math.Float64frombits(binary.LittleEndian.Uint64(src[i*8 : i*8+8])))
		}
	case FormatF64BE:
		for i := range numSamples {
			d.buf[i] = float32(math.Float64frombits(binary.BigEndian.Uint64(src[i*8 : i*8+8])))
		}
	}

	return d.buf, nil
}
