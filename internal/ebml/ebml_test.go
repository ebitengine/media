// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package ebml_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/ebitengine/media/internal/ebml"
)

// Synthetic EBML / Matroska builder helpers.

func encodeID(id uint32) []byte {
	switch {
	case id <= 0xFF:
		return []byte{byte(id)}
	case id <= 0xFFFF:
		return []byte{byte(id >> 8), byte(id)}
	case id <= 0xFFFFFF:
		return []byte{byte(id >> 16), byte(id >> 8), byte(id)}
	default:
		return []byte{byte(id >> 24), byte(id >> 16), byte(id >> 8), byte(id)}
	}
}

func encodeSize(size uint64) []byte {
	switch {
	case size < (1<<7)-1:
		return []byte{byte(0x80 | size)}
	case size < (1<<14)-1:
		return []byte{byte(0x40 | (size >> 8)), byte(size)}
	case size < (1<<21)-1:
		return []byte{byte(0x20 | (size >> 16)), byte(size >> 8), byte(size)}
	case size < (1<<28)-1:
		return []byte{byte(0x10 | (size >> 24)), byte(size >> 16), byte(size >> 8), byte(size)}
	default:
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], size)
		b[0] = 0x01
		return b[:]
	}
}

func encodeElem(id uint32, body []byte) []byte {
	var out []byte
	out = append(out, encodeID(id)...)
	out = append(out, encodeSize(uint64(len(body)))...)
	out = append(out, body...)
	return out
}

func encodeUnknownElem(id uint32, body []byte) []byte {
	var out []byte
	out = append(out, encodeID(id)...)
	out = append(out, 0x01, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF)
	out = append(out, body...)
	return out
}

func encodeUint(id uint32, v uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], v)
	start := 7
	for i := range 7 {
		if b[i] != 0 {
			start = i
			break
		}
	}
	return encodeElem(id, b[start:])
}

func encodeInt(id uint32, v int64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(v))
	return encodeElem(id, b[:])
}

func encodeFloat64(id uint32, v float64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], math.Float64bits(v))
	return encodeElem(id, b[:])
}

func encodeEBMLHeader(docType string) []byte {
	var body []byte
	body = append(body, encodeUint(0x4286, 1)...)
	body = append(body, encodeUint(0x42F7, 1)...)
	body = append(body, encodeElem(0x4282, []byte(docType))...)
	return encodeElem(0x1A45DFA3, body)
}

func encodeSimpleBlock(trackNum uint64, relTS int16, flags byte, payload []byte) []byte {
	var b []byte
	b = append(b, encodeSize(trackNum)...)
	b = append(b, byte(uint16(relTS)>>8), byte(uint16(relTS)))
	b = append(b, flags)
	b = append(b, payload...)
	return encodeElem(0xA3, b)
}

func encodeBlock(trackNum uint64, relTS int16, flags byte, payload []byte) []byte {
	var b []byte
	b = append(b, encodeSize(trackNum)...)
	b = append(b, byte(uint16(relTS)>>8), byte(uint16(relTS)))
	b = append(b, flags)
	b = append(b, payload...)
	return encodeElem(0xA1, b)
}

func encodeSignedVINT1(delta int64) byte {
	return byte(0x80 | (delta + 63))
}

func encodeSignedVINT2(delta int64) []byte {
	u := uint16(delta + 8191)
	return []byte{byte(0x40 | (u >> 8)), byte(u)}
}

func concat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

type readerOnly struct {
	r io.Reader
}

func (ro readerOnly) Read(p []byte) (int, error) {
	return ro.r.Read(p)
}

type maxReadRecorder struct {
	r      io.Reader
	maxLen int
}

func (m *maxReadRecorder) Read(p []byte) (int, error) {
	if len(p) > m.maxLen {
		m.maxLen = len(p)
	}
	return m.r.Read(p)
}

