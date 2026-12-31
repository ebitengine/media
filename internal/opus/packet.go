// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package opus

import "errors"

const (
	// MaxFramesPerPacket is the maximum number of Opus frames allowed in a single packet (RFC 6716 Section 3.2.5).
	MaxFramesPerPacket = 48
	// MaxPacketSamples is the maximum audio duration of a single Opus packet in 48 kHz samples per channel (120 ms).
	MaxPacketSamples = 5760
)

// ErrInvalidPacket is returned when an Opus packet violates RFC 6716 Section 3 framing rules.
var ErrInvalidPacket = errors.New("opus: invalid packet")

// Mode identifies the coding mode of an Opus frame.
type Mode uint8

const (
	ModeSILK Mode = iota
	ModeHybrid
	ModeCELT
)

// Bandwidth identifies the audio bandwidth of an Opus frame.
type Bandwidth uint8

const (
	BandwidthNB Bandwidth = iota
	BandwidthMB
	BandwidthWB
	BandwidthSWB
	BandwidthFB
)

// TOC holds the decoded fields of an Opus Table of Contents byte (RFC 6716 Section 3.1).
type TOC struct {
	Config    uint8
	Mode      Mode
	Bandwidth Bandwidth
	FrameSize int
	Stereo    bool
	FrameCode uint8
}

type tocConfigInfo struct {
	mode      Mode
	bandwidth Bandwidth
	frameSize int
}

// tocTable maps RFC 6716 Section 3.1 Table 2 configuration numbers (0..31) to mode, bandwidth, and 48 kHz frame size.
var tocTable = [32]tocConfigInfo{
	// SILK-only NB: 10, 20, 40, 60 ms.
	0: {mode: ModeSILK, bandwidth: BandwidthNB, frameSize: 480},
	1: {mode: ModeSILK, bandwidth: BandwidthNB, frameSize: 960},
	2: {mode: ModeSILK, bandwidth: BandwidthNB, frameSize: 1920},
	3: {mode: ModeSILK, bandwidth: BandwidthNB, frameSize: 2880},
	// SILK-only MB: 10, 20, 40, 60 ms.
	4: {mode: ModeSILK, bandwidth: BandwidthMB, frameSize: 480},
	5: {mode: ModeSILK, bandwidth: BandwidthMB, frameSize: 960},
	6: {mode: ModeSILK, bandwidth: BandwidthMB, frameSize: 1920},
	7: {mode: ModeSILK, bandwidth: BandwidthMB, frameSize: 2880},
	// SILK-only WB: 10, 20, 40, 60 ms.
	8:  {mode: ModeSILK, bandwidth: BandwidthWB, frameSize: 480},
	9:  {mode: ModeSILK, bandwidth: BandwidthWB, frameSize: 960},
	10: {mode: ModeSILK, bandwidth: BandwidthWB, frameSize: 1920},
	11: {mode: ModeSILK, bandwidth: BandwidthWB, frameSize: 2880},
	// Hybrid SWB: 10, 20 ms.
	12: {mode: ModeHybrid, bandwidth: BandwidthSWB, frameSize: 480},
	13: {mode: ModeHybrid, bandwidth: BandwidthSWB, frameSize: 960},
	// Hybrid FB: 10, 20 ms.
	14: {mode: ModeHybrid, bandwidth: BandwidthFB, frameSize: 480},
	15: {mode: ModeHybrid, bandwidth: BandwidthFB, frameSize: 960},
	// CELT-only NB: 2.5, 5, 10, 20 ms.
	16: {mode: ModeCELT, bandwidth: BandwidthNB, frameSize: 120},
	17: {mode: ModeCELT, bandwidth: BandwidthNB, frameSize: 240},
	18: {mode: ModeCELT, bandwidth: BandwidthNB, frameSize: 480},
	19: {mode: ModeCELT, bandwidth: BandwidthNB, frameSize: 960},
	// CELT-only WB: 2.5, 5, 10, 20 ms.
	20: {mode: ModeCELT, bandwidth: BandwidthWB, frameSize: 120},
	21: {mode: ModeCELT, bandwidth: BandwidthWB, frameSize: 240},
	22: {mode: ModeCELT, bandwidth: BandwidthWB, frameSize: 480},
	23: {mode: ModeCELT, bandwidth: BandwidthWB, frameSize: 960},
	// CELT-only SWB: 2.5, 5, 10, 20 ms.
	24: {mode: ModeCELT, bandwidth: BandwidthSWB, frameSize: 120},
	25: {mode: ModeCELT, bandwidth: BandwidthSWB, frameSize: 240},
	26: {mode: ModeCELT, bandwidth: BandwidthSWB, frameSize: 480},
	27: {mode: ModeCELT, bandwidth: BandwidthSWB, frameSize: 960},
	// CELT-only FB: 2.5, 5, 10, 20 ms.
	28: {mode: ModeCELT, bandwidth: BandwidthFB, frameSize: 120},
	29: {mode: ModeCELT, bandwidth: BandwidthFB, frameSize: 240},
	30: {mode: ModeCELT, bandwidth: BandwidthFB, frameSize: 480},
	31: {mode: ModeCELT, bandwidth: BandwidthFB, frameSize: 960},
}

