// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package opus_test

import (
	"encoding/binary"
	"errors"
	"math"
	"testing"

	"github.com/ebitengine/media/internal/opus"
)

func TestHybridDecodeRealLibopusStream(t *testing.T) {
	pkts := loadOpusPacketFixture(t, "hybrid_stereo.opk")
	want := loadOpusFloat32Fixture(t, "hybrid_stereo.f32")

	var hybridCount int
	for i, pkt := range pkts {
		parsed, err := opus.ParsePacket(pkt)
		if err != nil {
			t.Fatalf("packet %d ParsePacket: %v", i, err)
		}
		if parsed.TOC.Mode == opus.ModeHybrid {
			hybridCount++
		}
	}
	if hybridCount == 0 {
		t.Fatalf("hybrid_stereo.opk contains no ModeHybrid packets")
	}

	dec, err := opus.NewDecoder(2)
	if err != nil {
		t.Fatalf("NewDecoder(2): %v", err)
	}
	if dec.SampleRate() != 48000 {
		t.Errorf("SampleRate() = %d, want 48000", dec.SampleRate())
	}
	if dec.Channels() != 2 {
		t.Errorf("Channels() = %d, want 2", dec.Channels())
	}

	gotFull := decodeAllPackets(t, dec, pkts)
	const preSkip = 312
	skip := preSkip * 2
	if len(gotFull) < skip+len(want) {
		t.Fatalf("decoded %d samples, need at least %d", len(gotFull), skip+len(want))
	}
	got := gotFull[skip : skip+len(want)]

	var sumSq, maxErr float64
	for i := range want {
		diff := math.Abs(float64(got[i]) - float64(want[i]))
		sumSq += diff * diff
		if diff > maxErr {
			maxErr = diff
		}
	}
	rmse := math.Sqrt(sumSq / float64(len(want)))
	t.Logf("hybrid_stereo: %d samples (%d hybrid pkts), RMSE=%g, maxErr=%g", len(want), hybridCount, rmse, maxErr)
	if rmse >= 2e-3 {
		t.Errorf("RMSE = %g, want < 2e-3", rmse)
	}
	if maxErr >= 2e-2 {
		t.Errorf("maxErr = %g, want < 2e-2", maxErr)
	}

	// Verify Reset produces bit-identical output on re-decode.
	dec.Reset()
	gotFull2 := decodeAllPackets(t, dec, pkts)
	if len(gotFull2) != len(gotFull) {
		t.Fatalf("re-decoded len = %d, want %d", len(gotFull2), len(gotFull))
	}
	for i := range gotFull {
		if gotFull2[i] != gotFull[i] {
			t.Errorf("re-decoded sample %d = %g, want %g", i, gotFull2[i], gotFull[i])
			break
		}
	}
}

