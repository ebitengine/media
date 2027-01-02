// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package riff_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"github.com/ebitengine/media/internal/riff"
)

func buildRIFF(formType [4]byte, chunks []struct {
	id   [4]byte
	data []byte
}) []byte {
	var body bytes.Buffer
	body.Write(formType[:])
	for _, c := range chunks {
		body.Write(c.id[:])
		var sz [4]byte
		binary.LittleEndian.PutUint32(sz[:], uint32(len(c.data)))
		body.Write(sz[:])
		body.Write(c.data)
		if len(c.data)%2 != 0 {
			body.WriteByte(0)
		}
	}

	var out bytes.Buffer
	out.WriteString("RIFF")
	var sz [4]byte
	binary.LittleEndian.PutUint32(sz[:], uint32(body.Len()))
	out.Write(sz[:])
	out.Write(body.Bytes())
	return out.Bytes()
}

func TestReaderSequentialAndOddPadding(t *testing.T) {
	raw := buildRIFF([4]byte{'W', 'A', 'V', 'E'}, []struct {
		id   [4]byte
		data []byte
	}{
		{
			id:   [4]byte{'J', 'U', 'N', 'K'},
			data: []byte{1, 2, 3}, // odd size, skipped unread
		},
		{
			id:   [4]byte{'T', 'E', 'S', 'T'},
			data: []byte("hello"), // odd size, read fully
		},
		{
			id:   [4]byte{'E', 'V', 'E', 'N'},
			data: []byte{10, 20, 30, 40}, // partially read, remainder skipped
		},
		{
			id:   [4]byte{'L', 'A', 'S', 'T'},
			data: []byte{99}, // odd size at end
		},
	})

	rr, err := riff.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("NewReader failed: %v", err)
	}
	if got, want := rr.FormType(), [4]byte{'W', 'A', 'V', 'E'}; got != want {
		t.Errorf("FormType = %q, want %q", got, want)
	}
	if got, want := rr.Offset(), int64(12); got != want {
		t.Errorf("initial Offset = %d, want %d", got, want)
	}

	// Chunk 1: JUNK (skip unread)
	c, err := rr.Next()
	if err != nil {
		t.Fatalf("Next(1) failed: %v", err)
	}
	if got, want := c.ID, [4]byte{'J', 'U', 'N', 'K'}; got != want {
		t.Errorf("chunk 1 ID = %q, want %q", got, want)
	}
	if got, want := c.Size, uint32(3); got != want {
		t.Errorf("chunk 1 Size = %d, want %d", got, want)
	}

	// Chunk 2: TEST (read fully)
	c, err = rr.Next()
	if err != nil {
		t.Fatalf("Next(2) failed: %v", err)
	}
	if got, want := c.ID, [4]byte{'T', 'E', 'S', 'T'}; got != want {
		t.Errorf("chunk 2 ID = %q, want %q", got, want)
	}
	data, err := io.ReadAll(rr)
	if err != nil {
		t.Fatalf("ReadAll(2) failed: %v", err)
	}
	if got, want := string(data), "hello"; got != want {
		t.Errorf("chunk 2 data = %q, want %q", got, want)
	}

	// Chunk 3: EVEN (read 2 of 4 bytes)
	c, err = rr.Next()
	if err != nil {
		t.Fatalf("Next(3) failed: %v", err)
	}
	if got, want := c.ID, [4]byte{'E', 'V', 'E', 'N'}; got != want {
		t.Errorf("chunk 3 ID = %q, want %q", got, want)
	}
	var partial [2]byte
	if _, err := io.ReadFull(rr, partial[:]); err != nil {
		t.Fatalf("ReadFull(3) failed: %v", err)
	}
	if got, want := partial, [2]byte{10, 20}; got != want {
		t.Errorf("chunk 3 partial = %v, want %v", got, want)
	}

	// Chunk 4: LAST
	c, err = rr.Next()
	if err != nil {
		t.Fatalf("Next(4) failed: %v", err)
	}
	if got, want := c.ID, [4]byte{'L', 'A', 'S', 'T'}; got != want {
		t.Errorf("chunk 4 ID = %q, want %q", got, want)
	}
	data, err = io.ReadAll(rr)
	if err != nil {
		t.Fatalf("ReadAll(4) failed: %v", err)
	}
	if !bytes.Equal(data, []byte{99}) {
		t.Errorf("chunk 4 data = %v, want [99]", data)
	}

	// End of stream
	if _, err := rr.Next(); !errors.Is(err, io.EOF) {
		t.Errorf("final Next err = %v, want io.EOF", err)
	}
}