// ParseTOC decodes an Opus TOC byte into its configuration, mode, bandwidth, frame size, stereo flag, and frame code.
func ParseTOC(b byte) TOC {
	cfg := b >> 3
	info := tocTable[cfg]
	return TOC{
		Config:    cfg,
		Mode:      info.mode,
		Bandwidth: info.bandwidth,
		FrameSize: info.frameSize,
		Stereo:    b&0x04 != 0,
		FrameCode: b & 0x03,
	}
}

// ParsedPacket holds the TOC and extracted frame slices of a parsed Opus packet.
type ParsedPacket struct {
	TOC        TOC
	FrameCount int
	frames     [MaxFramesPerPacket][]byte
}

// Frames returns the parsed frame payloads as sub-slices of the input packet.
func (p *ParsedPacket) Frames() [][]byte {
	return p.frames[:p.FrameCount]
}

// parseFrameLength parses a 1- or 2-byte Opus frame length per RFC 6716 Section 3.2.1.
func parseFrameLength(data []byte) (n int, rest []byte, ok bool) {
	if len(data) < 1 {
		return 0, nil, false
	}
	b0 := data[0]
	data = data[1:]
	if b0 < 252 {
		return int(b0), data, true
	}
	if len(data) < 1 {
		return 0, nil, false
	}
	return 4*int(data[0]) + int(b0), data[1:], true
}

// ParsePacket parses an RFC 6716 Opus packet and extracts its frame payloads as sub-slices of pkt.
func ParsePacket(pkt []byte) (ParsedPacket, error) {
	if len(pkt) < 1 {
		return ParsedPacket{}, ErrInvalidPacket
	}
	toc := ParseTOC(pkt[0])
	data := pkt[1:]
	p := ParsedPacket{
		TOC: toc,
	}

	switch toc.FrameCode {
	case 0:
		p.FrameCount = 1
		p.frames[0] = data
		return p, nil

	case 1:
		if len(data)%2 != 0 {
			return ParsedPacket{}, ErrInvalidPacket
		}
		half := len(data) / 2
		p.FrameCount = 2
		p.frames[0] = data[:half]
		p.frames[1] = data[half:]
		return p, nil

	case 2:
		n, rest, ok := parseFrameLength(data)
		if !ok || n > len(rest) {
			return ParsedPacket{}, ErrInvalidPacket
		}
		p.FrameCount = 2
		p.frames[0] = rest[:n]
		p.frames[1] = rest[n:]
		return p, nil

	case 3:
		if len(data) < 1 {
			return ParsedPacket{}, ErrInvalidPacket
		}
		countByte := data[0]
		data = data[1:]
		vbr := countByte&0x80 != 0
		hasPadding := countByte&0x40 != 0
		count := int(countByte & 0x3f)
		if count == 0 || count > MaxFramesPerPacket || count*toc.FrameSize > MaxPacketSamples {
			return ParsedPacket{}, ErrInvalidPacket
		}

		if hasPadding {
			padding := 0
			for {
				if len(data) < 1 {
					return ParsedPacket{}, ErrInvalidPacket
				}
				b := int(data[0])
				data = data[1:]
				if b == 255 {
					if len(data)-padding < 254 {
						return ParsedPacket{}, ErrInvalidPacket
					}
					padding += 254
				} else {
					if len(data)-padding < b {
						return ParsedPacket{}, ErrInvalidPacket
					}
					padding += b
					break
				}
			}
			data = data[:len(data)-padding]
		}

		if !vbr {
			if len(data)%count != 0 {
				return ParsedPacket{}, ErrInvalidPacket
			}
			frameLen := len(data) / count
			for i := range count {
				start := i * frameLen
				p.frames[i] = data[start : start+frameLen]
			}
			p.FrameCount = count
			return p, nil
		}

		var lengths [MaxFramesPerPacket]int
		total := 0
		for i := range count - 1 {
			n, rest, ok := parseFrameLength(data)
			if !ok {
				return ParsedPacket{}, ErrInvalidPacket
			}
			data = rest
			if n > len(data)-total {
				return ParsedPacket{}, ErrInvalidPacket
			}
			lengths[i] = n
			total += n
		}
		lengths[count-1] = len(data) - total

		off := 0
		for i := range count {
			n := lengths[i]
			p.frames[i] = data[off : off+n]
			off += n
		}
		p.FrameCount = count
		return p, nil
	}

	return ParsedPacket{}, ErrInvalidPacket
}
