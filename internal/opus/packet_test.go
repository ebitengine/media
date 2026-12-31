// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package opus_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/ebitengine/media/internal/opus"
)

func TestParseTOCAllConfigs(t *testing.T) {
	type wantConfig struct {
		mode      opus.Mode
		bandwidth opus.Bandwidth
		frameSize int
	}

	// RFC 6716 Section 3.1 Table 2.
	wantTable := [32]wantConfig{
		0:  {mode: opus.ModeSILK, bandwidth: opus.BandwidthNB, frameSize: 480},
		1:  {mode: opus.ModeSILK, bandwidth: opus.BandwidthNB, frameSize: 960},
		2:  {mode: opus.ModeSILK, bandwidth: opus.BandwidthNB, frameSize: 1920},
		3:  {mode: opus.ModeSILK, bandwidth: opus.BandwidthNB, frameSize: 2880},
		4:  {mode: opus.ModeSILK, bandwidth: opus.BandwidthMB, frameSize: 480},
		5:  {mode: opus.ModeSILK, bandwidth: opus.BandwidthMB, frameSize: 960},
		6:  {mode: opus.ModeSILK, bandwidth: opus.BandwidthMB, frameSize: 1920},
		7:  {mode: opus.ModeSILK, bandwidth: opus.BandwidthMB, frameSize: 2880},
		8:  {mode: opus.ModeSILK, bandwidth: opus.BandwidthWB, frameSize: 480},
		9:  {mode: opus.ModeSILK, bandwidth: opus.BandwidthWB, frameSize: 960},
		10: {mode: opus.ModeSILK, bandwidth: opus.BandwidthWB, frameSize: 1920},
		11: {mode: opus.ModeSILK, bandwidth: opus.BandwidthWB, frameSize: 2880},
		12: {mode: opus.ModeHybrid, bandwidth: opus.BandwidthSWB, frameSize: 480},
		13: {mode: opus.ModeHybrid, bandwidth: opus.BandwidthSWB, frameSize: 960},
		14: {mode: opus.ModeHybrid, bandwidth: opus.BandwidthFB, frameSize: 480},
		15: {mode: opus.ModeHybrid, bandwidth: opus.BandwidthFB, frameSize: 960},
		16: {mode: opus.ModeCELT, bandwidth: opus.BandwidthNB, frameSize: 120},
		17: {mode: opus.ModeCELT, bandwidth: opus.BandwidthNB, frameSize: 240},
		18: {mode: opus.ModeCELT, bandwidth: opus.BandwidthNB, frameSize: 480},
		19: {mode: opus.ModeCELT, bandwidth: opus.BandwidthNB, frameSize: 960},
		20: {mode: opus.ModeCELT, bandwidth: opus.BandwidthWB, frameSize: 120},
		21: {mode: opus.ModeCELT, bandwidth: opus.BandwidthWB, frameSize: 240},
		22: {mode: opus.ModeCELT, bandwidth: opus.BandwidthWB, frameSize: 480},
		23: {mode: opus.ModeCELT, bandwidth: opus.BandwidthWB, frameSize: 960},
		24: {mode: opus.ModeCELT, bandwidth: opus.BandwidthSWB, frameSize: 120},
		25: {mode: opus.ModeCELT, bandwidth: opus.BandwidthSWB, frameSize: 240},
		26: {mode: opus.ModeCELT, bandwidth: opus.BandwidthSWB, frameSize: 480},
		27: {mode: opus.ModeCELT, bandwidth: opus.BandwidthSWB, frameSize: 960},
		28: {mode: opus.ModeCELT, bandwidth: opus.BandwidthFB, frameSize: 120},
		29: {mode: opus.ModeCELT, bandwidth: opus.BandwidthFB, frameSize: 240},
		30: {mode: opus.ModeCELT, bandwidth: opus.BandwidthFB, frameSize: 480},
		31: {mode: opus.ModeCELT, bandwidth: opus.BandwidthFB, frameSize: 960},
	}

	for cfg := range uint8(32) {
		for _, stereo := range []bool{false, true} {
			for code := range uint8(4) {
				b := (cfg << 3) | code
				if stereo {
					b |= 0x04
				}
				got := opus.ParseTOC(b)
				want := opus.TOC{
					Config:    cfg,
					Mode:      wantTable[cfg].mode,
					Bandwidth: wantTable[cfg].bandwidth,
					FrameSize: wantTable[cfg].frameSize,
					Stereo:    stereo,
					FrameCode: code,
				}
				if got != want {
					t.Errorf("ParseTOC(%#02x) = %+v, want %+v", b, got, want)
				}
			}
		}
	}
}