func TestParseHead(t *testing.T) {
	makeHead := func(version, channels uint8, preSkip uint16, rate uint32, gain int16, family uint8, extra ...byte) []byte {
		b := make([]byte, 19+len(extra))
		copy(b[:8], "OpusHead")
		b[8] = version
		b[9] = channels
		binary.LittleEndian.PutUint16(b[10:12], preSkip)
		binary.LittleEndian.PutUint32(b[12:16], rate)
		binary.LittleEndian.PutUint16(b[16:18], uint16(gain))
		b[18] = family
		copy(b[19:], extra)
		return b
	}

	t.Run("family0_mono", func(t *testing.T) {
		h, err := opus.ParseHead(makeHead(1, 1, 312, 48000, 0, 0))
		if err != nil {
			t.Fatalf("ParseHead: %v", err)
		}
		if h.Channels != 1 || h.PreSkip != 312 || h.InputSampleRate != 48000 || h.StreamCount != 1 || h.CoupledCount != 0 || len(h.ChannelMapping) != 1 || h.ChannelMapping[0] != 0 {
			t.Errorf("unexpected Head: %+v", h)
		}
	})

	t.Run("family0_stereo_with_gain", func(t *testing.T) {
		h, err := opus.ParseHead(makeHead(1, 2, 312, 44100, -512, 0))
		if err != nil {
			t.Fatalf("ParseHead: %v", err)
		}
		if h.Channels != 2 || h.OutputGain != -512 || h.StreamCount != 1 || h.CoupledCount != 1 || len(h.ChannelMapping) != 2 || h.ChannelMapping[0] != 0 || h.ChannelMapping[1] != 1 {
			t.Errorf("unexpected Head: %+v", h)
		}
	})

	t.Run("family1_5_1", func(t *testing.T) {
		h, err := opus.ParseHead(makeHead(1, 6, 312, 48000, 256, 1, 4, 2, 0, 4, 1, 2, 3, 5))
		if err != nil {
			t.Fatalf("ParseHead: %v", err)
		}
		if h.Channels != 6 || h.StreamCount != 4 || h.CoupledCount != 2 || h.OutputGain != 256 {
			t.Errorf("unexpected Head: %+v", h)
		}
		wantMap := []uint8{0, 4, 1, 2, 3, 5}
		for i, want := range wantMap {
			if h.ChannelMapping[i] != want {
				t.Errorf("ChannelMapping[%d] = %d, want %d", i, h.ChannelMapping[i], want)
			}
		}
	})

	t.Run("family255_with_silent_channel", func(t *testing.T) {
		h, err := opus.ParseHead(makeHead(1, 3, 0, 48000, 0, 255, 1, 1, 0, 255, 1))
		if err != nil {
			t.Fatalf("ParseHead: %v", err)
		}
		if h.Channels != 3 || h.ChannelMapping[1] != 255 {
			t.Errorf("unexpected Head: %+v", h)
		}
	})

	badCases := []struct {
		name string
		pkt  []byte
	}{
		{
			name: "truncated",
			pkt:  []byte("OpusHead\x01\x01"),
		},
		{
			name: "bad_magic",
			pkt:  []byte("OggSHead\x01\x01\x00\x00\x80\xbb\x00\x00\x00\x00\x00"),
		},
		{
			name: "version_0",
			pkt:  makeHead(0, 1, 0, 48000, 0, 0),
		},
		{
			name: "version_16",
			pkt:  makeHead(16, 1, 0, 48000, 0, 0),
		},
		{
			name: "zero_channels",
			pkt:  makeHead(1, 0, 0, 48000, 0, 0),
		},
		{
			name: "family0_3_channels",
			pkt:  makeHead(1, 3, 0, 48000, 0, 0),
		},
		{
			name: "family1_9_channels",
			pkt:  makeHead(1, 9, 0, 48000, 0, 1, 5, 4, 0, 1, 2, 3, 4, 5, 6, 7, 8),
		},
		{
			name: "family1_truncated_map",
			pkt:  makeHead(1, 4, 0, 48000, 0, 1, 2, 2, 0, 1),
		},
		{
			name: "family1_zero_streams",
			pkt:  makeHead(1, 2, 0, 48000, 0, 1, 0, 0, 0, 1),
		},
		{
			name: "family1_coupled_gt_streams",
			pkt:  makeHead(1, 2, 0, 48000, 0, 1, 1, 2, 0, 1),
		},
		{
			name: "family1_mapping_out_of_range",
			pkt:  makeHead(1, 2, 0, 48000, 0, 1, 1, 0, 0, 1),
		},
		{
			name: "unknown_family",
			pkt:  makeHead(1, 2, 0, 48000, 0, 2, 1, 1, 0, 1),
		},
	}

	for _, tc := range badCases {
		t.Run("invalid_"+tc.name, func(t *testing.T) {
			if _, err := opus.ParseHead(tc.pkt); !errors.Is(err, opus.ErrInvalidHeader) {
				t.Errorf("ParseHead(%s) err = %v, want ErrInvalidHeader", tc.name, err)
			}
		})
	}
}

