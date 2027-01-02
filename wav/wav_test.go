// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package wav_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"testing"
	"time"

	"github.com/ebitengine/media"
	"github.com/ebitengine/media/wav"
)

type wavChunk struct {
	id   [4]byte
	data []byte
}

func buildFmtChunk(audioFormat uint16, channels uint16, sampleRate uint32, bitsPerSample uint16) []byte {
	blockAlign := channels * (bitsPerSample / 8)
	byteRate := sampleRate * uint32(blockAlign)
	buf := make([]byte, 16)
	binary.LittleEndian.PutUint16(buf[0:2], audioFormat)
	binary.LittleEndian.PutUint16(buf[2:4], channels)
	binary.LittleEndian.PutUint32(buf[4:8], sampleRate)
	binary.LittleEndian.PutUint32(buf[8:12], byteRate)
	binary.LittleEndian.PutUint16(buf[12:14], blockAlign)
	binary.LittleEndian.PutUint16(buf[14:16], bitsPerSample)
	return buf
}

func buildExtensibleFmtChunk(channels uint16, sampleRate uint32, bitsPerSample uint16, validBits uint16, subFormat [16]byte) []byte {
	buf := make([]byte, 40)
	copy(buf[:16], buildFmtChunk(0xFFFE, channels, sampleRate, bitsPerSample))
	binary.LittleEndian.PutUint16(buf[16:18], 22)
	binary.LittleEndian.PutUint16(buf[18:20], validBits)
	copy(buf[24:40], subFormat[:])
	return buf
}

func buildWAV(chunks ...wavChunk) []byte {
	var body bytes.Buffer
	body.WriteString("WAVE")
	for _, c := range chunks {
		body.Write(c.id[:])
		var sz [4]byte
		binary.LittleEndian.PutUint32(sz[:], uint32(len(c.data)))
		body.Write(sz[:])
		body.Write(c.data)
		if len(c.data)%2 != 0 {
			body.WriteByte(0)
		}
	}

	var out bytes.Buffer
	out.WriteString("RIFF")
	var sz [4]byte
	binary.LittleEndian.PutUint32(sz[:], uint32(body.Len()))
	out.Write(sz[:])
	out.Write(body.Bytes())
	return out.Bytes()
}

type readerOnly struct {
	r io.Reader
}

func (ro readerOnly) Read(p []byte) (int, error) {
	return ro.r.Read(p)
}

func framesToDuration(frames int64, sampleRate int) time.Duration {
	sr := int64(sampleRate)
	sec := frames / sr
	rem := frames % sr
	return time.Duration(sec)*time.Second + time.Duration((rem*int64(time.Second)+sr/2)/sr)
}

func TestUnknownAndOddChunks(t *testing.T) {
	// 4 frames of 16-bit mono PCM
	pcmData := make([]byte, 8)
	want := make([]float32, 4)
	for i := range 4 {
		v := int16(i * 1000)
		binary.LittleEndian.PutUint16(pcmData[i*2:], uint16(v))
		want[i] = float32(v) / 32768.0
	}

	raw := buildWAV(
		wavChunk{
			id:   [4]byte{'J', 'U', 'N', 'K'},
			data: []byte{1, 2, 3, 4, 5}, // odd size
		},
		wavChunk{
			id:   [4]byte{'L', 'I', 'S', 'T'},
			data: []byte("INFOINAM\x03\x00\x00\x00ab\x00"), // odd size
		},
		wavChunk{
			id:   [4]byte{'f', 'm', 't', ' '},
			data: buildFmtChunk(1, 1, 8000, 16),
		},
		wavChunk{
			id:   [4]byte{'f', 'a', 'c', 't'},
			data: []byte{4, 0, 0, 0},
		},
		wavChunk{
			id:   [4]byte{'d', 'a', 't', 'a'},
			data: pcmData,
		},
	)

	d, err := wav.NewDecoder(bytes.NewReader(raw), nil)
	if err != nil {
		t.Fatalf("NewDecoder failed: %v", err)
	}

	streams := d.Streams()
	if len(streams) != 1 {
		t.Fatalf("len(Streams) = %d, want 1", len(streams))
	}
	if streams[0].Type != media.MediaTypeAudio || streams[0].Codec != media.CodecPCM || streams[0].SampleRate != 8000 || streams[0].Channels != 1 {
		t.Errorf("unexpected stream info: %+v", streams[0])
	}
	if wantDur := 500 * time.Microsecond; streams[0].Duration != wantDur {
		t.Errorf("Duration = %v, want %v", streams[0].Duration, wantDur)
	}

	// Verify Streams returns a defensive copy.
	streams[0].SampleRate = 1
	if d.Streams()[0].SampleRate != 8000 {
		t.Errorf("Streams() did not return a defensive copy")
	}

	frame, err := d.NextFrame()
	if err != nil {
		t.Fatalf("NextFrame failed: %v", err)
	}
	if frame.StreamIndex != 0 || frame.Type != media.MediaTypeAudio || frame.SampleRate != 8000 || frame.Channels != 1 {
		t.Errorf("unexpected frame metadata: %+v", frame)
	}
	if len(frame.Samples) != len(want) {
		t.Fatalf("len(Samples) = %d, want %d", len(frame.Samples), len(want))
	}
	if wantSamples := int64(len(frame.Samples) / streams[0].Channels); streams[0].Samples != wantSamples {
		t.Errorf("StreamInfo.Samples = %d, want %d", streams[0].Samples, wantSamples)
	}
	for i, w := range want {
		if frame.Samples[i] != w {
			t.Errorf("Samples[%d] = %v, want %v", i, frame.Samples[i], w)
		}
	}
	if _, err := d.NextFrame(); !errors.Is(err, io.EOF) {
		t.Errorf("second NextFrame err = %v, want io.EOF", err)
	}
}

