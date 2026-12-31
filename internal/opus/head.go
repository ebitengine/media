// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package opus

import (
	"bytes"
	"encoding/binary"
	"errors"
)

// ErrInvalidHeader is returned when an OpusHead or OpusTags header packet is malformed.
var ErrInvalidHeader = errors.New("opus: invalid header")

var (
	opusHeadMagic = []byte("OpusHead")
	opusTagsMagic = []byte("OpusTags")
)

// Head holds the parsed fields of an RFC 7845 Section 5.1 OpusHead identification header.
type Head struct {
	Version         uint8
	Channels        int
	PreSkip         uint16
	InputSampleRate uint32
	OutputGain      int16
	MappingFamily   uint8
	StreamCount     int
	CoupledCount    int
	ChannelMapping  []uint8
}

// ParseHead parses an RFC 7845 Section 5.1 OpusHead packet.
func ParseHead(pkt []byte) (Head, error) {
	if len(pkt) < 19 || !bytes.Equal(pkt[:8], opusHeadMagic) {
		return Head{}, ErrInvalidHeader
	}

	version := pkt[8]
	if version == 0 || (version&0xf0) != 0 {
		return Head{}, ErrInvalidHeader
	}

	channels := int(pkt[9])
	if channels == 0 {
		return Head{}, ErrInvalidHeader
	}

	h := Head{
		Version:         version,
		Channels:        channels,
		PreSkip:         binary.LittleEndian.Uint16(pkt[10:12]),
		InputSampleRate: binary.LittleEndian.Uint32(pkt[12:16]),
		OutputGain:      int16(binary.LittleEndian.Uint16(pkt[16:18])),
		MappingFamily:   pkt[18],
	}

	switch h.MappingFamily {
	case 0:
		if channels > 2 {
			return Head{}, ErrInvalidHeader
		}
		h.StreamCount = 1
		h.CoupledCount = channels - 1
		h.ChannelMapping = make([]uint8, channels)
		for i := range channels {
			h.ChannelMapping[i] = uint8(i)
		}
		return h, nil

	case 1, 255:
		if h.MappingFamily == 1 && channels > 8 {
			return Head{}, ErrInvalidHeader
		}
		if len(pkt) < 21+channels {
			return Head{}, ErrInvalidHeader
		}
		streamCount := int(pkt[19])
		coupledCount := int(pkt[20])
		if streamCount == 0 || coupledCount > streamCount || streamCount+coupledCount > 255 {
			return Head{}, ErrInvalidHeader
		}
		maxCh := streamCount + coupledCount
		mapping := make([]uint8, channels)
		copy(mapping, pkt[21:21+channels])
		for _, m := range mapping {
			if m != 255 && int(m) >= maxCh {
				return Head{}, ErrInvalidHeader
			}
		}
		h.StreamCount = streamCount
		h.CoupledCount = coupledCount
		h.ChannelMapping = mapping
		return h, nil

	default:
		return Head{}, ErrInvalidHeader
	}
}

// ValidateTags validates an RFC 7845 Section 5.2 OpusTags comment header packet.
func ValidateTags(pkt []byte) error {
	if len(pkt) < 16 || !bytes.Equal(pkt[:8], opusTagsMagic) {
		return ErrInvalidHeader
	}
	data := pkt[8:]

	vendorLen := binary.LittleEndian.Uint32(data[:4])
	data = data[4:]
	if uint64(vendorLen) > uint64(len(data)) {
		return ErrInvalidHeader
	}
	data = data[vendorLen:]

	if len(data) < 4 {
		return ErrInvalidHeader
	}
	commentCount := binary.LittleEndian.Uint32(data[:4])
	data = data[4:]

	// Each comment entry requires at least a 4-byte length prefix.
	if uint64(commentCount) > uint64(len(data)/4) {
		return ErrInvalidHeader
	}
	for range commentCount {
		if len(data) < 4 {
			return ErrInvalidHeader
		}
		commentLen := binary.LittleEndian.Uint32(data[:4])
		data = data[4:]
		if uint64(commentLen) > uint64(len(data)) {
			return ErrInvalidHeader
		}
		data = data[commentLen:]
	}
	return nil
}
