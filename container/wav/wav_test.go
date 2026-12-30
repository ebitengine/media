// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package wav_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/ebitengine/media"
	"github.com/ebitengine/media/codec"
	"github.com/ebitengine/media/container/wav"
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

func TestUnknownAndOddChunks(t *testing.T) {
	// 4 frames of 16-bit mono PCM
	pcmData := make([]byte, 8)
	for i := range 4 {
		binary.LittleEndian.PutUint16(pcmData[i*2:], uint16(int16(i*1000)))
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

	d, err := wav.NewDemuxer(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("NewDemuxer failed: %v", err)
	}

	streams := d.Streams()
	if len(streams) != 1 {
		t.Fatalf("len(Streams) = %d, want 1", len(streams))
	}
	if streams[0].Codec != codec.PCM_S16LE || streams[0].SampleRate != 8000 || streams[0].Channels != 1 {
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

	pkt, err := d.NextPacket()
	if err != nil {
		t.Fatalf("NextPacket failed: %v", err)
	}
	if !bytes.Equal(pkt.Data, pcmData) {
		t.Errorf("packet data = %v, want %v", pkt.Data, pcmData)
	}
	if _, err := d.NextPacket(); !errors.Is(err, io.EOF) {
		t.Errorf("second NextPacket err = %v, want io.EOF", err)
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

	d, err := wav.NewDemuxer(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("NewDemuxer failed: %v", err)
	}

	// Invalid stream index
	if err := d.Seek(1, 0); err == nil {
		t.Errorf("Seek(streamIndex=1) succeeded, want error")
	}

	// Seek to middle (500ms -> frame 500)
	if err := d.Seek(0, 500*time.Millisecond); err != nil {
		t.Fatalf("Seek(500ms) failed: %v", err)
	}
	pkt, err := d.NextPacket()
	if err != nil {
		t.Fatalf("NextPacket after Seek(500ms) failed: %v", err)
	}
	if pkt.PTS != 500*time.Millisecond {
		t.Errorf("PTS = %v, want 500ms", pkt.PTS)
	}
	if got := int16(binary.LittleEndian.Uint16(pkt.Data[0:2])); got != 500 {
		t.Errorf("first sample at 500ms = %d, want 500", got)
	}

	// Negative seek clamps to 0
	if err := d.Seek(0, -100*time.Millisecond); err != nil {
		t.Fatalf("Seek(-100ms) failed: %v", err)
	}
	pkt, err = d.NextPacket()
	if err != nil {
		t.Fatalf("NextPacket after Seek(-100ms) failed: %v", err)
	}
	if pkt.PTS != 0 {
		t.Errorf("PTS = %v, want 0", pkt.PTS)
	}
	if got := int16(binary.LittleEndian.Uint16(pkt.Data[0:2])); got != 0 {
		t.Errorf("first sample at 0 = %d, want 0", got)
	}

	// Seek to end and past end both clamp to EOF
	for _, ts := range []time.Duration{time.Second, 5 * time.Second} {
		if err := d.Seek(0, ts); err != nil {
			t.Fatalf("Seek(%v) failed: %v", ts, err)
		}
		if _, err := d.NextPacket(); !errors.Is(err, io.EOF) {
			t.Errorf("NextPacket after Seek(%v) err = %v, want io.EOF", ts, err)
		}
	}
}

func TestNonSeekableReader(t *testing.T) {
	pcmData := []byte{1, 2, 3, 4}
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

	d, err := wav.NewDemuxer(readerOnly{
		r: bytes.NewReader(raw),
	})
	if err != nil {
		t.Fatalf("NewDemuxer failed: %v", err)
	}
	if err := d.Seek(0, 0); !errors.Is(err, media.ErrSeekNotSupported) {
		t.Errorf("Seek err = %v, want media.ErrSeekNotSupported", err)
	}
	pkt, err := d.NextPacket()
	if err != nil {
		t.Fatalf("NextPacket failed: %v", err)
	}
	if !bytes.Equal(pkt.Data, pcmData) {
		t.Errorf("packet data = %v, want %v", pkt.Data, pcmData)
	}
}

func TestDataBeforeFmt(t *testing.T) {
	pcmData := []byte{10, 0, 20, 0}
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
	d, err := wav.NewDemuxer(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("NewDemuxer(seekable) failed: %v", err)
	}
	pkt, err := d.NextPacket()
	if err != nil {
		t.Fatalf("NextPacket failed: %v", err)
	}
	if !bytes.Equal(pkt.Data, pcmData) {
		t.Errorf("packet data = %v, want %v", pkt.Data, pcmData)
	}

	// Non-seekable reader fails
	if _, err := wav.NewDemuxer(readerOnly{
		r: bytes.NewReader(raw),
	}); err == nil {
		t.Errorf("NewDemuxer(non-seekable, data before fmt) succeeded, want error")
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
			if _, err := wav.NewDemuxer(bytes.NewReader(tc.raw)); err == nil {
				t.Errorf("NewDemuxer(%s) succeeded, want error", tc.name)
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
		d, err := wav.NewDemuxer(bytes.NewReader(truncated))
		if err != nil {
			t.Fatalf("NewDemuxer failed: %v", err)
		}
		if _, err := d.NextPacket(); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("NextPacket err = %v, want io.ErrUnexpectedEOF", err)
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
					data: []byte{0, 0, 0},
				},
			)
			d, err := wav.NewDemuxer(bytes.NewReader(raw))
			if tc.wantErr {
				if err == nil {
					t.Errorf("NewDemuxer succeeded, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("NewDemuxer failed: %v", err)
			}
			streams := d.Streams()
			if len(streams) != 1 || streams[0].Codec != codec.PCM_S24LE {
				t.Errorf("Streams = %+v, want single PCM_S24LE stream", streams)
			}
		})
	}
}

func TestTrailingJunkAfterRIFF(t *testing.T) {
	pcmData := []byte{1, 0, 2, 0}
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

	d, err := wav.NewDemuxer(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("NewDemuxer failed: %v", err)
	}
	pkt, err := d.NextPacket()
	if err != nil {
		t.Fatalf("NextPacket failed: %v", err)
	}
	if !bytes.Equal(pkt.Data, pcmData) {
		t.Errorf("packet data = %v, want %v", pkt.Data, pcmData)
	}
	if _, err := d.NextPacket(); !errors.Is(err, io.EOF) {
		t.Errorf("second NextPacket err = %v, want io.EOF", err)
	}
}