func TestVINTPrimitives(t *testing.T) {
	t.Run("ReadElementID", func(t *testing.T) {
		tests := []struct {
			name    string
			in      []byte
			wantID  uint32
			wantN   int
			wantErr error
		}{
			{
				name:   "1-byte",
				in:     []byte{0xA3},
				wantID: 0xA3,
				wantN:  1,
			},
			{
				name:   "2-byte",
				in:     []byte{0x42, 0x82},
				wantID: 0x4282,
				wantN:  2,
			},
			{
				name:   "3-byte",
				in:     []byte{0x2A, 0xD7, 0xB1},
				wantID: 0x2AD7B1,
				wantN:  3,
			},
			{
				name:   "4-byte",
				in:     []byte{0x1A, 0x45, 0xDF, 0xA3},
				wantID: 0x1A45DFA3,
				wantN:  4,
			},
			{
				name:    "zero",
				in:      []byte{0x00},
				wantErr: ebml.ErrInvalidVINT,
			},
			{
				name:    "over-4-bytes",
				in:      []byte{0x08, 0x01, 0x02, 0x03, 0x04},
				wantErr: ebml.ErrInvalidVINT,
			},
			{
				name:    "all-zero-data",
				in:      []byte{0x80},
				wantErr: ebml.ErrInvalidVINT,
			},
			{
				name:    "all-one-data",
				in:      []byte{0xFF},
				wantErr: ebml.ErrInvalidVINT,
			},
			{
				name:    "truncated",
				in:      []byte{0x1A, 0x45},
				wantErr: io.ErrUnexpectedEOF,
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				id, n, err := ebml.ReadElementID(bytes.NewReader(tc.in))
				if !errors.Is(err, tc.wantErr) {
					t.Errorf("err = %v, want %v", err, tc.wantErr)
					return
				}
				if tc.wantErr == nil {
					if id != tc.wantID || n != tc.wantN {
						t.Errorf("got (0x%X, %d), want (0x%X, %d)", id, n, tc.wantID, tc.wantN)
					}
				}
			})
		}
	})

	t.Run("ReadDataSize", func(t *testing.T) {
		tests := []struct {
			name        string
			in          []byte
			wantSize    uint64
			wantUnknown bool
			wantN       int
			wantErr     error
		}{
			{
				name:     "1-byte",
				in:       []byte{0x85},
				wantSize: 5,
				wantN:    1,
			},
			{
				name:     "2-byte",
				in:       []byte{0x40, 0x80},
				wantSize: 128,
				wantN:    2,
			},
			{
				name:     "8-byte",
				in:       []byte{0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00},
				wantSize: 256,
				wantN:    8,
			},
			{
				name:        "1-byte-unknown",
				in:          []byte{0xFF},
				wantUnknown: true,
				wantN:       1,
			},
			{
				name:        "2-byte-unknown",
				in:          []byte{0x7F, 0xFF},
				wantUnknown: true,
				wantN:       2,
			},
			{
				name:        "8-byte-unknown",
				in:          []byte{0x01, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF},
				wantUnknown: true,
				wantN:       8,
			},
			{
				name:    "zero-invalid",
				in:      []byte{0x00},
				wantErr: ebml.ErrInvalidVINT,
			},
			{
				name:    "truncated",
				in:      []byte{0x40},
				wantErr: io.ErrUnexpectedEOF,
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				sz, unk, n, err := ebml.ReadDataSize(bytes.NewReader(tc.in))
				if !errors.Is(err, tc.wantErr) {
					t.Errorf("err = %v, want %v", err, tc.wantErr)
					return
				}
				if tc.wantErr == nil {
					if sz != tc.wantSize || unk != tc.wantUnknown || n != tc.wantN {
						t.Errorf("got (%d, %v, %d), want (%d, %v, %d)", sz, unk, n, tc.wantSize, tc.wantUnknown, tc.wantN)
					}
				}
			})
		}
	})

	t.Run("DecodeSignedVINT", func(t *testing.T) {
		tests := []struct {
			in      []byte
			wantVal int64
			wantN   int
		}{
			{
				in:      []byte{0x80},
				wantVal: -63,
				wantN:   1,
			},
			{
				in:      []byte{0xBF},
				wantVal: 0,
				wantN:   1,
			},
			{
				in:      []byte{0xFF},
				wantVal: 64,
				wantN:   1,
			},
			{
				in:      []byte{0x40, 0x00},
				wantVal: -8191,
				wantN:   2,
			},
			{
				in:      []byte{0x5F, 0xFF},
				wantVal: 0,
				wantN:   2,
			},
			{
				in:      []byte{0x7F, 0xFF},
				wantVal: 8192,
				wantN:   2,
			},
		}
		for _, tc := range tests {
			got, n, err := ebml.DecodeSignedVINT(tc.in)
			if err != nil {
				t.Errorf("DecodeSignedVINT(%x) unexpected err: %v", tc.in, err)
				continue
			}
			if got != tc.wantVal || n != tc.wantN {
				t.Errorf("DecodeSignedVINT(%x) = (%d, %d), want (%d, %d)", tc.in, got, n, tc.wantVal, tc.wantN)
			}
		}
	})

	t.Run("TypedParsers", func(t *testing.T) {
		if v, err := ebml.ParseUint(nil); err != nil || v != 0 {
			t.Errorf("ParseUint(nil) = (%d, %v), want (0, nil)", v, err)
		}
		if _, err := ebml.ParseUint(make([]byte, 9)); !errors.Is(err, ebml.ErrInvalidFormat) {
			t.Errorf("ParseUint(9 bytes) err = %v, want ErrInvalidFormat", err)
		}
		if v, err := ebml.ParseInt([]byte{0xFF}); err != nil || v != -1 {
			t.Errorf("ParseInt(0xFF) = (%d, %v), want (-1, nil)", v, err)
		}
		if v, err := ebml.ParseInt([]byte{0x80, 0x00}); err != nil || v != -32768 {
			t.Errorf("ParseInt(0x8000) = (%d, %v), want (-32768, nil)", v, err)
		}
		var f32 [4]byte
		binary.BigEndian.PutUint32(f32[:], math.Float32bits(48000.5))
		if v, err := ebml.ParseFloat(f32[:]); err != nil || v != 48000.5 {
			t.Errorf("ParseFloat(f32) = (%v, %v), want (48000.5, nil)", v, err)
		}
		if _, err := ebml.ParseFloat([]byte{1, 2}); !errors.Is(err, ebml.ErrInvalidFormat) {
			t.Errorf("ParseFloat(2 bytes) err = %v, want ErrInvalidFormat", err)
		}
		if got := ebml.ParseString([]byte("webm\x00\x00")); got != "webm" {
			t.Errorf("ParseString = %q, want %q", got, "webm")
		}
	})
}

