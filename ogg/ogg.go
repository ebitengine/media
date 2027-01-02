// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package ogg

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/ebitengine/media"
	internalogg "github.com/ebitengine/media/internal/ogg"
	"github.com/ebitengine/media/internal/opus"
	"github.com/ebitengine/media/internal/vorbis"
)

const (
	opusSampleRate = 48000
	opusPreRoll    = 3840 // 80 ms at 48 kHz (RFC 7845 Section 4.6)
)

func init() {
	media.RegisterFormat("ogg", "OggS", NewDecoder)
}

type codecDecoder interface {
	Decode(pkt []byte) ([]float32, error)
	Reset()
}

type decoder struct {
	oggReader       *internalogg.Reader
	codec           codecDecoder
	stream          media.StreamInfo
	serial          uint32
	seekable        bool
	dataStartOffset int64
	totalGranules   int64
	preSkip         int64
	preRoll         int64
	rawPos          int64
	pendingTrim     int64
	eof             bool
	disabled        bool
}

// NewDecoder returns a media.Decoder for an Ogg stream.
func NewDecoder(r io.Reader, opts *media.DecoderOptions) (media.Decoder, error) {
	if r == nil {
		return nil, errors.New("ogg: nil reader")
	}

	_, seekable := r.(io.ReadSeeker)
	oggReader, err := internalogg.NewReader(r)
	if err != nil {
		return nil, err
	}

	bosPkt, err := oggReader.NextPacket()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, io.ErrUnexpectedEOF
		}
		return nil, err
	}
	if !bosPkt.BOS {
		return nil, errors.New("ogg: first packet is not a beginning-of-stream page")
	}

	switch {
	case isVorbisIDHeader(bosPkt.Data):
		return newVorbisDecoder(oggReader, bosPkt, seekable, opts)
	case isOpusIDHeader(bosPkt.Data):
		return newOpusDecoder(oggReader, bosPkt, seekable, opts)
	default:
		return nil, errors.New("ogg: unsupported codec in beginning-of-stream packet")
	}
}

func isVorbisIDHeader(pkt []byte) bool {
	return len(pkt) >= 7 && pkt[0] == 1 && string(pkt[1:7]) == "vorbis"
}

func isOpusIDHeader(pkt []byte) bool {
	return len(pkt) >= 8 && string(pkt[:8]) == "OpusHead"
}

func newVorbisDecoder(oggReader *internalogg.Reader, bosPkt internalogg.Packet, seekable bool, opts *media.DecoderOptions) (*decoder, error) {
	if bosPkt.EOS {
		return nil, errors.New("ogg: unexpected end of stream in vorbis identification header")
	}

	serial := bosPkt.Serial
	idHeader := append([]byte(nil), bosPkt.Data...)

	commentPkt, err := nextPacketForSerial(oggReader, serial)
	if err != nil {
		return nil, fmt.Errorf("ogg: reading vorbis comment header: %w", err)
	}
	if commentPkt.EOS {
		return nil, errors.New("ogg: unexpected end of stream in vorbis comment header")
	}
	commentHeader := append([]byte(nil), commentPkt.Data...)

	setupPkt, err := nextPacketForSerial(oggReader, serial)
	if err != nil {
		return nil, fmt.Errorf("ogg: reading vorbis setup header: %w", err)
	}
	setupHeader := append([]byte(nil), setupPkt.Data...)

	vorbisDec, err := vorbis.NewDecoder(idHeader, commentHeader, setupHeader)
	if err != nil {
		return nil, err
	}

	// Per Vorbis I Appendix A.2, the setup header ends on a page boundary,
	// so audio packets begin at the current page offset.
	dataStartOffset := oggReader.Offset()

	totalGranules := int64(-1)
	samples := int64(-1)
	duration := time.Duration(-1)
	if seekable {
		lastGranule, err := oggReader.LastGranulePosition(serial)
		if err != nil {
			return nil, err
		}
		if lastGranule >= 0 {
			totalGranules = lastGranule
			samples = totalGranules
			duration = samplesToDuration(totalGranules, vorbisDec.SampleRate())
		}
	}

	stream := media.StreamInfo{
		Index:      0,
		Type:       media.MediaTypeAudio,
		Codec:      media.CodecVorbis,
		Duration:   duration,
		SampleRate: vorbisDec.SampleRate(),
		Channels:   vorbisDec.Channels(),
		Samples:    samples,
	}

	if opts != nil && opts.StreamEnabled != nil && !opts.StreamEnabled(stream) {
		return &decoder{
			stream:   stream,
			seekable: seekable,
			eof:      true,
			disabled: true,
		}, nil
	}

	return &decoder{
		oggReader:       oggReader,
		codec:           vorbisDec,
		stream:          stream,
		serial:          serial,
		seekable:        seekable,
		dataStartOffset: dataStartOffset,
		totalGranules:   totalGranules,
		eof:             setupPkt.EOS,
	}, nil
}