func TestValidateTags(t *testing.T) {
	buildTags := func(vendor string, comments []string) []byte {
		var b []byte
		b = append(b, "OpusTags"...)
		b = binary.LittleEndian.AppendUint32(b, uint32(len(vendor)))
		b = append(b, vendor...)
		b = binary.LittleEndian.AppendUint32(b, uint32(len(comments)))
		for _, c := range comments {
			b = binary.LittleEndian.AppendUint32(b, uint32(len(c)))
			b = append(b, c...)
		}
		return b
	}

	valid := buildTags("libopus 1.5", []string{"TITLE=test", "ARTIST=ebitengine"})
	if err := opus.ValidateTags(valid); err != nil {
		t.Errorf("ValidateTags(valid): %v", err)
	}
	if err := opus.ValidateTags(buildTags("", nil)); err != nil {
		t.Errorf("ValidateTags(empty): %v", err)
	}

	bad := [][]byte{
		[]byte("OpusTag"),
		[]byte("BadMagic\x00\x00\x00\x00\x00\x00\x00\x00"),
		valid[:14],
		valid[:len(valid)-1],
	}
	for i, pkt := range bad {
		if err := opus.ValidateTags(pkt); !errors.Is(err, opus.ErrInvalidHeader) {
			t.Errorf("ValidateTags(bad[%d]) = %v, want ErrInvalidHeader", i, err)
		}
	}
}

func TestOutputGainScaling(t *testing.T) {
	pkts := loadOpusPacketFixture(t, "silk_mono.opk")
	dec0, err := opus.NewDecoder(1)
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}

	const gainQ8 = int16(-6 * 256) // -6 dB
	decGain, err := opus.NewDecoderFromHead(opus.Head{
		Version:        1,
		Channels:       1,
		MappingFamily:  0,
		StreamCount:    1,
		CoupledCount:   0,
		OutputGain:     gainQ8,
		ChannelMapping: []uint8{0},
	})
	if err != nil {
		t.Fatalf("NewDecoderFromHead: %v", err)
	}

	wantMul := float32(math.Pow(10, float64(gainQ8)/(20.0*256.0)))
	for i := range 5 {
		ref, err := dec0.Decode(pkts[i])
		if err != nil {
			t.Fatalf("dec0.Decode(%d): %v", i, err)
		}
		got, err := decGain.Decode(pkts[i])
		if err != nil {
			t.Fatalf("decGain.Decode(%d): %v", i, err)
		}
		for j := range ref {
			want := ref[j] * wantMul
			if math.Abs(float64(got[j]-want)) > 1e-6 {
				t.Fatalf("pkt %d sample %d: got %g, want %g", i, j, got[j], want)
			}
		}
	}
}

// makeSelfDelimiting converts a single-frame (code 0) Opus packet into an RFC 6716 Appendix B self-delimiting packet.
func makeSelfDelimiting(t *testing.T, pkt []byte) []byte {
	t.Helper()
	if len(pkt) < 1 || pkt[0]&0x03 != 0 {
		t.Fatalf("expected code-0 packet")
	}
	payload := pkt[1:]
	var out []byte
	out = append(out, pkt[0])
	if len(payload) < 252 {
		out = append(out, byte(len(payload)))
	} else {
		rem := len(payload) - 252
		b0 := 252 + (rem & 3)
		b1 := (len(payload) - b0) / 4
		out = append(out, byte(b0), byte(b1))
	}
	out = append(out, payload...)
	return out
}

