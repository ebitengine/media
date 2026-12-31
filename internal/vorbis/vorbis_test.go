// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package vorbis_test

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/ebitengine/media/internal/vorbis"
)

// bitWriter packs bits LSB-first for constructing Vorbis test bitstreams.
type bitWriter struct {
	buf   []byte
	acc   uint64
	nbits uint
}

func (w *bitWriter) writeBits(v uint32, n uint) {
	if n == 0 {
		return
	}
	w.acc |= (uint64(v) & ((uint64(1) << n) - 1)) << w.nbits
	w.nbits += n
	for w.nbits >= 8 {
		w.buf = append(w.buf, byte(w.acc))
		w.acc >>= 8
		w.nbits -= 8
	}
}

func (w *bitWriter) bytes() []byte {
	out := make([]byte, len(w.buf))
	copy(out, w.buf)
	if w.nbits > 0 {
		out = append(out, byte(w.acc))
	}
	return out
}

func TestBitReader(t *testing.T) {
	// 0b10110100, 0b01001110, 0x12, 0x34, 0x56, 0x78
	br := vorbis.NewBitReader([]byte{0xb4, 0x4e, 0x12, 0x34, 0x56, 0x78})

	if v, ok := br.ReadBits(0); !ok || v != 0 {
		t.Errorf("ReadBits(0) = (%d, %v), want (0, true)", v, ok)
	}
	// LSB of 0xb4 (1011_0100) is 0.
	if v, ok := br.ReadBits(1); !ok || v != 0 {
		t.Errorf("ReadBits(1) = (%d, %v), want (0, true)", v, ok)
	}
	// Next 3 bits: 010 (2).
	if v, ok := br.ReadBits(3); !ok || v != 0b010 {
		t.Errorf("ReadBits(3) = (%#b, %v), want (0b010, true)", v, ok)
	}
	// Next 12 bits cross byte boundary: upper nibble of 0xb4 (0b1011) + 0x4e = 0x4eb.
	if v, ok := br.ReadBits(12); !ok || v != 0x4eb {
		t.Errorf("ReadBits(12) = (%#x, %v), want (0x4eb, true)", v, ok)
	}
	// Full 32-bit read: 0x78563412.
	if v, ok := br.ReadBits(32); !ok || v != 0x78563412 {
		t.Errorf("ReadBits(32) = (%#x, %v), want (0x78563412, true)", v, ok)
	}
	// Next read hits EOF cleanly without panicking.
	if _, ok := br.ReadBits(1); ok || !br.EOF() {
		t.Errorf("expected EOF after consuming all bits, got ok=%v eof=%v", ok, br.EOF())
	}
	// Zero-bit read still returns 0, true.
	if v, ok := br.ReadBits(0); !ok || v != 0 {
		t.Errorf("ReadBits(0) at EOF = (%d, %v), want (0, true)", v, ok)
	}
}

func TestFloat32Unpack(t *testing.T) {
	// float32_unpack(x) = (-1)^sign * mantissa * 2^(exponent - 788).
	cases := []struct {
		name string
		raw  uint32
		want float32
	}{
		{
			name: "zero",
			raw:  0,
			want: 0,
		},
		{
			name: "one",
			raw:  (788 << 21) | 1,
			want: 1.0,
		},
		{
			name: "negative_half",
			raw:  (1 << 31) | (787 << 21) | 1,
			want: -0.5,
		},
		{
			name: "positive_scaled",
			raw:  (790 << 21) | 3,
			want: 12.0,
		},
		{
			name: "small_negative",
			raw:  (1 << 31) | (780 << 21) | 5,
			want: -5.0 / 256.0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := vorbis.Float32Unpack(tc.raw)
			if got != tc.want {
				t.Errorf("Float32Unpack(%#x) = %g, want %g", tc.raw, got, tc.want)
			}
		})
	}
}

