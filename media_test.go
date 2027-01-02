// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package media_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ebitengine/media"
	_ "github.com/ebitengine/media/ogg"
	_ "github.com/ebitengine/media/wav"
)

type sampleEncoding int

const (
	encU8 sampleEncoding = iota
	encS16LE
	encS24LE
	encS32LE
	encF32LE
	encF64LE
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

func encodeSamples(samples []float32, enc sampleEncoding) []byte {
	switch enc {
	case encU8:
		b := make([]byte, len(samples))
		for i, s := range samples {
			b[i] = byte(math.Round(float64(s)*128.0 + 128.0))
		}
		return b
	case encS16LE:
		b := make([]byte, len(samples)*2)
		for i, s := range samples {
			v := int16(math.Round(float64(s) * 32768.0))
			binary.LittleEndian.PutUint16(b[i*2:], uint16(v))
		}
		return b
	case encS24LE:
		b := make([]byte, len(samples)*3)
		for i, s := range samples {
			v := int32(math.Round(float64(s) * 8388608.0))
			b[i*3] = byte(v)
			b[i*3+1] = byte(v >> 8)
			b[i*3+2] = byte(v >> 16)
		}
		return b
	case encS32LE:
		b := make([]byte, len(samples)*4)
		for i, s := range samples {
			v := int32(math.Round(float64(s) * 2147483648.0))
			binary.LittleEndian.PutUint32(b[i*4:], uint32(v))
		}
		return b
	case encF32LE:
		b := make([]byte, len(samples)*4)
		for i, s := range samples {
			binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(s))
		}
		return b
	case encF64LE:
		b := make([]byte, len(samples)*8)
		for i, s := range samples {
			binary.LittleEndian.PutUint64(b[i*8:], math.Float64bits(float64(s)))
		}
		return b
	default:
		panic("unsupported test encoding")
	}
}

func TestWAVIntegrationAllFormats(t *testing.T) {
	const (
		sampleRate = 48000
		channels   = 2
		numFrames  = 2500 // spans multiple 1024-frame chunks
	)
	wantSamples := generateWaveform(numFrames, channels)

	tests := []struct {
		name          string
		audioFormat   uint16
		subFormat     *[16]byte
		bitsPerSample uint16
		encoding      sampleEncoding
		eps           float64
	}{
		{
			name:          "PCM_U8",
			audioFormat:   1,
			bitsPerSample: 8,
			encoding:      encU8,
			eps:           1.0 / 128.0,
		},
		{
			name:          "PCM_S16LE",
			audioFormat:   1,
			bitsPerSample: 16,
			encoding:      encS16LE,
			eps:           1.0 / 32768.0,
		},
		{
			name:          "PCM_S24LE",
			audioFormat:   1,
			bitsPerSample: 24,
			encoding:      encS24LE,
			eps:           1e-5,
		},
		{
			name:          "PCM_S32LE",
			audioFormat:   1,
			bitsPerSample: 32,
			encoding:      encS32LE,
			eps:           1e-5,
		},
		{
			name:          "PCM_F32LE",
			audioFormat:   3,
			bitsPerSample: 32,
			encoding:      encF32LE,
			eps:           1e-6,
		},
		{
			name:          "PCM_F64LE",
			audioFormat:   3,
			bitsPerSample: 64,
			encoding:      encF64LE,
			eps:           1e-6,
		},
		{
			name:          "EXTENSIBLE_PCM_S24LE",
			audioFormat:   0xFFFE,
			subFormat:     &guidPCM,
			bitsPerSample: 24,
			encoding:      encS24LE,
			eps:           1e-5,
		},
		{
			name:          "EXTENSIBLE_IEEE_FLOAT_F32LE",
			audioFormat:   0xFFFE,
			subFormat:     &guidIEEEFloat,
			bitsPerSample: 32,
			encoding:      encF32LE,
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
				encodeSamples(wantSamples, tc.encoding),
			)

			dec, format, err := media.NewDecoder(bytes.NewReader(raw), nil)
			if err != nil {
				t.Fatalf("NewDecoder failed: %v", err)
			}
			if format != "wav" {
				t.Errorf("format = %q, want %q", format, "wav")
			}

			streams := dec.Streams()
			if len(streams) != 1 {
				t.Fatalf("len(Streams) = %d, want 1", len(streams))
			}
			if streams[0].Type != media.MediaTypeAudio || streams[0].Codec != media.CodecPCM || streams[0].SampleRate != sampleRate || streams[0].Channels != channels {
				t.Errorf("unexpected stream info: %+v", streams[0])
			}

			var decoded []float32
			var frameCount int
			var prevPTS time.Duration
			for {
				frame, err := dec.NextFrame()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("NextFrame failed: %v", err)
				}
				if frame.Type != media.MediaTypeAudio {
					t.Errorf("frame %d Type = %v, want MediaTypeAudio", frameCount, frame.Type)
				}
				if frame.StreamIndex != 0 {
					t.Errorf("frame %d StreamIndex = %d, want 0", frameCount, frame.StreamIndex)
				}
				if frame.SampleRate != sampleRate || frame.Channels != channels {
					t.Errorf("frame %d audio params = (%d, %d), want (%d, %d)", frameCount, frame.SampleRate, frame.Channels, sampleRate, channels)
				}
				if frameCount > 0 && frame.PTS <= prevPTS {
					t.Errorf("frame %d PTS (%v) did not advance past %v", frameCount, frame.PTS, prevPTS)
				}
				prevPTS = frame.PTS
				frameCount++

				decoded = append(decoded, frame.Samples...)
			}

			if frameCount != 3 {
				t.Errorf("frame count = %d, want 3 (1024 + 1024 + 452)", frameCount)
			}
			if len(decoded) != len(wantSamples) {
				t.Fatalf("decoded sample count = %d, want %d", len(decoded), len(wantSamples))
			}
			if wantFrames := int64(len(decoded) / channels); streams[0].Samples != wantFrames {
				t.Errorf("Samples = %d, want %d", streams[0].Samples, wantFrames)
			}
			for i, w := range wantSamples {
				if diff := math.Abs(float64(decoded[i] - w)); diff > tc.eps {
					t.Fatalf("sample[%d] = %v, want %v (diff %v > %v)", i, decoded[i], w, diff, tc.eps)
				}
			}
		})
	}
}

