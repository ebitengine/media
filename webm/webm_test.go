// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package webm_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"io"
	"math"
	"testing"
	"time"

	"github.com/ebitengine/media"
	"github.com/ebitengine/media/webm"
)

// minimalVP8Keyframe is a valid 16x16 VP8 keyframe payload.
var minimalVP8Keyframe = []byte{
	0xb0, 0x02, 0x00, 0x9d, 0x01, 0x2a, 0x10, 0x00,
	0x10, 0x00, 0x00, 0x47, 0x08, 0x85, 0x85, 0x88,
	0x85, 0x84, 0x88, 0x02, 0x02, 0x02, 0x75, 0xaa,
	0x03, 0xf8, 0x02, 0x0c, 0xfd, 0x28, 0x00, 0xfe,
	0xff, 0x4d, 0x12, 0xff, 0xfc, 0x58, 0x57, 0xf1,
	0x61, 0x5f, 0xc5, 0x85, 0x7f, 0xf1, 0x61, 0x5f,
	0xfc, 0xfc, 0xce, 0xed, 0xc5, 0xfc, 0xe6, 0x00,
}

// minimalOpusHead is a valid 19-byte RFC 7845 OpusHead for 1-channel, PreSkip=0.
var minimalOpusHead = []byte{
	'O', 'p', 'u', 's', 'H', 'e', 'a', 'd',
	1,          // version
	1,          // channels
	0x00, 0x00, // pre-skip
	0x80, 0xbb, 0x00, 0x00, // input sample rate (48000)
	0x00, 0x00, // output gain
	0, // mapping family
}

// minimalOpusSilencePacket is a 1-byte CELT FB 20 ms mono DTX silence packet (960 samples).
var minimalOpusSilencePacket = []byte{0xfc}

// Synthetic EBML / WebM builder helpers.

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

func encodeFloat64(id uint32, v float64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], math.Float64bits(v))
	return encodeElem(id, b[:])
}

func encodeSimpleBlock(trackNum uint64, relTS int16, flags byte, payload []byte) []byte {
	var b []byte
	b = append(b, encodeSize(trackNum)...)
	b = append(b, byte(uint16(relTS)>>8), byte(uint16(relTS)))
	b = append(b, flags)
	b = append(b, payload...)
	return encodeElem(0xA3, b)
}

func concat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func buildSyntheticWebM(includeUnsupported bool) []byte {
	ebmlHeader := encodeElem(0x1A45DFA3, concat(
		encodeUint(0x4286, 1),
		encodeUint(0x42F7, 1),
		encodeElem(0x4282, []byte("webm")),
	))

	info := encodeElem(0x1549A966, concat(
		encodeUint(0x2AD7B1, 1_000_000),
		encodeFloat64(0x4489, 100.0),
	))

	track1 := encodeElem(0xAE, concat(
		encodeUint(0xD7, 1),
		encodeUint(0x83, 1), // video
		encodeElem(0x86, []byte("V_VP8")),
		encodeElem(0xE0, concat(
			encodeUint(0xB0, 16),
			encodeUint(0xBA, 16),
		)),
	))

	track2 := encodeElem(0xAE, concat(
		encodeUint(0xD7, 2),
		encodeUint(0x83, 2), // audio
		encodeElem(0x86, []byte("A_OPUS")),
		encodeElem(0x63A2, minimalOpusHead),
		encodeElem(0xE1, concat(
			encodeFloat64(0xB5, 48000),
			encodeUint(0x9F, 1),
		)),
	))

	tracksBody := concat(track1, track2)
	if includeUnsupported {
		track3 := encodeElem(0xAE, concat(
			encodeUint(0xD7, 3),
			encodeUint(0x83, 1), // video
			encodeElem(0x86, []byte("V_VP9")),
			encodeElem(0xE0, concat(
				encodeUint(0xB0, 32),
				encodeUint(0xBA, 32),
			)),
		))
		track4 := encodeElem(0xAE, concat(
			encodeUint(0xD7, 4),
			encodeUint(0x83, 17), // subtitle
			encodeElem(0x86, []byte("S_TEXT/UTF8")),
		))
		tracksBody = concat(tracksBody, track3, track4)
	}
	tracks := encodeElem(0x1654AE6B, tracksBody)

	clusterBody := concat(
		encodeUint(0xE7, 0),
		encodeSimpleBlock(1, 0, 0x80, minimalVP8Keyframe),
		encodeSimpleBlock(2, 0, 0x80, minimalOpusSilencePacket),
		encodeSimpleBlock(2, 20, 0x80, minimalOpusSilencePacket),
		encodeSimpleBlock(1, 40, 0x80, minimalVP8Keyframe),
	)
	if includeUnsupported {
		clusterBody = concat(
			encodeUint(0xE7, 0),
			encodeSimpleBlock(3, 0, 0x80, []byte{0x01, 0x02, 0x03}),
			encodeSimpleBlock(4, 0, 0x80, []byte("hello")),
			encodeSimpleBlock(1, 0, 0x80, minimalVP8Keyframe),
			encodeSimpleBlock(2, 0, 0x80, minimalOpusSilencePacket),
			encodeSimpleBlock(1, 40, 0x80, minimalVP8Keyframe),
		)
	}
	cluster := encodeElem(0x1F43B675, clusterBody)

	segment := encodeElem(0x18538067, concat(info, tracks, cluster))
	return concat(ebmlHeader, segment)
}