func newOpusDecoder(oggReader *internalogg.Reader, bosPkt internalogg.Packet, seekable bool, opts *media.DecoderOptions) (*decoder, error) {
	if bosPkt.EOS {
		return nil, errors.New("ogg: unexpected end of stream in opus identification header")
	}

	head, err := opus.ParseHead(bosPkt.Data)
	if err != nil {
		return nil, err
	}

	serial := bosPkt.Serial
	tagsPkt, err := nextPacketForSerial(oggReader, serial)
	if err != nil {
		return nil, fmt.Errorf("ogg: reading opus tags header: %w", err)
	}
	if err := opus.ValidateTags(tagsPkt.Data); err != nil {
		return nil, err
	}

	// Per RFC 7845 Section 3, OpusTags ends on a page boundary,
	// so audio packets begin at the current page offset.
	dataStartOffset := oggReader.Offset()

	preSkip := int64(head.PreSkip)
	totalGranules := int64(-1)
	samples := int64(-1)
	duration := time.Duration(-1)
	if seekable {
		lastGranule, err := oggReader.LastGranulePosition(serial)
		if err != nil {
			return nil, err
		}
		if lastGranule >= 0 {
			totalGranules = lastGranule
			samples = max(int64(0), lastGranule-preSkip)
			duration = samplesToDuration(samples, opusSampleRate)
		}
	}

	stream := media.StreamInfo{
		Index:      0,
		Type:       media.MediaTypeAudio,
		Codec:      media.CodecOpus,
		Duration:   duration,
		SampleRate: opusSampleRate,
		Channels:   head.Channels,
		Samples:    samples,
	}

	if opts != nil && opts.StreamEnabled != nil && !opts.StreamEnabled(stream) {
		return &decoder{
			stream:   stream,
			seekable: seekable,
			eof:      true,
			disabled: true,
		}, nil
	}

	opusDec, err := opus.NewDecoderFromHead(head)
	if err != nil {
		return nil, err
	}

	return &decoder{
		oggReader:       oggReader,
		codec:           opusDec,
		stream:          stream,
		serial:          serial,
		seekable:        seekable,
		dataStartOffset: dataStartOffset,
		totalGranules:   totalGranules,
		preSkip:         preSkip,
		preRoll:         opusPreRoll,
		pendingTrim:     preSkip,
		eof:             tagsPkt.EOS,
	}, nil
}

func nextPacketForSerial(r *internalogg.Reader, serial uint32) (internalogg.Packet, error) {
	for {
		pkt, err := r.NextPacket()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return internalogg.Packet{}, io.ErrUnexpectedEOF
			}
			return internalogg.Packet{}, err
		}
		if pkt.Serial == serial {
			return pkt, nil
		}
	}
}

func samplesToDuration(samples int64, sampleRate int) time.Duration {
	sr := int64(sampleRate)
	sec := samples / sr
	rem := samples % sr
	return time.Duration(sec)*time.Second + time.Duration((rem*int64(time.Second)+sr/2)/sr)
}

func durationToSamples(ts time.Duration, sampleRate int) int64 {
	sr := int64(sampleRate)
	sec := int64(ts / time.Second)
	rem := int64(ts % time.Second)
	return sec*sr + (rem*sr+int64(time.Second)/2)/int64(time.Second)
}

func (d *decoder) Streams() []media.StreamInfo {
	return []media.StreamInfo{d.stream}
}