func TestSeekBehavior(t *testing.T) {
	// 1 second of 16-bit mono at 1000 Hz (1000 frames, 2 bytes each).
	const sampleRate = 1000
	const totalFrames = 1000
	pcmData := make([]byte, totalFrames*2)
	for i := range totalFrames {
		binary.LittleEndian.PutUint16(pcmData[i*2:], uint16(int16(i)))
	}

	raw := buildWAV(
		wavChunk{
			id:   [4]byte{'f', 'm', 't', ' '},
			data: buildFmtChunk(1, 1, sampleRate, 16),
		},
		wavChunk{
			id:   [4]byte{'d', 'a', 't', 'a'},
			data: pcmData,
		},
	)

	d, err := wav.NewDecoder(bytes.NewReader(raw), nil)
	if err != nil {
		t.Fatalf("NewDecoder failed: %v", err)
	}

	// Seek to middle (500ms -> frame 500)
	if err := d.Seek(500 * time.Millisecond); err != nil {
		t.Fatalf("Seek(500ms) failed: %v", err)
	}
	frame, err := d.NextFrame()
	if err != nil {
		t.Fatalf("NextFrame after Seek(500ms) failed: %v", err)
	}
	if frame.PTS != 500*time.Millisecond {
		t.Errorf("PTS = %v, want 500ms", frame.PTS)
	}
	if want := float32(500) / 32768.0; frame.Samples[0] != want {
		t.Errorf("first sample at 500ms = %v, want %v", frame.Samples[0], want)
	}

	// Negative seek clamps to 0
	if err := d.Seek(-100 * time.Millisecond); err != nil {
		t.Fatalf("Seek(-100ms) failed: %v", err)
	}
	frame, err = d.NextFrame()
	if err != nil {
		t.Fatalf("NextFrame after Seek(-100ms) failed: %v", err)
	}
	if frame.PTS != 0 {
		t.Errorf("PTS = %v, want 0", frame.PTS)
	}
	if frame.Samples[0] != 0 {
		t.Errorf("first sample at 0 = %v, want 0", frame.Samples[0])
	}

	// Seek to end and past end both clamp to EOF
	for _, ts := range []time.Duration{time.Second, 5 * time.Second} {
		if err := d.Seek(ts); err != nil {
			t.Fatalf("Seek(%v) failed: %v", ts, err)
		}
		if _, err := d.NextFrame(); !errors.Is(err, io.EOF) {
			t.Errorf("NextFrame after Seek(%v) err = %v, want io.EOF", ts, err)
		}
	}
}

func TestNonSeekableReader(t *testing.T) {
	pcmData := []byte{0, 0, 0, 0x40}
	raw := buildWAV(
		wavChunk{
			id:   [4]byte{'f', 'm', 't', ' '},
			data: buildFmtChunk(1, 1, 1000, 16),
		},
		wavChunk{
			id:   [4]byte{'d', 'a', 't', 'a'},
			data: pcmData,
		},
	)

	d, err := wav.NewDecoder(readerOnly{
		r: bytes.NewReader(raw),
	}, nil)
	if err != nil {
		t.Fatalf("NewDecoder failed: %v", err)
	}
	if err := d.Seek(0); !errors.Is(err, media.ErrSeekNotSupported) {
		t.Errorf("Seek err = %v, want media.ErrSeekNotSupported", err)
	}
	frame, err := d.NextFrame()
	if err != nil {
		t.Fatalf("NextFrame failed: %v", err)
	}
	if len(frame.Samples) != 2 || frame.Samples[0] != 0 || frame.Samples[1] != 0.5 {
		t.Errorf("Samples = %v, want [0 0.5]", frame.Samples)
	}
	info := d.Streams()[0]
	if info.Codec != media.CodecPCM {
		t.Errorf("StreamInfo.Codec = %q, want %q", info.Codec, media.CodecPCM)
	}
	if info.Samples != int64(len(frame.Samples)/info.Channels) {
		t.Errorf("StreamInfo.Samples = %d, want %d", info.Samples, len(frame.Samples)/info.Channels)
	}
}