type readerOnly struct {
	r io.Reader
}

func (ro readerOnly) Read(p []byte) (int, error) {
	return ro.r.Read(p)
}

func TestNewDecoderNilReader(t *testing.T) {
	if _, err := webm.NewDecoder(nil, nil); err == nil {
		t.Errorf("NewDecoder(nil, nil) succeeded, want error")
	}
}

func TestFormatSniffingAndSeekability(t *testing.T) {
	data := buildSyntheticWebM(false)

	t.Run("seekable_at_nonzero_offset", func(t *testing.T) {
		const prefixLen = 17
		prefixed := append(make([]byte, prefixLen), data...)
		rs := bytes.NewReader(prefixed)
		if _, err := rs.Seek(prefixLen, io.SeekStart); err != nil {
			t.Fatalf("Seek(%d) failed: %v", prefixLen, err)
		}

		d, format, err := media.NewDecoder(rs, nil)
		if err != nil {
			t.Fatalf("media.NewDecoder failed: %v", err)
		}
		if format != "webm" {
			t.Errorf("format = %q, want %q", format, "webm")
		}

		var count1 int
		for {
			_, err := d.NextFrame()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("NextFrame failed: %v", err)
			}
			count1++
		}
		if count1 != 4 {
			t.Errorf("first pass frame count = %d, want 4", count1)
		}

		if err := d.Seek(0); err != nil {
			t.Fatalf("Seek(0) failed: %v", err)
		}

		var count2 int
		for {
			_, err := d.NextFrame()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("NextFrame after Seek(0) failed: %v", err)
			}
			count2++
		}
		if count2 != count1 {
			t.Errorf("second pass frame count = %d, want %d", count2, count1)
		}
	})

	t.Run("non_seekable", func(t *testing.T) {
		d, format, err := media.NewDecoder(readerOnly{r: bytes.NewReader(data)}, nil)
		if err != nil {
			t.Fatalf("media.NewDecoder failed: %v", err)
		}
		if format != "webm" {
			t.Errorf("format = %q, want %q", format, "webm")
		}
		if err := d.Seek(0); !errors.Is(err, media.ErrSeekNotSupported) {
			t.Errorf("Seek(0) err = %v, want %v", err, media.ErrSeekNotSupported)
		}

		var count int
		for {
			_, err := d.NextFrame()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("NextFrame failed: %v", err)
			}
			count++
		}
		if count != 4 {
			t.Errorf("frame count = %d, want 4", count)
		}
	})
}

