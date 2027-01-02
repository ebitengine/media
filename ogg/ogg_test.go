// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package ogg_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ebitengine/media"
	internalogg "github.com/ebitengine/media/internal/ogg"
	"github.com/ebitengine/media/ogg"
)

type readerOnly struct {
	r io.Reader
}

func (ro readerOnly) Read(p []byte) (int, error) {
	return ro.r.Read(p)
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("ReadFile(%q) failed: %v", name, err)
	}
	return b
}

func decodeAll(t *testing.T, d media.Decoder) (samples []float32, firstPTS time.Duration, hasFrame bool) {
	t.Helper()
	streams := d.Streams()
	if len(streams) != 1 {
		t.Fatalf("len(Streams) = %d, want 1", len(streams))
	}
	info := streams[0]

	var prevPTS time.Duration
	for {
		frame, err := d.NextFrame()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("NextFrame failed: %v", err)
		}
		if frame.StreamIndex != 0 {
			t.Errorf("StreamIndex = %d, want 0", frame.StreamIndex)
		}
		if frame.Type != media.MediaTypeAudio {
			t.Errorf("Type = %v, want MediaTypeAudio", frame.Type)
		}
		if frame.SampleRate != info.SampleRate || frame.Channels != info.Channels {
			t.Errorf("frame audio params = (%d, %d), want (%d, %d)", frame.SampleRate, frame.Channels, info.SampleRate, info.Channels)
		}
		if len(frame.Samples) == 0 {
			t.Errorf("got empty frame")
		}
		if !hasFrame {
			firstPTS = frame.PTS
			hasFrame = true
		} else if frame.PTS <= prevPTS {
			t.Errorf("PTS %v did not advance past %v", frame.PTS, prevPTS)
		}
		prevPTS = frame.PTS
		samples = append(samples, frame.Samples...)
	}
	return samples, firstPTS, hasFrame
}

func durationToSamples(ts time.Duration, sampleRate int) int64 {
	if ts <= 0 {
		return 0
	}
	sr := int64(sampleRate)
	sec := int64(ts / time.Second)
	rem := int64(ts % time.Second)
	return sec*sr + (rem*sr+int64(time.Second)/2)/int64(time.Second)
}

func samplesToDuration(samples int64, sampleRate int) time.Duration {
	sr := int64(sampleRate)
	sec := samples / sr
	rem := samples % sr
	return time.Duration(sec)*time.Second + time.Duration((rem*int64(time.Second)+sr/2)/sr)
}