func TestNewDecoderPreservesSeekabilityAndNonSeekable(t *testing.T) {
	const (
		sampleRate = 1000
		channels   = 1
		numFrames  = 1000
	)
	samples := generateWaveform(numFrames, channels)
	raw := buildTestWAV(3, nil, sampleRate, channels, 32, encodeSamples(samples, encF32LE))

	t.Run("ReadSeeker at non-zero initial offset", func(t *testing.T) {
		prefixed := append([]byte("PREFIX1234"), raw...)
		rs := bytes.NewReader(prefixed)
		if _, err := rs.Seek(10, io.SeekStart); err != nil {
			t.Fatalf("initial Seek failed: %v", err)
		}

		dec, format, err := media.NewDecoder(rs, nil)
		if err != nil {
			t.Fatalf("NewDecoder failed: %v", err)
		}
		if format != "wav" {
			t.Errorf("format = %q, want %q", format, "wav")
		}

		if err := dec.Seek(250 * time.Millisecond); err != nil {
			t.Fatalf("Seek failed: %v", err)
		}
		frame, err := dec.NextFrame()
		if err != nil {
			t.Fatalf("NextFrame failed: %v", err)
		}
		if frame.PTS != 250*time.Millisecond {
			t.Errorf("PTS = %v, want 250ms", frame.PTS)
		}
		if diff := math.Abs(float64(frame.Samples[0] - samples[250])); diff > 1e-6 {
			t.Errorf("sample[250] = %v, want %v", frame.Samples[0], samples[250])
		}
	})

	t.Run("pure io.Reader", func(t *testing.T) {
		dec, format, err := media.NewDecoder(readerOnly{
			r: bytes.NewReader(raw),
		}, nil)
		if err != nil {
			t.Fatalf("NewDecoder failed: %v", err)
		}
		if format != "wav" {
			t.Errorf("format = %q, want %q", format, "wav")
		}
		if err := dec.Seek(0); !errors.Is(err, media.ErrSeekNotSupported) {
			t.Errorf("Seek err = %v, want media.ErrSeekNotSupported", err)
		}
		frame, err := dec.NextFrame()
		if err != nil {
			t.Fatalf("NextFrame failed: %v", err)
		}
		if len(frame.Samples) == 0 {
			t.Errorf("expected non-empty samples")
		}
	})
}

