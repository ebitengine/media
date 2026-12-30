// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package media_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/ebitengine/media"
	"github.com/ebitengine/media/codec"
	_ "github.com/ebitengine/media/codec/pcm"
	_ "github.com/ebitengine/media/container/wav"
)

var (
	guidPCM = [16]byte{
		0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x10, 0x00,
		0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71,
	}
	guidIEEEFloat = [16]byte{
		0x03, 0x00, 0x00, 0x00, 0x00, 0x00, 0x10, 0x00,
		0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71,
	}
)

type readerOnly struct {
	r io.Reader
}

func (ro readerOnly) Read(p []byte) (int, error) {
	return ro.r.Read(p)
}

func buildTestWAV(audioFormat uint16, subFormat *[16]byte, sampleRate uint32, channels uint16, bitsPerSample uint16, pcmData []byte) []byte {
	blockAlign := channels * (bitsPerSample / 8)
	byteRate := sampleRate * uint32(blockAlign)

	var fmtBuf []byte
	if audioFormat == 0xFFFE {
		fmtBuf = make([]byte, 40)
		binary.LittleEndian.PutUint16(fmtBuf[16:18], 22)
		binary.LittleEndian.PutUint16(fmtBuf[18:20], bitsPerSample)
		binary.LittleEndian.PutUint32(fmtBuf[20:24], 0)
		copy(fmtBuf[24:40], subFormat[:])
	} else {
		fmtBuf = make([]byte, 16)
	}
	binary.LittleEndian.PutUint16(fmtBuf[0:2], audioFormat)
	binary.LittleEndian.PutUint16(fmtBuf[2:4], channels)
	binary.LittleEndian.PutUint32(fmtBuf[4:8], sampleRate)
	binary.LittleEndian.PutUint32(fmtBuf[8:12], byteRate)
	binary.LittleEndian.PutUint16(fmtBuf[12:14], blockAlign)
	binary.LittleEndian.PutUint16(fmtBuf[14:16], bitsPerSample)

	var body bytes.Buffer
	body.WriteString("WAVE")
	body.WriteString("fmt ")
	var sz [4]byte
	binary.LittleEndian.PutUint32(sz[:], uint32(len(fmtBuf)))
	body.Write(sz[:])
	body.Write(fmtBuf)
	body.WriteString("data")
	binary.LittleEndian.PutUint32(sz[:], uint32(len(pcmData)))
	body.Write(sz[:])
	body.Write(pcmData)
	if len(pcmData)%2 != 0 {
		body.WriteByte(0)
	}

	var out bytes.Buffer
	out.WriteString("RIFF")
	binary.LittleEndian.PutUint32(sz[:], uint32(body.Len()))
	out.Write(sz[:])
	out.Write(body.Bytes())
	return out.Bytes()
}

func generateWaveform(numFrames, channels int) []float32 {
	out := make([]float32, numFrames*channels)
	for f := range numFrames {
		for ch := range channels {
			// Stay within [-0.9, 0.9] to avoid integer saturation on positive +1.0.
			phase := 2 * math.Pi * float64(f) / 64.0
			if ch == 1 {
				phase += math.Pi / 2
			}
			out[f*channels+ch] = float32(0.9 * math.Sin(phase))
		}
	}
	return out
}

func encodeSamples(samples []float32, id codec.ID) []byte {
	switch id {
	case codec.PCM_U8:
		b := make([]byte, len(samples))
		for i, s := range samples {
			b[i] = byte(math.Round(float64(s)*128.0 + 128.0))
		}
		return b
	case codec.PCM_S16LE:
		b := make([]byte, len(samples)*2)
		for i, s := range samples {
			v := int16(math.Round(float64(s) * 32768.0))
			binary.LittleEndian.PutUint16(b[i*2:], uint16(v))
		}
		return b
	case codec.PCM_S24LE:
		b := make([]byte, len(samples)*3)
		for i, s := range samples {
			v := int32(math.Round(float64(s) * 8388608.0))
			b[i*3] = byte(v)
			b[i*3+1] = byte(v >> 8)
			b[i*3+2] = byte(v >> 16)
		}
		return b
	case codec.PCM_S32LE:
		b := make([]byte, len(samples)*4)
		for i, s := range samples {
			v := int32(math.Round(float64(s) * 2147483648.0))
			binary.LittleEndian.PutUint32(b[i*4:], uint32(v))
		}
		return b
	case codec.PCM_F32LE:
		b := make([]byte, len(samples)*4)
		for i, s := range samples {
			binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(s))
		}
		return b
	case codec.PCM_F64LE:
		b := make([]byte, len(samples)*8)
		for i, s := range samples {
			binary.LittleEndian.PutUint64(b[i*8:], math.Float64bits(float64(s)))
		}
		return b
	default:
		panic("unsupported test codec")
	}
}

