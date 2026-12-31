// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package opus_test

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/ebitengine/media/internal/opus"
)

func naiveIMDCT(x []float64, stride, n int) []float64 {
	n2 := n / 2
	n4 := float64(n) / 4.0
	y := make([]float64, n)
	for i := range n {
		var sum float64
		for k := range n2 {
			ang := (2 * math.Pi / float64(n)) * (float64(i) + 0.5 + n4) * (float64(k) + 0.5)
			sum += x[k*stride] * math.Cos(ang)
		}
		y[i] = sum
	}
	return y
}

func TestCELTIMDCTAccuracy(t *testing.T) {
	sizes := []struct {
		lm int
		n  int
	}{
		{
			lm: 0,
			n:  240,
		},
		{
			lm: 1,
			n:  480,
		},
		{
			lm: 2,
			n:  960,
		},
		{
			lm: 3,
			n:  1920,
		},
	}

	// Deterministic pseudo-random input.
	var rng uint32 = 0x13579bdf
	nextVal := func() float64 {
		rng = rng*1664525 + 1013904223
		return float64(int32(rng)) / float64(1<<31)
	}

	for _, sz := range sizes {
		n2 := sz.n / 2
		x := make([]float64, n2)
		for i := range x {
			x[i] = nextVal()
		}
		got := make([]float64, sz.n)
		opus.CELTIMDCTFull(sz.lm, x, 1, got)
		want := naiveIMDCT(x, 1, sz.n)

		var maxErr float64
		for i := range sz.n {
			diff := math.Abs(got[i] - want[i])
			if diff > maxErr {
				maxErr = diff
			}
		}
		if maxErr >= 1e-5 {
			t.Errorf("IMDCT N=%d: maxErr = %g, want < 1e-5", sz.n, maxErr)
		}
	}

	// Verify transient short blocks (LM=3, M=8 interleaved N=240 IMDCTs) with overlap-add.
	const (
		lm          = 3
		shortBlocks = 8
		frameSize   = 960
		overlap     = 120
	)
	x := make([]float64, frameSize)
	for i := range x {
		x[i] = nextVal()
	}
	prevGot := make([]float64, overlap)
	prevWant := make([]float64, overlap)
	for i := range overlap {
		v := nextVal()
		prevGot[i] = v
		prevWant[i] = v
	}

	outGot := make([]float64, frameSize)
	opus.CELTIMDCTOverlapAdd(lm, shortBlocks, x, prevGot, outGot)

	win := opus.CELTWindow()
	outWant := make([]float64, frameSize+overlap)
	copy(outWant[:overlap], prevWant)
	for b := range shortBlocks {
		y := naiveIMDCT(x[b:], shortBlocks, 240)
		base := b * overlap
		for i := range overlap {
			outWant[base+i] += y[i] * win[i]
			outWant[base+overlap+i] += y[overlap+i] * win[overlap-1-i]
		}
	}
	copy(prevWant, outWant[frameSize:frameSize+overlap])

	var maxErr float64
	for i := range frameSize {
		if d := math.Abs(outGot[i] - outWant[i]); d > maxErr {
			maxErr = d
		}
	}
	for i := range overlap {
		if d := math.Abs(prevGot[i] - prevWant[i]); d > maxErr {
			maxErr = d
		}
	}
	if maxErr >= 1e-5 {
		t.Errorf("transient short-block IMDCT overlap-add: maxErr = %g, want < 1e-5", maxErr)
	}
}

