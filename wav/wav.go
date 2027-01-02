// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package wav

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/ebitengine/media"
	"github.com/ebitengine/media/internal/pcm"
	"github.com/ebitengine/media/internal/riff"
)

const (
	formatPCM        = 1
	formatIEEEFloat  = 3
	formatExtensible = 0xFFFE

	packetFrames    = 1024
	maxFmtChunkSize = 1 << 20
	maxChannels     = 256
	maxSampleRate   = 1 << 24
)

var (
	subformatPCM = [16]byte{
		0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x10, 0x00,
		0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71,
	}
	subformatIEEEFloat = [16]byte{
		0x03, 0x00, 0x00, 0x00, 0x00, 0x00, 0x10, 0x00,
		0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71,
	}
)

func init() {
	media.RegisterFormat("wav", "RIFF????WAVE", NewDecoder)
}

type decoder struct {
	r           io.Reader
	rs          io.ReadSeeker
	pcm         *pcm.Decoder
	stream      media.StreamInfo
	blockAlign  int
	dataOffset  int64
	dataSize    int64
	totalFrames int64
	pos         int64
	framePos    int64
	buf         []byte
	pendingLen  int
	pendingErr  error
	eof         bool
	disabled    bool
}

// NewDecoder returns a media.Decoder for a WAV stream.
func NewDecoder(r io.Reader, opts *media.DecoderOptions) (media.Decoder, error) {
	if r == nil {
		return nil, errors.New("wav: nil reader")
	}

	var baseOffset int64
	rs, isSeeker := r.(io.ReadSeeker)
	if isSeeker {
		if off, err := rs.Seek(0, io.SeekCurrent); err == nil {
			baseOffset = off
		}
	}

	rr, err := riff.NewReader(r)
	if err != nil {
		return nil, err
	}
	if rr.FormType() != [4]byte{'W', 'A', 'V', 'E'} {
		return nil, fmt.Errorf("wav: unexpected RIFF form type %q", rr.FormType())
	}

	var (
		hasFmt     bool
		hasData    bool
		pcmFormat  pcm.Format
		channels   int
		sampleRate int
		blockAlign int
		dataOffset int64
		dataSize   int64
	)

	for {
		chunk, err := rr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}

		switch chunk.ID {
		case [4]byte{'f', 'm', 't', ' '}:
			if chunk.Size < 16 || chunk.Size > maxFmtChunkSize {
				return nil, fmt.Errorf("wav: invalid fmt chunk size %d", chunk.Size)
			}
			fmtBuf := make([]byte, chunk.Size)
			if _, err := io.ReadFull(rr, fmtBuf); err != nil {
				if errors.Is(err, io.EOF) {
					return nil, io.ErrUnexpectedEOF
				}
				return nil, err
			}
			pcmFormat, channels, sampleRate, blockAlign, err = parseFmtChunk(fmtBuf)
			if err != nil {
				return nil, err
			}
			hasFmt = true
		case [4]byte{'d', 'a', 't', 'a'}:
			dataOffset = baseOffset + rr.Offset()
			dataSize = int64(chunk.Size)
			hasData = true
			if !hasFmt && !isSeeker {
				return nil, errors.New("wav: data chunk precedes fmt chunk on non-seekable reader")
			}
		}

		if hasFmt && hasData {
			break
		}
	}

	if !hasFmt {
		return nil, errors.New("wav: missing fmt chunk")
	}
	if !hasData {
		return nil, errors.New("wav: missing data chunk")
	}

	// If fmt appeared after data on a seekable stream, rewind to the start of data.
	if isSeeker && baseOffset+rr.Offset() != dataOffset {
		if _, err := rs.Seek(dataOffset, io.SeekStart); err != nil {
			return nil, err
		}
	}

	if riff.IsPlaceholderSize(uint32(dataSize)) {
		resolved := false
		if isSeeker {
			if cur, err := rs.Seek(0, io.SeekCurrent); err == nil {
				if end, err := rs.Seek(0, io.SeekEnd); err == nil {
					if _, err := rs.Seek(cur, io.SeekStart); err != nil {
						return nil, err
					}
					if end >= cur {
						dataSize = end - cur
						resolved = true
					}
				}
			}
		}
		if !resolved {
			dataSize = -1
			rs = nil
		}
	}

	var totalFrames int64
	samples := int64(-1)
	duration := time.Duration(-1)
	if dataSize >= 0 {
		totalFrames = dataSize / int64(blockAlign)
		samples = totalFrames
		duration = framesToDuration(totalFrames, sampleRate)
	}
	stream := media.StreamInfo{
		Index:      0,
		Type:       media.MediaTypeAudio,
		Codec:      media.CodecPCM,
		Duration:   duration,
		SampleRate: sampleRate,
		Channels:   channels,
		Samples:    samples,
	}

	if opts != nil && opts.StreamEnabled != nil && !opts.StreamEnabled(stream) {
		return &decoder{
			rs:       rs,
			stream:   stream,
			disabled: true,
		}, nil
	}

	pcmDec, err := pcm.NewDecoder(pcmFormat, channels)
	if err != nil {
		return nil, err
	}

	return &decoder{
		r:           r,
		rs:          rs,
		pcm:         pcmDec,
		stream:      stream,
		blockAlign:  blockAlign,
		dataOffset:  dataOffset,
		dataSize:    dataSize,
		totalFrames: totalFrames,
		buf:         make([]byte, packetFrames*blockAlign),
	}, nil
}

