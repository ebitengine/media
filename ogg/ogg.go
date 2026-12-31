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
	"github.com/ebitengine/media/internal/vorbis"
)

func init() {
	media.RegisterFormat("ogg", "OggS", NewDecoder)
}

type decoder struct {
	oggReader       *internalogg.Reader
	vorbisDec       *vorbis.Decoder
	stream          media.StreamInfo
	serial          uint32
	seekable        bool
	dataStartOffset int64
	totalGranules   int64
	samplePos       int64
	pendingTrim     int64
	eof             bool
}

// NewDecoder returns a media.Decoder for an Ogg stream.
func NewDecoder(r io.Reader) (media.Decoder, error) {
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
		return newVorbisDecoder(oggReader, bosPkt, seekable)
	default:
		return nil, errors.New("ogg: unsupported codec in beginning-of-stream packet")
	}
}

func isVorbisIDHeader(pkt []byte) bool {
	return len(pkt) >= 7 && pkt[0] == 1 && string(pkt[1:7]) == "vorbis"
}

func newVorbisDecoder(oggReader *internalogg.Reader, bosPkt internalogg.Packet, seekable bool) (*decoder, error) {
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
	var duration time.Duration
	if seekable {
		lastGranule, err := oggReader.LastGranulePosition(serial)
		if err != nil {
			return nil, err
		}
		if lastGranule >= 0 {
			totalGranules = lastGranule
			duration = samplesToDuration(totalGranules, vorbisDec.SampleRate())
		}
	}

	return &decoder{
		oggReader: oggReader,
		vorbisDec: vorbisDec,
		stream: media.StreamInfo{
			Index:      0,
			Type:       media.MediaTypeAudio,
			Duration:   duration,
			SampleRate: vorbisDec.SampleRate(),
			Channels:   vorbisDec.Channels(),
		},
		serial:          serial,
		seekable:        seekable,
		dataStartOffset: dataStartOffset,
		totalGranules:   totalGranules,
		eof:             setupPkt.EOS,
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
	return time.Duration(sec)*time.Second + time.Duration(rem)*time.Second/time.Duration(sr)
}

func durationToSamples(ts time.Duration, sampleRate int) int64 {
	sr := int64(sampleRate)
	sec := int64(ts / time.Second)
	rem := int64(ts % time.Second)
	return sec*sr + rem*sr/int64(time.Second)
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

		samples, err := d.vorbisDec.Decode(pkt.Data)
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

		// Apply Vorbis I EOS granule trimming so emitted PCM frames match the EOS granule position.
		if pkt.EOS && pkt.GranulePosition >= 0 {
			if d.samplePos >= pkt.GranulePosition {
				return media.Frame{}, io.EOF
			}
			if d.samplePos+numFrames > pkt.GranulePosition {
				keep := pkt.GranulePosition - d.samplePos
				samples = samples[:int(keep)*channels]
				numFrames = keep
			}
		}

		// Discard leading frames when finishing a sample-accurate seek.
		if d.pendingTrim > 0 {
			if d.pendingTrim >= numFrames {
				d.samplePos += numFrames
				d.pendingTrim -= numFrames
				if d.eof {
					return media.Frame{}, io.EOF
				}
				continue
			}
			skip := d.pendingTrim
			samples = samples[int(skip)*channels:]
			numFrames -= skip
			d.samplePos += skip
			d.pendingTrim = 0
		}

		frameStartPos := d.samplePos
		d.samplePos += numFrames

		return media.Frame{
			StreamIndex: 0,
			Type:        media.MediaTypeAudio,
			PTS:         samplesToDuration(frameStartPos, d.stream.SampleRate),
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

	var targetGranule int64
	if ts > 0 {
		targetGranule = durationToSamples(ts, d.stream.SampleRate)
	}
	if d.totalGranules >= 0 && (ts >= d.stream.Duration || targetGranule >= d.totalGranules) {
		d.eof = true
		d.samplePos = d.totalGranules
		d.pendingTrim = 0
		return nil
	}
	if targetGranule == 0 {
		if err := d.oggReader.ResetToOffset(d.dataStartOffset); err != nil {
			return err
		}
		d.vorbisDec.Reset()
		d.samplePos = 0
		d.pendingTrim = 0
		d.eof = false
		return nil
	}

	bestGranule, err := d.oggReader.SeekGranule(d.serial, targetGranule, d.dataStartOffset)
	if err != nil {
		return err
	}
	d.vorbisDec.Reset()

	if bestGranule < 0 {
		d.samplePos = 0
		d.pendingTrim = targetGranule
		d.eof = false
		return nil
	}

	// Consume packets through the final packet on the page ending at bestGranule
	// to prime overlap-add state at exact sample position bestGranule.
	for {
		pkt, err := d.oggReader.NextPacket()
		if err != nil {
			if errors.Is(err, io.EOF) {
				d.samplePos = bestGranule
				d.pendingTrim = 0
				d.eof = true
				return nil
			}
			return err
		}
		if pkt.Serial != d.serial {
			continue
		}
		if _, err := d.vorbisDec.Decode(pkt.Data); err != nil {
			return err
		}
		if pkt.GranulePosition == bestGranule {
			d.samplePos = bestGranule
			d.pendingTrim = targetGranule - bestGranule
			d.eof = pkt.EOS
			return nil
		}
		if pkt.GranulePosition > bestGranule {
			// Fallback if the target page contained only a discarded continuation packet.
			if err := d.oggReader.ResetToOffset(d.dataStartOffset); err != nil {
				return err
			}
			d.vorbisDec.Reset()
			d.samplePos = 0
			d.pendingTrim = targetGranule
			d.eof = false
			return nil
		}
	}
}