func TestSeekRoundTrip44100(t *testing.T) {
	const (
		sampleRate   = 44100
		totalSamples = 2000
	)
	pcmData := make([]byte, totalSamples*2)
	for i := range totalSamples {
		binary.LittleEndian.PutUint16(pcmData[i*2:], uint16(int16(i+1)))
	}

	raw := buildWAV(
		wavChunk{
			id:   [4]byte{'f', 'm', 't', ' '},
			data: buildFmtChunk(1, 1, sampleRate, 16),
		},
		wavChunk{
			id:   [4]byte{'d', 'a', 't', 'a'},
			data: pcmData,
		},
	)

	d, err := wav.NewDecoder(bytes.NewReader(raw), nil)
	if err != nil {
		t.Fatalf("NewDecoder failed: %v", err)
	}

	info := d.Streams()[0]
	var fullSamples []float32
	for {
		frame, err := d.NextFrame()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("NextFrame failed: %v", err)
		}
		fullSamples = append(fullSamples, frame.Samples...)
	}
	if want := int64(len(fullSamples) / info.Channels); info.Samples != want {
		t.Errorf("StreamInfo.Samples = %d, want %d", info.Samples, want)
	}

	indices := []int64{0, 1, 2, 3, 7, 100, totalSamples - 2, totalSamples - 1}
	for _, idx := range indices {
		ts := framesToDuration(idx, sampleRate)
		if err := d.Seek(ts); err != nil {
			t.Fatalf("Seek(%v) for sample %d failed: %v", ts, idx, err)
		}

		var (
			got      []float32
			firstPTS time.Duration
			hasFrame bool
		)
		for {
			frame, err := d.NextFrame()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("NextFrame after Seek(%v) for sample %d failed: %v", ts, idx, err)
			}
			if !hasFrame {
				firstPTS = frame.PTS
				hasFrame = true
			}
			got = append(got, frame.Samples...)
		}
		if !hasFrame {
			t.Fatalf("Seek(%v) for sample %d produced no frames", ts, idx)
		}
		if firstPTS != ts {
			t.Errorf("sample %d: firstPTS = %v, want %v", idx, firstPTS, ts)
		}
		want := fullSamples[int(idx)*info.Channels:]
		if len(got) != len(want) {
			t.Errorf("sample %d: decoded %d samples, want %d", idx, len(got), len(want))
			continue
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("sample %d: got[%d] = %v, want %v", idx, i, got[i], want[i])
				break
			}
		}
	}
}

func TestDataBeforeFmt(t *testing.T) {
	pcmData := []byte{0, 0, 0, 0x40}
	raw := buildWAV(
		wavChunk{
			id:   [4]byte{'d', 'a', 't', 'a'},
			data: pcmData,
		},
		wavChunk{
			id:   [4]byte{'f', 'm', 't', ' '},
			data: buildFmtChunk(1, 1, 1000, 16),
		},
	)

	// Seekable reader succeeds
	d, err := wav.NewDecoder(bytes.NewReader(raw), nil)
	if err != nil {
		t.Fatalf("NewDecoder(seekable) failed: %v", err)
	}
	frame, err := d.NextFrame()
	if err != nil {
		t.Fatalf("NextFrame failed: %v", err)
	}
	if len(frame.Samples) != 2 || frame.Samples[0] != 0 || frame.Samples[1] != 0.5 {
		t.Errorf("Samples = %v, want [0 0.5]", frame.Samples)
	}

	// Non-seekable reader fails
	if _, err := wav.NewDecoder(readerOnly{
		r: bytes.NewReader(raw),
	}, nil); err == nil {
		t.Errorf("NewDecoder(non-seekable, data before fmt) succeeded, want error")
	}
}

