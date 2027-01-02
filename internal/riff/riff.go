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

// IsPlaceholderSize reports whether size is a streaming-writer placeholder for an unknown chunk length.
func IsPlaceholderSize(size uint32) bool {
	// Standard RIFF does not define placeholder sizes, but piped or interrupted
	// writers commonly leave RIFF or data chunk sizes as 0 or 0xffffffff.
	return size == 0 || size == 0xffffffff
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
	if !IsPlaceholderSize(size) && size < 4 {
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
		if err := r.skip(r.chunkRem); err != nil {
			return Chunk{}, err
		}
	}

	hasRIFFEnd := !IsPlaceholderSize(r.size)
	riffEnd := 8 + int64(r.size)
	if r.pad > 0 {
		r.pad = 0
		if !hasRIFFEnd || r.pos < riffEnd {
			var b [1]byte
			n, err := io.ReadFull(r.r, b[:])
			r.pos += int64(n)
			if err != nil {
				if errors.Is(err, io.EOF) {
					return Chunk{}, io.EOF
				}
				return Chunk{}, err
			}
		}
	}

	if hasRIFFEnd {
		if r.pos >= riffEnd {
			return Chunk{}, io.EOF
		}
		if riffEnd-r.pos < 8 {
			return Chunk{}, io.ErrUnexpectedEOF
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
	isDataPlaceholder := id == [4]byte{'d', 'a', 't', 'a'} && IsPlaceholderSize(size)
	if hasRIFFEnd && !isDataPlaceholder && int64(size) > riffEnd-r.pos {
		return Chunk{}, io.ErrUnexpectedEOF
	}
	r.chunkRem = int64(size)
	r.pad = int64(size & 1)
	return Chunk{
		ID:   id,
		Size: size,
	}, nil
}

func (r *Reader) skip(n int64) error {
	if rs, ok := r.r.(io.ReadSeeker); ok && n > 1 {
		if _, err := rs.Seek(n-1, io.SeekCurrent); err == nil {
			r.pos += n - 1
			r.chunkRem -= n - 1
			var b [1]byte
			readN, err := io.ReadFull(r.r, b[:])
			r.pos += int64(readN)
			r.chunkRem -= int64(readN)
			if err != nil {
				if errors.Is(err, io.EOF) {
					return io.ErrUnexpectedEOF
				}
				return err
			}
			return nil
		}
	}

	written, err := io.CopyN(io.Discard, r.r, n)
	r.pos += written
	r.chunkRem -= written
	if err != nil {
		if errors.Is(err, io.EOF) {
			return io.ErrUnexpectedEOF
		}
		return err
	}
	return nil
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