func TestCodebook(t *testing.T) {
	t.Run("unordered_non_sparse_spec_example", func(t *testing.T) {
		// Vorbis I Section 3.2.1 example: lengths [2, 4, 4, 4, 4, 2, 3, 3].
		var w bitWriter
		w.writeBits(0x564342, 24)
		w.writeBits(1, 16) // dimensions
		w.writeBits(8, 24) // entries
		w.writeBits(0, 1)  // unordered
		w.writeBits(0, 1)  // non-sparse
		lengths := []uint32{2, 4, 4, 4, 4, 2, 3, 3}
		for _, l := range lengths {
			w.writeBits(l-1, 5)
		}
		w.writeBits(0, 4) // lookup type 0

		cb, err := vorbis.ParseCodebook(w.bytes())
		if err != nil {
			t.Fatalf("ParseCodebook: %v", err)
		}

		// Encode entries 0..7 using their LSB-first root-to-leaf paths:
		// 0: 00, 1: 0100, 2: 0101, 3: 0110, 4: 0111, 5: 10, 6: 110, 7: 111.
		// Write each bit in root-to-leaf order (LSB-first).
		paths := []string{"00", "0100", "0101", "0110", "0111", "10", "110", "111"}
		var sw bitWriter
		for _, p := range paths {
			for i := range len(p) {
				if p[i] == '1' {
					sw.writeBits(1, 1)
				} else {
					sw.writeBits(0, 1)
				}
			}
		}

		br := vorbis.NewBitReader(sw.bytes())
		for want := range uint32(8) {
			got, ok := cb.DecodeScalar(br)
			if !ok || got != want {
				t.Errorf("symbol %d: got (%d, %v), want (%d, true)", want, got, ok, want)
			}
		}
	})

	t.Run("ordered_and_lookup1_with_sequenceP", func(t *testing.T) {
		// 4 entries, 2 dimensions, ordered all length 2 (codewords 00, 01, 10, 11).
		// Lookup type 1: lookup1_values(4, 2) = 2, multiplicands [1, 3], min=1.0, delta=2.0, sequenceP=true.
		var w bitWriter
		w.writeBits(0x564342, 24)
		w.writeBits(2, 16)           // dimensions
		w.writeBits(4, 24)           // entries
		w.writeBits(1, 1)            // ordered
		w.writeBits(1, 5)            // start length = 2
		w.writeBits(4, 3)            // count = 4 (ilog(4)=3)
		w.writeBits(1, 4)            // lookup type 1
		w.writeBits((788<<21)|1, 32) // min = 1.0
		w.writeBits((789<<21)|1, 32) // delta = 2.0
		w.writeBits(3, 4)            // value_bits = 4
		w.writeBits(1, 1)            // sequence_p = true
		w.writeBits(1, 4)            // multiplicands[0] = 1 -> 1*2 + 1 = 3
		w.writeBits(3, 4)            // multiplicands[1] = 3 -> 3*2 + 1 = 7

		cb, err := vorbis.ParseCodebook(w.bytes())
		if err != nil {
			t.Fatalf("ParseCodebook: %v", err)
		}

		// Entry 1 (path 01) -> off0 = 1%2 = 1 (7), off1 = 0%2 = 0 (3 + last=7 -> 10).
		var sw bitWriter
		sw.writeBits(0, 1)
		sw.writeBits(1, 1)
		br := vorbis.NewBitReader(sw.bytes())
		dst := make([]float32, 2)
		if !cb.DecodeVQ(br, dst) {
			t.Fatal("DecodeVQ failed")
		}
		if dst[0] != 7.0 || dst[1] != 10.0 {
			t.Errorf("DecodeVQ(entry 1) = %v, want [7 10]", dst)
		}
	})

	t.Run("sparse_single_entry_and_lookup2", func(t *testing.T) {
		// 3 entries, only entry 2 is used with length 1; lookup type 2, sequenceP=false.
		var w bitWriter
		w.writeBits(0x564342, 24)
		w.writeBits(2, 16)           // dimensions
		w.writeBits(3, 24)           // entries
		w.writeBits(0, 1)            // unordered
		w.writeBits(1, 1)            // sparse
		w.writeBits(0, 1)            // entry 0 unused
		w.writeBits(0, 1)            // entry 1 unused
		w.writeBits(1, 1)            // entry 2 used
		w.writeBits(0, 5)            // length 1
		w.writeBits(2, 4)            // lookup type 2
		w.writeBits(0, 32)           // min = 0
		w.writeBits((788<<21)|1, 32) // delta = 1.0
		w.writeBits(3, 4)            // value_bits = 4
		w.writeBits(0, 1)            // sequence_p = false
		// 3*2 = 6 multiplicands; entry 2 uses indices 4, 5.
		for _, m := range []uint32{0, 0, 0, 0, 5, 9} {
			w.writeBits(m, 4)
		}

		cb, err := vorbis.ParseCodebook(w.bytes())
		if err != nil {
			t.Fatalf("ParseCodebook: %v", err)
		}

		var sw bitWriter
		sw.writeBits(0, 1) // codeword 0 -> entry 2
		br := vorbis.NewBitReader(sw.bytes())
		dst := make([]float32, 2)
		if !cb.DecodeVQ(br, dst) {
			t.Fatal("DecodeVQ failed")
		}
		if dst[0] != 5.0 || dst[1] != 9.0 {
			t.Errorf("DecodeVQ(entry 2) = %v, want [5 9]", dst)
		}
	})

	t.Run("reject_oversubscribed_tree", func(t *testing.T) {
		var w bitWriter
		w.writeBits(0x564342, 24)
		w.writeBits(1, 16)
		w.writeBits(3, 24)
		w.writeBits(0, 1) // unordered
		w.writeBits(0, 1) // non-sparse
		// Three entries of length 1 -> oversubscribed.
		w.writeBits(0, 5)
		w.writeBits(0, 5)
		w.writeBits(0, 5)
		w.writeBits(0, 4)

		if _, err := vorbis.ParseCodebook(w.bytes()); err == nil {
			t.Error("expected error for oversubscribed Huffman tree, got nil")
		}
	})

	t.Run("reject_underpopulated_tree", func(t *testing.T) {
		var w bitWriter
		w.writeBits(0x564342, 24)
		w.writeBits(1, 16)
		w.writeBits(2, 24)
		w.writeBits(0, 1) // unordered
		w.writeBits(0, 1) // non-sparse
		// Two entries of length 2 -> underpopulated.
		w.writeBits(1, 5)
		w.writeBits(1, 5)
		w.writeBits(0, 4)

		if _, err := vorbis.ParseCodebook(w.bytes()); err == nil {
			t.Error("expected error for underpopulated Huffman tree, got nil")
		}
	})
}