func TestMetadataAndTracks(t *testing.T) {
	// Place Duration before TimestampScale to verify scale applies regardless of order.
	info := encodeElem(0x1549A966, concat(
		encodeFloat64(0x4489, 2500.0),
		encodeUint(0x2AD7B1, 500_000), // 0.5 ms per tick => 2500 ticks = 1.25s.
	))

	videoTrack := encodeElem(0xAE, concat(
		encodeUint(0xD7, 1),
		encodeUint(0x83, uint64(ebml.TrackTypeVideo)),
		encodeElem(0x86, []byte("V_VP8")),
		encodeUint(0x23E383, uint64(33_333_333)),
		encodeElem(0xE0, concat(
			encodeUint(0xB0, 640),
			encodeUint(0xBA, 360),
		)),
	))

	codecPriv := []byte("OpusHead\x01\x02")
	audioTrack := encodeElem(0xAE, concat(
		encodeUint(0xD7, 2),
		encodeUint(0x83, uint64(ebml.TrackTypeAudio)),
		encodeElem(0x86, []byte("A_OPUS")),
		encodeElem(0x63A2, codecPriv),
		encodeUint(0x56AA, uint64(6_500_000)),
		encodeUint(0x56BB, uint64(80_000_000)),
		encodeElem(0xE1, concat(
			encodeFloat64(0xB5, 48000),
			encodeFloat64(0x78B5, 48000),
			encodeUint(0x9F, 2),
			encodeUint(0x6264, 16),
		)),
	))

	tracks := encodeElem(0x1654AE6B, concat(videoTrack, audioTrack))
	voidElem := encodeElem(0xEC, []byte{0, 0, 0, 0})
	segment := encodeElem(0x18538067, concat(voidElem, tracks, info))
	stream := concat(encodeEBMLHeader("webm"), segment)

	rd, err := ebml.NewReader(bytes.NewReader(stream))
	if err != nil {
		t.Fatalf("NewReader failed: %v", err)
	}

	if got := rd.DocType(); got != "webm" {
		t.Errorf("DocType = %q, want %q", got, "webm")
	}
	if got := rd.TimestampScale(); got != 500_000 {
		t.Errorf("TimestampScale = %d, want 500000", got)
	}
	wantDur := 1250 * time.Millisecond
	if got := rd.Duration(); got != wantDur {
		t.Errorf("Duration = %v, want %v", got, wantDur)
	}

	gotTracks := rd.Tracks()
	if len(gotTracks) != 2 {
		t.Fatalf("len(Tracks) = %d, want 2", len(gotTracks))
	}

	v := gotTracks[0]
	if v.Number != 1 || v.Type != ebml.TrackTypeVideo || v.CodecID != "V_VP8" ||
		v.PixelWidth != 640 || v.PixelHeight != 360 || v.DefaultDuration != 33_333_333*time.Nanosecond {
		t.Errorf("unexpected video track: %+v", v)
	}

	a := gotTracks[1]
	if a.Number != 2 || a.Type != ebml.TrackTypeAudio || a.CodecID != "A_OPUS" ||
		!bytes.Equal(a.CodecPrivate, codecPriv) ||
		a.CodecDelay != 6_500_000*time.Nanosecond ||
		a.SeekPreRoll != 80*time.Millisecond ||
		a.SamplingFrequency != 48000 || a.OutputSamplingFrequency != 48000 ||
		a.Channels != 2 || a.BitDepth != 16 {
		t.Errorf("unexpected audio track: %+v", a)
	}

	// Verify Tracks returns a defensive copy (including CodecPrivate).
	gotTracks[1].CodecPrivate[0] = 'X'
	gotTracks[0].CodecID = "MUTATED"
	again := rd.Tracks()
	if again[0].CodecID != "V_VP8" || again[1].CodecPrivate[0] != 'O' {
		t.Errorf("Tracks did not return a defensive copy")
	}

	if _, err := rd.NextPacket(); !errors.Is(err, io.EOF) {
		t.Errorf("NextPacket on clusterless segment = %v, want io.EOF", err)
	}
}