func (d *decoder) NextFrame() (media.Frame, error) {
	if d.eof {
		return media.Frame{}, io.EOF
	}

	channels := d.stream.Channels
	for {
		pkt, err := d.oggReader.NextPacket()
		if err != nil {
			if errors.Is(err, io.EOF) {
				d.eof = true
				return media.Frame{}, io.EOF
			}
			return media.Frame{}, err
		}
		if pkt.Serial != d.serial {
			continue
		}

		samples, err := d.codec.Decode(pkt.Data)
		if err != nil {
			return media.Frame{}, err
		}
		if pkt.EOS {
			d.eof = true
		}

		numFrames := int64(len(samples) / channels)
		if numFrames == 0 {
			if d.eof {
				return media.Frame{}, io.EOF
			}
			continue
		}

		// Apply EOS granule trimming so emitted PCM frames match the EOS granule position.
		if pkt.EOS && pkt.GranulePosition >= 0 {
			if d.rawPos >= pkt.GranulePosition {
				return media.Frame{}, io.EOF
			}
			if d.rawPos+numFrames > pkt.GranulePosition {
				keep := pkt.GranulePosition - d.rawPos
				samples = samples[:int(keep)*channels]
				numFrames = keep
			}
		}

		// Discard leading frames for initial PreSkip or sample-accurate seek pre-roll.
		if d.pendingTrim > 0 {
			if d.pendingTrim >= numFrames {
				d.rawPos += numFrames
				d.pendingTrim -= numFrames
				if d.eof {
					return media.Frame{}, io.EOF
				}
				continue
			}
			skip := d.pendingTrim
			samples = samples[int(skip)*channels:]
			numFrames -= skip
			d.rawPos += skip
			d.pendingTrim = 0
		}

		frameStartPos := d.rawPos
		d.rawPos += numFrames

		return media.Frame{
			StreamIndex: 0,
			Type:        media.MediaTypeAudio,
			PTS:         samplesToDuration(frameStartPos-d.preSkip, d.stream.SampleRate),
			Samples:     samples,
			SampleRate:  d.stream.SampleRate,
			Channels:    channels,
		}, nil
	}
}

func (d *decoder) Seek(ts time.Duration) error {
	if !d.seekable {
		return media.ErrSeekNotSupported
	}
	if d.disabled {
		return nil
	}

	var targetPlayable int64
	if ts > 0 {
		targetPlayable = durationToSamples(ts, d.stream.SampleRate)
	}
	if d.totalGranules >= 0 {
		totalPlayable := max(int64(0), d.totalGranules-d.preSkip)
		if ts >= d.stream.Duration || targetPlayable >= totalPlayable {
			d.eof = true
			d.rawPos = d.totalGranules
			d.pendingTrim = 0
			return nil
		}
	}

	targetGranule := targetPlayable + d.preSkip
	if targetPlayable == 0 {
		if err := d.oggReader.ResetToOffset(d.dataStartOffset); err != nil {
			return err
		}
		d.codec.Reset()
		d.rawPos = 0
		d.pendingTrim = d.preSkip
		d.eof = false
		return nil
	}

	seekGranule := targetGranule - d.preRoll
	if seekGranule <= 0 {
		if err := d.oggReader.ResetToOffset(d.dataStartOffset); err != nil {
			return err
		}
		d.codec.Reset()
		d.rawPos = 0
		d.pendingTrim = targetGranule
		d.eof = false
		return nil
	}

	bestGranule, err := d.oggReader.SeekGranule(d.serial, seekGranule, d.dataStartOffset)
	if err != nil {
		return err
	}
	d.codec.Reset()

	if bestGranule < 0 {
		d.rawPos = 0
		d.pendingTrim = targetGranule
		d.eof = false
		return nil
	}

	// Consume packets through the final packet on the page ending at bestGranule
	// to prime codec state at exact granule position bestGranule.
	for {
		pkt, err := d.oggReader.NextPacket()
		if err != nil {
			if errors.Is(err, io.EOF) {
				d.rawPos = bestGranule
				d.pendingTrim = 0
				d.eof = true
				return nil
			}
			return err
		}
		if pkt.Serial != d.serial {
			continue
		}
		if _, err := d.codec.Decode(pkt.Data); err != nil {
			return err
		}
		if pkt.GranulePosition == bestGranule {
			d.rawPos = bestGranule
			d.pendingTrim = targetGranule - bestGranule
			d.eof = pkt.EOS
			return nil
		}
		if pkt.GranulePosition > bestGranule {
			// Fallback if the target page contained only a discarded continuation packet.
			if err := d.oggReader.ResetToOffset(d.dataStartOffset); err != nil {
				return err
			}
			d.codec.Reset()
			d.rawPos = 0
			d.pendingTrim = targetGranule
			d.eof = false
			return nil
		}
	}
}
