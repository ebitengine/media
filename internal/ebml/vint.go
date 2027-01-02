// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package ebml

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"math/bits"
)

var (
	// ErrSeekNotSupported is returned when Seek is called on a non-seekable reader.
	ErrSeekNotSupported = errors.New("ebml: seek not supported")
	// ErrInvalidFormat is returned when the input violates EBML or Matroska structure.
	ErrInvalidFormat = errors.New("ebml: invalid format")
	// ErrUnsupportedDocType is returned when the EBML DocType is neither webm nor matroska.
	ErrUnsupportedDocType = errors.New("ebml: unsupported doc type")
	// ErrInvalidVINT is returned when a variable-length integer is malformed.
	ErrInvalidVINT = errors.New("ebml: invalid VINT")
	// ErrElementTooLarge is returned when an element exceeds the maximum allowed size.
	ErrElementTooLarge = errors.New("ebml: element exceeds maximum size")
)

// ReadElementID reads a 1 to 4 byte EBML element ID from r, preserving its leading marker bit.
// It returns the decoded ID and the number of bytes consumed.
func ReadElementID(r io.Reader) (uint32, int, error) {
	var buf [4]byte
	if _, err := io.ReadFull(r, buf[:1]); err != nil {
		return 0, 0, err
	}
	b0 := buf[0]
	if b0 == 0 {
		return 0, 1, ErrInvalidVINT
	}
	n := bits.LeadingZeros8(b0) + 1
	if n > 4 {
		return 0, 1, ErrInvalidVINT
	}
	if n > 1 {
		if _, err := io.ReadFull(r, buf[1:n]); err != nil {
			if errors.Is(err, io.EOF) {
				return 0, 0, io.ErrUnexpectedEOF
			}
			return 0, 0, err
		}
	}

	var id uint32
	for i := range n {
		id = (id << 8) | uint32(buf[i])
	}

	// Reject reserved IDs whose VINT_DATA bits are all 0 or all 1 (RFC 8794 Section 5).
	dataMask := (uint32(1) << (7 * n)) - 1
	data := id & dataMask
	if data == 0 || data == dataMask {
		return 0, n, ErrInvalidVINT
	}
	return id, n, nil
}

// ReadDataSize reads a 1 to 8 byte EBML data size VINT from r, stripping its leading marker bit.
// When all value bits are 1, unknown is true and size is 0.
func ReadDataSize(r io.Reader) (size uint64, unknown bool, n int, err error) {
	var buf [8]byte
	if _, err := io.ReadFull(r, buf[:1]); err != nil {
		return 0, false, 0, err
	}
	b0 := buf[0]
	if b0 == 0 {
		return 0, false, 1, ErrInvalidVINT
	}
	n = bits.LeadingZeros8(b0) + 1
	if n > 1 {
		if _, err := io.ReadFull(r, buf[1:n]); err != nil {
			if errors.Is(err, io.EOF) {
				return 0, false, 0, io.ErrUnexpectedEOF
			}
			return 0, false, 0, err
		}
	}

	mask := byte(0xFF >> n)
	val := uint64(b0 & mask)
	for i := 1; i < n; i++ {
		val = (val << 8) | uint64(buf[i])
	}

	allOnes := (uint64(1) << (7 * n)) - 1
	if val == allOnes {
		return 0, true, n, nil
	}
	return val, false, n, nil
}

// DecodeVINT decodes a 1 to 8 byte unsigned VINT from the start of b, stripping its leading marker bit.
// It returns the decoded value and the number of bytes consumed.
func DecodeVINT(b []byte) (uint64, int, error) {
	if len(b) == 0 {
		return 0, 0, io.ErrUnexpectedEOF
	}
	b0 := b[0]
	if b0 == 0 {
		return 0, 0, ErrInvalidVINT
	}
	n := bits.LeadingZeros8(b0) + 1
	if len(b) < n {
		return 0, 0, io.ErrUnexpectedEOF
	}
	mask := byte(0xFF >> n)
	val := uint64(b0 & mask)
	for i := 1; i < n; i++ {
		val = (val << 8) | uint64(b[i])
	}
	return val, n, nil
}

// DecodeSignedVINT decodes a 1 to 8 byte signed VINT (used for EBML lacing deltas) from the start of b.
// It returns the decoded signed value and the number of bytes consumed.
func DecodeSignedVINT(b []byte) (int64, int, error) {
	uval, n, err := DecodeVINT(b)
	if err != nil {
		return 0, 0, err
	}
	bias := (uint64(1) << (7*n - 1)) - 1
	return int64(uval) - int64(bias), n, nil
}

// ParseUint parses a 0 to 8 byte big-endian unsigned integer.
func ParseUint(b []byte) (uint64, error) {
	if len(b) > 8 {
		return 0, ErrInvalidFormat
	}
	var v uint64
	for _, x := range b {
		v = (v << 8) | uint64(x)
	}
	return v, nil
}

// ParseInt parses a 0 to 8 byte big-endian two's-complement signed integer.
func ParseInt(b []byte) (int64, error) {
	if len(b) == 0 {
		return 0, nil
	}
	if len(b) > 8 {
		return 0, ErrInvalidFormat
	}
	var v uint64
	if b[0]&0x80 != 0 {
		v = ^uint64(0)
	}
	for _, x := range b {
		v = (v << 8) | uint64(x)
	}
	return int64(v), nil
}

// ParseFloat parses a 0, 4, or 8 byte IEEE 754 big-endian floating-point value.
func ParseFloat(b []byte) (float64, error) {
	switch len(b) {
	case 0:
		return 0, nil
	case 4:
		return float64(math.Float32frombits(binary.BigEndian.Uint32(b))), nil
	case 8:
		return math.Float64frombits(binary.BigEndian.Uint64(b)), nil
	default:
		return 0, ErrInvalidFormat
	}
}

// ParseString decodes an EBML ASCII/UTF-8 string, trimming any null padding.
func ParseString(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}