func TestReaderErrors(t *testing.T) {
	tests := []struct {
		name string
		data []byte
	}{
		{
			name: "empty",
			data: nil,
		},
		{
			name: "truncated header",
			data: []byte("RIFF\x04\x00"),
		},
		{
			name: "bad magic",
			data: []byte("FORM\x04\x00\x00\x00WAVE"),
		},
		{
			name: "size too small",
			data: []byte("RIFF\x03\x00\x00\x00WAVE"),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := riff.NewReader(bytes.NewReader(tc.data)); err == nil {
				t.Errorf("NewReader(%s) succeeded, want error", tc.name)
			}
		})
	}

	t.Run("truncated subchunk header", func(t *testing.T) {
		data := []byte("RIFF\x08\x00\x00\x00WAVEfmt")
		rr, err := riff.NewReader(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("NewReader failed: %v", err)
		}
		if _, err := rr.Next(); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("Next err = %v, want io.ErrUnexpectedEOF", err)
		}
	})

	t.Run("truncated unread chunk payload", func(t *testing.T) {
		data := []byte("RIFF\x14\x00\x00\x00WAVEJUNK\x08\x00\x00\x00\x01\x02")
		rr, err := riff.NewReader(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("NewReader failed: %v", err)
		}
		if _, err := rr.Next(); err != nil {
			t.Fatalf("Next(1) failed: %v", err)
		}
		if _, err := rr.Next(); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("Next(2) err = %v, want io.ErrUnexpectedEOF", err)
		}
	})
}

func TestReaderRIFFBoundary(t *testing.T) {
	base := buildRIFF([4]byte{'W', 'A', 'V', 'E'}, []struct {
		id   [4]byte
		data []byte
	}{
		{
			id:   [4]byte{'T', 'E', 'S', 'T'},
			data: []byte{1, 2, 3, 4},
		},
	})

	trailingCases := []struct {
		name  string
		extra []byte
	}{
		{
			name:  "trailing fewer than 8 bytes",
			extra: []byte{0xde, 0xad, 0xbe},
		},
		{
			name:  "trailing 8 or more bytes",
			extra: []byte("ID3\x03\x00\x00\x00\x00\x00\x00extra"),
		},
	}

	for _, tc := range trailingCases {
		t.Run(tc.name, func(t *testing.T) {
			raw := append(append([]byte(nil), base...), tc.extra...)
			rr, err := riff.NewReader(bytes.NewReader(raw))
			if err != nil {
				t.Fatalf("NewReader failed: %v", err)
			}
			c, err := rr.Next()
			if err != nil {
				t.Fatalf("Next(1) failed: %v", err)
			}
			if got, want := c.ID, [4]byte{'T', 'E', 'S', 'T'}; got != want {
				t.Errorf("chunk ID = %q, want %q", got, want)
			}
			if _, err := rr.Next(); !errors.Is(err, io.EOF) {
				t.Errorf("Next(2) err = %v, want io.EOF", err)
			}
		})
	}

	t.Run("odd final chunk omitting pad byte before trailing junk", func(t *testing.T) {
		// RIFF size = 4 (WAVE) + 8 (hdr) + 3 (payload) = 15, omitting pad byte.
		raw := []byte("RIFF\x0f\x00\x00\x00WAVEODD \x03\x00\x00\x00abcTRAILINGJUNK")
		rr, err := riff.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("NewReader failed: %v", err)
		}
		c, err := rr.Next()
		if err != nil {
			t.Fatalf("Next(1) failed: %v", err)
		}
		if got, want := c.Size, uint32(3); got != want {
			t.Errorf("chunk Size = %d, want %d", got, want)
		}
		got, err := io.ReadAll(rr)
		if err != nil {
			t.Fatalf("ReadAll failed: %v", err)
		}
		if string(got) != "abc" {
			t.Errorf("chunk data = %q, want %q", got, "abc")
		}
		if _, err := rr.Next(); !errors.Is(err, io.EOF) {
			t.Errorf("Next(2) err = %v, want io.EOF", err)
		}
	})

	t.Run("subchunk header truncated by RIFF size", func(t *testing.T) {
		// RIFF size = 8 leaves only 4 bytes after WAVE even though more bytes follow.
		raw := []byte("RIFF\x08\x00\x00\x00WAVEJUNK\x04\x00\x00\x00\x01\x02\x03\x04")
		rr, err := riff.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("NewReader failed: %v", err)
		}
		if _, err := rr.Next(); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("Next err = %v, want io.ErrUnexpectedEOF", err)
		}
	})

	t.Run("subchunk payload extends past RIFF size", func(t *testing.T) {
		// RIFF size = 14 leaves only 2 bytes for JUNK payload, but JUNK declares 8 bytes.
		raw := []byte("RIFF\x0e\x00\x00\x00WAVEJUNK\x08\x00\x00\x00\x01\x02\x03\x04\x05\x06\x07\x08")
		rr, err := riff.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("NewReader failed: %v", err)
		}
		if _, err := rr.Next(); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("Next err = %v, want io.ErrUnexpectedEOF", err)
		}
	})
}

