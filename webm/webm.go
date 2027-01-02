// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

// Package webm implements a WebM decoder supporting VP8 video and Vorbis and Opus audio.
package webm

import (
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/ebitengine/media"
	"github.com/ebitengine/media/internal/ebml"
	"github.com/ebitengine/media/internal/opus"
	"github.com/ebitengine/media/internal/vorbis"
	"github.com/ebitengine/media/internal/vp8"
)

const opusSampleRate = 48000

var errInvalidVorbisCodecPrivate = errors.New("webm: invalid vorbis codec private")

func init() {
	media.RegisterFormat("webm", "\x1a\x45\xdf\xa3", NewDecoder)
}

type streamState struct {
	index        int
	trackNumber  uint64
	info         media.StreamInfo
	enabled      bool
	vp8Dec       *vp8.Decoder
	vorbisDec    *vorbis.Decoder
	opusDec      *opus.Decoder
	needKeyframe bool
	preSkip      int64
	preSkipDur   time.Duration
	pendingTrim  int64
}

type decoder struct {
	ebmlReader      *ebml.Reader
	streamInfos     []media.StreamInfo
	streams         []streamState
	trackToStream   map[uint64]int
	enabledCount    int
	firstVideoTrack uint64
}

// NewDecoder returns a media.Decoder for a WebM stream.
func NewDecoder(r io.Reader, opts *media.DecoderOptions) (media.Decoder, error) {
	if r == nil {
		return nil, errors.New("webm: nil reader")
	}

	ebmlReader, err := ebml.NewReader(r)
	if err != nil {
		return nil, err
	}

	tracks := ebmlReader.Tracks()
	duration := ebmlReader.Duration()

	d := &decoder{
		ebmlReader:    ebmlReader,
		streamInfos:   make([]media.StreamInfo, len(tracks)),
		streams:       make([]streamState, len(tracks)),
		trackToStream: make(map[uint64]int, len(tracks)),
	}

	for i, tr := range tracks {
		info := media.StreamInfo{
			Index:    i,
			Duration: duration,
		}

		var (
			vorbisID      []byte
			vorbisComment []byte
			vorbisSetup   []byte
			vorbisPrivErr error
			opusHead      opus.Head
			hasOpusHead   bool
			opusHeadErr   error
		)

		switch tr.CodecID {
		case "V_VP8":
			info.Type = media.MediaTypeVideo
			info.Codec = media.CodecVP8
			info.Width = tr.PixelWidth
			info.Height = tr.PixelHeight
			info.Samples = 0

		case "A_VORBIS":
			info.Type = media.MediaTypeAudio
			info.Codec = media.CodecVorbis
			info.Samples = -1
			info.SampleRate = int(math.Round(tr.SamplingFrequency))
			info.Channels = tr.Channels
			vorbisID, vorbisComment, vorbisSetup, vorbisPrivErr = parseVorbisCodecPrivate(tr.CodecPrivate)
			if vorbisPrivErr == nil {
				if hdr, err := vorbis.ParseIdentificationHeader(vorbisID); err == nil {
					info.SampleRate = hdr.SampleRate
					info.Channels = hdr.Channels
				}
			}

		case "A_OPUS":
			info.Type = media.MediaTypeAudio
			info.Codec = media.CodecOpus
			info.Samples = -1
			info.SampleRate = opusSampleRate
			info.Channels = tr.Channels
			if len(tr.CodecPrivate) > 0 {
				opusHead, opusHeadErr = opus.ParseHead(tr.CodecPrivate)
				if opusHeadErr == nil {
					hasOpusHead = true
					info.Channels = opusHead.Channels
				}
			}

		default:
			info.Codec = media.CodecUnknown
			switch tr.Type {
			case ebml.TrackTypeVideo:
				info.Type = media.MediaTypeVideo
				info.Width = tr.PixelWidth
				info.Height = tr.PixelHeight
			case ebml.TrackTypeAudio:
				info.Type = media.MediaTypeAudio
				info.SampleRate = int(math.Round(tr.SamplingFrequency))
				info.Channels = tr.Channels
				info.Samples = -1
			default:
				info.Type = media.MediaTypeUnknown
			}
		}

		enabled := info.Codec != media.CodecUnknown && (opts == nil || opts.StreamEnabled == nil || opts.StreamEnabled(info))
		st := streamState{
			index:       i,
			trackNumber: tr.Number,
			info:        info,
			enabled:     enabled,
		}

		if enabled {
			switch info.Codec {
			case media.CodecVP8:
				st.vp8Dec = vp8.NewDecoder()
				if d.firstVideoTrack == 0 {
					d.firstVideoTrack = tr.Number
				}

			case media.CodecVorbis:
				if vorbisPrivErr != nil {
					return nil, fmt.Errorf("webm: track %d: %w", tr.Number, vorbisPrivErr)
				}
				vorbisDec, err := vorbis.NewDecoder(vorbisID, vorbisComment, vorbisSetup)
				if err != nil {
					return nil, fmt.Errorf("webm: track %d: %w", tr.Number, err)
				}
				st.vorbisDec = vorbisDec
				info.SampleRate = vorbisDec.SampleRate()
				info.Channels = vorbisDec.Channels()
				st.info = info

			case media.CodecOpus:
				if opusHeadErr != nil {
					return nil, fmt.Errorf("webm: track %d: %w", tr.Number, opusHeadErr)
				}
				var opusDec *opus.Decoder
				if hasOpusHead {
					opusDec, err = opus.NewDecoderFromHead(opusHead)
				} else {
					opusDec, err = opus.NewDecoder(tr.Channels)
				}
				if err != nil {
					return nil, fmt.Errorf("webm: track %d: %w", tr.Number, err)
				}
				st.opusDec = opusDec

				var preSkip int64
				if hasOpusHead && opusHead.PreSkip > 0 {
					preSkip = int64(opusHead.PreSkip)
				} else if tr.CodecDelay > 0 {
					preSkip = durationToSamples(tr.CodecDelay, opusSampleRate)
				}
				st.preSkip = preSkip
				st.pendingTrim = preSkip
				if tr.CodecDelay > 0 {
					st.preSkipDur = tr.CodecDelay
				} else if preSkip > 0 {
					st.preSkipDur = samplesToDuration(preSkip, opusSampleRate)
				}
			}
			d.enabledCount++
		}

		d.streamInfos[i] = info
		d.streams[i] = st
		if tr.Number != 0 {
			if _, exists := d.trackToStream[tr.Number]; !exists {
				d.trackToStream[tr.Number] = i
			}
		}
	}

	return d, nil
}