func TestStreamEnabled(t *testing.T) {
	data := buildSyntheticWebM(false)

	t.Run("video_only", func(t *testing.T) {
		d, err := webm.NewDecoder(bytes.NewReader(data), &media.DecoderOptions{
			StreamEnabled: func(info media.StreamInfo) bool {
				return info.Type == media.MediaTypeVideo
			},
		})
		if err != nil {
			t.Fatalf("NewDecoder failed: %v", err)
		}
		if got := len(d.Streams()); got != 2 {
			t.Errorf("len(Streams()) = %d, want 2", got)
		}

		var count int
		for {
			f, err := d.NextFrame()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("NextFrame failed: %v", err)
			}
			if f.Type != media.MediaTypeVideo {
				t.Errorf("frame %d Type = %v, want MediaTypeVideo", count, f.Type)
			}
			count++
		}
		if count != 2 {
			t.Errorf("video frame count = %d, want 2", count)
		}
	})

	t.Run("audio_only", func(t *testing.T) {
		d, err := webm.NewDecoder(bytes.NewReader(data), &media.DecoderOptions{
			StreamEnabled: func(info media.StreamInfo) bool {
				return info.Type == media.MediaTypeAudio
			},
		})
		if err != nil {
			t.Fatalf("NewDecoder failed: %v", err)
		}

		var count int
		for {
			f, err := d.NextFrame()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("NextFrame failed: %v", err)
			}
			if f.Type != media.MediaTypeAudio {
				t.Errorf("frame %d Type = %v, want MediaTypeAudio", count, f.Type)
			}
			count++
		}
		if count != 2 {
			t.Errorf("audio frame count = %d, want 2", count)
		}
	})

	t.Run("all_disabled", func(t *testing.T) {
		opts := &media.DecoderOptions{
			StreamEnabled: func(media.StreamInfo) bool {
				return false
			},
		}

		dSeek, err := webm.NewDecoder(bytes.NewReader(data), opts)
		if err != nil {
			t.Fatalf("NewDecoder(seekable) failed: %v", err)
		}
		if got := len(dSeek.Streams()); got != 2 {
			t.Errorf("len(Streams()) = %d, want 2", got)
		}
		if _, err := dSeek.NextFrame(); !errors.Is(err, io.EOF) {
			t.Errorf("NextFrame() err = %v, want io.EOF", err)
		}
		if err := dSeek.Seek(0); err != nil {
			t.Errorf("Seek(0) on seekable disabled decoder err = %v, want nil", err)
		}

		dNonSeek, err := webm.NewDecoder(readerOnly{r: bytes.NewReader(data)}, opts)
		if err != nil {
			t.Fatalf("NewDecoder(non-seekable) failed: %v", err)
		}
		if err := dNonSeek.Seek(0); !errors.Is(err, media.ErrSeekNotSupported) {
			t.Errorf("Seek(0) on non-seekable disabled decoder err = %v, want %v", err, media.ErrSeekNotSupported)
		}
	})
}

func TestUnsupportedTracks(t *testing.T) {
	data := buildSyntheticWebM(true)
	d, err := webm.NewDecoder(bytes.NewReader(data), nil)
	if err != nil {
		t.Fatalf("NewDecoder failed: %v", err)
	}

	streams := d.Streams()
	if len(streams) != 4 {
		t.Fatalf("len(Streams()) = %d, want 4", len(streams))
	}

	want := []struct {
		index int
		typ   media.MediaType
		codec media.Codec
	}{
		{
			index: 0,
			typ:   media.MediaTypeVideo,
			codec: media.CodecVP8,
		},
		{
			index: 1,
			typ:   media.MediaTypeAudio,
			codec: media.CodecOpus,
		},
		{
			index: 2,
			typ:   media.MediaTypeVideo,
			codec: media.CodecUnknown,
		},
		{
			index: 3,
			typ:   media.MediaTypeUnknown,
			codec: media.CodecUnknown,
		},
	}
	for i, w := range want {
		s := streams[i]
		if s.Index != w.index || s.Type != w.typ || s.Codec != w.codec {
			t.Errorf("stream[%d] = {Index:%d Type:%v Codec:%q}, want {Index:%d Type:%v Codec:%q}",
				i, s.Index, s.Type, s.Codec, w.index, w.typ, w.codec)
		}
		if s.Duration != 100*time.Millisecond {
			t.Errorf("stream[%d].Duration = %v, want 100ms", i, s.Duration)
		}
	}

	var videoCount, audioCount int
	for {
		f, err := d.NextFrame()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("NextFrame failed: %v", err)
		}
		switch f.Type {
		case media.MediaTypeVideo:
			videoCount++
		case media.MediaTypeAudio:
			audioCount++
		default:
			t.Errorf("unexpected frame type %v", f.Type)
		}
	}
	if videoCount != 2 || audioCount != 1 {
		t.Errorf("decoded counts = (video:%d, audio:%d), want (2, 1)", videoCount, audioCount)
	}
}

func TestStreamsDefensiveCopy(t *testing.T) {
	data := buildSyntheticWebM(false)
	d, err := webm.NewDecoder(bytes.NewReader(data), nil)
	if err != nil {
		t.Fatalf("NewDecoder failed: %v", err)
	}

	s1 := d.Streams()
	if len(s1) == 0 {
		t.Fatalf("expected non-empty Streams()")
	}
	origCodec := s1[0].Codec
	s1[0].Codec = media.CodecUnknown
	s1[0].Width = 9999

	s2 := d.Streams()
	if s2[0].Codec != origCodec || s2[0].Width != 16 {
		t.Errorf("Streams() was mutated: got {Codec:%q Width:%d}, want {Codec:%q Width:16}",
			s2[0].Codec, s2[0].Width, origCodec)
	}
}

