// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package ebml

import (
	"encoding/binary"
	"io"
)

type frameSpan struct {
	start int
	end   int
}

type parsedBlockHeader struct {
	trackNumber uint64
	relTS       int16
	keyframe    bool
	invisible   bool
}

// parseBlock parses a Matroska SimpleBlock or Block payload into header metadata and frame spans
// appended to dst (which is reset to length 0 first). sizesBuf is reused as scratch storage.
func parseBlock(data []byte, simpleBlock bool, dst []frameSpan, sizesBuf []int) (parsedBlockHeader, []frameSpan, []int, error) {
	dst = dst[:0]
	trackNum, n, err := DecodeVINT(data)
	if err != nil {
		return parsedBlockHeader{}, dst, sizesBuf, err
	}
	if len(data) < n+3 {
		return parsedBlockHeader{}, dst, sizesBuf, io.ErrUnexpectedEOF
	}
	relTS := int16(binary.BigEndian.Uint16(data[n : n+2]))
	flags := data[n+2]
	pos := n + 3

	hdr := parsedBlockHeader{
		trackNumber: trackNum,
		relTS:       relTS,
		keyframe:    simpleBlock && (flags&0x80 != 0),
		invisible:   flags&0x08 != 0,
	}

	lacing := (flags >> 1) & 0x03
	switch lacing {
	case 0: // No lacing.
		dst = append(dst, frameSpan{
			start: pos,
			end:   len(data),
		})
		return hdr, dst, sizesBuf, nil

	case 1: // Xiph lacing.
		if pos >= len(data) {
			return parsedBlockHeader{}, dst, sizesBuf, io.ErrUnexpectedEOF
		}
		numFrames := int(data[pos]) + 1
		pos++
		sizesBuf = sizesBuf[:0]
		var total int
		for range numFrames - 1 {
			var frameSize int
			for {
				if pos >= len(data) {
					return parsedBlockHeader{}, dst, sizesBuf, io.ErrUnexpectedEOF
				}
				v := data[pos]
				pos++
				frameSize += int(v)
				if frameSize > len(data)-pos {
					return parsedBlockHeader{}, dst, sizesBuf, ErrInvalidFormat
				}
				if v < 255 {
					break
				}
			}
			sizesBuf = append(sizesBuf, frameSize)
			total += frameSize
			if total > len(data)-pos {
				return parsedBlockHeader{}, dst, sizesBuf, ErrInvalidFormat
			}
		}
		offset := pos
		for _, sz := range sizesBuf {
			dst = append(dst, frameSpan{
				start: offset,
				end:   offset + sz,
			})
			offset += sz
		}
		dst = append(dst, frameSpan{
			start: offset,
			end:   len(data),
		})
		return hdr, dst, sizesBuf, nil

	case 2: // Fixed-size lacing.
		if pos >= len(data) {
			return parsedBlockHeader{}, dst, sizesBuf, io.ErrUnexpectedEOF
		}
		numFrames := int(data[pos]) + 1
		pos++
		rem := len(data) - pos
		if rem%numFrames != 0 {
			return parsedBlockHeader{}, dst, sizesBuf, ErrInvalidFormat
		}
		frameSize := rem / numFrames
		offset := pos
		for range numFrames {
			dst = append(dst, frameSpan{
				start: offset,
				end:   offset + frameSize,
			})
			offset += frameSize
		}
		return hdr, dst, sizesBuf, nil

	case 3: // EBML lacing.
		if pos >= len(data) {
			return parsedBlockHeader{}, dst, sizesBuf, io.ErrUnexpectedEOF
		}
		numFrames := int(data[pos]) + 1
		pos++
		if numFrames == 1 {
			dst = append(dst, frameSpan{
				start: pos,
				end:   len(data),
			})
			return hdr, dst, sizesBuf, nil
		}
		firstSize, consumed, err := DecodeVINT(data[pos:])
		if err != nil {
			return parsedBlockHeader{}, dst, sizesBuf, err
		}
		pos += consumed
		if firstSize > uint64(len(data)-pos) {
			return parsedBlockHeader{}, dst, sizesBuf, ErrInvalidFormat
		}
		sizesBuf = sizesBuf[:0]
		prevSize := int64(firstSize)
		sizesBuf = append(sizesBuf, int(prevSize))
		total := int(prevSize)
		for i := 1; i < numFrames-1; i++ {
			delta, consumed, err := DecodeSignedVINT(data[pos:])
			if err != nil {
				return parsedBlockHeader{}, dst, sizesBuf, err
			}
			pos += consumed
			prevSize += delta
			if prevSize < 0 || prevSize > int64(len(data)-pos-total) {
				return parsedBlockHeader{}, dst, sizesBuf, ErrInvalidFormat
			}
			sizesBuf = append(sizesBuf, int(prevSize))
			total += int(prevSize)
		}
		if total > len(data)-pos {
			return parsedBlockHeader{}, dst, sizesBuf, ErrInvalidFormat
		}
		offset := pos
		for _, sz := range sizesBuf {
			dst = append(dst, frameSpan{
				start: offset,
				end:   offset + sz,
			})
			offset += sz
		}
		dst = append(dst, frameSpan{
			start: offset,
			end:   len(data),
		})
		return hdr, dst, sizesBuf, nil
	}

	return parsedBlockHeader{}, dst, sizesBuf, ErrInvalidFormat
}
