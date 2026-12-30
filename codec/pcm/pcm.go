// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package pcm

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/ebitengine/media"
	"github.com/ebitengine/media/codec"
)

var supportedCodecs = []codec.ID{
	codec.PCM_U8,
	codec.PCM_S16LE,
	codec.PCM_S16BE,
	codec.PCM_S24LE,
	codec.PCM_S24BE,
	codec.PCM_S32LE,
	codec.PCM_S32BE,
	codec.PCM_F32LE,
	codec.PCM_F32BE,
	codec.PCM_F64LE,
	codec.PCM_F64BE,
}

func init() {
	for _, id := range supportedCodecs {
		media.RegisterAudioDecoder(id, NewDecoder)
	}
}

type decoder struct {
	codecID        codec.ID
	sampleRate     int
	channels       int
	bytesPerSample int
	buf            []float32
}

// NewDecoder returns a media.AudioDecoder for the PCM codec specified by info.
func NewDecoder(info *media.StreamInfo) (media.AudioDecoder, error) {
	if info == nil {
		return nil, errors.New("pcm: nil stream info")
	}
	if info.Channels <= 0 {
		return nil, fmt.Errorf("pcm: invalid channel count %d", info.Channels)
	}
	if info.SampleRate <= 0 {
		return nil, fmt.Errorf("pcm: invalid sample rate %d", info.SampleRate)
	}

	bps, ok := codecBytesPerSample(info.Codec)
	if !ok {
		return nil, media.ErrCodec
	}

	return &decoder{
		codecID:        info.Codec,
		sampleRate:     info.SampleRate,
		channels:       info.Channels,
		bytesPerSample: bps,
	}, nil
}

func codecBytesPerSample(id codec.ID) (int, bool) {
	switch id {
	case codec.PCM_U8:
		return 1, true
	case codec.PCM_S16LE, codec.PCM_S16BE:
		return 2, true
	case codec.PCM_S24LE, codec.PCM_S24BE:
		return 3, true
	case codec.PCM_S32LE, codec.PCM_S32BE, codec.PCM_F32LE, codec.PCM_F32BE:
		return 4, true
	case codec.PCM_F64LE, codec.PCM_F64BE:
		return 8, true
	default:
		return 0, false
	}
}

func (d *decoder) Decode(pkt media.Packet) (media.AudioFrame, error) {
	if len(pkt.Data) == 0 {
		return media.AudioFrame{
			Samples:    d.buf[:0],
			SampleRate: d.sampleRate,
			Channels:   d.channels,
			PTS:        pkt.PTS,
		}, nil
	}

	frameBytes := d.bytesPerSample * d.channels
	if len(pkt.Data)%frameBytes != 0 {
		return media.AudioFrame{}, fmt.Errorf("pcm: packet size %d is not a multiple of frame size %d", len(pkt.Data), frameBytes)
	}

	numSamples := len(pkt.Data) / d.bytesPerSample
	if cap(d.buf) < numSamples {
		d.buf = make([]float32, numSamples)
	} else {
		d.buf = d.buf[:numSamples]
	}

	data := pkt.Data
	switch d.codecID {
	case codec.PCM_U8:
		for i, v := range data {
			d.buf[i] = (float32(v) - 128.0) / 128.0
		}
	case codec.PCM_S16LE:
		for i := range numSamples {
			v := int16(binary.LittleEndian.Uint16(data[i*2 : i*2+2]))
			d.buf[i] = float32(v) / 32768.0
		}
	case codec.PCM_S16BE:
		for i := range numSamples {
			v := int16(binary.BigEndian.Uint16(data[i*2 : i*2+2]))
			d.buf[i] = float32(v) / 32768.0
		}
	case codec.PCM_S24LE:
		for i := range numSamples {
			off := i * 3
			v := int32(uint32(data[off])<<8|uint32(data[off+1])<<16|uint32(data[off+2])<<24) >> 8
			d.buf[i] = float32(v) / 8388608.0
		}
	case codec.PCM_S24BE:
		for i := range numSamples {
			off := i * 3
			v := int32(uint32(data[off])<<24|uint32(data[off+1])<<16|uint32(data[off+2])<<8) >> 8
			d.buf[i] = float32(v) / 8388608.0
		}
	case codec.PCM_S32LE:
		for i := range numSamples {
			v := int32(binary.LittleEndian.Uint32(data[i*4 : i*4+4]))
			d.buf[i] = float32(float64(v) / 2147483648.0)
		}
	case codec.PCM_S32BE:
		for i := range numSamples {
			v := int32(binary.BigEndian.Uint32(data[i*4 : i*4+4]))
			d.buf[i] = float32(float64(v) / 2147483648.0)
		}
	case codec.PCM_F32LE:
		for i := range numSamples {
			d.buf[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[i*4 : i*4+4]))
		}
	case codec.PCM_F32BE:
		for i := range numSamples {
			d.buf[i] = math.Float32frombits(binary.BigEndian.Uint32(data[i*4 : i*4+4]))
		}
	case codec.PCM_F64LE:
		for i := range numSamples {
			d.buf[i] = float32(math.Float64frombits(binary.LittleEndian.Uint64(data[i*8 : i*8+8])))
		}
	case codec.PCM_F64BE:
		for i := range numSamples {
			d.buf[i] = float32(math.Float64frombits(binary.BigEndian.Uint64(data[i*8 : i*8+8])))
		}
	}

	return media.AudioFrame{
		Samples:    d.buf,
		SampleRate: d.sampleRate,
		Channels:   d.channels,
		PTS:        pkt.PTS,
	}, nil
}

func (d *decoder) Reset() {}
