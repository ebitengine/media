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

	"github.com/ebitengine/media/codec"
)

var (
	// ErrFormat indicates that input did not match any registered container format.
	ErrFormat = errors.New("media: unknown container format")
	// ErrCodec indicates that a stream's codec has no registered decoder.
	ErrCodec = errors.New("media: unknown codec")
	// ErrSeekNotSupported indicates that a demuxer cannot seek its underlying input.
	ErrSeekNotSupported = errors.New("media: seek not supported")
)

// MediaType classifies a media stream.
type MediaType int

const (
	MediaTypeUnknown MediaType = iota
	MediaTypeAudio
	MediaTypeVideo
)

// StreamInfo describes a single stream within a container.
type StreamInfo struct {
	// Index is the zero-based stream index within the container.
	Index int
	// Type is the media kind of the stream (audio or video).
	Type MediaType
	// Codec identifies the encoding of the stream.
	Codec codec.ID
	// Duration is the total duration of the stream, or 0 if unknown.
	Duration time.Duration
	// SampleRate is the audio sampling rate in Hz, or 0 for non-audio streams.
	SampleRate int
	// Channels is the number of audio channels, or 0 for non-audio streams.
	Channels int
	// Width is the video frame width in pixels, or 0 for non-video streams.
	Width int
	// Height is the video frame height in pixels, or 0 for non-video streams.
	Height int
	// ExtraData holds codec-specific initialization data from the container, if any.
	ExtraData []byte
}

// Packet holds an encoded chunk of media data from a demuxer.
type Packet struct {
	// StreamIndex identifies the stream this packet belongs to.
	StreamIndex int
	// Data holds the raw encoded payload. It is valid only until the next NextPacket or Seek call.
	Data []byte
	// PTS is the presentation timestamp of the packet.
	PTS time.Duration
	// DTS is the decoding timestamp of the packet.
	DTS time.Duration
	// Duration is the playback duration of the packet, or 0 if unknown.
	Duration time.Duration
	// IsKeyframe reports whether decoding can begin at this packet without prior packets.
	IsKeyframe bool
}

// AudioFrame holds decoded, interleaved PCM samples.
type AudioFrame struct {
	// Samples holds interleaved samples converted to float32 and normalized to [-1.0, 1.0],
	// regardless of the codec's native sample format.
	// It is valid only until the next Decode or Reset call.
	Samples []float32
	// SampleRate is the audio sampling rate in Hz.
	SampleRate int
	// Channels is the number of interleaved audio channels.
	Channels int
	// PTS is the presentation timestamp of the first sample frame.
	PTS time.Duration
}

// VideoFrame holds a decoded video image and its presentation timestamp.
type VideoFrame struct {
	// Image is the decoded video frame image. The concrete image.Image type depends on the codec.
	Image image.Image
	// PTS is the presentation timestamp of the frame.
	PTS time.Duration
}

// Demuxer reads elementary stream packets from a media container.
type Demuxer interface {
	Streams() []StreamInfo
	NextPacket() (Packet, error)
	Seek(streamIndex int, ts time.Duration) error
}

// AudioDecoder decodes audio packets into PCM audio frames.
type AudioDecoder interface {
	Decode(pkt Packet) (AudioFrame, error)
	Reset()
}

// VideoDecoder decodes video packets into video frames.
type VideoDecoder interface {
	Decode(pkt Packet) (VideoFrame, error)
	Reset()
}

type formatEntry struct {
	name  string
	magic string
	open  func(io.Reader) (Demuxer, error)
}

var (
	formatsMu       sync.RWMutex
	formats         []formatEntry
	audioDecodersMu sync.RWMutex
	audioDecoders   = map[codec.ID]func(*StreamInfo) (AudioDecoder, error){}
	videoDecodersMu sync.RWMutex
	videoDecoders   = map[codec.ID]func(*StreamInfo) (VideoDecoder, error){}
)

// RegisterFormat registers a container format for use by NewDemuxer.
// A '?' byte in magic matches any single byte.
func RegisterFormat(name, magic string, open func(io.Reader) (Demuxer, error)) {
	formatsMu.Lock()
	defer formatsMu.Unlock()
	formats = append(formats, formatEntry{
		name:  name,
		magic: magic,
		open:  open,
	})
}

// RegisterAudioDecoder registers an audio decoder factory for id.
func RegisterAudioDecoder(id codec.ID, fn func(*StreamInfo) (AudioDecoder, error)) {
	audioDecodersMu.Lock()
	defer audioDecodersMu.Unlock()
	audioDecoders[id] = fn
}

// RegisterVideoDecoder registers a video decoder factory for id.
func RegisterVideoDecoder(id codec.ID, fn func(*StreamInfo) (VideoDecoder, error)) {
	videoDecodersMu.Lock()
	defer videoDecodersMu.Unlock()
	videoDecoders[id] = fn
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

func lookupAudioDecoder(id codec.ID) (func(*StreamInfo) (AudioDecoder, error), bool) {
	audioDecodersMu.RLock()
	defer audioDecodersMu.RUnlock()
	fn, ok := audioDecoders[id]
	return fn, ok
}

func lookupVideoDecoder(id codec.ID) (func(*StreamInfo) (VideoDecoder, error), bool) {
	videoDecodersMu.RLock()
	defer videoDecodersMu.RUnlock()
	fn, ok := videoDecoders[id]
	return fn, ok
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

// NewDemuxer sniffs r to identify a registered container format and returns a Demuxer and format name.
// If r implements io.ReadSeeker, seekability is preserved for the returned Demuxer.
func NewDemuxer(r io.Reader) (Demuxer, string, error) {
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
		d, err := entry.open(rs)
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
	d, err := entry.open(io.MultiReader(bytes.NewReader(buf[:n]), r))
	if err != nil {
		return nil, "", err
	}
	return d, entry.name, nil
}

// NewAudioDecoder creates an AudioDecoder for the codec specified by info.
func NewAudioDecoder(info *StreamInfo) (AudioDecoder, error) {
	if info == nil {
		return nil, errors.New("media: nil stream info")
	}
	fn, ok := lookupAudioDecoder(info.Codec)
	if !ok {
		return nil, ErrCodec
	}
	return fn(info)
}

// NewVideoDecoder creates a VideoDecoder for the codec specified by info.
func NewVideoDecoder(info *StreamInfo) (VideoDecoder, error) {
	if info == nil {
		return nil, errors.New("media: nil stream info")
	}
	fn, ok := lookupVideoDecoder(info.Codec)
	if !ok {
		return nil, ErrCodec
	}
	return fn(info)
}