func TestParsePacketValid(t *testing.T) {
	// Build a 2-byte length frame (length = 252 + 4*1 = 256, encoded as [252, 1]).
	frame256 := bytes.Repeat([]byte{0xab}, 256)
	code2TwoByte := append([]byte{(31 << 3) | 2, 252, 1}, frame256...)
	code2TwoByte = append(code2TwoByte, 0xde, 0xad)

	// Build Code 3 CBR with multi-byte padding: 255 (254) + 3 = 257 bytes of padding.
	code3MultiPad := []byte{(31 << 3) | 3, 0x40 | 2, 255, 3, 0x11, 0x22, 0x33, 0x44}
	code3MultiPad = append(code3MultiPad, make([]byte, 257)...)

	// Build Code 3 CBR max 48 frames of 2.5 ms (config 28, frameSize = 120, 48 * 120 = 5760).
	code3Max48 := make([]byte, 2+48)
	code3Max48[0] = (28 << 3) | 3
	code3Max48[1] = 48
	for i := range 48 {
		code3Max48[2+i] = byte(i + 1)
	}
	wantMax48 := make([][]byte, 48)
	for i := range 48 {
		wantMax48[i] = []byte{byte(i + 1)}
	}

	// Build Code 3 VBR with 3 frames (lengths 2, 256 via 2-byte encoding, and remaining 1) + 4 bytes of padding.
	code3VBRPad := []byte{(31 << 3) | 3, 0x80 | 0x40 | 3, 4, 2, 252, 1, 0x01, 0x02}
	code3VBRPad = append(code3VBRPad, frame256...)
	code3VBRPad = append(code3VBRPad, 0x99, 0x00, 0x00, 0x00, 0x00)

	tests := []struct {
		name   string
		pkt    []byte
		frames [][]byte
	}{
		{
			name:   "code 0 single frame",
			pkt:    []byte{(31 << 3) | 0, 0x01, 0x02, 0x03},
			frames: [][]byte{{0x01, 0x02, 0x03}},
		},
		{
			name:   "code 0 empty DTX frame",
			pkt:    []byte{(31 << 3) | 0},
			frames: [][]byte{{}},
		},
		{
			name:   "code 1 two equal frames",
			pkt:    []byte{(31 << 3) | 1, 0x10, 0x20, 0x30, 0x40},
			frames: [][]byte{{0x10, 0x20}, {0x30, 0x40}},
		},
		{
			name:   "code 2 one-byte length",
			pkt:    []byte{(31 << 3) | 2, 2, 0xaa, 0xbb, 0xcc},
			frames: [][]byte{{0xaa, 0xbb}, {0xcc}},
		},
		{
			name:   "code 2 two-byte length",
			pkt:    code2TwoByte,
			frames: [][]byte{frame256, {0xde, 0xad}},
		},
		{
			name:   "code 3 CBR without padding",
			pkt:    []byte{(31 << 3) | 3, 3, 1, 2, 3, 4, 5, 6},
			frames: [][]byte{{1, 2}, {3, 4}, {5, 6}},
		},
		{
			name:   "code 3 CBR with single-byte zero padding",
			pkt:    []byte{(31 << 3) | 3, 0x40 | 2, 0, 0xaa, 0xbb},
			frames: [][]byte{{0xaa}, {0xbb}},
		},
		{
			name:   "code 3 CBR with multi-byte 255 padding",
			pkt:    code3MultiPad,
			frames: [][]byte{{0x11, 0x22}, {0x33, 0x44}},
		},
		{
			name:   "code 3 CBR 48 frames of 2.5 ms",
			pkt:    code3Max48,
			frames: wantMax48,
		},
		{
			name:   "code 3 VBR without padding",
			pkt:    []byte{(31 << 3) | 3, 0x80 | 3, 1, 3, 0xaa, 0xbb, 0xcc, 0xdd, 0xee},
			frames: [][]byte{{0xaa}, {0xbb, 0xcc, 0xdd}, {0xee}},
		},
		{
			name:   "code 3 VBR with padding and 2-byte length",
			pkt:    code3VBRPad,
			frames: [][]byte{{0x01, 0x02}, frame256, {0x99}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, err := opus.ParsePacket(tc.pkt)
			if err != nil {
				t.Fatalf("ParsePacket() error = %v", err)
			}
			got := p.Frames()
			if len(got) != len(tc.frames) {
				t.Fatalf("len(Frames()) = %d, want %d", len(got), len(tc.frames))
			}
			for i := range tc.frames {
				if !bytes.Equal(got[i], tc.frames[i]) {
					t.Errorf("frame[%d] = %x, want %x", i, got[i], tc.frames[i])
				}
			}
		})
	}
}