func oggCRC(data []byte) uint32 {
	var crc uint32
	for _, b := range data {
		crc ^= uint32(b) << 24
		for range 8 {
			if crc&0x80000000 != 0 {
				crc = (crc << 1) ^ 0x04c11db7
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

func buildOggPage(headerType byte, granule int64, serial, seq uint32, payload []byte) []byte {
	var segs []byte
	rem := len(payload)
	for rem >= 255 {
		segs = append(segs, 255)
		rem -= 255
	}
	segs = append(segs, byte(rem))

	page := make([]byte, 27+len(segs)+len(payload))
	copy(page[0:4], "OggS")
	page[4] = 0
	page[5] = headerType
	binary.LittleEndian.PutUint64(page[6:14], uint64(granule))
	binary.LittleEndian.PutUint32(page[14:18], serial)
	binary.LittleEndian.PutUint32(page[18:22], seq)
	page[26] = byte(len(segs))
	copy(page[27:27+len(segs)], segs)
	copy(page[27+len(segs):], payload)
	binary.LittleEndian.PutUint32(page[22:26], oggCRC(page))
	return page
}

func TestStreamsAndDecode(t *testing.T) {
	tests := []struct {
		name       string
		file       string
		codec      media.Codec
		sampleRate int
		channels   int
	}{
		{
			name:       "mono",
			file:       "mono.ogg",
			codec:      media.CodecVorbis,
			sampleRate: 44100,
			channels:   1,
		},
		{
			name:       "stereo",
			file:       "stereo.ogg",
			codec:      media.CodecVorbis,
			sampleRate: 48000,
			channels:   2,
		},
		{
			name:       "opus_celt_stereo",
			file:       "opus_celt_stereo.opus",
			codec:      media.CodecOpus,
			sampleRate: 48000,
			channels:   2,
		},
		{
			name:       "opus_silk_mono",
			file:       "opus_silk_mono.opus",
			codec:      media.CodecOpus,
			sampleRate: 48000,
			channels:   1,
		},
		{
			name:       "opus_hybrid_stereo",
			file:       "opus_hybrid_stereo.opus",
			codec:      media.CodecOpus,
			sampleRate: 48000,
			channels:   2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw := readFixture(t, tc.file)
			d, err := ogg.NewDecoder(bytes.NewReader(raw), nil)
			if err != nil {
				t.Fatalf("NewDecoder failed: %v", err)
			}

			streams := d.Streams()
			if len(streams) != 1 {
				t.Fatalf("len(Streams) = %d, want 1", len(streams))
			}
			info := streams[0]
			if info.Index != 0 || info.Type != media.MediaTypeAudio || info.Codec != tc.codec || info.SampleRate != tc.sampleRate || info.Channels != tc.channels {
				t.Errorf("unexpected StreamInfo: %+v", info)
			}
			if info.Duration <= 0 {
				t.Errorf("Duration = %v, want > 0", info.Duration)
			}

			// Verify defensive copy.
			streams[0].SampleRate = 1
			if d.Streams()[0].SampleRate != tc.sampleRate {
				t.Errorf("Streams() did not return a defensive copy")
			}

			samples, firstPTS, hasFrame := decodeAll(t, d)
			if !hasFrame {
				t.Fatalf("decoded zero frames")
			}
			if firstPTS != 0 {
				t.Errorf("firstPTS = %v, want 0", firstPTS)
			}

			decodedFrames := int64(len(samples) / tc.channels)
			if info.Samples != decodedFrames {
				t.Errorf("Samples = %d, want %d", info.Samples, decodedFrames)
			}
			wantDur := samplesToDuration(decodedFrames, tc.sampleRate)
			if info.Duration != wantDur {
				t.Errorf("Duration = %v, want %v (from %d decoded frames)", info.Duration, wantDur, decodedFrames)
			}

			// Subsequent NextFrame calls after EOF keep returning io.EOF.
			if _, err := d.NextFrame(); !errors.Is(err, io.EOF) {
				t.Errorf("NextFrame after EOF err = %v, want io.EOF", err)
			}
		})
	}
}

func TestNonZeroInitialOffsetAndNonSeekable(t *testing.T) {
	tests := []struct {
		name    string
		file    string
		codec   media.Codec
		seekEps float64
	}{
		{
			name:    "vorbis_mono",
			file:    "mono.ogg",
			codec:   media.CodecVorbis,
			seekEps: 1e-6,
		},
		{
			name:    "opus_celt_stereo",
			file:    "opus_celt_stereo.opus",
			codec:   media.CodecOpus,
			seekEps: 1e-3,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw := readFixture(t, tc.file)

			baseDec, err := ogg.NewDecoder(bytes.NewReader(raw), nil)
			if err != nil {
				t.Fatalf("NewDecoder failed: %v", err)
			}
			wantSamples, _, _ := decodeAll(t, baseDec)
			wantInfo := baseDec.Streams()[0]

			t.Run("ReadSeeker at non-zero initial offset", func(t *testing.T) {
				prefix := []byte("PREFIX_OFFSET_12345")
				prefixed := append(append([]byte(nil), prefix...), raw...)
				rs := bytes.NewReader(prefixed)
				if _, err := rs.Seek(int64(len(prefix)), io.SeekStart); err != nil {
					t.Fatalf("initial Seek failed: %v", err)
				}

				d, err := ogg.NewDecoder(rs, nil)
				if err != nil {
					t.Fatalf("NewDecoder failed: %v", err)
				}
				if got := d.Streams()[0].Codec; got != tc.codec {
					t.Errorf("Codec = %q, want %q", got, tc.codec)
				}
				if got := d.Streams()[0].Duration; got != wantInfo.Duration {
					t.Errorf("Duration = %v, want %v", got, wantInfo.Duration)
				}
				if got := d.Streams()[0].Samples; got != wantInfo.Samples {
					t.Errorf("Samples = %d, want %d", got, wantInfo.Samples)
				}

				gotSamples, _, _ := decodeAll(t, d)
				if len(gotSamples) != len(wantSamples) {
					t.Fatalf("len(got) = %d, want %d", len(gotSamples), len(wantSamples))
				}
				for i := range wantSamples {
					if gotSamples[i] != wantSamples[i] {
						t.Fatalf("sample[%d] = %v, want %v", i, gotSamples[i], wantSamples[i])
					}
				}

				// Verify seeking also respects the non-zero initial offset.
				seekTS := 500 * time.Millisecond
				if err := d.Seek(seekTS); err != nil {
					t.Fatalf("Seek(%v) failed: %v", seekTS, err)
				}
				afterSeek, firstPTS, hasFrame := decodeAll(t, d)
				if !hasFrame {
					t.Fatalf("no frames after Seek(%v)", seekTS)
				}
				targetFrame := durationToSamples(seekTS, wantInfo.SampleRate)
				if wantPTS := samplesToDuration(targetFrame, wantInfo.SampleRate); firstPTS != wantPTS {
					t.Errorf("firstPTS = %v, want %v", firstPTS, wantPTS)
				}
				wantTail := wantSamples[int(targetFrame)*wantInfo.Channels:]
				if len(afterSeek) != len(wantTail) {
					t.Fatalf("len(afterSeek) = %d, want %d", len(afterSeek), len(wantTail))
				}
				for i := range wantTail {
					if diff := math.Abs(float64(afterSeek[i] - wantTail[i])); diff > tc.seekEps {
						t.Fatalf("afterSeek[%d] = %v, want %v (diff %v > %v)", i, afterSeek[i], wantTail[i], diff, tc.seekEps)
					}
				}
			})

			t.Run("non-seekable reader", func(t *testing.T) {
				d, err := ogg.NewDecoder(readerOnly{
					r: bytes.NewReader(raw),
				}, nil)
				if err != nil {
					t.Fatalf("NewDecoder failed: %v", err)
				}
				if got := d.Streams()[0].Codec; got != tc.codec {
					t.Errorf("Codec = %q, want %q", got, tc.codec)
				}
				if got := d.Streams()[0].Duration; got != -1 {
					t.Errorf("Duration = %v, want -1", got)
				}
				if got := d.Streams()[0].Samples; got != -1 {
					t.Errorf("Samples = %d, want -1", got)
				}
				if err := d.Seek(0); !errors.Is(err, media.ErrSeekNotSupported) {
					t.Errorf("Seek err = %v, want media.ErrSeekNotSupported", err)
				}
				gotSamples, _, _ := decodeAll(t, d)
				if len(gotSamples) != len(wantSamples) {
					t.Fatalf("len(got) = %d, want %d", len(gotSamples), len(wantSamples))
				}
				for i := range wantSamples {
					if gotSamples[i] != wantSamples[i] {
						t.Fatalf("sample[%d] = %v, want %v", i, gotSamples[i], wantSamples[i])
					}
				}
			})
		})
	}
}

func TestSeekSampleAccurate(t *testing.T) {
	tests := []struct {
		name    string
		file    string
		seekEps float64
	}{
		{
			name:    "vorbis_stereo",
			file:    "stereo.ogg",
			seekEps: 1e-6,
		},
		{
			name:    "opus_celt_stereo",
			file:    "opus_celt_stereo.opus",
			seekEps: 1e-3,
		},
		{
			name:    "opus_silk_mono",
			file:    "opus_silk_mono.opus",
			seekEps: 1e-2,
		},
		{
			name:    "opus_hybrid_stereo",
			file:    "opus_hybrid_stereo.opus",
			seekEps: 1e-3,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw := readFixture(t, tc.file)

			// Collect page granule boundaries so we can test exact page boundaries.
			or, err := internalogg.NewReader(bytes.NewReader(raw))
			if err != nil {
				t.Fatalf("internalogg.NewReader failed: %v", err)
			}
			var preSkip int64
			var pageGranules []int64
			for {
				p, err := or.ReadPage()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("ReadPage failed: %v", err)
				}
				if p.HeaderType&internalogg.FlagBOS != 0 && len(p.Payload) >= 12 && string(p.Payload[:8]) == "OpusHead" {
					preSkip = int64(binary.LittleEndian.Uint16(p.Payload[10:12]))
				}
				if p.GranulePosition > preSkip {
					pageGranules = append(pageGranules, p.GranulePosition-preSkip)
				}
			}
			if len(pageGranules) < 3 {
				t.Fatalf("expected at least 3 audio pages in %s, got %d", tc.file, len(pageGranules))
			}

			d, err := ogg.NewDecoder(bytes.NewReader(raw), nil)
			if err != nil {
				t.Fatalf("NewDecoder failed: %v", err)
			}
			info := d.Streams()[0]
			fullSamples, _, _ := decodeAll(t, d)
			totalFrames := int64(len(fullSamples) / info.Channels)

			// Build a sequence of forward, backward, boundary, near-EOF, and negative seeks.
			targets := []time.Duration{
				0,
				1200 * time.Millisecond,
				300 * time.Millisecond, // backward seek
				samplesToDuration(pageGranules[1], info.SampleRate), // exact page boundary
				samplesToDuration(pageGranules[2], info.SampleRate), // another exact page boundary
				info.Duration - 5*time.Millisecond,                  // near EOF
				-200 * time.Millisecond,                             // negative clamps to 0
				1400 * time.Millisecond,
			}

			for _, ts := range targets {
				if err := d.Seek(ts); err != nil {
					t.Fatalf("Seek(%v) failed: %v", ts, err)
				}
				got, firstPTS, hasFrame := decodeAll(t, d)
				if !hasFrame {
					t.Fatalf("Seek(%v) produced no frames", ts)
				}
				targetFrame := durationToSamples(ts, info.SampleRate)
				if targetFrame >= totalFrames {
					t.Fatalf("test target %v (%d) >= totalFrames (%d)", ts, targetFrame, totalFrames)
				}
				if wantPTS := samplesToDuration(targetFrame, info.SampleRate); firstPTS != wantPTS {
					t.Errorf("Seek(%v): firstPTS = %v, want %v", ts, firstPTS, wantPTS)
				}
				want := fullSamples[int(targetFrame)*info.Channels:]
				if len(got) != len(want) {
					t.Fatalf("Seek(%v): decoded %d samples, want %d", ts, len(got), len(want))
				}
				for i := range want {
					if diff := math.Abs(float64(got[i] - want[i])); diff > tc.seekEps {
						t.Fatalf("Seek(%v): sample[%d] = %v, want %v (diff %v > %v)", ts, i, got[i], want[i], diff, tc.seekEps)
					}
				}
			}

			// Seek to EOF and past EOF both yield io.EOF.
			for _, ts := range []time.Duration{info.Duration, info.Duration + 5*time.Second} {
				if err := d.Seek(ts); err != nil {
					t.Fatalf("Seek(%v) failed: %v", ts, err)
				}
				if _, err := d.NextFrame(); !errors.Is(err, io.EOF) {
					t.Errorf("NextFrame after Seek(%v) err = %v, want io.EOF", ts, err)
				}
			}

			// Seeking back after EOF works cleanly.
			if err := d.Seek(500 * time.Millisecond); err != nil {
				t.Fatalf("Seek(500ms) after EOF failed: %v", err)
			}
			frame, err := d.NextFrame()
			if err != nil {
				t.Fatalf("NextFrame after Seek(500ms) failed: %v", err)
			}
			if len(frame.Samples) == 0 {
				t.Errorf("expected non-empty samples after seeking back from EOF")
			}
		})
	}
}