func referenceIMDCT(n int, in []float32) []float64 {
	out := make([]float64, n)
	halfN := n / 2
	quarterN := float64(n) / 4.0
	scale := 2.0 * math.Pi / float64(n)
	for i := range n {
		var sum float64
		ci := float64(i) + 0.5 + quarterN
		for k := range halfN {
			sum += float64(in[k]) * math.Cos(scale*ci*(float64(k)+0.5))
		}
		out[i] = sum
	}
	return out
}

func TestIMDCT(t *testing.T) {
	sizes := []int{64, 128, 256, 512, 1024, 2048, 4096}
	for _, n := range sizes {
		in := make([]float32, n/2)
		for k := range in {
			// Deterministic non-trivial spectrum.
			in[k] = float32(math.Sin(float64(k)*0.37+0.13) / (1.0 + float64(k)*0.02))
		}

		got := vorbis.IMDCTBackward(n, in)
		want := referenceIMDCT(n, in)

		var maxErr float64
		for i := range n {
			diff := math.Abs(float64(got[i]) - want[i])
			if diff > maxErr {
				maxErr = diff
			}
		}
		if maxErr >= 1e-5 {
			t.Errorf("IMDCT(n=%d) max error = %g, want < 1e-5", n, maxErr)
		}
	}
}

func TestFloor0(t *testing.T) {
	// Verify even-order and odd-order Floor 0 synthesis produce finite positive curves.
	for _, order := range []int{4, 5} {
		coeffs := make([]float32, order)
		for i := range order {
			coeffs[i] = float32(math.Pi * float64(i+1) / float64(order+1))
		}
		out := vorbis.SynthesizeFloor0(order, 44100, 128, 12, 140, 2048, coeffs, 128)
		for i, v := range out {
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) || v <= 0 {
				t.Errorf("Floor0(order=%d)[%d] = %g, want finite > 0", order, i, v)
				break
			}
		}
	}
}