func TestLacingAndBlockGroup(t *testing.T) {
	// Frame payloads.
	fNone := []byte("plain-frame")

	// Xiph lacing: frame 0 = 260 bytes (255 + 5), frame 1 = 3 bytes, frame 2 = 4 bytes.
	xiphF0 := bytes.Repeat([]byte{'A'}, 260)
	xiphF1 := []byte("BBB")
	xiphF2 := []byte("CCCC")
	xiphPayload := concat([]byte{2, 255, 5, 3}, xiphF0, xiphF1, xiphF2)

	// Fixed-size lacing: 3 frames of 4 bytes each.
	fixedPayload := concat([]byte{2}, []byte("1111"), []byte("2222"), []byte("3333"))

	// EBML lacing: 4 frames of sizes 5, 3 (delta -2), 10 (delta +7), 2 (remaining).
	ebmlPayload := concat(
		[]byte{3},
		encodeSize(5),
		[]byte{encodeSignedVINT1(-2)},
		encodeSignedVINT2(7),
		[]byte("aaaaa"),
		[]byte("bbb"),
		[]byte("cccccccccc"),
		[]byte("dd"),
	)

	// BlockGroup with laced Block + DiscardPadding and NO ReferenceBlock => Keyframe = true.
	bgKey := encodeElem(0xA0, concat(
		encodeBlock(2, 50, 0x04, concat([]byte{1}, []byte("XX"), []byte("YY"))), // Fixed-size lacing, 2 frames.
		encodeInt(0x75A2, 12_500_000),                                           // 12.5 ms discard padding.
	))

	// BlockGroup with ReferenceBlock => Keyframe = false.
	bgNonKey := encodeElem(0xA0, concat(
		encodeBlock(1, 60, 0x00, []byte("delta")),
		encodeInt(0xFB, -10),
	))

	cluster := encodeElem(0x1F43B675, concat(
		encodeUint(0xE7, 100), // Cluster timestamp = 100 ms.
		encodeSimpleBlock(1, -5, 0x80, fNone),
		encodeSimpleBlock(2, 10, 0x08|0x02, xiphPayload), // Invisible + Xiph.
		encodeSimpleBlock(2, 20, 0x04, fixedPayload),     // Fixed-size.
		encodeSimpleBlock(2, 30, 0x06, ebmlPayload),      // EBML.
		bgKey,
		bgNonKey,
	))

	stream := concat(encodeEBMLHeader("webm"), encodeElem(0x18538067, cluster))
	rd, err := ebml.NewReader(bytes.NewReader(stream))
	if err != nil {
		t.Fatalf("NewReader failed: %v", err)
	}

	type wantPkt struct {
		track   uint64
		ts      time.Duration
		key     bool
		invis   bool
		discard time.Duration
		data    []byte
	}
	wants := []wantPkt{
		{
			track: 1,
			ts:    95 * time.Millisecond,
			key:   true,
			data:  fNone,
		},
		{
			track: 2,
			ts:    110 * time.Millisecond,
			invis: true,
			data:  xiphF0,
		},
		{
			track: 2,
			ts:    110 * time.Millisecond,
			invis: true,
			data:  xiphF1,
		},
		{
			track: 2,
			ts:    110 * time.Millisecond,
			invis: true,
			data:  xiphF2,
		},
		{
			track: 2,
			ts:    120 * time.Millisecond,
			data:  []byte("1111"),
		},
		{
			track: 2,
			ts:    120 * time.Millisecond,
			data:  []byte("2222"),
		},
		{
			track: 2,
			ts:    120 * time.Millisecond,
			data:  []byte("3333"),
		},
		{
			track: 2,
			ts:    130 * time.Millisecond,
			data:  []byte("aaaaa"),
		},
		{
			track: 2,
			ts:    130 * time.Millisecond,
			data:  []byte("bbb"),
		},
		{
			track: 2,
			ts:    130 * time.Millisecond,
			data:  []byte("cccccccccc"),
		},
		{
			track: 2,
			ts:    130 * time.Millisecond,
			data:  []byte("dd"),
		},
		{
			track:   2,
			ts:      150 * time.Millisecond,
			key:     true,
			discard: 0,
			data:    []byte("XX"),
		},
		{
			track:   2,
			ts:      150 * time.Millisecond,
			key:     true,
			discard: 12_500_000 * time.Nanosecond,
			data:    []byte("YY"),
		},
		{
			track: 1,
			ts:    160 * time.Millisecond,
			key:   false,
			data:  []byte("delta"),
		},
	}

	for i, w := range wants {
		pkt, err := rd.NextPacket()
		if err != nil {
			t.Fatalf("packet %d: unexpected err: %v", i, err)
		}
		if pkt.TrackNumber != w.track ||
			pkt.Timestamp != w.ts ||
			pkt.Keyframe != w.key ||
			pkt.Invisible != w.invis ||
			pkt.DiscardPadding != w.discard ||
			!bytes.Equal(pkt.Data, w.data) {
			t.Errorf("packet %d: got {track=%d ts=%v key=%v invis=%v discard=%v data=%q}, want {track=%d ts=%v key=%v invis=%v discard=%v data=%q}",
				i, pkt.TrackNumber, pkt.Timestamp, pkt.Keyframe, pkt.Invisible, pkt.DiscardPadding, pkt.Data,
				w.track, w.ts, w.key, w.invis, w.discard, w.data)
		}
	}

	if _, err := rd.NextPacket(); !errors.Is(err, io.EOF) {
		t.Errorf("after last packet: err = %v, want io.EOF", err)
	}
}