func TestMalformedAndTruncated(t *testing.T) {
	tests := []struct {
		name string
		raw  []byte
	}{
		{
			name: "wrong RIFF form type",
			raw:  []byte("RIFF\x04\x00\x00\x00AVI "),
		},
		{
			name: "missing fmt chunk",
			raw: buildWAV(wavChunk{
				id:   [4]byte{'d', 'a', 't', 'a'},
				data: []byte{0, 0},
			}),
		},
		{
			name: "missing data chunk",
			raw: buildWAV(wavChunk{
				id:   [4]byte{'f', 'm', 't', ' '},
				data: buildFmtChunk(1, 1, 44100, 16),
			}),
		},
		{
			name: "unsupported audio format",
			raw: buildWAV(
				wavChunk{
					id:   [4]byte{'f', 'm', 't', ' '},
					data: buildFmtChunk(6, 1, 44100, 8),
				},
				wavChunk{
					id:   [4]byte{'d', 'a', 't', 'a'},
					data: []byte{0, 0},
				},
			),
		},
		{
			name: "unsupported PCM bit depth",
			raw: buildWAV(
				wavChunk{
					id:   [4]byte{'f', 'm', 't', ' '},
					data: buildFmtChunk(1, 1, 44100, 12),
				},
				wavChunk{
					id:   [4]byte{'d', 'a', 't', 'a'},
					data: []byte{0, 0},
				},
			),
		},
		{
			name: "fmt chunk too small",
			raw: buildWAV(
				wavChunk{
					id:   [4]byte{'f', 'm', 't', ' '},
					data: []byte{1, 0, 1, 0},
				},
				wavChunk{
					id:   [4]byte{'d', 'a', 't', 'a'},
					data: []byte{0, 0},
				},
			),
		},
		{
			name: "excessive channel count",
			raw: buildWAV(
				wavChunk{
					id:   [4]byte{'f', 'm', 't', ' '},
					data: buildFmtChunk(1, 257, 44100, 16),
				},
				wavChunk{
					id:   [4]byte{'d', 'a', 't', 'a'},
					data: []byte{0, 0},
				},
			),
		},
		{
			name: "out-of-range sample rate",
			raw: buildWAV(
				wavChunk{
					id:   [4]byte{'f', 'm', 't', ' '},
					data: buildFmtChunk(1, 1, 0xFFFFFFFF, 16),
				},
				wavChunk{
					id:   [4]byte{'d', 'a', 't', 'a'},
					data: []byte{0, 0},
				},
			),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := wav.NewDecoder(bytes.NewReader(tc.raw), nil); err == nil {
				t.Errorf("NewDecoder(%s) succeeded, want error", tc.name)
			}
		})
	}

	t.Run("truncated data payload", func(t *testing.T) {
		raw := buildWAV(
			wavChunk{
				id:   [4]byte{'f', 'm', 't', ' '},
				data: buildFmtChunk(1, 1, 44100, 16),
			},
			wavChunk{
				id:   [4]byte{'d', 'a', 't', 'a'},
				data: make([]byte, 20),
			},
		)
		// Chop off the last 10 bytes of the data payload.
		truncated := raw[:len(raw)-10]
		d, err := wav.NewDecoder(bytes.NewReader(truncated), nil)
		if err != nil {
			t.Fatalf("NewDecoder failed: %v", err)
		}
		if _, err := d.NextFrame(); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("NextFrame err = %v, want io.ErrUnexpectedEOF", err)
		}
	})
}