func TestOggEndToEnd(t *testing.T) {
	tests := []struct {
		name       string
		file       string
		codec      media.Codec
		sampleRate int
	}{
		{
			name:       "vorbis",
			file:       "mono.ogg",
			codec:      media.CodecVorbis,
			sampleRate: 44100,
		},
		{
			name:       "opus",
			file:       "opus_celt_stereo.opus",
			codec:      media.CodecOpus,
			sampleRate: 48000,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("ogg", "testdata", tc.file))
			if err != nil {
				t.Fatalf("ReadFile failed: %v", err)
			}

			t.Run("ReadSeeker at non-zero initial offset", func(t *testing.T) {
				prefix := []byte("PREFIX1234")
				prefixed := append(append([]byte(nil), prefix...), raw...)
				rs := bytes.NewReader(prefixed)
				if _, err := rs.Seek(int64(len(prefix)), io.SeekStart); err != nil {
					t.Fatalf("initial Seek failed: %v", err)
				}

				dec, format, err := media.NewDecoder(rs, nil)
				if err != nil {
					t.Fatalf("NewDecoder failed: %v", err)
				}
				if format != "ogg" {
					t.Errorf("format = %q, want %q", format, "ogg")
				}
				streams := dec.Streams()
				if len(streams) != 1 || streams[0].Type != media.MediaTypeAudio || streams[0].Codec != tc.codec || streams[0].SampleRate != tc.sampleRate || streams[0].Duration <= 0 || streams[0].Samples <= 0 {
					t.Fatalf("unexpected streams: %+v", streams)
				}
				var decoded int64
				for {
					frame, err := dec.NextFrame()
					if errors.Is(err, io.EOF) {
						break
					}
					if err != nil {
						t.Fatalf("NextFrame failed: %v", err)
					}
					decoded += int64(len(frame.Samples) / streams[0].Channels)
				}
				if streams[0].Samples != decoded {
					t.Errorf("Samples = %d, want %d", streams[0].Samples, decoded)
				}
				if err := dec.Seek(250 * time.Millisecond); err != nil {
					t.Fatalf("Seek failed: %v", err)
				}
				frame, err := dec.NextFrame()
				if err != nil {
					t.Fatalf("NextFrame failed: %v", err)
				}
				if frame.PTS != 250*time.Millisecond {
					t.Errorf("PTS = %v, want 250ms", frame.PTS)
				}
				if len(frame.Samples) == 0 {
					t.Errorf("expected non-empty samples")
				}
			})

			t.Run("pure io.Reader", func(t *testing.T) {
				dec, format, err := media.NewDecoder(readerOnly{
					r: bytes.NewReader(raw),
				}, nil)
				if err != nil {
					t.Fatalf("NewDecoder failed: %v", err)
				}
				if format != "ogg" {
					t.Errorf("format = %q, want %q", format, "ogg")
				}
				if got := dec.Streams()[0].Codec; got != tc.codec {
					t.Errorf("Codec = %q, want %q", got, tc.codec)
				}
				if got := dec.Streams()[0].Duration; got != -1 {
					t.Errorf("Duration = %v, want -1", got)
				}
				if got := dec.Streams()[0].Samples; got != -1 {
					t.Errorf("Samples = %d, want -1", got)
				}
				if err := dec.Seek(0); !errors.Is(err, media.ErrSeekNotSupported) {
					t.Errorf("Seek err = %v, want media.ErrSeekNotSupported", err)
				}
				frame, err := dec.NextFrame()
				if err != nil {
					t.Fatalf("NextFrame failed: %v", err)
				}
				if len(frame.Samples) == 0 {
					t.Errorf("expected non-empty samples")
				}
			})
		})
	}
}

func TestRegistryErrorsAndConcurrency(t *testing.T) {
	if _, _, err := media.NewDecoder(nil, nil); err == nil {
		t.Errorf("NewDecoder(nil, nil) succeeded, want error")
	}
	if _, _, err := media.NewDecoder(bytes.NewReader([]byte("not a valid container")), nil); !errors.Is(err, media.ErrFormat) {
		t.Errorf("NewDecoder(invalid) err = %v, want media.ErrFormat", err)
	}

	// Concurrent registry lookups to exercise RWMutex under -race.
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 20 {
				_, _, _ = media.NewDecoder(bytes.NewReader([]byte("xxxx")), nil)
			}
		})
	}
	wg.Wait()
}