func TestStreamingNonSeekableUnknownSizes(t *testing.T) {
	c1 := encodeUnknownElem(0x1F43B675, concat(
		encodeUint(0xE7, 0),
		encodeSimpleBlock(1, 0, 0x80, []byte("c1-p0")),
		encodeSimpleBlock(1, 33, 0x00, []byte("c1-p1")),
	))
	c2 := encodeUnknownElem(0x1F43B675, concat(
		encodeUint(0xE7, 1000),
		encodeSimpleBlock(1, 0, 0x80, []byte("c2-p0")),
	))
	tags := encodeElem(0x1254C367, []byte{0x01, 0x02, 0x03})
	stream := concat(
		encodeEBMLHeader("matroska"),
		encodeUnknownElem(0x18538067, concat(c1, c2, tags)),
	)

	rd, err := ebml.NewReader(readerOnly{r: bytes.NewReader(stream)})
	if err != nil {
		t.Fatalf("NewReader failed: %v", err)
	}
	if rd.Seekable() {
		t.Errorf("Seekable = true, want false")
	}
	if err := rd.Seek(0, 1); !errors.Is(err, ebml.ErrSeekNotSupported) {
		t.Errorf("Seek err = %v, want ErrSeekNotSupported", err)
	}
	if got := rd.Duration(); got != -1 {
		t.Errorf("Duration = %v, want -1", got)
	}

	var gotPayloads []string
	var gotTS []time.Duration
	for {
		pkt, err := rd.NextPacket()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("NextPacket failed: %v", err)
		}
		gotPayloads = append(gotPayloads, string(pkt.Data))
		gotTS = append(gotTS, pkt.Timestamp)
	}

	wantPayloads := []string{"c1-p0", "c1-p1", "c2-p0"}
	wantTS := []time.Duration{0, 33 * time.Millisecond, 1000 * time.Millisecond}
	if !slices.Equal(gotPayloads, wantPayloads) {
		t.Errorf("payloads = %v, want %v", gotPayloads, wantPayloads)
	}
	if !slices.Equal(gotTS, wantTS) {
		t.Errorf("timestamps = %v, want %v", gotTS, wantTS)
	}
}