func TestWAVPCMIntegrationAllFormats(t *testing.T) {
	const (
		sampleRate = 48000
		channels   = 2
		numFrames  = 2500 // spans multiple 1024-frame packets
	)
	wantSamples := generateWaveform(numFrames, channels)

	tests := []struct {
		name          string
		audioFormat   uint16
		subFormat     *[16]byte
		bitsPerSample uint16
		wantCodec     codec.ID
		eps           float64
	}{
		{
			name:          "PCM_U8",
			audioFormat:   1,
			bitsPerSample: 8,
			wantCodec:     codec.PCM_U8,
			eps:           1.0 / 128.0,
		},
		{
			name:          "PCM_S16LE",
			audioFormat:   1,
			bitsPerSample: 16,
			wantCodec:     codec.PCM_S16LE,
			eps:           1.0 / 32768.0,
		},
		{
			name:          "PCM_S24LE",
			audioFormat:   1,
			bitsPerSample: 24,
			wantCodec:     codec.PCM_S24LE,
			eps:           1e-5,
		},
		{
			name:          "PCM_S32LE",
			audioFormat:   1,
			bitsPerSample: 32,
			wantCodec:     codec.PCM_S32LE,
			eps:           1e-5,
		},
		{
			name:          "PCM_F32LE",
			audioFormat:   3,
			bitsPerSample: 32,
			wantCodec:     codec.PCM_F32LE,
			eps:           1e-6,
		},
		{
			name:          "PCM_F64LE",
			audioFormat:   3,
			bitsPerSample: 64,
			wantCodec:     codec.PCM_F64LE,
			eps:           1e-6,
		},
		{
			name:          "EXTENSIBLE_PCM_S24LE",
			audioFormat:   0xFFFE,
			subFormat:     &guidPCM,
			bitsPerSample: 24,
			wantCodec:     codec.PCM_S24LE,
			eps:           1e-5,
		},
		{
			name:          "EXTENSIBLE_IEEE_FLOAT_F32LE",
			audioFormat:   0xFFFE,
			subFormat:     &guidIEEEFloat,
			bitsPerSample: 32,
			wantCodec:     codec.PCM_F32LE,
			eps:           1e-6,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw := buildTestWAV(
				tc.audioFormat,
				tc.subFormat,
				sampleRate,
				channels,
				tc.bitsPerSample,
				encodeSamples(wantSamples, tc.wantCodec),
			)

			demuxer, format, err := media.NewDemuxer(bytes.NewReader(raw))
			if err != nil {
				t.Fatalf("NewDemuxer failed: %v", err)
			}
			if format != "wav" {
				t.Errorf("format = %q, want %q", format, "wav")
			}

			streams := demuxer.Streams()
			if len(streams) != 1 {
				t.Fatalf("len(Streams) = %d, want 1", len(streams))
			}
			info := streams[0]
			if info.Codec != tc.wantCodec {
				t.Errorf("Codec = %q, want %q", info.Codec, tc.wantCodec)
			}

			dec, err := media.NewAudioDecoder(&info)
			if err != nil {
				t.Fatalf("NewAudioDecoder failed: %v", err)
			}

			var decoded []float32
			var pktCount int
			var prevEnd time.Duration
			for {
				pkt, err := demuxer.NextPacket()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("NextPacket failed: %v", err)
				}
				if !pkt.IsKeyframe {
					t.Errorf("packet %d IsKeyframe = false, want true", pktCount)
				}
				if pkt.PTS != pkt.DTS {
					t.Errorf("packet %d PTS (%v) != DTS (%v)", pktCount, pkt.PTS, pkt.DTS)
				}
				if pktCount > 0 && pkt.PTS < prevEnd {
					t.Errorf("packet %d PTS (%v) went backwards from %v", pktCount, pkt.PTS, prevEnd)
				}
				prevEnd = pkt.PTS + pkt.Duration
				pktCount++

				frame, err := dec.Decode(pkt)
				if err != nil {
					t.Fatalf("Decode failed: %v", err)
				}
				if frame.PTS != pkt.PTS {
					t.Errorf("frame PTS = %v, want %v", frame.PTS, pkt.PTS)
				}
				decoded = append(decoded, frame.Samples...)
			}

			if pktCount != 3 {
				t.Errorf("packet count = %d, want 3 (1024 + 1024 + 452)", pktCount)
			}
			if len(decoded) != len(wantSamples) {
				t.Fatalf("decoded sample count = %d, want %d", len(decoded), len(wantSamples))
			}
			for i, w := range wantSamples {
				if diff := math.Abs(float64(decoded[i] - w)); diff > tc.eps {
					t.Fatalf("sample[%d] = %v, want %v (diff %v > %v)", i, decoded[i], w, diff, tc.eps)
				}
			}
		})
	}
}