func TestExtensibleValidBitsPerSample(t *testing.T) {
	subformatPCM := [16]byte{
		0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x10, 0x00,
		0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71,
	}

	tests := []struct {
		name      string
		validBits uint16
		wantErr   bool
	}{
		{
			name:      "zero valid bits accepted",
			validBits: 0,
			wantErr:   false,
		},
		{
			name:      "20 valid bits in 24-bit container accepted",
			validBits: 20,
			wantErr:   false,
		},
		{
			name:      "valid bits exceeding container rejected",
			validBits: 25,
			wantErr:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw := buildWAV(
				wavChunk{
					id:   [4]byte{'f', 'm', 't', ' '},
					data: buildExtensibleFmtChunk(1, 48000, 24, tc.validBits, subformatPCM),
				},
				wavChunk{
					id:   [4]byte{'d', 'a', 't', 'a'},
					data: []byte{0x00, 0x00, 0x40}, // +0.5
				},
			)
			d, err := wav.NewDecoder(bytes.NewReader(raw), nil)
			if tc.wantErr {
				if err == nil {
					t.Errorf("NewDecoder succeeded, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("NewDecoder failed: %v", err)
			}
			frame, err := d.NextFrame()
			if err != nil {
				t.Fatalf("NextFrame failed: %v", err)
			}
			if len(frame.Samples) != 1 || math.Abs(float64(frame.Samples[0]-0.5)) > 1e-6 {
				t.Errorf("Samples = %v, want [0.5]", frame.Samples)
			}
		})
	}
}

func TestTrailingJunkAfterRIFF(t *testing.T) {
	pcmData := []byte{0, 0, 0, 0x40}
	raw := buildWAV(
		wavChunk{
			id:   [4]byte{'f', 'm', 't', ' '},
			data: buildFmtChunk(1, 1, 8000, 16),
		},
		wavChunk{
			id:   [4]byte{'d', 'a', 't', 'a'},
			data: pcmData,
		},
	)
	raw = append(raw, []byte("ID3\x03\x00\x00\x00\x00\x00\x00trailing")...)

	d, err := wav.NewDecoder(bytes.NewReader(raw), nil)
	if err != nil {
		t.Fatalf("NewDecoder failed: %v", err)
	}
	frame, err := d.NextFrame()
	if err != nil {
		t.Fatalf("NextFrame failed: %v", err)
	}
	if len(frame.Samples) != 2 || frame.Samples[0] != 0 || frame.Samples[1] != 0.5 {
		t.Errorf("Samples = %v, want [0 0.5]", frame.Samples)
	}
	if _, err := d.NextFrame(); !errors.Is(err, io.EOF) {
		t.Errorf("second NextFrame err = %v, want io.EOF", err)
	}
}

func TestNextFrameAllocs(t *testing.T) {
	// 105 chunks of 1024 stereo 16-bit frames (1 warm-up + 100 measured runs).
	const totalFrames = 1024 * 105
	raw := buildWAV(
		wavChunk{
			id:   [4]byte{'f', 'm', 't', ' '},
			data: buildFmtChunk(1, 2, 48000, 16),
		},
		wavChunk{
			id:   [4]byte{'d', 'a', 't', 'a'},
			data: make([]byte, totalFrames*4),
		},
	)

	d, err := wav.NewDecoder(bytes.NewReader(raw), nil)
	if err != nil {
		t.Fatalf("NewDecoder failed: %v", err)
	}

	// Warm up internal buffers.
	if _, err := d.NextFrame(); err != nil {
		t.Fatalf("warm-up NextFrame failed: %v", err)
	}

	allocs := testing.AllocsPerRun(100, func() {
		if _, err := d.NextFrame(); err != nil {
			t.Fatalf("NextFrame failed: %v", err)
		}
	})
	if allocs != 0 {
		t.Errorf("AllocsPerRun = %v, want 0", allocs)
	}
}

func buildStreamingWAV(riffSize, dataSize uint32, fmtChunk, pcmData []byte) []byte {
	var out bytes.Buffer
	var sz [4]byte

	out.WriteString("RIFF")
	binary.LittleEndian.PutUint32(sz[:], riffSize)
	out.Write(sz[:])
	out.WriteString("WAVE")

	out.WriteString("fmt ")
	binary.LittleEndian.PutUint32(sz[:], uint32(len(fmtChunk)))
	out.Write(sz[:])
	out.Write(fmtChunk)
	if len(fmtChunk)%2 != 0 {
		out.WriteByte(0)
	}

	out.WriteString("data")
	binary.LittleEndian.PutUint32(sz[:], dataSize)
	out.Write(sz[:])
	out.Write(pcmData)
	return out.Bytes()
}

type oneByteReader struct {
	r io.Reader
}

func (o oneByteReader) Read(p []byte) (int, error) {
	if len(p) > 1 {
		p = p[:1]
	}
	return o.r.Read(p)
}

type failingSeeker struct {
	r io.Reader
}

func (f failingSeeker) Read(p []byte) (int, error) {
	return f.r.Read(p)
}

func (f failingSeeker) Seek(offset int64, whence int) (int64, error) {
	return 0, errors.ErrUnsupported
}

type seekStartOnlyReader struct {
	rs io.ReadSeeker
}

func (s *seekStartOnlyReader) Read(p []byte) (int, error) {
	return s.rs.Read(p)
}

func (s *seekStartOnlyReader) Seek(offset int64, whence int) (int64, error) {
	if whence != io.SeekStart {
		return 0, errors.ErrUnsupported
	}
	return s.rs.Seek(offset, whence)
}

type scriptedRead struct {
	data []byte
	err  error
}

type scriptedReader struct {
	reads []scriptedRead
	index int
}

func (s *scriptedReader) Read(p []byte) (int, error) {
	if s.index >= len(s.reads) {
		return 0, io.EOF
	}
	step := s.reads[s.index]
	s.index++
	n := copy(p, step.data)
	return n, step.err
}

func TestPlaceholderDataSize(t *testing.T) {
	// 2 stereo 16-bit frames (8 bytes) plus 2 trailing partial bytes.
	fullPCM := []byte{
		0x00, 0x00, 0x00, 0x40, // frame 0: 0, +0.5
		0x00, 0xC0, 0x00, 0x20, // frame 1: -0.5, +0.25
	}
	wantSamples := []float32{0, 0.5, -0.5, 0.25}
	fmtChunk := buildFmtChunk(1, 2, 1000, 16)

	placeholderCases := []struct {
		name     string
		riffSize uint32
		dataSize uint32
	}{
		{
			name:     "size 0",
			riffSize: 0,
			dataSize: 0,
		},
		{
			name:     "size 0xffffffff",
			riffSize: 0xffffffff,
			dataSize: 0xffffffff,
		},
	}

	for _, tc := range placeholderCases {
		t.Run("seekable/"+tc.name, func(t *testing.T) {
			raw := buildStreamingWAV(tc.riffSize, tc.dataSize, fmtChunk, fullPCM)
			d, err := wav.NewDecoder(bytes.NewReader(raw), nil)
			if err != nil {
				t.Fatalf("NewDecoder failed: %v", err)
			}
			info := d.Streams()[0]
			if info.Samples != 2 {
				t.Errorf("StreamInfo.Samples = %d, want 2", info.Samples)
			}
			if wantDur := 2 * time.Millisecond; info.Duration != wantDur {
				t.Errorf("StreamInfo.Duration = %v, want %v", info.Duration, wantDur)
			}

			frame, err := d.NextFrame()
			if err != nil {
				t.Fatalf("NextFrame failed: %v", err)
			}
			if len(frame.Samples) != len(wantSamples) {
				t.Fatalf("len(Samples) = %d, want %d", len(frame.Samples), len(wantSamples))
			}
			for i, w := range wantSamples {
				if frame.Samples[i] != w {
					t.Errorf("Samples[%d] = %v, want %v", i, frame.Samples[i], w)
				}
			}
			if _, err := d.NextFrame(); !errors.Is(err, io.EOF) {
				t.Errorf("second NextFrame err = %v, want io.EOF", err)
			}

			if err := d.Seek(time.Millisecond); err != nil {
				t.Fatalf("Seek(1ms) failed: %v", err)
			}
			frame, err = d.NextFrame()
			if err != nil {
				t.Fatalf("NextFrame after Seek failed: %v", err)
			}
			if len(frame.Samples) != 2 || frame.Samples[0] != -0.5 || frame.Samples[1] != 0.25 {
				t.Errorf("Samples after Seek = %v, want [-0.5 0.25]", frame.Samples)
			}
		})

		t.Run("non-seekable one-byte reads with trailing partial frame/"+tc.name, func(t *testing.T) {
			pcmWithPartial := append(append([]byte(nil), fullPCM...), 0x12, 0x34)
			raw := buildStreamingWAV(tc.riffSize, tc.dataSize, fmtChunk, pcmWithPartial)
			d, err := wav.NewDecoder(oneByteReader{
				r: bytes.NewReader(raw),
			}, nil)
			if err != nil {
				t.Fatalf("NewDecoder failed: %v", err)
			}
			info := d.Streams()[0]
			if info.Samples != -1 || info.Duration != -1 {
				t.Errorf("StreamInfo = %+v, want Samples=-1 Duration=-1", info)
			}
			if err := d.Seek(0); !errors.Is(err, media.ErrSeekNotSupported) {
				t.Errorf("Seek err = %v, want media.ErrSeekNotSupported", err)
			}

			var got []float32
			for {
				frame, err := d.NextFrame()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("NextFrame failed: %v", err)
				}
				got = append(got, frame.Samples...)
			}
			if len(got) != len(wantSamples) {
				t.Fatalf("len(got) = %d, want %d", len(got), len(wantSamples))
			}
			for i, w := range wantSamples {
				if got[i] != w {
					t.Errorf("got[%d] = %v, want %v", i, got[i], w)
				}
			}
		})

		t.Run("failing seeker/"+tc.name, func(t *testing.T) {
			raw := buildStreamingWAV(tc.riffSize, tc.dataSize, fmtChunk, fullPCM)
			d, err := wav.NewDecoder(failingSeeker{
				r: bytes.NewReader(raw),
			}, nil)
			if err != nil {
				t.Fatalf("NewDecoder failed: %v", err)
			}
			info := d.Streams()[0]
			if info.Samples != -1 || info.Duration != -1 {
				t.Errorf("StreamInfo = %+v, want Samples=-1 Duration=-1", info)
			}
			if err := d.Seek(0); !errors.Is(err, media.ErrSeekNotSupported) {
				t.Errorf("Seek err = %v, want media.ErrSeekNotSupported", err)
			}
			frame, err := d.NextFrame()
			if err != nil {
				t.Fatalf("NextFrame failed: %v", err)
			}
			if len(frame.Samples) != len(wantSamples) {
				t.Fatalf("len(Samples) = %d, want %d", len(frame.Samples), len(wantSamples))
			}
		})
	}

	t.Run("transient read error preserves partial frame", func(t *testing.T) {
		header := buildStreamingWAV(0xffffffff, 0xffffffff, fmtChunk, nil)
		errTemp := errors.New("temporary read error")
		sr := &scriptedReader{
			reads: []scriptedRead{
				{
					data: fullPCM[:6], // 1 complete frame (4 bytes) + 2 partial bytes
					err:  errTemp,
				},
				{
					data: fullPCM[6:], // remaining 2 bytes of frame 1
					err:  io.EOF,
				},
			},
		}

		d, err := wav.NewDecoder(io.MultiReader(bytes.NewReader(header), sr), nil)
		if err != nil {
			t.Fatalf("NewDecoder failed: %v", err)
		}

		frame1, err := d.NextFrame()
		if err != nil {
			t.Fatalf("NextFrame(1) failed: %v", err)
		}
		if len(frame1.Samples) != 2 || frame1.Samples[0] != 0 || frame1.Samples[1] != 0.5 {
			t.Errorf("frame1.Samples = %v, want [0 0.5]", frame1.Samples)
		}

		if _, err := d.NextFrame(); !errors.Is(err, errTemp) {
			t.Errorf("NextFrame(2) err = %v, want %v", err, errTemp)
		}

		frame2, err := d.NextFrame()
		if err != nil {
			t.Fatalf("NextFrame(3) failed: %v", err)
		}
		if len(frame2.Samples) != 2 || frame2.Samples[0] != -0.5 || frame2.Samples[1] != 0.25 {
			t.Errorf("frame2.Samples = %v, want [-0.5 0.25]", frame2.Samples)
		}

		if _, err := d.NextFrame(); !errors.Is(err, io.EOF) {
			t.Errorf("NextFrame(4) err = %v, want io.EOF", err)
		}
	})
}

