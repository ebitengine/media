// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp9

import "errors"

var errInvalidSuperframe = errors.New("vp9: invalid superframe")

// parseSuperframe splits a VP9 packet into its constituent frames according to
// VP9 specification Annex B. Non-superframe packets return a single-element slice.
func parseSuperframe(data []byte, dst *[8][]byte) ([][]byte, error) {
	if len(data) == 0 {
		return nil, errTruncated
	}
	marker := data[len(data)-1]
	if (marker & 0xe0) != 0xc0 {
		dst[0] = data
		return dst[:1], nil
	}

	bytesPerSize := int((marker>>3)&0x03) + 1
	numFrames := int(marker&0x07) + 1
	indexSize := 2 + bytesPerSize*numFrames

	if len(data) < indexSize || data[len(data)-indexSize] != marker {
		dst[0] = data
		return dst[:1], nil
	}

	payloadEnd := len(data) - indexSize
	idxPos := payloadEnd + 1
	var off int
	for i := range numFrames {
		var sz int
		for j := range bytesPerSize {
			sz |= int(data[idxPos+j]) << (8 * j)
		}
		idxPos += bytesPerSize
		if sz < 0 || off+sz > payloadEnd {
			return nil, errInvalidSuperframe
		}
		dst[i] = data[off : off+sz]
		off += sz
	}
	return dst[:numFrames], nil
}

// IsKeyframe reports whether pkt starts with a VP9 keyframe.
// It inspects the first frame of a raw frame or superframe and returns false
// on truncated or malformed packets.
func IsKeyframe(pkt []byte) bool {
	var frameBufs [8][]byte
	frames, err := parseSuperframe(pkt, &frameBufs)
	if err != nil || len(frames) == 0 {
		return false
	}
	f := frames[0]
	if len(f) == 0 {
		return false
	}

	var br bitReader
	br.init(f)

	frameMarker := br.readLiteral(2)
	if br.err != nil || frameMarker != 2 {
		return false
	}
	profileLow := br.readBit()
	profileHigh := br.readBit()
	profile := (profileHigh << 1) | profileLow
	if profile == 3 {
		if br.readBit() != 0 {
			return false
		}
	}
	showExisting := br.readBit()
	if br.err != nil || showExisting != 0 {
		return false
	}
	frameType := br.readBit()
	if br.err != nil {
		return false
	}
	return frameType == 0
}