func TestNewDemuxerPreservesSeekabilityAndNonSeekable(t *testing.T) {
	const (
		sampleRate = 1000
		channels   = 1
		numFrames  = 1000
	)
	samples := generateWaveform(numFrames, channels)
	raw := buildTestWAV(3, nil, sampleRate, channels, 32, encodeSamples(samples, codec.PCM_F32LE))

	t.Run("ReadSeeker at non-zero initial offset", func(t *testing.T) {
		prefixed := append([]byte("PREFIX1234"), raw...)
		rs := bytes.NewReader(prefixed)
		if _, err := rs.Seek(10, io.SeekStart); err != nil {
			t.Fatalf("initial Seek failed: %v", err)
		}

		d, format, err := media.NewDemuxer(rs)
		if err != nil {
			t.Fatalf("NewDemuxer failed: %v", err)
		}
		if format != "wav" {
			t.Errorf("format = %q, want %q", format, "wav")
		}
		dec, err := media.NewAudioDecoder(&d.Streams()[0])
		if err != nil {
			t.Fatalf("NewAudioDecoder failed: %v", err)
		}

		if err := d.Seek(0, 250*time.Millisecond); err != nil {
			t.Fatalf("Seek failed: %v", err)
		}
		pkt, err := d.NextPacket()
		if err != nil {
			t.Fatalf("NextPacket failed: %v", err)
		}
		frame, err := dec.Decode(pkt)
		if err != nil {
			t.Fatalf("Decode failed: %v", err)
		}
		if frame.PTS != 250*time.Millisecond {
			t.Errorf("PTS = %v, want 250ms", frame.PTS)
		}
		if diff := math.Abs(float64(frame.Samples[0] - samples[250])); diff > 1e-6 {
			t.Errorf("sample[250] = %v, want %v", frame.Samples[0], samples[250])
		}
	})

	t.Run("pure io.Reader", func(t *testing.T) {
		d, format, err := media.NewDemuxer(readerOnly{
			r: bytes.NewReader(raw),
		})
		if err != nil {
			t.Fatalf("NewDemuxer failed: %v", err)
		}
		if format != "wav" {
			t.Errorf("format = %q, want %q", format, "wav")
		}
		if err := d.Seek(0, 0); !errors.Is(err, media.ErrSeekNotSupported) {
			t.Errorf("Seek err = %v, want media.ErrSeekNotSupported", err)
		}
		pkt, err := d.NextPacket()
		if err != nil {
			t.Fatalf("NextPacket failed: %v", err)
		}
		if len(pkt.Data) == 0 {
			t.Errorf("expected non-empty packet data")
		}
	})
}

func TestRegistryErrorsAndConcurrency(t *testing.T) {
	if _, _, err := media.NewDemuxer(bytes.NewReader([]byte("not a valid container"))); !errors.Is(err, media.ErrFormat) {
		t.Errorf("NewDemuxer(invalid) err = %v, want media.ErrFormat", err)
	}
	if _, err := media.NewAudioDecoder(nil); err == nil {
		t.Errorf("NewAudioDecoder(nil) succeeded, want error")
	}
	if _, err := media.NewVideoDecoder(nil); err == nil {
		t.Errorf("NewVideoDecoder(nil) succeeded, want error")
	}
	if _, err := media.NewAudioDecoder(&media.StreamInfo{
		Codec: codec.ID("no_such_audio_codec"),
	}); !errors.Is(err, media.ErrCodec) {
		t.Errorf("NewAudioDecoder(unregistered) err = %v, want media.ErrCodec", err)
	}
	if _, err := media.NewVideoDecoder(&media.StreamInfo{
		Codec: codec.ID("no_such_video_codec"),
	}); !errors.Is(err, media.ErrCodec) {
		t.Errorf("NewVideoDecoder(unregistered) err = %v, want media.ErrCodec", err)
	}

	// Concurrent registry lookups to exercise RWMutex under -race.
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 20 {
				_, _, _ = media.NewDemuxer(bytes.NewReader([]byte("xxxx")))
				_, _ = media.NewAudioDecoder(&media.StreamInfo{
					Codec:      codec.PCM_S16LE,
					SampleRate: 44100,
					Channels:   2,
				})
				_, _ = media.NewVideoDecoder(&media.StreamInfo{
					Codec: codec.ID("missing"),
				})
			}
		})
	}
	wg.Wait()
}