func TestCodecVP8(t *testing.T) {
	if media.CodecVP8 != "vp8" {
		t.Errorf("CodecVP8 = %q, want %q", media.CodecVP8, "vp8")
	}
}

func TestDecoderOptionsStreamEnabled(t *testing.T) {
	wavRaw := buildTestWAV(3, nil, 1000, 1, 32, encodeSamples(generateWaveform(100, 1), encF32LE))
	oggRaw, err := os.ReadFile(filepath.Join("ogg", "testdata", "mono.ogg"))
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}

	tests := []struct {
		name           string
		raw            []byte
		wantFormat     string
		wantCodec      media.Codec
		wantSampleRate int
		wantChannels   int
	}{
		{
			name:           "wav",
			raw:            wavRaw,
			wantFormat:     "wav",
			wantCodec:      media.CodecPCM,
			wantSampleRate: 1000,
			wantChannels:   1,
		},
		{
			name:           "ogg",
			raw:            oggRaw,
			wantFormat:     "ogg",
			wantCodec:      media.CodecVorbis,
			wantSampleRate: 44100,
			wantChannels:   1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("enabled", func(t *testing.T) {
				var seen []media.StreamInfo
				dec, format, err := media.NewDecoder(bytes.NewReader(tc.raw), &media.DecoderOptions{
					StreamEnabled: func(info media.StreamInfo) bool {
						seen = append(seen, info)
						return true
					},
				})
				if err != nil {
					t.Fatalf("NewDecoder failed: %v", err)
				}
				if format != tc.wantFormat {
					t.Errorf("format = %q, want %q", format, tc.wantFormat)
				}
				if len(seen) != 1 {
					t.Fatalf("StreamEnabled called %d times, want 1", len(seen))
				}
				if seen[0].Index != 0 || seen[0].Type != media.MediaTypeAudio || seen[0].Codec != tc.wantCodec || seen[0].SampleRate != tc.wantSampleRate || seen[0].Channels != tc.wantChannels {
					t.Errorf("StreamEnabled received %+v", seen[0])
				}
				frame, err := dec.NextFrame()
				if err != nil {
					t.Fatalf("NextFrame failed: %v", err)
				}
				if len(frame.Samples) == 0 {
					t.Errorf("expected non-empty samples")
				}
			})

			t.Run("disabled seekable", func(t *testing.T) {
				var seen []media.StreamInfo
				dec, format, err := media.NewDecoder(bytes.NewReader(tc.raw), &media.DecoderOptions{
					StreamEnabled: func(info media.StreamInfo) bool {
						seen = append(seen, info)
						return false
					},
				})
				if err != nil {
					t.Fatalf("NewDecoder failed: %v", err)
				}
				if format != tc.wantFormat {
					t.Errorf("format = %q, want %q", format, tc.wantFormat)
				}
				if len(seen) != 1 {
					t.Fatalf("StreamEnabled called %d times, want 1", len(seen))
				}
				streams := dec.Streams()
				if len(streams) != 1 || streams[0] != seen[0] {
					t.Errorf("Streams() = %+v, want [%+v]", streams, seen[0])
				}
				if _, err := dec.NextFrame(); !errors.Is(err, io.EOF) {
					t.Errorf("NextFrame err = %v, want io.EOF", err)
				}
				if err := dec.Seek(0); err != nil {
					t.Errorf("Seek(0) err = %v, want nil", err)
				}
				if _, err := dec.NextFrame(); !errors.Is(err, io.EOF) {
					t.Errorf("NextFrame after Seek err = %v, want io.EOF", err)
				}
			})

			t.Run("disabled non-seekable", func(t *testing.T) {
				dec, _, err := media.NewDecoder(readerOnly{
					r: bytes.NewReader(tc.raw),
				}, &media.DecoderOptions{
					StreamEnabled: func(media.StreamInfo) bool {
						return false
					},
				})
				if err != nil {
					t.Fatalf("NewDecoder failed: %v", err)
				}
				if len(dec.Streams()) != 1 {
					t.Fatalf("len(Streams) = %d, want 1", len(dec.Streams()))
				}
				if err := dec.Seek(0); !errors.Is(err, media.ErrSeekNotSupported) {
					t.Errorf("Seek err = %v, want media.ErrSeekNotSupported", err)
				}
				if _, err := dec.NextFrame(); !errors.Is(err, io.EOF) {
					t.Errorf("NextFrame err = %v, want io.EOF", err)
				}
			})
		})
	}
}
