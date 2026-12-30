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
		data := []byte("RIFF\x10\x00\x00\x00WAVEJUNK\x08\x00\x00\x00\x01\x02")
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