func TestMultistreamDecodeAndChannelMapping(t *testing.T) {
	stereoPkts := loadOpusPacketFixture(t, "silk_stereo.opk")
	monoPkts := loadOpusPacketFixture(t, "silk_mono.opk")

	// 4 output channels: [stream0.R (1), silent (255), stream1.mono (2), stream0.L (0)].
	head := opus.Head{
		Version:        1,
		Channels:       4,
		MappingFamily:  255,
		StreamCount:    2,
		CoupledCount:   1,
		ChannelMapping: []uint8{1, 255, 2, 0},
	}
	msDec, err := opus.NewDecoderFromHead(head)
	if err != nil {
		t.Fatalf("NewDecoderFromHead: %v", err)
	}
	refStereo, err := opus.NewDecoder(2)
	if err != nil {
		t.Fatalf("NewDecoder(2): %v", err)
	}
	refMono, err := opus.NewDecoder(1)
	if err != nil {
		t.Fatalf("NewDecoder(1): %v", err)
	}

	for i := range 5 {
		msPkt := append(makeSelfDelimiting(t, stereoPkts[i]), monoPkts[i]...)
		got, err := msDec.Decode(msPkt)
		if err != nil {
			t.Fatalf("packet %d multistream Decode: %v", i, err)
		}
		wantSt, err := refStereo.Decode(stereoPkts[i])
		if err != nil {
			t.Fatalf("packet %d refStereo.Decode: %v", i, err)
		}
		wantMo, err := refMono.Decode(monoPkts[i])
		if err != nil {
			t.Fatalf("packet %d refMono.Decode: %v", i, err)
		}

		nSamples := len(wantMo)
		if len(got) != nSamples*4 {
			t.Fatalf("packet %d got len %d, want %d", i, len(got), nSamples*4)
		}
		for s := range nSamples {
			if got[4*s+0] != wantSt[2*s+1] {
				t.Fatalf("pkt %d sample %d ch0 = %g, want %g", i, s, got[4*s+0], wantSt[2*s+1])
			}
			if got[4*s+1] != 0 {
				t.Fatalf("pkt %d sample %d ch1 (silent) = %g, want 0", i, s, got[4*s+1])
			}
			if got[4*s+2] != wantMo[s] {
				t.Fatalf("pkt %d sample %d ch2 = %g, want %g", i, s, got[4*s+2], wantMo[s])
			}
			if got[4*s+3] != wantSt[2*s+0] {
				t.Fatalf("pkt %d sample %d ch3 = %g, want %g", i, s, got[4*s+3], wantSt[2*s+0])
			}
		}
	}

	// Mismatched duration between streams (20 ms SILK + 10 ms CELT) must fail with ErrInvalidPacket.
	celt10ms := loadOpusPacketFixture(t, "celt_stereo.opk")
	badMS := append(makeSelfDelimiting(t, stereoPkts[0]), celt10ms[0]...)
	if _, err := msDec.Decode(badMS); !errors.Is(err, opus.ErrInvalidPacket) {
		t.Errorf("mismatched multistream duration err = %v, want ErrInvalidPacket", err)
	}
}

func TestHybridMalformedPackets(t *testing.T) {
	dec, err := opus.NewDecoder(2)
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}

	var rng uint32 = 0x7331cafe
	for cfg := uint8(12); cfg < 16; cfg++ {
		for _, stereoBit := range []uint8{0, 4} {
			tocByte := (cfg << 3) | stereoBit
			for _, length := range []int{0, 1, 2, 7, 19, 48} {
				pkt := make([]byte, 1+length)
				pkt[0] = tocByte
				for i := 1; i < len(pkt); i++ {
					rng = rng*1664525 + 1013904223
					pkt[i] = byte(rng >> 24)
				}
				if _, err := dec.Decode(pkt); err != nil {
					t.Errorf("Decode(cfg=%d, stereo=%v, len=%d) unexpected error: %v", cfg, stereoBit != 0, length, err)
				}
			}
		}
	}
}

func TestDecoderZeroAllocs(t *testing.T) {
	cases := []struct {
		name     string
		opk      string
		channels int
	}{
		{
			name:     "silk_stereo",
			opk:      "silk_stereo.opk",
			channels: 2,
		},
		{
			name:     "hybrid_stereo",
			opk:      "hybrid_stereo.opk",
			channels: 2,
		},
		{
			name:     "celt_stereo",
			opk:      "celt_stereo.opk",
			channels: 2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pkts := loadOpusPacketFixture(t, tc.opk)
			dec, err := opus.NewDecoder(tc.channels)
			if err != nil {
				t.Fatalf("NewDecoder: %v", err)
			}
			// Warm up.
			if _, err := dec.Decode(pkts[0]); err != nil {
				t.Fatalf("warm-up Decode: %v", err)
			}

			idx := 1
			allocs := testing.AllocsPerRun(50, func() {
				if _, err := dec.Decode(pkts[idx%len(pkts)]); err != nil {
					t.Fatalf("Decode: %v", err)
				}
				idx++
			})
			if allocs != 0 {
				t.Errorf("%s steady-state allocs = %v, want 0", tc.name, allocs)
			}
		})
	}
}