func TestSeekRoundTrip44100(t *testing.T) {
	raw := readFixture(t, "mono.ogg")
	d, err := ogg.NewDecoder(bytes.NewReader(raw), nil)
	if err != nil {
		t.Fatalf("NewDecoder failed: %v", err)
	}

	info := d.Streams()[0]
	if info.SampleRate != 44100 {
		t.Fatalf("SampleRate = %d, want 44100", info.SampleRate)
	}

	fullSamples, _, hasFrame := decodeAll(t, d)
	if !hasFrame {
		t.Fatalf("decoded zero frames")
	}
	totalSamples := int64(len(fullSamples) / info.Channels)
	if info.Samples != totalSamples {
		t.Errorf("Samples = %d, want %d", info.Samples, totalSamples)
	}

	indices := []int64{0, 1, 2, 3, 7, 100, totalSamples - 2, totalSamples - 1}
	for _, idx := range indices {
		ts := samplesToDuration(idx, info.SampleRate)
		if err := d.Seek(ts); err != nil {
			t.Fatalf("Seek(%v) for sample %d failed: %v", ts, idx, err)
		}
		got, firstPTS, hasFrame := decodeAll(t, d)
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
			if diff := math.Abs(float64(got[i] - want[i])); diff > 1e-6 {
				t.Errorf("sample %d: got[%d] = %v, want %v (diff %v > 1e-6)", idx, i, got[i], want[i], diff)
				break
			}
		}
	}
}