func TestPerStreamBufferContract(t *testing.T) {
	data := buildSyntheticWebM(false)
	d, err := webm.NewDecoder(bytes.NewReader(data), nil)
	if err != nil {
		t.Fatalf("NewDecoder failed: %v", err)
	}

	// First frame is video.
	vFrame, err := d.NextFrame()
	if err != nil {
		t.Fatalf("first NextFrame failed: %v", err)
	}
	if vFrame.Type != media.MediaTypeVideo {
		t.Fatalf("first frame Type = %v, want MediaTypeVideo", vFrame.Type)
	}
	ycbcr, ok := vFrame.Image.(*image.YCbCr)
	if !ok {
		t.Fatalf("video frame Image has type %T, want *image.YCbCr", vFrame.Image)
	}

	wantY := append([]byte(nil), ycbcr.Y...)
	wantCb := append([]byte(nil), ycbcr.Cb...)
	wantCr := append([]byte(nil), ycbcr.Cr...)

	// Read two audio frames; the video frame's backing slices must stay intact.
	for i := range 2 {
		aFrame, err := d.NextFrame()
		if err != nil {
			t.Fatalf("audio NextFrame #%d failed: %v", i, err)
		}
		if aFrame.Type != media.MediaTypeAudio {
			t.Fatalf("frame #%d Type = %v, want MediaTypeAudio", i, aFrame.Type)
		}
		if !bytes.Equal(ycbcr.Y, wantY) || !bytes.Equal(ycbcr.Cb, wantCb) || !bytes.Equal(ycbcr.Cr, wantCr) {
			t.Errorf("video frame buffer was modified after reading audio frame #%d", i)
		}
	}
}

func TestParseVorbisCodecPrivate(t *testing.T) {
	t.Run("valid_small", func(t *testing.T) {
		idWant := []byte("id-header-payload")
		commentWant := []byte("comment-payload")
		setupWant := []byte("setup-header-payload-12345")

		var raw []byte
		raw = append(raw, 2, byte(len(idWant)), byte(len(commentWant)))
		raw = append(raw, idWant...)
		raw = append(raw, commentWant...)
		raw = append(raw, setupWant...)

		id, comment, setup, err := webm.ParseVorbisCodecPrivate(raw)
		if err != nil {
			t.Fatalf("ParseVorbisCodecPrivate failed: %v", err)
		}
		if !bytes.Equal(id, idWant) || !bytes.Equal(comment, commentWant) || !bytes.Equal(setup, setupWant) {
			t.Errorf("parsed headers mismatch")
		}
	})

	t.Run("valid_multibyte_xiph", func(t *testing.T) {
		idWant := bytes.Repeat([]byte{'A'}, 255)
		commentWant := bytes.Repeat([]byte{'B'}, 265)
		setupWant := []byte("setup")

		var raw []byte
		raw = append(raw, 2)
		raw = append(raw, 255, 0)  // 255
		raw = append(raw, 255, 10) // 265
		raw = append(raw, idWant...)
		raw = append(raw, commentWant...)
		raw = append(raw, setupWant...)

		id, comment, setup, err := webm.ParseVorbisCodecPrivate(raw)
		if err != nil {
			t.Fatalf("ParseVorbisCodecPrivate failed: %v", err)
		}
		if !bytes.Equal(id, idWant) || !bytes.Equal(comment, commentWant) || !bytes.Equal(setup, setupWant) {
			t.Errorf("parsed multi-byte Xiph headers mismatch")
		}
	})

	t.Run("malformed", func(t *testing.T) {
		cases := []struct {
			name string
			in   []byte
		}{
			{
				name: "empty",
				in:   nil,
			},
			{
				name: "wrong_count",
				in:   []byte{1, 1, 1, 'a', 'b', 'c'},
			},
			{
				name: "truncated_xiph_len1",
				in:   []byte{2, 255, 255, 255},
			},
			{
				name: "truncated_xiph_len2",
				in:   []byte{2, 1, 255, 255},
			},
			{
				name: "zero_len1",
				in:   []byte{2, 0, 1, 'b', 'c'},
			},
			{
				name: "zero_len2",
				in:   []byte{2, 1, 0, 'a', 'c'},
			},
			{
				name: "zero_len3",
				in:   []byte{2, 1, 1, 'a', 'b'},
			},
			{
				name: "length_exceeds_payload",
				in:   []byte{2, 10, 10, 'a', 'b', 'c'},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if _, _, _, err := webm.ParseVorbisCodecPrivate(tc.in); !errors.Is(err, webm.ErrInvalidVorbisCodecPrivate) {
					t.Errorf("err = %v, want %v", err, webm.ErrInvalidVorbisCodecPrivate)
				}
			})
		}
	})
}