func TestFloor1(t *testing.T) {
	// Check FLOOR1_fromdB_LOOKUP endpoints against Vorbis I Section 9.2.8.
	if got := vorbis.Floor1FromDBLookup(0); math.Abs(float64(got-1.0649863e-07)) > 1e-12 {
		t.Errorf("Floor1FromDBLookup(0) = %g, want 1.0649863e-07", got)
	}
	if got := vorbis.Floor1FromDBLookup(255); got != 1.0 {
		t.Errorf("Floor1FromDBLookup(255) = %g, want 1.0", got)
	}

	// Check renderPoint midpoint interpolation.
	if got := vorbis.RenderPoint(0, 10, 100, 50, 50); got != 30 {
		t.Errorf("RenderPoint midpoint = %d, want 30", got)
	}

	// Check renderLine horizontal and sloped segments.
	line := make([]int, 8)
	vorbis.RenderLine(0, 10, 8, 18, line)
	for i := range 8 {
		if line[i] != 10+i {
			t.Errorf("RenderLine[%d] = %d, want %d", i, line[i], 10+i)
		}
	}

	// Synthesize a simple 3-point floor curve with multiplier 2.
	// xList = [0, 16, 8], y = [50, 50, 0] -> predicted at x=8 is 50, flat curve at 50*2 = 100.
	curve := vorbis.SynthesizeFloor1([]int{0, 16, 8}, 2, []int{50, 50, 0}, 16)
	wantVal := vorbis.Floor1FromDBLookup(100)
	for i, got := range curve {
		if got != wantVal {
			t.Errorf("SynthesizeFloor1[%d] = %g, want %g", i, got, wantVal)
		}
	}
}

func TestInverseCoupling(t *testing.T) {
	// Test all 4 sign quadrants of (magnitude, angle) per Vorbis I Section 4.3.4.
	mag := []float32{5.0, 5.0, -5.0, -5.0}
	ang := []float32{2.0, -2.0, 2.0, -2.0}
	wantMag := []float32{5.0, 3.0, -5.0, -3.0}
	wantAng := []float32{3.0, 5.0, -3.0, -5.0}

	vorbis.InverseCoupling(mag, ang)
	for i := range mag {
		if mag[i] != wantMag[i] || ang[i] != wantAng[i] {
			t.Errorf("quadrant %d: got (%g, %g), want (%g, %g)", i, mag[i], ang[i], wantMag[i], wantAng[i])
		}
	}
}