func (d *decoder) Streams() []media.StreamInfo {
	if len(d.streamInfos) == 0 {
		return nil
	}
	out := make([]media.StreamInfo, len(d.streamInfos))
	copy(out, d.streamInfos)
	return out
}

func (d *decoder) NextFrame() (media.Frame, error) {
	if d.enabledCount == 0 {
		return media.Frame{}, io.EOF
	}

	for {
		pkt, err := d.ebmlReader.NextPacket()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return media.Frame{}, io.EOF
			}
			return media.Frame{}, err
		}

		idx, ok := d.trackToStream[pkt.TrackNumber]
		if !ok {
			continue
		}
		st := &d.streams[idx]
		if !st.enabled {
			continue
		}

		switch st.info.Codec {
		case media.CodecVP8:
			if st.needKeyframe {
				isKey := pkt.Keyframe || (len(pkt.Data) > 0 && (pkt.Data[0]&1) == 0)
				if !isKey {
					continue
				}
				st.needKeyframe = false
			}
			img, show, err := st.vp8Dec.Decode(pkt.Data)
			if err != nil {
				return media.Frame{}, err
			}
			if !show || pkt.Invisible {
				continue
			}
			return media.Frame{
				StreamIndex: st.index,
				Type:        media.MediaTypeVideo,
				PTS:         pkt.Timestamp,
				Image:       img,
			}, nil

		case media.CodecVorbis:
			samples, err := st.vorbisDec.Decode(pkt.Data)
			if err != nil {
				return media.Frame{}, err
			}
			channels := st.info.Channels
			numFrames := int64(len(samples) / channels)
			if numFrames == 0 {
				continue
			}
			if pkt.DiscardPadding > 0 {
				discard := durationToSamples(pkt.DiscardPadding, st.info.SampleRate)
				if discard >= numFrames {
					continue
				}
				numFrames -= discard
				samples = samples[:int(numFrames)*channels]
			}
			return media.Frame{
				StreamIndex: st.index,
				Type:        media.MediaTypeAudio,
				PTS:         pkt.Timestamp,
				Samples:     samples,
				SampleRate:  st.info.SampleRate,
				Channels:    channels,
			}, nil

		case media.CodecOpus:
			samples, err := st.opusDec.Decode(pkt.Data)
			if err != nil {
				return media.Frame{}, err
			}
			channels := st.info.Channels
			numFrames := int64(len(samples) / channels)
			if numFrames == 0 {
				continue
			}

			var skipped int64
			if st.pendingTrim > 0 {
				if st.pendingTrim >= numFrames {
					st.pendingTrim -= numFrames
					continue
				}
				skipped = st.pendingTrim
				samples = samples[int(skipped)*channels:]
				numFrames -= skipped
				st.pendingTrim = 0
			}

			if pkt.DiscardPadding > 0 {
				discard := durationToSamples(pkt.DiscardPadding, opusSampleRate)
				if discard >= numFrames {
					continue
				}
				numFrames -= discard
				samples = samples[:int(numFrames)*channels]
			}

			pts := max(pkt.Timestamp-st.preSkipDur+samplesToDuration(skipped, opusSampleRate), 0)

			return media.Frame{
				StreamIndex: st.index,
				Type:        media.MediaTypeAudio,
				PTS:         pts,
				Samples:     samples,
				SampleRate:  opusSampleRate,
				Channels:    channels,
			}, nil
		}
	}
}