func buildMultiClusterWebM(cuesMode string) []byte {
	info := encodeElem(0x1549A966, encodeUint(0x2AD7B1, 1_000_000))
	c0 := encodeElem(0x1F43B675, concat(
		encodeUint(0xE7, 0),
		encodeSimpleBlock(1, 0, 0x80, []byte("v0")),
		encodeSimpleBlock(2, 0, 0x80|0x04, concat([]byte{1}, []byte("a0"), []byte("a1"))),
	))
	c1 := encodeElem(0x1F43B675, concat(
		encodeUint(0xE7, 1000),
		encodeSimpleBlock(1, 0, 0x80, []byte("v1")),
		encodeSimpleBlock(2, 20, 0x80, []byte("a2")),
	))
	c2 := encodeElem(0x1F43B675, concat(
		encodeUint(0xE7, 2000),
		encodeSimpleBlock(2, 0, 0x80, []byte("a3")),
	))
	c3 := encodeElem(0x1F43B675, concat(
		encodeUint(0xE7, 3000),
		encodeSimpleBlock(1, 0, 0x80, []byte("v3")),
	))

	makeCuePoint := func(ts uint64, track uint64, clusterPos uint64) []byte {
		return encodeElem(0xBB, concat(
			encodeUint(0xB3, ts),
			encodeElem(0xB7, concat(
				encodeUint(0xF7, track),
				encodeUint(0xF1, clusterPos),
			)),
		))
	}

	switch cuesMode {
	case "leading":
		// Compute cluster positions after info + cues using a two-pass fixed-size cues build.
		cuesPlaceholder := encodeElem(0x1C53BB6B, concat(
			makeCuePoint(0, 1, 0x1000),
			makeCuePoint(1000, 1, 0x1000),
			makeCuePoint(2000, 2, 0x1000),
			makeCuePoint(3000, 1, 0x1000),
		))
		basePos := uint64(len(info) + len(cuesPlaceholder))
		pos0 := basePos
		pos1 := pos0 + uint64(len(c0))
		pos2 := pos1 + uint64(len(c1))
		pos3 := pos2 + uint64(len(c2))
		cues := encodeElem(0x1C53BB6B, concat(
			makeCuePoint(0, 1, pos0),
			makeCuePoint(1000, 1, pos1),
			makeCuePoint(2000, 2, pos2),
			makeCuePoint(3000, 1, pos3),
		))
		// Adjust positions if cues length shrank slightly.
		diff := int64(len(cues)) - int64(len(cuesPlaceholder))
		if diff != 0 {
			cues = encodeElem(0x1C53BB6B, concat(
				makeCuePoint(0, 1, uint64(int64(pos0)+diff)),
				makeCuePoint(1000, 1, uint64(int64(pos1)+diff)),
				makeCuePoint(2000, 2, uint64(int64(pos2)+diff)),
				makeCuePoint(3000, 1, uint64(int64(pos3)+diff)),
			))
		}
		seg := encodeElem(0x18538067, concat(info, cues, c0, c1, c2, c3))
		return concat(encodeEBMLHeader("webm"), seg)

	case "trailing":
		makeSeekHead := func(cuesPos uint64) []byte {
			return encodeElem(0x114D9B74, encodeElem(0x4DBB, concat(
				encodeElem(0x53AB, encodeID(0x1C53BB6B)),
				encodeUint(0x53AC, cuesPos),
			)))
		}
		// Compute exact SeekHead size iteratively.
		sh := makeSeekHead(0x1000)
		for range 3 {
			pos0 := uint64(len(sh) + len(info))
			cuesPos := pos0 + uint64(len(c0)+len(c1)+len(c2)+len(c3))
			sh = makeSeekHead(cuesPos)
		}
		pos0 := uint64(len(sh) + len(info))
		pos1 := pos0 + uint64(len(c0))
		pos2 := pos1 + uint64(len(c1))
		pos3 := pos2 + uint64(len(c2))
		cues := encodeElem(0x1C53BB6B, concat(
			makeCuePoint(0, 1, pos0),
			makeCuePoint(1000, 1, pos1),
			makeCuePoint(2000, 2, pos2),
			makeCuePoint(3000, 1, pos3),
		))
		seg := encodeElem(0x18538067, concat(sh, info, c0, c1, c2, c3, cues))
		return concat(encodeEBMLHeader("webm"), seg)

	default:
		seg := encodeElem(0x18538067, concat(info, c0, c1, c2, c3))
		return concat(encodeEBMLHeader("webm"), seg)
	}
}