func TestCELTCWRSPVQAndLaplace(t *testing.T) {
	// Verify V(N, K) known combinatorial values.
	vCases := []struct {
		n    int
		k    int
		want uint32
	}{
		{
			n:    1,
			k:    0,
			want: 1,
		},
		{
			n:    1,
			k:    5,
			want: 2,
		},
		{
			n:    2,
			k:    1,
			want: 4,
		},
		{
			n:    2,
			k:    3,
			want: 12,
		},
		{
			n:    3,
			k:    2,
			want: 18,
		},
		{
			n:    4,
			k:    2,
			want: 32,
		},
		{
			n:    4,
			k:    3,
			want: 88,
		},
		{
			n:    8,
			k:    4,
			want: 2816,
		},
	}
	for _, tc := range vCases {
		got := opus.CELTNCWRS(tc.n, tc.k)
		if got != tc.want {
			t.Errorf("V(%d, %d) = %d, want %d", tc.n, tc.k, got, tc.want)
		}
	}

	// Exhaustively check bijection of CWRS decoding for (N=4, K=3): all 88 indices produce distinct vectors with L1 norm 3 and unit L2 norm after normalization.
	const (
		n = 4
		k = 3
	)
	total := opus.CELTNCWRS(n, k)
	seen := make(map[[n]int]bool, total)
	for idx := range total {
		y := opus.CELTCWRSI(n, k, idx)
		var l1 int
		var key [n]int
		for i, v := range y {
			if v < 0 {
				l1 -= v
			} else {
				l1 += v
			}
			key[i] = v
		}
		if l1 != k {
			t.Errorf("cwrsi(%d,%d,%d) = %v: L1 norm = %d, want %d", n, k, idx, y, l1, k)
		}
		if seen[key] {
			t.Errorf("cwrsi(%d,%d,%d) produced duplicate vector %v", n, k, idx, y)
		}
		seen[key] = true

		norm := opus.CELTNormaliseResidual(y)
		var e float64
		for _, v := range norm {
			e += v * v
		}
		if math.Abs(e-1.0) > 1e-12 {
			t.Errorf("normalised residual energy = %g, want 1.0", e)
		}
	}

	// Verify Laplace decoder returns 0 on an all-zero bitstream (highest probability symbol).
	var rd opus.RangeDecoder
	rd.Init([]byte{0x00, 0x00, 0x00, 0x00})
	if v := opus.CELTDecLaplace(&rd, 128<<7, 64<<6); v != 0 {
		t.Errorf("CELTDecLaplace(all-zero) = %d, want 0", v)
	}
	// Verify Laplace decoder returns non-zero on high-valued bitstream.
	rd.Init([]byte{0xff, 0xff, 0xff, 0xff})
	if v := opus.CELTDecLaplace(&rd, 42<<7, 121<<6); v == 0 {
		t.Errorf("CELTDecLaplace(all-ones) = 0, want non-zero")
	}
}

func loadOpusPacketFixture(t *testing.T, name string) [][]byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", name, err)
	}
	var pkts [][]byte
	for len(raw) >= 4 {
		n := binary.LittleEndian.Uint32(raw[:4])
		raw = raw[4:]
		if uint64(n) > uint64(len(raw)) {
			t.Fatalf("truncated packet fixture %q", name)
		}
		pkts = append(pkts, raw[:n])
		raw = raw[n:]
	}
	return pkts
}

func loadOpusFloat32Fixture(t *testing.T, name string) []float32 {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", name, err)
	}
	if len(raw)%4 != 0 {
		t.Fatalf("fixture %q size %d not a multiple of 4", name, len(raw))
	}
	out := make([]float32, len(raw)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4 : i*4+4]))
	}
	return out
}

func decodeCELTFixture(t *testing.T, dec *opus.CELTDecoder, pkts [][]byte, channels int) []float32 {
	t.Helper()
	var rd opus.RangeDecoder
	var out []float32
	frameBuf := make([]float32, 960*channels)
	for i, pkt := range pkts {
		parsed, err := opus.ParsePacket(pkt)
		if err != nil {
			t.Fatalf("packet %d ParsePacket: %v", i, err)
		}
		if parsed.TOC.Mode != opus.ModeCELT {
			t.Fatalf("packet %d mode=%v, want ModeCELT", i, parsed.TOC.Mode)
		}
		endBand := opus.CELTBandwidthEndBand(parsed.TOC.Bandwidth)
		for fIdx, frame := range parsed.Frames() {
			rd.Init(frame)
			n := parsed.TOC.FrameSize * channels
			if err := dec.DecodeFrame(&rd, parsed.TOC.FrameSize, parsed.TOC.Stereo, 0, endBand, frameBuf[:n]); err != nil {
				t.Fatalf("packet %d frame %d DecodeFrame: %v", i, fIdx, err)
			}
			out = append(out, frameBuf[:n]...)
		}
	}
	return out
}