type countingReadSeeker struct {
	rs        io.ReadSeeker
	readBytes int64
	seekCalls int
}

func (c *countingReadSeeker) Read(p []byte) (int, error) {
	n, err := c.rs.Read(p)
	c.readBytes += int64(n)
	return n, err
}

func (c *countingReadSeeker) Seek(offset int64, whence int) (int64, error) {
	c.seekCalls++
	return c.rs.Seek(offset, whence)
}

func TestReaderSeekSkip(t *testing.T) {
	const skipSize = 64 * 1024
	raw := buildRIFF([4]byte{'W', 'A', 'V', 'E'}, []struct {
		id   [4]byte
		data []byte
	}{
		{
			id:   [4]byte{'J', 'U', 'N', 'K'},
			data: make([]byte, skipSize),
		},
		{
			id:   [4]byte{'N', 'E', 'X', 'T'},
			data: []byte("ok"),
		},
	})

	t.Run("skips unread chunk with Seek", func(t *testing.T) {
		crs := &countingReadSeeker{
			rs: bytes.NewReader(raw),
		}
		rr, err := riff.NewReader(crs)
		if err != nil {
			t.Fatalf("NewReader failed: %v", err)
		}
		c, err := rr.Next()
		if err != nil {
			t.Fatalf("Next(1) failed: %v", err)
		}
		if got, want := c.ID, [4]byte{'J', 'U', 'N', 'K'}; got != want {
			t.Errorf("chunk 1 ID = %q, want %q", got, want)
		}

		c, err = rr.Next()
		if err != nil {
			t.Fatalf("Next(2) failed: %v", err)
		}
		if got, want := c.ID, [4]byte{'N', 'E', 'X', 'T'}; got != want {
			t.Errorf("chunk 2 ID = %q, want %q", got, want)
		}
		data, err := io.ReadAll(rr)
		if err != nil {
			t.Fatalf("ReadAll failed: %v", err)
		}
		if string(data) != "ok" {
			t.Errorf("chunk 2 data = %q, want %q", data, "ok")
		}
		if crs.seekCalls == 0 {
			t.Errorf("seekCalls = 0, want > 0")
		}
		if crs.readBytes >= skipSize {
			t.Errorf("readBytes = %d, want < %d", crs.readBytes, skipSize)
		}
	})

	t.Run("truncated unread chunk still fails on ReadSeeker", func(t *testing.T) {
		truncated := raw[:100]
		crs := &countingReadSeeker{
			rs: bytes.NewReader(truncated),
		}
		rr, err := riff.NewReader(crs)
		if err != nil {
			t.Fatalf("NewReader failed: %v", err)
		}
		if _, err := rr.Next(); err != nil {
			t.Fatalf("Next(1) failed: %v", err)
		}
		if _, err := rr.Next(); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("Next(2) err = %v, want io.ErrUnexpectedEOF", err)
		}
		if crs.seekCalls == 0 {
			t.Errorf("seekCalls = 0, want > 0")
		}
	})
}

type seekStartOnlyReader struct {
	rs io.ReadSeeker
}

func (s *seekStartOnlyReader) Read(p []byte) (int, error) {
	return s.rs.Read(p)
}

func (s *seekStartOnlyReader) Seek(offset int64, whence int) (int64, error) {
	if whence != io.SeekStart {
		return 0, errors.ErrUnsupported
	}
	return s.rs.Seek(offset, whence)
}