// buildMinimalHeaders builds a valid set of mono Vorbis headers with two modes
// (mode 0 = short blockSize0, mode 1 = long blockSize1) for testing window transitions.
func buildMinimalHeaders(blockSize0, blockSize1 int) (id, comment, setup []byte) {
	bs0Exp := byte(vorbis.Ilog(blockSize0) - 1)
	bs1Exp := byte(vorbis.Ilog(blockSize1) - 1)

	id = make([]byte, 30)
	id[0] = 1
	copy(id[1:7], "vorbis")
	binary.LittleEndian.PutUint32(id[7:11], 0)
	id[11] = 1 // mono
	binary.LittleEndian.PutUint32(id[12:16], 44100)
	id[28] = bs0Exp | (bs1Exp << 4)
	id[29] = 1 // framing

	comment = make([]byte, 7+4+4+1)
	comment[0] = 3
	copy(comment[1:7], "vorbis")
	comment[len(comment)-1] = 1 // framing

	var w bitWriter
	// 1 codebook (single-entry, dim 1, lookup 1, val = 0).
	w.writeBits(0, 8) // 1 codebook
	w.writeBits(0x564342, 24)
	w.writeBits(1, 16) // dimensions = 1
	w.writeBits(1, 24) // entries = 1
	w.writeBits(0, 1)  // unordered
	w.writeBits(0, 1)  // non-sparse
	w.writeBits(0, 5)  // length = 1
	w.writeBits(1, 4)  // lookup type 1
	w.writeBits(0, 32) // min = 0
	w.writeBits(0, 32) // delta = 0
	w.writeBits(0, 4)  // value_bits = 1
	w.writeBits(0, 1)  // sequence_p = false
	w.writeBits(0, 1)  // 1 multiplicand

	// Time domain transforms: 1 zero.
	w.writeBits(0, 6)
	w.writeBits(0, 16)

	// 1 Floor 1 with 0 partitions.
	w.writeBits(0, 6)  // 1 floor
	w.writeBits(1, 16) // floor type 1
	w.writeBits(0, 5)  // 0 partitions
	w.writeBits(0, 2)  // multiplier = 1
	w.writeBits(6, 4)  // rangebits = 6

	// 1 Residue 0 with empty range (begin == end == 0).
	w.writeBits(0, 6)  // 1 residue
	w.writeBits(0, 16) // residue type 0
	w.writeBits(0, 24) // begin
	w.writeBits(0, 24) // end
	w.writeBits(0, 24) // partitionSize = 1
	w.writeBits(0, 6)  // classifications = 1
	w.writeBits(0, 8)  // classbook = 0
	w.writeBits(0, 3)  // cascade low = 0
	w.writeBits(0, 1)  // cascade bitflag = 0

	// 1 Mapping.
	w.writeBits(0, 6)  // 1 mapping
	w.writeBits(0, 16) // mapping type 0
	w.writeBits(0, 1)  // submaps = 1
	w.writeBits(0, 1)  // no polar coupling
	w.writeBits(0, 2)  // reserved = 0
	w.writeBits(0, 8)  // time placeholder
	w.writeBits(0, 8)  // floor 0
	w.writeBits(0, 8)  // residue 0

	// 2 Modes: mode 0 (short), mode 1 (long).
	w.writeBits(1, 6) // 2 modes
	// Mode 0: short
	w.writeBits(0, 1)
	w.writeBits(0, 16)
	w.writeBits(0, 16)
	w.writeBits(0, 8)
	// Mode 1: long
	w.writeBits(1, 1)
	w.writeBits(0, 16)
	w.writeBits(0, 16)
	w.writeBits(0, 8)

	// Framing bit.
	w.writeBits(1, 1)

	setup = append([]byte{5, 'v', 'o', 'r', 'b', 'i', 's'}, w.bytes()...)
	return id, comment, setup
}

func makeSilentAudioPacket(isLong, prevLong, nextLong bool) []byte {
	var w bitWriter
	w.writeBits(0, 1) // audio packet
	if isLong {
		w.writeBits(1, 1) // mode 1 (long)
		if prevLong {
			w.writeBits(1, 1)
		} else {
			w.writeBits(0, 1)
		}
		if nextLong {
			w.writeBits(1, 1)
		} else {
			w.writeBits(0, 1)
		}
	} else {
		w.writeBits(0, 1) // mode 0 (short)
	}
	w.writeBits(0, 1) // floor1 nonzero = 0 (silent)
	return w.bytes()
}

func TestOverlapAddAndReset(t *testing.T) {
	const shortN = 256
	const longN = 2048
	id, comment, setup := buildMinimalHeaders(shortN, longN)

	dec, err := vorbis.NewDecoder(id, comment, setup)
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	if dec.SampleRate() != 44100 || dec.Channels() != 1 {
		t.Errorf("got sr=%d ch=%d, want 44100, 1", dec.SampleRate(), dec.Channels())
	}
	s, l := dec.BlockSizes()
	if s != shortN || l != longN {
		t.Errorf("BlockSizes() = (%d, %d), want (%d, %d)", s, l, shortN, longN)
	}

	pktShort := makeSilentAudioPacket(false, false, false)
	pktLongSS := makeSilentAudioPacket(true, false, false)
	pktLongSL := makeSilentAudioPacket(true, false, true)
	pktLongLS := makeSilentAudioPacket(true, true, false)

	// Verify PacketBlockSize does not modify decoder state.
	if bs, err := dec.PacketBlockSize(pktShort); err != nil || bs != shortN {
		t.Errorf("PacketBlockSize(short) = (%d, %v), want (%d, nil)", bs, err, shortN)
	}
	if bs, err := dec.PacketBlockSize(pktLongSS); err != nil || bs != longN {
		t.Errorf("PacketBlockSize(long) = (%d, %v), want (%d, nil)", bs, err, longN)
	}

	// Sequence exercising all four transitions:
	// 1) short (prime -> 0)
	// 2) short (short->short -> 128)
	// 3) long  (short->long  -> (256+2048)/4 = 576)
	// 4) long  (long->long   -> 1024)
	// 5) short (long->short  -> (2048+256)/4 = 576)
	steps := []struct {
		name    string
		pkt     []byte
		wantLen int
	}{
		{
			name:    "first_short",
			pkt:     pktShort,
			wantLen: 0,
		},
		{
			name:    "short_to_short",
			pkt:     pktShort,
			wantLen: shortN / 2,
		},
		{
			name:    "short_to_long",
			pkt:     pktLongSL,
			wantLen: (shortN + longN) / 4,
		},
		{
			name:    "long_to_long",
			pkt:     pktLongLS,
			wantLen: longN / 2,
		},
		{
			name:    "long_to_short",
			pkt:     pktShort,
			wantLen: (longN + shortN) / 4,
		},
	}

	for _, st := range steps {
		out, err := dec.Decode(st.pkt)
		if err != nil {
			t.Fatalf("%s: Decode failed: %v", st.name, err)
		}
		if len(out) != st.wantLen {
			t.Errorf("%s: len(out) = %d, want %d", st.name, len(out), st.wantLen)
		}
	}

	// Reset must cause the next packet to return an empty slice again.
	dec.Reset()
	out, err := dec.Decode(pktLongSS)
	if err != nil {
		t.Fatalf("Decode after Reset: %v", err)
	}
	if len(out) != 0 {
		t.Errorf("len(out) after Reset = %d, want 0", len(out))
	}
}