func TestCELTDecodeRealLibopusStreams(t *testing.T) {
	cases := []struct {
		name     string
		opk      string
		f32      string
		channels int
		preSkip  int
	}{
		{
			name:     "mono_20ms",
			opk:      "celt_mono.opk",
			f32:      "celt_mono.f32",
			channels: 1,
			preSkip:  120,
		},
		{
			name:     "stereo_10ms",
			opk:      "celt_stereo.opk",
			f32:      "celt_stereo.f32",
			channels: 2,
			preSkip:  120,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pkts := loadOpusPacketFixture(t, tc.opk)
			want := loadOpusFloat32Fixture(t, tc.f32)

			dec := opus.NewCELTDecoder(tc.channels)
			gotFull := decodeCELTFixture(t, dec, pkts, tc.channels)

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
			if rmse >= 1e-3 {
				t.Errorf("RMSE = %g, want < 1e-3", rmse)
			}
			if maxErr >= 5e-3 {
				t.Errorf("maxErr = %g, want < 5e-3", maxErr)
			}

			// Verify Reset produces bit-identical output on re-decode.
			dec.Reset()
			gotFull2 := decodeCELTFixture(t, dec, pkts, tc.channels)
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

func TestCELTMalformedAndTruncatedFrames(t *testing.T) {
	dec := opus.NewCELTDecoder(2)
	var rd opus.RangeDecoder
	out := make([]float32, 960*2)

	payloads := [][]byte{
		nil,
		{},
		{0x00},
		{0xff},
		{0xff, 0xff},
		{0x80, 0x00, 0x00},
		{0xde, 0xad, 0xbe, 0xef, 0xca, 0xfe, 0xba, 0xbe},
	}

	// Deterministic random payloads of various lengths.
	var rng uint32 = 0x9e3779b9
	for _, length := range []int{3, 7, 15, 32, 64} {
		b := make([]byte, length)
		for i := range b {
			rng = rng*1664525 + 1013904223
			b[i] = byte(rng >> 24)
		}
		payloads = append(payloads, b)
	}

	for _, stereo := range []bool{false, true} {
		for _, frameSize := range []int{120, 240, 480, 960} {
			for _, p := range payloads {
				rd.Init(p)
				if err := dec.DecodeFrame(&rd, frameSize, stereo, 0, 21, out[:frameSize*2]); err != nil {
					t.Errorf("DecodeFrame(size=%d, stereo=%v, len=%d) unexpected error: %v", frameSize, stereo, len(p), err)
				}
			}
		}
	}
}

func TestCELTDecodeZeroAllocs(t *testing.T) {
	pkts := loadOpusPacketFixture(t, "celt_stereo.opk")
	frames := make([][]byte, 0, len(pkts))
	var frameSize int
	var codedStereo bool
	var endBand int
	for _, pkt := range pkts {
		parsed, err := opus.ParsePacket(pkt)
		if err != nil {
			t.Fatalf("ParsePacket: %v", err)
		}
		frameSize = parsed.TOC.FrameSize
		codedStereo = parsed.TOC.Stereo
		endBand = opus.CELTBandwidthEndBand(parsed.TOC.Bandwidth)
		frames = append(frames, parsed.Frames()...)
	}

	dec := opus.NewCELTDecoder(2)
	var rd opus.RangeDecoder
	out := make([]float32, frameSize*2)

	// Warm up.
	rd.Init(frames[0])
	if err := dec.DecodeFrame(&rd, frameSize, codedStereo, 0, endBand, out); err != nil {
		t.Fatalf("warm-up DecodeFrame: %v", err)
	}

	idx := 1
	allocs := testing.AllocsPerRun(50, func() {
		rd.Init(frames[idx%len(frames)])
		idx++
		if err := dec.DecodeFrame(&rd, frameSize, codedStereo, 0, endBand, out); err != nil {
			t.Fatalf("DecodeFrame: %v", err)
		}
	})
	if allocs != 0 {
		t.Errorf("DecodeFrame steady-state allocs = %v, want 0", allocs)
	}
}
