// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package riff

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Chunk describes a RIFF subchunk header.
type Chunk struct {
	// ID is the 4-byte FourCC identifier of the subchunk.
	ID [4]byte
	// Size is the payload size of the subchunk in bytes, excluding any alignment padding byte.
	Size uint32
}

// Reader reads chunks sequentially from a RIFF stream.
type Reader struct {
	r        io.Reader
	formType [4]byte
	size     uint32
	pos      int64
	chunkRem int64
	pad      int64
}

// NewReader validates the 12-byte RIFF header from r and returns a Reader positioned at the first subchunk.
func NewReader(r io.Reader) (*Reader, error) {
	if r == nil {
		return nil, errors.New("riff: nil reader")
	}
	var hdr [12]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, io.ErrUnexpectedEOF
		}
		return nil, err
	}
	if string(hdr[0:4]) != "RIFF" {
		return nil, fmt.Errorf("riff: invalid header %q", hdr[0:4])
	}
	size := binary.LittleEndian.Uint32(hdr[4:8])
	if size < 4 {
		return nil, fmt.Errorf("riff: invalid chunk size %d", size)
	}
	var formType [4]byte
	copy(formType[:], hdr[8:12])
	return &Reader{
		r:        r,
		formType: formType,
		size:     size,
		pos:      12,
	}, nil
}

// FormType returns the 4-byte RIFF form type (for example, "WAVE").
func (r *Reader) FormType() [4]byte {
	return r.formType
}

// Size returns the size declared in the RIFF header.
func (r *Reader) Size() uint32 {
	return r.size
}

// Offset returns the number of bytes consumed from the start of the RIFF stream.
func (r *Reader) Offset() int64 {
	return r.pos
}

// Next advances to the next subchunk, skipping any unread bytes and word-alignment padding from the previous chunk.
func (r *Reader) Next() (Chunk, error) {
	if r.chunkRem > 0 {
		n, err := io.CopyN(io.Discard, r.r, r.chunkRem)
		r.pos += n
		r.chunkRem -= n
		if err != nil {
			if errors.Is(err, io.EOF) {
				return Chunk{}, io.ErrUnexpectedEOF
			}
			return Chunk{}, err
		}
	}
	if r.pad > 0 {
		var b [1]byte
		n, err := io.ReadFull(r.r, b[:])
		r.pos += int64(n)
		r.pad = 0
		if err != nil {
			if errors.Is(err, io.EOF) {
				return Chunk{}, io.EOF
			}
			return Chunk{}, err
		}
	}

	var hdr [8]byte
	n, err := io.ReadFull(r.r, hdr[:])
	r.pos += int64(n)
	if err != nil {
		return Chunk{}, err
	}
	var id [4]byte
	copy(id[:], hdr[0:4])
	size := binary.LittleEndian.Uint32(hdr[4:8])
	r.chunkRem = int64(size)
	r.pad = int64(size & 1)
	return Chunk{
		ID:   id,
		Size: size,
	}, nil
}

// Read reads payload bytes from the current subchunk.
func (r *Reader) Read(p []byte) (int, error) {
	if r.chunkRem == 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > r.chunkRem {
		p = p[:r.chunkRem]
	}
	n, err := r.r.Read(p)
	r.pos += int64(n)
	r.chunkRem -= int64(n)
	return n, err
}