func TestMalformedInputs(t *testing.T) {
	id, comment, setup := buildMinimalHeaders(256, 2048)

	// Identification header errors.
	badIDs := [][]byte{
		nil,
		make([]byte, 29),
		func() []byte { b := append([]byte(nil), id...); b[0] = 2; return b }(),
		func() []byte { b := append([]byte(nil), id...); b[11] = 0; return b }(),
		func() []byte { b := append([]byte(nil), id...); b[28] = 0x56; return b }(), // bs0 > bs1
		func() []byte { b := append([]byte(nil), id...); b[29] = 0; return b }(),    // framing = 0
		func() []byte {
			b := append([]byte(nil), id...)
			binary.LittleEndian.PutUint32(b[12:16], vorbis.MaxSampleRate+1)
			return b
		}(),
		func() []byte {
			b := append([]byte(nil), id...)
			binary.LittleEndian.PutUint32(b[12:16], 0xffffffff)
			return b
		}(),
	}
	for i, bad := range badIDs {
		if _, err := vorbis.ParseIdentificationHeader(bad); err == nil {
			t.Errorf("badIDs[%d]: expected error, got nil", i)
		}
	}

	// Comment header with huge vendor length and huge comment count (must not overflow or allocate).
	hugeVendor := make([]byte, 7+4+4+1)
	hugeVendor[0] = 3
	copy(hugeVendor[1:7], "vorbis")
	binary.LittleEndian.PutUint32(hugeVendor[7:11], 0xffffffff)
	hugeVendor[len(hugeVendor)-1] = 1
	if _, err := vorbis.NewDecoder(id, hugeVendor, setup); err == nil {
		t.Error("expected error for huge comment vendor length, got nil")
	}

	hugeCount := make([]byte, 7+4+4+1)
	hugeCount[0] = 3
	copy(hugeCount[1:7], "vorbis")
	binary.LittleEndian.PutUint32(hugeCount[11:15], 0xffffffff)
	hugeCount[len(hugeCount)-1] = 1
	if _, err := vorbis.NewDecoder(id, hugeCount, setup); err == nil {
		t.Error("expected error for huge comment count, got nil")
	}

	// Truncated setup header.
	if _, err := vorbis.NewDecoder(id, comment, setup[:10]); err == nil {
		t.Error("expected error for truncated setup header, got nil")
	}

	// Malformed audio packets.
	dec, err := vorbis.NewDecoder(id, comment, setup)
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	if _, err := dec.Decode(nil); err == nil {
		t.Error("expected error for empty audio packet, got nil")
	}
	if _, err := dec.Decode([]byte{0x01}); err == nil {
		t.Error("expected error for non-audio packet (bit 0 == 1), got nil")
	}
	if _, err := dec.PacketBlockSize([]byte{0x01}); err == nil {
		t.Error("expected error from PacketBlockSize for non-audio packet, got nil")
	}
}

