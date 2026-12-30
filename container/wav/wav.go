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
	"github.com/ebitengine/media/codec"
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
	media.RegisterFormat("wav", "RIFF????WAVE", NewDemuxer)
}

type demuxer struct {
	r           io.Reader
	rs          io.ReadSeeker
	stream      media.StreamInfo
	blockAlign  int
	dataOffset  int64
	dataSize    int64
	totalFrames int64
	pos         int64
	framePos    int64
	buf         []byte
}

// NewDemuxer returns a media.Demuxer for a WAV stream.
func NewDemuxer(r io.Reader) (media.Demuxer, error) {
	if r == nil {
		return nil, errors.New("wav: nil reader")
	}

	var baseOffset int64
	rs, isSeeker := r.(io.ReadSeeker)
	if isSeeker {
		var err error
		baseOffset, err = rs.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, err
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
		codecID    codec.ID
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
			codecID, channels, sampleRate, blockAlign, err = parseFmtChunk(fmtBuf)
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

	totalFrames := dataSize / int64(blockAlign)
	stream := media.StreamInfo{
		Index:      0,
		Type:       media.MediaTypeAudio,
		Codec:      codecID,
		Duration:   framesToDuration(totalFrames, sampleRate),
		SampleRate: sampleRate,
		Channels:   channels,
	}

	return &demuxer{
		r:           r,
		rs:          rs,
		stream:      stream,
		blockAlign:  blockAlign,
		dataOffset:  dataOffset,
		dataSize:    dataSize,
		totalFrames: totalFrames,
		buf:         make([]byte, packetFrames*blockAlign),
	}, nil
}

func parseFmtChunk(b []byte) (codec.ID, int, int, int, error) {
	audioFormat := binary.LittleEndian.Uint16(b[0:2])
	channels := int(binary.LittleEndian.Uint16(b[2:4]))
	rawSampleRate := binary.LittleEndian.Uint32(b[4:8])
	blockAlign := int(binary.LittleEndian.Uint16(b[12:14]))
	bitsPerSample := int(binary.LittleEndian.Uint16(b[14:16]))

	if channels <= 0 || channels > maxChannels {
		return "", 0, 0, 0, fmt.Errorf("wav: invalid channel count %d", channels)
	}
	if rawSampleRate == 0 || rawSampleRate > maxSampleRate {
		return "", 0, 0, 0, fmt.Errorf("wav: invalid sample rate %d", rawSampleRate)
	}
	sampleRate := int(rawSampleRate)
	if blockAlign <= 0 {
		return "", 0, 0, 0, fmt.Errorf("wav: invalid block align %d", blockAlign)
	}

	var codecID codec.ID
	var err error
	switch audioFormat {
	case formatPCM:
		codecID, err = pcmCodecID(bitsPerSample)
	case formatIEEEFloat:
		codecID, err = floatCodecID(bitsPerSample)
	case formatExtensible:
		if len(b) < 40 {
			return "", 0, 0, 0, fmt.Errorf("wav: extensible fmt chunk too small: %d", len(b))
		}
		cbSize := binary.LittleEndian.Uint16(b[16:18])
		if cbSize < 22 {
			return "", 0, 0, 0, fmt.Errorf("wav: invalid extensible cbSize %d", cbSize)
		}
		validBits := int(binary.LittleEndian.Uint16(b[18:20]))
		if validBits > bitsPerSample {
			return "", 0, 0, 0, fmt.Errorf("wav: valid bits per sample %d exceeds bits per sample %d", validBits, bitsPerSample)
		}
		var subFormat [16]byte
		copy(subFormat[:], b[24:40])
		switch subFormat {
		case subformatPCM:
			codecID, err = pcmCodecID(bitsPerSample)
		case subformatIEEEFloat:
			codecID, err = floatCodecID(bitsPerSample)
		default:
			return "", 0, 0, 0, fmt.Errorf("wav: unsupported extensible subformat %x", subFormat)
		}
	default:
		return "", 0, 0, 0, fmt.Errorf("wav: unsupported audio format %d", audioFormat)
	}
	if err != nil {
		return "", 0, 0, 0, err
	}

	expectedBlockAlign := channels * (bitsPerSample / 8)
	if blockAlign != expectedBlockAlign {
		return "", 0, 0, 0, fmt.Errorf("wav: block align %d does not match %d channels * %d bytes", blockAlign, channels, bitsPerSample/8)
	}

	return codecID, channels, sampleRate, blockAlign, nil
}

func pcmCodecID(bitsPerSample int) (codec.ID, error) {
	switch bitsPerSample {
	case 8:
		return codec.PCM_U8, nil
	case 16:
		return codec.PCM_S16LE, nil
	case 24:
		return codec.PCM_S24LE, nil
	case 32:
		return codec.PCM_S32LE, nil
	default:
		return "", fmt.Errorf("wav: unsupported PCM bit depth %d", bitsPerSample)
	}
}

func floatCodecID(bitsPerSample int) (codec.ID, error) {
	switch bitsPerSample {
	case 32:
		return codec.PCM_F32LE, nil
	case 64:
		return codec.PCM_F64LE, nil
	default:
		return "", fmt.Errorf("wav: unsupported IEEE float bit depth %d", bitsPerSample)
	}
}

func framesToDuration(frames int64, sampleRate int) time.Duration {
	sr := int64(sampleRate)
	sec := frames / sr
	rem := frames % sr
	return time.Duration(sec)*time.Second + time.Duration(rem)*time.Second/time.Duration(sr)
}

func durationToFrames(ts time.Duration, sampleRate int) int64 {
	sr := int64(sampleRate)
	sec := int64(ts / time.Second)
	rem := int64(ts % time.Second)
	return sec*sr + rem*sr/int64(time.Second)
}

func (d *demuxer) Streams() []media.StreamInfo {
	s := d.stream
	if s.ExtraData != nil {
		s.ExtraData = append([]byte(nil), s.ExtraData...)
	}
	return []media.StreamInfo{s}
}

func (d *demuxer) NextPacket() (media.Packet, error) {
	remFrames := (d.dataSize - d.pos) / int64(d.blockAlign)
	if remFrames <= 0 {
		return media.Packet{}, io.EOF
	}

	frames := min(remFrames, packetFrames)
	byteCount := int(frames) * d.blockAlign
	n, err := io.ReadFull(d.r, d.buf[:byteCount])
	if err != nil {
		if errors.Is(err, io.EOF) {
			return media.Packet{}, io.ErrUnexpectedEOF
		}
		return media.Packet{}, err
	}

	pts := framesToDuration(d.framePos, d.stream.SampleRate)
	dur := framesToDuration(frames, d.stream.SampleRate)
	d.pos += int64(n)
	d.framePos += frames

	return media.Packet{
		StreamIndex: 0,
		Data:        d.buf[:byteCount],
		PTS:         pts,
		DTS:         pts,
		Duration:    dur,
		IsKeyframe:  true,
	}, nil
}

func (d *demuxer) Seek(streamIndex int, ts time.Duration) error {
	if streamIndex != 0 {
		return fmt.Errorf("wav: invalid stream index %d", streamIndex)
	}
	if d.rs == nil {
		return media.ErrSeekNotSupported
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