func parseFmtChunk(b []byte) (pcm.Format, int, int, int, error) {
	audioFormat := binary.LittleEndian.Uint16(b[0:2])
	channels := int(binary.LittleEndian.Uint16(b[2:4]))
	rawSampleRate := binary.LittleEndian.Uint32(b[4:8])
	blockAlign := int(binary.LittleEndian.Uint16(b[12:14]))
	bitsPerSample := int(binary.LittleEndian.Uint16(b[14:16]))

	if channels <= 0 || channels > maxChannels {
		return pcm.FormatUnknown, 0, 0, 0, fmt.Errorf("wav: invalid channel count %d", channels)
	}
	if rawSampleRate == 0 || rawSampleRate > maxSampleRate {
		return pcm.FormatUnknown, 0, 0, 0, fmt.Errorf("wav: invalid sample rate %d", rawSampleRate)
	}
	sampleRate := int(rawSampleRate)
	if blockAlign <= 0 {
		return pcm.FormatUnknown, 0, 0, 0, fmt.Errorf("wav: invalid block align %d", blockAlign)
	}

	var format pcm.Format
	var err error
	switch audioFormat {
	case formatPCM:
		format, err = pcmFormatFromBits(bitsPerSample)
	case formatIEEEFloat:
		format, err = floatFormatFromBits(bitsPerSample)
	case formatExtensible:
		if len(b) < 40 {
			return pcm.FormatUnknown, 0, 0, 0, fmt.Errorf("wav: extensible fmt chunk too small: %d", len(b))
		}
		cbSize := binary.LittleEndian.Uint16(b[16:18])
		if cbSize < 22 || 18+int(cbSize) > len(b) {
			return pcm.FormatUnknown, 0, 0, 0, fmt.Errorf("wav: invalid extensible cbSize %d", cbSize)
		}
		validBits := int(binary.LittleEndian.Uint16(b[18:20]))
		if validBits > bitsPerSample {
			return pcm.FormatUnknown, 0, 0, 0, fmt.Errorf("wav: valid bits per sample %d exceeds bits per sample %d", validBits, bitsPerSample)
		}
		var subFormat [16]byte
		copy(subFormat[:], b[24:40])
		switch subFormat {
		case subformatPCM:
			format, err = pcmFormatFromBits(bitsPerSample)
		case subformatIEEEFloat:
			format, err = floatFormatFromBits(bitsPerSample)
		default:
			return pcm.FormatUnknown, 0, 0, 0, fmt.Errorf("wav: unsupported extensible subformat %x", subFormat)
		}
	default:
		return pcm.FormatUnknown, 0, 0, 0, fmt.Errorf("wav: unsupported audio format %d", audioFormat)
	}
	if err != nil {
		return pcm.FormatUnknown, 0, 0, 0, err
	}

	expectedBlockAlign := channels * (bitsPerSample / 8)
	if blockAlign != expectedBlockAlign {
		return pcm.FormatUnknown, 0, 0, 0, fmt.Errorf("wav: block align %d does not match %d channels * %d bytes", blockAlign, channels, bitsPerSample/8)
	}

	return format, channels, sampleRate, blockAlign, nil
}

func pcmFormatFromBits(bitsPerSample int) (pcm.Format, error) {
	switch bitsPerSample {
	case 8:
		return pcm.FormatU8, nil
	case 16:
		return pcm.FormatS16LE, nil
	case 24:
		return pcm.FormatS24LE, nil
	case 32:
		return pcm.FormatS32LE, nil
	default:
		return pcm.FormatUnknown, fmt.Errorf("wav: unsupported PCM bit depth %d", bitsPerSample)
	}
}