func TestSeekModesAndNonZeroOffset(t *testing.T) {
	t.Run("LeadingCuesAndVideoTrackPreference", func(t *testing.T) {
		stream := buildMultiClusterWebM("leading")
		rd, err := ebml.NewReader(bytes.NewReader(stream))
		if err != nil {
			t.Fatalf("NewReader failed: %v", err)
		}

		// Read one packet of the laced audio block to leave a laced frame queued.
		if _, err := rd.NextPacket(); err != nil {
			t.Fatalf("NextPacket 0 failed: %v", err)
		}
		if _, err := rd.NextPacket(); err != nil {
			t.Fatalf("NextPacket 1 failed: %v", err)
		}

		// Seek to 2500ms preferring video track 1: cluster at 2000ms only has audio track 2 cue,
		// so video track preference should land at 1000ms ("v1").
		if err := rd.Seek(2500*time.Millisecond, 1); err != nil {
			t.Fatalf("Seek(2500ms, 1) failed: %v", err)
		}
		pkt, err := rd.NextPacket()
		if err != nil {
			t.Fatalf("NextPacket after Seek failed: %v", err)
		}
		if string(pkt.Data) != "v1" || pkt.Timestamp != 1000*time.Millisecond {
			t.Errorf("got (%q, %v), want (%q, 1s)", pkt.Data, pkt.Timestamp, "v1")
		}

		// Seek to 2500ms with track 0 (any track) should land at 2000ms ("a3").
		if err := rd.Seek(2500*time.Millisecond, 0); err != nil {
			t.Fatalf("Seek(2500ms, 0) failed: %v", err)
		}
		pkt, err = rd.NextPacket()
		if err != nil {
			t.Fatalf("NextPacket after Seek failed: %v", err)
		}
		if string(pkt.Data) != "a3" || pkt.Timestamp != 2000*time.Millisecond {
			t.Errorf("got (%q, %v), want (%q, 2s)", pkt.Data, pkt.Timestamp, "a3")
		}

		// Seek to 0 should return to first cluster ("v0").
		if err := rd.Seek(0, 1); err != nil {
			t.Fatalf("Seek(0, 1) failed: %v", err)
		}
		pkt, err = rd.NextPacket()
		if err != nil {
			t.Fatalf("NextPacket after Seek(0) failed: %v", err)
		}
		if string(pkt.Data) != "v0" || pkt.Timestamp != 0 {
			t.Errorf("got (%q, %v), want (%q, 0)", pkt.Data, pkt.Timestamp, "v0")
		}
	})

	t.Run("TrailingCuesViaSeekHeadAtNonZeroOffset", func(t *testing.T) {
		prefix := bytes.Repeat([]byte{0xDE}, 123)
		stream := concat(prefix, buildMultiClusterWebM("trailing"))
		rs := bytes.NewReader(stream)
		if _, err := rs.Seek(int64(len(prefix)), io.SeekStart); err != nil {
			t.Fatalf("Seek to prefix end failed: %v", err)
		}

		rd, err := ebml.NewReader(rs)
		if err != nil {
			t.Fatalf("NewReader failed: %v", err)
		}

		// Sequential read must start at the first cluster after loading trailing Cues.
		pkt, err := rd.NextPacket()
		if err != nil {
			t.Fatalf("NextPacket failed: %v", err)
		}
		if string(pkt.Data) != "v0" {
			t.Errorf("first packet = %q, want %q", pkt.Data, "v0")
		}

		// Seek to 3500ms should use the trailing Cues and land at 3000ms ("v3").
		if err := rd.Seek(3500*time.Millisecond, 1); err != nil {
			t.Fatalf("Seek(3500ms, 1) failed: %v", err)
		}
		pkt, err = rd.NextPacket()
		if err != nil {
			t.Fatalf("NextPacket after Seek failed: %v", err)
		}
		if string(pkt.Data) != "v3" || pkt.Timestamp != 3000*time.Millisecond {
			t.Errorf("got (%q, %v), want (%q, 3s)", pkt.Data, pkt.Timestamp, "v3")
		}
	})

	t.Run("FallbackScanWithoutCues", func(t *testing.T) {
		stream := buildMultiClusterWebM("none")
		rd, err := ebml.NewReader(bytes.NewReader(stream))
		if err != nil {
			t.Fatalf("NewReader failed: %v", err)
		}
		if err := rd.Seek(1500*time.Millisecond, 1); err != nil {
			t.Fatalf("Seek(1500ms, 1) failed: %v", err)
		}
		pkt, err := rd.NextPacket()
		if err != nil {
			t.Fatalf("NextPacket after Seek failed: %v", err)
		}
		if string(pkt.Data) != "v1" || pkt.Timestamp != 1000*time.Millisecond {
			t.Errorf("got (%q, %v), want (%q, 1s)", pkt.Data, pkt.Timestamp, "v1")
		}
	})
}