func TestMalformedAndUnsupported(t *testing.T) {
	if _, err := ogg.NewDecoder(nil, nil); err == nil {
		t.Errorf("NewDecoder(nil) succeeded, want error")
	}

	speexBOS := buildOggPage(internalogg.FlagBOS, 0, 1, 0, []byte("Speex   1.2.0"))
	vorbisIDEOS := buildOggPage(internalogg.FlagBOS|internalogg.FlagEOS, 0, 1, 0, append([]byte{1, 'v', 'o', 'r', 'b', 'i', 's'}, make([]byte, 23)...))
	vorbisIDOnly := buildOggPage(internalogg.FlagBOS, 0, 1, 0, append([]byte{1, 'v', 'o', 'r', 'b', 'i', 's'}, make([]byte, 23)...))
	validOpusHead := []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00")
	opusHeadEOS := buildOggPage(internalogg.FlagBOS|internalogg.FlagEOS, 0, 1, 0, validOpusHead)
	opusHeadOnly := buildOggPage(internalogg.FlagBOS, 0, 1, 0, validOpusHead)
	opusBadTags := append(
		buildOggPage(internalogg.FlagBOS, 0, 1, 0, validOpusHead),
		buildOggPage(0, 0, 1, 1, []byte("NotOpusTags!!!!!"))...,
	)
	nonBOS := buildOggPage(0, 0, 1, 0, append([]byte{1, 'v', 'o', 'r', 'b', 'i', 's'}, make([]byte, 23)...))

	tests := []struct {
		name string
		raw  []byte
	}{
		{
			name: "empty stream",
			raw:  nil,
		},
		{
			name: "invalid capture pattern",
			raw:  []byte("not an ogg stream at all!!!"),
		},
		{
			name: "first page not BOS",
			raw:  nonBOS,
		},
		{
			name: "unsupported codec BOS (Speex)",
			raw:  speexBOS,
		},
		{
			name: "EOS on vorbis ID header",
			raw:  vorbisIDEOS,
		},
		{
			name: "truncated after vorbis ID header",
			raw:  vorbisIDOnly,
		},
		{
			name: "EOS on opus head header",
			raw:  opusHeadEOS,
		},
		{
			name: "truncated after opus head header",
			raw:  opusHeadOnly,
		},
		{
			name: "invalid opus tags header",
			raw:  opusBadTags,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ogg.NewDecoder(bytes.NewReader(tc.raw), nil); err == nil {
				t.Errorf("NewDecoder(%s) succeeded, want error", tc.name)
			}
		})
	}
}