func floatFormatFromBits(bitsPerSample int) (pcm.Format, error) {
	switch bitsPerSample {
	case 32:
		return pcm.FormatF32LE, nil
	case 64:
		return pcm.FormatF64LE, nil
	default:
		return pcm.FormatUnknown, fmt.Errorf("wav: unsupported IEEE float bit depth %d", bitsPerSample)
	}
}

func framesToDuration(frames int64, sampleRate int) time.Duration {
	sr := int64(sampleRate)
	sec := frames / sr
	rem := frames % sr
	return time.Duration(sec)*time.Second + time.Duration((rem*int64(time.Second)+sr/2)/sr)
}

func durationToFrames(ts time.Duration, sampleRate int) int64 {
	sr := int64(sampleRate)
	sec := int64(ts / time.Second)
	rem := int64(ts % time.Second)
	return sec*sr + (rem*sr+int64(time.Second)/2)/int64(time.Second)
}

func (d *decoder) Streams() []media.StreamInfo {
	return []media.StreamInfo{d.stream}
}

func (d *decoder) NextFrame() (media.Frame, error) {
	if d.disabled {
		return media.Frame{}, io.EOF
	}
	if d.dataSize < 0 {
		return d.nextFrameUnknownLength()
	}

	remFrames := (d.dataSize - d.pos) / int64(d.blockAlign)
	if remFrames <= 0 {
		return media.Frame{}, io.EOF
	}

	frames := min(remFrames, packetFrames)
	byteCount := int(frames) * d.blockAlign
	n, err := io.ReadFull(d.r, d.buf[:byteCount])
	if err != nil {
		if errors.Is(err, io.EOF) {
			return media.Frame{}, io.ErrUnexpectedEOF
		}
		return media.Frame{}, err
	}

	samples, err := d.pcm.Decode(d.buf[:byteCount])
	if err != nil {
		return media.Frame{}, err
	}

	pts := framesToDuration(d.framePos, d.stream.SampleRate)
	d.pos += int64(n)
	d.framePos += frames

	return media.Frame{
		StreamIndex: 0,
		Type:        media.MediaTypeAudio,
		PTS:         pts,
		Samples:     samples,
		SampleRate:  d.stream.SampleRate,
		Channels:    d.stream.Channels,
	}, nil
}

func (d *decoder) nextFrameUnknownLength() (media.Frame, error) {
	if d.pendingErr != nil {
		err := d.pendingErr
		d.pendingErr = nil
		return media.Frame{}, err
	}
	if d.eof {
		return media.Frame{}, io.EOF
	}

	n := d.pendingLen
	d.pendingLen = 0
	var readErr error
	var emptyReads int
	for n < len(d.buf) {
		rn, err := d.r.Read(d.buf[n:])
		n += rn
		if err != nil {
			readErr = err
			break
		}
		if rn == 0 {
			emptyReads++
			if emptyReads >= 100 {
				readErr = io.ErrNoProgress
				break
			}
			continue
		}
		emptyReads = 0
	}

	isEOF := errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF)
	if isEOF {
		d.eof = true
	}

	completeBytes := (n / d.blockAlign) * d.blockAlign
	rem := n - completeBytes
	if completeBytes == 0 {
		if isEOF {
			return media.Frame{}, io.EOF
		}
		d.pendingLen = rem
		return media.Frame{}, readErr
	}

	samples, err := d.pcm.Decode(d.buf[:completeBytes])
	if err != nil {
		return media.Frame{}, err
	}

	if !isEOF && rem > 0 {
		copy(d.buf[:rem], d.buf[completeBytes:n])
		d.pendingLen = rem
	}
	if readErr != nil && !isEOF {
		d.pendingErr = readErr
	}

	frames := int64(completeBytes / d.blockAlign)
	pts := framesToDuration(d.framePos, d.stream.SampleRate)
	d.pos += int64(completeBytes)
	d.framePos += frames

	return media.Frame{
		StreamIndex: 0,
		Type:        media.MediaTypeAudio,
		PTS:         pts,
		Samples:     samples,
		SampleRate:  d.stream.SampleRate,
		Channels:    d.stream.Channels,
	}, nil
}

func (d *decoder) Seek(ts time.Duration) error {
	if d.rs == nil {
		return media.ErrSeekNotSupported
	}
	if d.disabled {
		return nil
	}

	var targetFrame int64
	if ts > 0 {
		targetFrame = min(durationToFrames(ts, d.stream.SampleRate), d.totalFrames)
	}

	targetPos := targetFrame * int64(d.blockAlign)
	if _, err := d.rs.Seek(d.dataOffset+targetPos, io.SeekStart); err != nil {
		return err
	}
	d.pos = targetPos
	d.framePos = targetFrame
	return nil
}