func TestMalformedInputsAndBoundedReads(t *testing.T) {
	t.Run("InvalidMagic", func(t *testing.T) {
		if _, err := ebml.NewReader(bytes.NewReader([]byte("OggS\x00\x00"))); !errors.Is(err, ebml.ErrInvalidFormat) {
			t.Errorf("err = %v, want ErrInvalidFormat", err)
		}
	})

	t.Run("UnsupportedDocType", func(t *testing.T) {
		stream := concat(encodeEBMLHeader("other"), encodeElem(0x18538067, nil))
		if _, err := ebml.NewReader(bytes.NewReader(stream)); !errors.Is(err, ebml.ErrUnsupportedDocType) {
			t.Errorf("err = %v, want ErrUnsupportedDocType", err)
		}
	})

	t.Run("AbsurdBlockSizeRejected", func(t *testing.T) {
		// SimpleBlock declaring 128 MiB payload (exceeds 64 MiB cap).
		hugeBlock := concat(encodeID(0xA3), encodeSize(128<<20), []byte{0x81, 0, 0, 0})
		cluster := encodeUnknownElem(0x1F43B675, concat(encodeUint(0xE7, 0), hugeBlock))
		stream := concat(encodeEBMLHeader("webm"), encodeUnknownElem(0x18538067, cluster))
		rd, err := ebml.NewReader(readerOnly{r: bytes.NewReader(stream)})
		if err != nil {
			t.Fatalf("NewReader failed: %v", err)
		}
		if _, err := rd.NextPacket(); !errors.Is(err, ebml.ErrElementTooLarge) {
			t.Errorf("NextPacket err = %v, want ErrElementTooLarge", err)
		}
	})

	t.Run("TruncatedLargeBlockUsesBoundedReads", func(t *testing.T) {
		// SimpleBlock declaring 32 MiB payload (under cap), but stream is truncated after 8 bytes.
		// Verify Reader never hands an oversized slice to underlying Read.
		largeBlock := concat(encodeID(0xA3), encodeSize(32<<20), []byte{0x81, 0, 0, 0, 1, 2, 3, 4})
		cluster := encodeUnknownElem(0x1F43B675, concat(encodeUint(0xE7, 0), largeBlock))
		stream := concat(encodeEBMLHeader("webm"), encodeUnknownElem(0x18538067, cluster))
		rec := &maxReadRecorder{r: bytes.NewReader(stream)}
		rd, err := ebml.NewReader(rec)
		if err != nil {
			t.Fatalf("NewReader failed: %v", err)
		}
		if _, err := rd.NextPacket(); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("NextPacket err = %v, want io.ErrUnexpectedEOF", err)
		}
		if rec.maxLen > 64<<10 {
			t.Errorf("max Read buffer len = %d, want <= %d", rec.maxLen, 64<<10)
		}
	})

	t.Run("InvalidLacing", func(t *testing.T) {
		cases := []struct {
			name    string
			flags   byte
			payload []byte
		}{
			{
				name:    "fixed-not-divisible",
				flags:   0x04,
				payload: []byte{2, 1, 2, 3, 4}, // 3 frames, 4 bytes.
			},
			{
				name:    "ebml-negative-size",
				flags:   0x06,
				payload: concat([]byte{2}, encodeSize(2), []byte{encodeSignedVINT1(-10)}, []byte{1, 2, 3, 4}),
			},
			{
				name:    "xiph-exceeds-payload",
				flags:   0x02,
				payload: []byte{1, 200, 1, 2, 3},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				cluster := encodeElem(0x1F43B675, concat(
					encodeUint(0xE7, 0),
					encodeSimpleBlock(1, 0, tc.flags, tc.payload),
				))
				stream := concat(encodeEBMLHeader("webm"), encodeElem(0x18538067, cluster))
				rd, err := ebml.NewReader(bytes.NewReader(stream))
				if err != nil {
					t.Fatalf("NewReader failed: %v", err)
				}
				if _, err := rd.NextPacket(); !errors.Is(err, ebml.ErrInvalidFormat) {
					t.Errorf("NextPacket err = %v, want ErrInvalidFormat", err)
				}
			})
		}
	})
}

func TestNextPacketSteadyStateAllocs(t *testing.T) {
	var blocks []byte
	blocks = append(blocks, encodeUint(0xE7, 0)...)
	payload := bytes.Repeat([]byte{0x42}, 512)
	for i := range 64 {
		blocks = append(blocks, encodeSimpleBlock(1, int16(i*10), 0x80, payload)...)
	}
	stream := concat(encodeEBMLHeader("webm"), encodeElem(0x18538067, encodeElem(0x1F43B675, blocks)))
	rd, err := ebml.NewReader(bytes.NewReader(stream))
	if err != nil {
		t.Fatalf("NewReader failed: %v", err)
	}

	// Warm up internal buffers.
	if _, err := rd.NextPacket(); err != nil {
		t.Fatalf("warm-up NextPacket failed: %v", err)
	}

	allocs := testing.AllocsPerRun(50, func() {
		pkt, err := rd.NextPacket()
		if errors.Is(err, io.EOF) {
			if err := rd.Seek(0, 1); err != nil {
				t.Fatalf("Seek failed: %v", err)
			}
			pkt, err = rd.NextPacket()
		}
		if err != nil {
			t.Fatalf("NextPacket failed: %v", err)
		}
		if len(pkt.Data) != len(payload) {
			t.Fatalf("len(Data) = %d, want %d", len(pkt.Data), len(payload))
		}
	})
	if allocs != 0 {
		t.Errorf("NextPacket allocs = %v, want 0", allocs)
	}
}