func TestNextFrameAllocs(t *testing.T) {
	tests := []struct {
		name string
		file string
		runs int
	}{
		{
			name: "vorbis_stereo",
			file: "stereo.ogg",
			runs: 100,
		},
		{
			name: "opus_celt_stereo",
			file: "opus_celt_stereo.opus",
			runs: 50,
		},
		{
			name: "opus_silk_mono",
			file: "opus_silk_mono.opus",
			runs: 50,
		},
		{
			name: "opus_hybrid_stereo",
			file: "opus_hybrid_stereo.opus",
			runs: 50,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw := readFixture(t, tc.file)
			d, err := ogg.NewDecoder(bytes.NewReader(raw), nil)
			if err != nil {
				t.Fatalf("NewDecoder failed: %v", err)
			}

			// Warm up internal buffers.
			if _, err := d.NextFrame(); err != nil {
				t.Fatalf("warm-up NextFrame failed: %v", err)
			}

			allocs := testing.AllocsPerRun(tc.runs, func() {
				if _, err := d.NextFrame(); err != nil {
					t.Fatalf("NextFrame failed: %v", err)
				}
			})
			if allocs != 0 {
				t.Errorf("AllocsPerRun = %v, want 0", allocs)
			}
		})
	}
}

func TestDecoderOptionsStreamEnabled(t *testing.T) {
	tests := []struct {
		name       string
		file       string
		codec      media.Codec
		sampleRate int
		channels   int
	}{
		{
			name:       "vorbis",
			file:       "mono.ogg",
			codec:      media.CodecVorbis,
			sampleRate: 44100,
			channels:   1,
		},
		{
			name:       "opus",
			file:       "opus_celt_stereo.opus",
			codec:      media.CodecOpus,
			sampleRate: 48000,
			channels:   2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw := readFixture(t, tc.file)

			t.Run("enabled", func(t *testing.T) {
				var seen []media.StreamInfo
				d, err := ogg.NewDecoder(bytes.NewReader(raw), &media.DecoderOptions{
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
				if seen[0].Index != 0 || seen[0].Type != media.MediaTypeAudio || seen[0].Codec != tc.codec || seen[0].SampleRate != tc.sampleRate || seen[0].Channels != tc.channels || seen[0].Duration <= 0 || seen[0].Samples <= 0 {
					t.Errorf("StreamEnabled received unexpected info: %+v", seen[0])
				}
				frame, err := d.NextFrame()
				if err != nil {
					t.Fatalf("NextFrame failed: %v", err)
				}
				if len(frame.Samples) == 0 {
					t.Errorf("expected non-empty samples")
				}
			})

			t.Run("disabled seekable", func(t *testing.T) {
				var seen []media.StreamInfo
				d, err := ogg.NewDecoder(bytes.NewReader(raw), &media.DecoderOptions{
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
				if err := d.Seek(100 * time.Millisecond); err != nil {
					t.Errorf("Seek err = %v, want nil", err)
				}
				if _, err := d.NextFrame(); !errors.Is(err, io.EOF) {
					t.Errorf("NextFrame after Seek err = %v, want io.EOF", err)
				}
			})

			t.Run("disabled non-seekable", func(t *testing.T) {
				d, err := ogg.NewDecoder(readerOnly{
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
		})
	}
}
