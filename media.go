// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package media

import (
	"bytes"
	"errors"
	"image"
	"io"
	"sync"
	"time"
)

var (
	// ErrFormat indicates that input did not match any registered format.
	ErrFormat = errors.New("media: unknown format")
	// ErrSeekNotSupported indicates that a decoder cannot seek its underlying input.
	ErrSeekNotSupported = errors.New("media: seek not supported")
)

// MediaType classifies a media stream or frame.
type MediaType int

const (
	MediaTypeUnknown MediaType = iota
	MediaTypeAudio
	MediaTypeVideo
)

// Codec identifies the encoding of a media stream.
type Codec string

const (
	CodecUnknown Codec = ""
	CodecPCM     Codec = "pcm"
	CodecVorbis  Codec = "vorbis"
	CodecOpus    Codec = "opus"
	CodecVP8     Codec = "vp8"
)

// StreamInfo describes a single stream within a container.
type StreamInfo struct {
	// Index is the zero-based stream index within the container.
	Index int
	// Type is the media kind of the stream (audio or video).
	Type MediaType
	// Codec identifies the encoding of the stream, or CodecUnknown if unknown.
	Codec Codec
	// Duration is the total duration of the stream, or -1 (negative) if unknown.
	// A value of 0 represents a known zero-length stream.
	Duration time.Duration
	// SampleRate is the audio sampling rate in Hz, or 0 for non-audio streams.
	SampleRate int
	// Channels is the number of audio channels, or 0 for non-audio streams.
	Channels int
	// Samples is the total number of audio PCM frames (samples per channel),
	// -1 (negative) if unknown, or 0 for non-audio streams.
	// For an audio stream, 0 represents a known zero-sample stream.
	Samples int64
	// Width is the video frame width in pixels, or 0 for non-video streams.
	Width int
	// Height is the video frame height in pixels, or 0 for non-video streams.
	Height int
}

// Frame holds a decoded audio or video frame.
type Frame struct {
	// StreamIndex identifies the stream this frame belongs to.
	StreamIndex int
	// Type is the media kind of the frame (audio or video).
	Type MediaType
	// PTS is the presentation timestamp of the frame.
	PTS time.Duration

	// Samples holds interleaved audio samples converted to float32 and normalized to [-1.0, 1.0].
	// It is valid only until the next NextFrame call that returns a frame with the same StreamIndex,
	// or until Seek is called.
	Samples []float32
	// SampleRate is the audio sampling rate in Hz, or 0 for non-audio frames.
	SampleRate int
	// Channels is the number of interleaved audio channels, or 0 for non-audio frames.
	Channels int

	// Image is the decoded video frame image, or nil for non-video frames.
	// Its pixel data is valid only until the next NextFrame call that returns a frame with the same StreamIndex,
	// or until Seek is called.
	Image image.Image
}

// DecoderOptions configures a Decoder created by NewDecoder or a format package's NewDecoder.
type DecoderOptions struct {
	// StreamEnabled reports whether the given stream should be decoded.
	// If nil, all supported streams are decoded.
	// Streams for which StreamEnabled returns false, as well as streams with unsupported
	// codecs (CodecUnknown), are still reported by Decoder.Streams but are not decoded.
	StreamEnabled func(StreamInfo) bool
}

// Decoder decodes media streams into audio and video frames.
type Decoder interface {
	// Streams returns metadata for all streams in the container.
	// The returned slice is a copy safe for callers to mutate.
	Streams() []StreamInfo

	// NextFrame decodes and returns the next frame from any enabled stream.
	// It returns io.EOF when no more frames remain.
	NextFrame() (Frame, error)

	// Seek positions the decoder at ts.
	// For audio-only decoders, Seek positions sample-accurately at ts.
	// For containers with keyframe-based video streams, Seek positions at the nearest
	// keyframe at or before ts (PTS <= ts) and resumes decoding from there.
	Seek(ts time.Duration) error
}

type formatEntry struct {
	name  string
	magic string
	open  func(io.Reader, *DecoderOptions) (Decoder, error)
}

var (
	formatsMu sync.RWMutex
	formats   []formatEntry
)

// RegisterFormat registers a media format for use by NewDecoder.
// A '?' byte in magic matches any single byte.
func RegisterFormat(name, magic string, open func(io.Reader, *DecoderOptions) (Decoder, error)) {
	formatsMu.Lock()
	defer formatsMu.Unlock()
	formats = append(formats, formatEntry{
		name:  name,
		magic: magic,
		open:  open,
	})
}

func snapshotFormats() ([]formatEntry, int) {
	formatsMu.RLock()
	defer formatsMu.RUnlock()
	if len(formats) == 0 {
		return nil, 0
	}
	out := make([]formatEntry, len(formats))
	copy(out, formats)
	var maxMagic int
	for _, f := range out {
		if len(f.magic) > maxMagic {
			maxMagic = len(f.magic)
		}
	}
	return out, maxMagic
}

func matchMagic(magic string, b []byte) bool {
	if len(magic) > len(b) {
		return false
	}
	for i := range len(magic) {
		if magic[i] != '?' && magic[i] != b[i] {
			return false
		}
	}
	return true
}

func matchFormat(entries []formatEntry, header []byte) (formatEntry, bool) {
	for _, e := range entries {
		if matchMagic(e.magic, header) {
			return e, true
		}
	}
	return formatEntry{}, false
}

func readPeek(r io.Reader, buf []byte) (int, error) {
	if len(buf) == 0 {
		return 0, nil
	}
	n, err := io.ReadFull(r, buf)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return n, nil
	}
	return n, err
}

// NewDecoder sniffs r to identify a registered format and returns a Decoder and format name.
// If r implements io.ReadSeeker, seekability is preserved for the returned Decoder.
// If opts is nil, all supported streams are decoded.
func NewDecoder(r io.Reader, opts *DecoderOptions) (Decoder, string, error) {
	if r == nil {
		return nil, "", errors.New("media: nil reader")
	}

	registered, maxMagic := snapshotFormats()
	if len(registered) == 0 {
		return nil, "", ErrFormat
	}

	buf := make([]byte, maxMagic)
	if rs, ok := r.(io.ReadSeeker); ok {
		origPos, err := rs.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, "", err
		}
		n, err := readPeek(rs, buf)
		if err != nil {
			return nil, "", err
		}
		if _, err := rs.Seek(origPos, io.SeekStart); err != nil {
			return nil, "", err
		}
		entry, matched := matchFormat(registered, buf[:n])
		if !matched {
			return nil, "", ErrFormat
		}
		d, err := entry.open(rs, opts)
		if err != nil {
			return nil, "", err
		}
		return d, entry.name, nil
	}

	n, err := readPeek(r, buf)
	if err != nil {
		return nil, "", err
	}
	entry, matched := matchFormat(registered, buf[:n])
	if !matched {
		return nil, "", ErrFormat
	}
	d, err := entry.open(io.MultiReader(bytes.NewReader(buf[:n]), r), opts)
	if err != nil {
		return nil, "", err
	}
	return d, entry.name, nil
}