func TestSeekStartOnlyReader(t *testing.T) {
	pcmData := []byte{0x00, 0x00, 0x00, 0x40}
	raw := buildWAV(
		wavChunk{
			id:   [4]byte{'J', 'U', 'N', 'K'},
			data: []byte{1, 2, 3, 4},
		},
		wavChunk{
			id:   [4]byte{'f', 'm', 't', ' '},
			data: buildFmtChunk(1, 1, 1000, 16),
		},
		wavChunk{
			id:   [4]byte{'d', 'a', 't', 'a'},
			data: pcmData,
		},
	)

	d, err := wav.NewDecoder(&seekStartOnlyReader{
		rs: bytes.NewReader(raw),
	}, nil)
	if err != nil {
		t.Fatalf("NewDecoder failed: %v", err)
	}

	frame, err := d.NextFrame()
	if err != nil {
		t.Fatalf("NextFrame(1) failed: %v", err)
	}
	if len(frame.Samples) != 2 || frame.Samples[0] != 0 || frame.Samples[1] != 0.5 {
		t.Errorf("first pass Samples = %v, want [0 0.5]", frame.Samples)
	}
	if _, err := d.NextFrame(); !errors.Is(err, io.EOF) {
		t.Errorf("NextFrame(2) err = %v, want io.EOF", err)
	}

	if err := d.Seek(0); err != nil {
		t.Fatalf("Seek(0) failed: %v", err)
	}
	frame, err = d.NextFrame()
	if err != nil {
		t.Fatalf("NextFrame after Seek(0) failed: %v", err)
	}
	if len(frame.Samples) != 2 || frame.Samples[0] != 0 || frame.Samples[1] != 0.5 {
		t.Errorf("second pass Samples = %v, want [0 0.5]", frame.Samples)
	}
}