func TestReaderPlaceholderSizes(t *testing.T) {
	t.Run("placeholder RIFF and data sizes", func(t *testing.T) {
		tests := []struct {
			name     string
			riffSize uint32
			dataSize uint32
		}{
			{
				name:     "riff 0 data 0",
				riffSize: 0,
				dataSize: 0,
			},
			{
				name:     "riff 0xffffffff data 0xffffffff",
				riffSize: 0xffffffff,
				dataSize: 0xffffffff,
			},
			{
				name:     "bounded riff with data 0xffffffff",
				riffSize: 20, // WAVE(4) + fmt (8+0) + data(8)
				dataSize: 0xffffffff,
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				var buf bytes.Buffer
				buf.WriteString("RIFF")
				var sz [4]byte
				binary.LittleEndian.PutUint32(sz[:], tc.riffSize)
				buf.Write(sz[:])
				buf.WriteString("WAVE")
				buf.WriteString("fmt ")
				binary.LittleEndian.PutUint32(sz[:], 0)
				buf.Write(sz[:])
				buf.WriteString("data")
				binary.LittleEndian.PutUint32(sz[:], tc.dataSize)
				buf.Write(sz[:])
				buf.Write([]byte{1, 2, 3, 4})

				rr, err := riff.NewReader(bytes.NewReader(buf.Bytes()))
				if err != nil {
					t.Fatalf("NewReader failed: %v", err)
				}
				c, err := rr.Next()
				if err != nil {
					t.Fatalf("Next(1) failed: %v", err)
				}
				if got, want := c.ID, [4]byte{'f', 'm', 't', ' '}; got != want {
					t.Errorf("chunk 1 ID = %q, want %q", got, want)
				}
				c, err = rr.Next()
				if err != nil {
					t.Fatalf("Next(2) failed: %v", err)
				}
				if got, want := c.ID, [4]byte{'d', 'a', 't', 'a'}; got != want {
					t.Errorf("chunk 2 ID = %q, want %q", got, want)
				}
				if got, want := c.Size, tc.dataSize; got != want {
					t.Errorf("chunk 2 Size = %d, want %d", got, want)
				}
			})
		}
	})

	t.Run("huge non-data chunk rejected", func(t *testing.T) {
		var buf bytes.Buffer
		buf.WriteString("RIFF")
		var sz [4]byte
		binary.LittleEndian.PutUint32(sz[:], 20)
		buf.Write(sz[:])
		buf.WriteString("WAVE")
		buf.WriteString("JUNK")
		binary.LittleEndian.PutUint32(sz[:], 0x7fffffff)
		buf.Write(sz[:])
		buf.Write([]byte{1, 2, 3, 4})

		rr, err := riff.NewReader(bytes.NewReader(buf.Bytes()))
		if err != nil {
			t.Fatalf("NewReader failed: %v", err)
		}
		if _, err := rr.Next(); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("Next err = %v, want io.ErrUnexpectedEOF", err)
		}
	})

	t.Run("skip falls back when SeekCurrent unsupported", func(t *testing.T) {
		raw := buildRIFF([4]byte{'W', 'A', 'V', 'E'}, []struct {
			id   [4]byte
			data []byte
		}{
			{
				id:   [4]byte{'J', 'U', 'N', 'K'},
				data: []byte{1, 2, 3, 4},
			},
			{
				id:   [4]byte{'N', 'E', 'X', 'T'},
				data: []byte("ok"),
			},
		})
		rr, err := riff.NewReader(&seekStartOnlyReader{
			rs: bytes.NewReader(raw),
		})
		if err != nil {
			t.Fatalf("NewReader failed: %v", err)
		}
		if _, err := rr.Next(); err != nil {
			t.Fatalf("Next(1) failed: %v", err)
		}
		c, err := rr.Next()
		if err != nil {
			t.Fatalf("Next(2) failed: %v", err)
		}
		if got, want := c.ID, [4]byte{'N', 'E', 'X', 'T'}; got != want {
			t.Errorf("chunk 2 ID = %q, want %q", got, want)
		}
		got, err := io.ReadAll(rr)
		if err != nil {
			t.Fatalf("ReadAll failed: %v", err)
		}
		if string(got) != "ok" {
			t.Errorf("chunk 2 data = %q, want %q", got, "ok")
		}
	})
}