func loadPacketFixture(t *testing.T, name string) [][]byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", name, err)
	}
	var packets [][]byte
	for len(raw) >= 4 {
		n := binary.LittleEndian.Uint32(raw[:4])
		raw = raw[4:]
		if uint64(n) > uint64(len(raw)) {
			t.Fatalf("truncated packet fixture %q", name)
		}
		packets = append(packets, raw[:n])
		raw = raw[n:]
	}
	return packets
}

func loadFloat32Fixture(t *testing.T, name string) []float32 {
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

func TestDecodeRealVorbisStream(t *testing.T) {
	packets := loadPacketFixture(t, "stereo.vpk")
	if len(packets) < 4 {
		t.Fatalf("expected at least 4 packets, got %d", len(packets))
	}
	wantPCM := loadFloat32Fixture(t, "stereo.f32")

	dec, err := vorbis.NewDecoder(packets[0], packets[1], packets[2])
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	if dec.SampleRate() != 22050 || dec.Channels() != 2 {
		t.Errorf("got sr=%d ch=%d, want 22050, 2", dec.SampleRate(), dec.Channels())
	}

	var gotPCM []float32
	for i, pkt := range packets[3:] {
		if _, err := dec.PacketBlockSize(pkt); err != nil {
			t.Fatalf("packet %d PacketBlockSize: %v", i, err)
		}
		samples, err := dec.Decode(pkt)
		if err != nil {
			t.Fatalf("packet %d Decode: %v", i, err)
		}
		if i == 0 && len(samples) != 0 {
			t.Errorf("first audio packet returned %d samples, want 0", len(samples))
		}
		gotPCM = append(gotPCM, samples...)
	}

	if len(gotPCM) != len(wantPCM) {
		t.Fatalf("decoded sample count = %d, want %d", len(gotPCM), len(wantPCM))
	}

	var sumSq, maxErr float64
	for i := range gotPCM {
		diff := math.Abs(float64(gotPCM[i]) - float64(wantPCM[i]))
		sumSq += diff * diff
		if diff > maxErr {
			maxErr = diff
		}
	}
	rmse := math.Sqrt(sumSq / float64(len(gotPCM)))
	t.Logf("stereo.vpk: %d samples, RMSE=%g, maxErr=%g", len(gotPCM), rmse, maxErr)
	if maxErr >= 1e-4 {
		t.Errorf("maxErr = %g, want < 1e-4", maxErr)
	}
	if rmse >= 1e-4 {
		t.Errorf("RMSE = %g, want < 1e-4", rmse)
	}

	// Verify Reset produces identical output on re-decode.
	dec.Reset()
	var gotPCM2 []float32
	for _, pkt := range packets[3:] {
		samples, err := dec.Decode(pkt)
		if err != nil {
			t.Fatalf("Decode after Reset: %v", err)
		}
		gotPCM2 = append(gotPCM2, samples...)
	}
	if len(gotPCM2) != len(gotPCM) {
		t.Fatalf("re-decoded length = %d, want %d", len(gotPCM2), len(gotPCM))
	}
	for i := range gotPCM {
		if gotPCM2[i] != gotPCM[i] {
			t.Errorf("re-decoded sample %d = %g, want %g", i, gotPCM2[i], gotPCM[i])
			break
		}
	}
}

func TestDecodeZeroAllocs(t *testing.T) {
	packets := loadPacketFixture(t, "stereo.vpk")
	dec, err := vorbis.NewDecoder(packets[0], packets[1], packets[2])
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	// Prime overlap-add state.
	if _, err := dec.Decode(packets[3]); err != nil {
		t.Fatalf("prime Decode: %v", err)
	}

	audioPkts := packets[4:]
	var idx int
	allocs := testing.AllocsPerRun(50, func() {
		pkt := audioPkts[idx%len(audioPkts)]
		idx++
		if _, err := dec.Decode(pkt); err != nil {
			t.Fatalf("Decode: %v", err)
		}
	})
	if allocs != 0 {
		t.Errorf("Decode steady-state allocs = %v, want 0", allocs)
	}
}