func TestExtensibleCBSizeOutOfBounds(t *testing.T) {
	subformatPCM := [16]byte{
		0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x10, 0x00,
		0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71,
	}
	fmtChunk := buildExtensibleFmtChunk(1, 48000, 24, 24, subformatPCM)
	binary.LittleEndian.PutUint16(fmtChunk[16:18], 24) // 18 + 24 > 40

	raw := buildWAV(
		wavChunk{
			id:   [4]byte{'f', 'm', 't', ' '},
			data: fmtChunk,
		},
		wavChunk{
			id:   [4]byte{'d', 'a', 't', 'a'},
			data: []byte{0x00, 0x00, 0x40},
		},
	)
	if _, err := wav.NewDecoder(bytes.NewReader(raw), nil); err == nil {
		t.Errorf("NewDecoder succeeded with out-of-bounds cbSize, want error")
	}
}

func TestEmptyWAV(t *testing.T) {
	raw := buildWAV(
		wavChunk{
			id:   [4]byte{'f', 'm', 't', ' '},
			data: buildFmtChunk(1, 1, 44100, 16),
		},
		wavChunk{
			id:   [4]byte{'d', 'a', 't', 'a'},
			data: nil,
		},
	)

	d, err := wav.NewDecoder(bytes.NewReader(raw), nil)
	if err != nil {
		t.Fatalf("NewDecoder failed: %v", err)
	}
	info := d.Streams()[0]
	if info.Duration != 0 {
		t.Errorf("Duration = %v, want 0", info.Duration)
	}
	if info.Samples != 0 {
		t.Errorf("Samples = %d, want 0", info.Samples)
	}
	if _, err := d.NextFrame(); !errors.Is(err, io.EOF) {
		t.Errorf("NextFrame err = %v, want io.EOF", err)
	}
}