func TestParsePacketMalformed(t *testing.T) {
	tests := []struct {
		name string
		pkt  []byte
	}{
		{
			name: "empty packet",
			pkt:  nil,
		},
		{
			name: "code 1 odd payload length",
			pkt:  []byte{(31 << 3) | 1, 0x01, 0x02, 0x03},
		},
		{
			name: "code 2 missing length byte",
			pkt:  []byte{(31 << 3) | 2},
		},
		{
			name: "code 2 truncated two-byte length",
			pkt:  []byte{(31 << 3) | 2, 252},
		},
		{
			name: "code 2 length exceeds payload",
			pkt:  []byte{(31 << 3) | 2, 5, 0x01, 0x02},
		},
		{
			name: "code 3 missing frame count byte",
			pkt:  []byte{(31 << 3) | 3},
		},
		{
			name: "code 3 frame count zero",
			pkt:  []byte{(31 << 3) | 3, 0},
		},
		{
			name: "code 3 frame count exceeds MaxFramesPerPacket",
			pkt:  []byte{(28 << 3) | 3, 49},
		},
		{
			name: "code 3 total duration exceeds 120 ms",
			// Config 3 is SILK 60 ms (2880 samples): 3 frames = 8640 > 5760.
			pkt: []byte{(3 << 3) | 3, 3, 0x01, 0x02, 0x03},
		},
		{
			name: "code 3 missing padding byte",
			pkt:  []byte{(31 << 3) | 3, 0x40 | 1},
		},
		{
			name: "code 3 truncated 255 padding",
			pkt:  append([]byte{(31 << 3) | 3, 0x40 | 1, 255}, make([]byte, 254)...),
		},
		{
			name: "code 3 padding exceeds remaining payload",
			pkt:  []byte{(31 << 3) | 3, 0x40 | 1, 5, 0x01, 0x02},
		},
		{
			name: "code 3 CBR payload not divisible by count",
			pkt:  []byte{(31 << 3) | 3, 3, 0x01, 0x02, 0x03, 0x04},
		},
		{
			name: "code 3 VBR truncated frame length",
			pkt:  []byte{(31 << 3) | 3, 0x80 | 3, 1},
		},
		{
			name: "code 3 VBR sum of lengths exceeds payload",
			pkt:  []byte{(31 << 3) | 3, 0x80 | 3, 2, 2, 0x01, 0x02, 0x03},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := opus.ParsePacket(tc.pkt)
			if !errors.Is(err, opus.ErrInvalidPacket) {
				t.Errorf("ParsePacket() error = %v, want %v", err, opus.ErrInvalidPacket)
			}
		})
	}
}

func TestParsePacketAllocs(t *testing.T) {
	pkt := []byte{(31 << 3) | 3, 0x80 | 0x40 | 3, 2, 1, 2, 0xaa, 0xbb, 0xcc, 0xdd, 0x00, 0x00}
	allocs := testing.AllocsPerRun(100, func() {
		p, err := opus.ParsePacket(pkt)
		if err != nil {
			t.Fatal(err)
		}
		_ = p.Frames()
	})
	if allocs != 0 {
		t.Errorf("ParsePacket allocs/op = %v, want 0", allocs)
	}
}
