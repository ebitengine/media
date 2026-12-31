// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package opus_test

import (
	"math"
	"testing"

	"github.com/ebitengine/media/internal/opus"
)

func decodeAllPackets(t *testing.T, dec *opus.Decoder, pkts [][]byte) []float32 {
	t.Helper()
	var out []float32
	for i, pkt := range pkts {
		pcm, err := dec.Decode(pkt)
		if err != nil {
			t.Fatalf("packet %d Decode: %v", i, err)
		}
		out = append(out, pcm...)
	}
	return out
}

func TestSILKDecodeRealLibopusStreams(t *testing.T) {
	cases := []struct {
		name       string
		opk        string
		f32        string
		channels   int
		preSkip    int
		wantStereo bool
	}{
		{
			name:       "silk_mono",
			opk:        "silk_mono.opk",
			f32:        "silk_mono.f32",
			channels:   1,
			preSkip:    312,
			wantStereo: false,
		},
		{
			name:       "silk_stereo",
			opk:        "silk_stereo.opk",
			f32:        "silk_stereo.f32",
			channels:   2,
			preSkip:    312,
			wantStereo: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pkts := loadOpusPacketFixture(t, tc.opk)
			want := loadOpusFloat32Fixture(t, tc.f32)

			for i, pkt := range pkts {
				parsed, err := opus.ParsePacket(pkt)
				if err != nil {
					t.Fatalf("packet %d ParsePacket: %v", i, err)
				}
				if parsed.TOC.Mode != opus.ModeSILK {
					t.Fatalf("packet %d mode = %v, want ModeSILK", i, parsed.TOC.Mode)
				}
				if parsed.TOC.Stereo != tc.wantStereo {
					t.Fatalf("packet %d stereo = %v, want %v", i, parsed.TOC.Stereo, tc.wantStereo)
				}
			}

			dec, err := opus.NewDecoder(tc.channels)
			if err != nil {
				t.Fatalf("NewDecoder(%d): %v", tc.channels, err)
			}
			gotFull := decodeAllPackets(t, dec, pkts)

			skip := tc.preSkip * tc.channels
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
			t.Logf("%s: %d samples, RMSE=%g, maxErr=%g", tc.name, len(want), rmse, maxErr)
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
		})
	}
}

func TestSILKMalformedAndTruncatedPackets(t *testing.T) {
	dec, err := opus.NewDecoder(2)
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}

	payloads := [][]byte{
		{},
		{0x00},
		{0xff},
		{0xff, 0xff},
		{0x80, 0x00, 0x00},
		{0xde, 0xad, 0xbe, 0xef, 0xca, 0xfe, 0xba, 0xbe},
	}

	var rng uint32 = 0x51a7beef
	for _, length := range []int{2, 5, 11, 24, 64} {
		b := make([]byte, length)
		for i := range b {
			rng = rng*1664525 + 1013904223
			b[i] = byte(rng >> 24)
		}
		payloads = append(payloads, b)
	}

	// Test all SILK TOC configs (0..11: NB/MB/WB x 10/20/40/60 ms) for mono and stereo.
	for cfg := range uint8(12) {
		for _, stereoBit := range []uint8{0, 4} {
			tocByte := (cfg << 3) | stereoBit
			for _, p := range payloads {
				pkt := make([]byte, 1+len(p))
				pkt[0] = tocByte
				copy(pkt[1:], p)
				if _, err := dec.Decode(pkt); err != nil {
					t.Errorf("Decode(cfg=%d, stereo=%v, len=%d) unexpected error: %v", cfg, stereoBit != 0, len(p), err)
				}
			}
		}
	}
}