func TestDecoderOptionsStreamEnabled(t *testing.T) {
	pcmData := []byte{0x00, 0x00, 0x00, 0x40}
	raw := buildWAV(
		wavChunk{
			id:   [4]byte{'f', 'm', 't', ' '},
			data: buildFmtChunk(1, 2, 8000, 16),
		},
		wavChunk{
			id:   [4]byte{'d', 'a', 't', 'a'},
			data: pcmData,
		},
	)

	t.Run("enabled", func(t *testing.T) {
		var seen []media.StreamInfo
		d, err := wav.NewDecoder(bytes.NewReader(raw), &media.DecoderOptions{
			StreamEnabled: func(info media.StreamInfo) bool {
				seen = append(seen, info)
				return true
			},
		})
		if err != nil {
			t.Fatalf("NewDecoder failed: %v", err)
		}
		if len(seen) != 1 {
			t.Fatalf("StreamEnabled called %d times, want 1", len(seen))
		}
		wantInfo := media.StreamInfo{
			Index:      0,
			Type:       media.MediaTypeAudio,
			Codec:      media.CodecPCM,
			Duration:   framesToDuration(1, 8000),
			SampleRate: 8000,
			Channels:   2,
			Samples:    1,
		}
		if seen[0] != wantInfo {
			t.Errorf("StreamEnabled received %+v, want %+v", seen[0], wantInfo)
		}
		frame, err := d.NextFrame()
		if err != nil {
			t.Fatalf("NextFrame failed: %v", err)
		}
		if len(frame.Samples) != 2 || frame.Samples[0] != 0 || frame.Samples[1] != 0.5 {
			t.Errorf("Samples = %v, want [0 0.5]", frame.Samples)
		}
	})

	t.Run("disabled seekable", func(t *testing.T) {
		var seen []media.StreamInfo
		d, err := wav.NewDecoder(bytes.NewReader(raw), &media.DecoderOptions{
			StreamEnabled: func(info media.StreamInfo) bool {
				seen = append(seen, info)
				return false
			},
		})
		if err != nil {
			t.Fatalf("NewDecoder failed: %v", err)
		}
		if len(seen) != 1 {
			t.Fatalf("StreamEnabled called %d times, want 1", len(seen))
		}
		streams := d.Streams()
		if len(streams) != 1 || streams[0] != seen[0] {
			t.Errorf("Streams() = %+v, want [%+v]", streams, seen[0])
		}
		if _, err := d.NextFrame(); !errors.Is(err, io.EOF) {
			t.Errorf("NextFrame err = %v, want io.EOF", err)
		}
		if err := d.Seek(0); err != nil {
			t.Errorf("Seek(0) err = %v, want nil", err)
		}
		if _, err := d.NextFrame(); !errors.Is(err, io.EOF) {
			t.Errorf("NextFrame after Seek err = %v, want io.EOF", err)
		}
	})

	t.Run("disabled non-seekable", func(t *testing.T) {
		d, err := wav.NewDecoder(readerOnly{
			r: bytes.NewReader(raw),
		}, &media.DecoderOptions{
			StreamEnabled: func(media.StreamInfo) bool {
				return false
			},
		})
		if err != nil {
			t.Fatalf("NewDecoder failed: %v", err)
		}
		if len(d.Streams()) != 1 {
			t.Fatalf("len(Streams) = %d, want 1", len(d.Streams()))
		}
		if err := d.Seek(0); !errors.Is(err, media.ErrSeekNotSupported) {
			t.Errorf("Seek err = %v, want media.ErrSeekNotSupported", err)
		}
		if _, err := d.NextFrame(); !errors.Is(err, io.EOF) {
			t.Errorf("NextFrame err = %v, want io.EOF", err)
		}
	})
}