func (d *decoder) Seek(ts time.Duration) error {
	if !d.ebmlReader.Seekable() {
		return media.ErrSeekNotSupported
	}
	if d.enabledCount == 0 {
		return nil
	}

	if err := d.ebmlReader.Seek(ts, d.firstVideoTrack); err != nil {
		if errors.Is(err, ebml.ErrSeekNotSupported) {
			return media.ErrSeekNotSupported
		}
		return err
	}

	for i := range d.streams {
		st := &d.streams[i]
		if !st.enabled {
			continue
		}
		switch st.info.Codec {
		case media.CodecVP8:
			st.vp8Dec.Reset()
			st.needKeyframe = true
		case media.CodecVorbis:
			st.vorbisDec.Reset()
		case media.CodecOpus:
			st.opusDec.Reset()
			if ts <= 0 {
				st.pendingTrim = st.preSkip
			} else {
				st.pendingTrim = 0
			}
		}
	}
	return nil
}

// parseVorbisCodecPrivate splits Matroska Xiph-laced Vorbis CodecPrivate into
// the identification, comment, and setup header packets.
func parseVorbisCodecPrivate(data []byte) (id, comment, setup []byte, err error) {
	if len(data) < 4 || data[0] != 2 {
		return nil, nil, nil, errInvalidVorbisCodecPrivate
	}

	size1, pos, err := readXiphSize(data, 1)
	if err != nil {
		return nil, nil, nil, err
	}
	size2, pos, err := readXiphSize(data, pos)
	if err != nil {
		return nil, nil, nil, err
	}

	rem := len(data) - pos
	if size1 == 0 || size2 == 0 || size1 > rem || size2 > rem-size1 || rem-size1-size2 == 0 {
		return nil, nil, nil, errInvalidVorbisCodecPrivate
	}

	id = data[pos : pos+size1]
	comment = data[pos+size1 : pos+size1+size2]
	setup = data[pos+size1+size2:]
	return id, comment, setup, nil
}

func readXiphSize(data []byte, pos int) (int, int, error) {
	var total int
	for {
		if pos >= len(data) {
			return 0, pos, errInvalidVorbisCodecPrivate
		}
		b := int(data[pos])
		pos++
		if total > len(data)-b {
			return 0, pos, errInvalidVorbisCodecPrivate
		}
		total += b
		if b < 255 {
			return total, pos, nil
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
