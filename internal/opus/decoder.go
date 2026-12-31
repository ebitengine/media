// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package opus

import (
	"errors"
	"math"
)

const (
	opusSampleRate = 48000
	opusF2_5       = 120 // 2.5 ms at 48 kHz
	opusF5         = 240 // 5 ms at 48 kHz
	opusMaxSILK48k = 2880
)

// ErrInvalidConfig is returned when decoder configuration parameters are invalid.
var ErrInvalidConfig = errors.New("opus: invalid decoder configuration")

// streamDecoder decodes a single 1- or 2-channel Opus elementary stream (SILK, Hybrid, or CELT).
type streamDecoder struct {
	channels       int
	silk           *silkDecoder
	celt           *celtDecoder
	rd             rangeDecoder
	redRD          rangeDecoder
	prevMode       Mode
	hasPrev        bool
	prevRedundancy bool

	// Reusable scratch buffers for zero-allocation steady-state decoding.
	silkBuf  [opusMaxSILK48k * 2]int16
	redBuf   [opusF5 * 2]float32
	prevTail [opusF2_5 * 2]float32
}

func newStreamDecoder(channels int) *streamDecoder {
	return &streamDecoder{
		channels: channels,
		silk:     newSILKDecoder(channels),
		celt:     newCELTDecoder(channels),
	}
}

func (s *streamDecoder) reset() {
	s.silk.reset()
	s.celt.reset()
	s.prevMode = ModeSILK
	s.hasPrev = false
	s.prevRedundancy = false
	clear(s.prevTail[:])
}

func (s *streamDecoder) decodeFrame(toc TOC, frame []byte, out []float32) error {
	frameSize := toc.FrameSize
	n := frameSize * s.channels
	if len(out) < n {
		return ErrInvalidPacket
	}

	// Empty or 1-byte DTX/PLC frames produce silence cleanly without error.
	if len(frame) <= 1 {
		clear(out[:n])
		if frameSize >= opusF2_5 {
			clear(s.prevTail[:opusF2_5*s.channels])
		}
		return nil
	}

	mode := toc.Mode
	transition := s.hasPrev && !s.prevRedundancy && ((mode == ModeCELT) != (s.prevMode == ModeCELT))

	s.rd.init(frame)

	if mode != ModeCELT {
		if s.hasPrev && s.prevMode == ModeCELT {
			s.silk.reset()
		}
		var fsInKHz int
		if mode == ModeHybrid {
			fsInKHz = 16
		} else {
			switch toc.Bandwidth {
			case BandwidthNB:
				fsInKHz = 8
			case BandwidthMB:
				fsInKHz = 12
			default:
				fsInKHz = 16
			}
		}
		payloadMS := frameSize / 48
		if _, err := s.silk.decodePacket(&s.rd, fsInKHz, payloadMS, toc.Stereo, s.silkBuf[:n]); err != nil {
			return err
		}
	}

	// Check for optional 5 ms redundant CELT frame (RFC 6716 Section 4.2.5).
	var (
		redundancy      bool
		celtToSilk      bool
		redundancyBytes int
	)
	totalBits := len(frame) * 8
	minRedBits := 17
	if mode == ModeHybrid {
		minRedBits += 20
	}
	if mode != ModeCELT && s.rd.tell()+minRedBits <= totalBits {
		if mode == ModeHybrid {
			redundancy = s.rd.decBitLogP(12) != 0
		} else {
			redundancy = true
		}
		if redundancy {
			celtToSilk = s.rd.decBitLogP(1) != 0
			if mode == ModeHybrid {
				redundancyBytes = int(s.rd.decUint(256)) + 2
			} else {
				redundancyBytes = len(frame) - ((s.rd.tell() + 7) >> 3)
			}
			celtLen := len(frame) - redundancyBytes
			if redundancyBytes < 2 || celtLen < 0 || celtLen*8 < s.rd.tell() {
				redundancy = false
				redundancyBytes = 0
			} else {
				// Shrink range decoder buffer so tail raw bits read from the CELT payload.
				s.rd.buf = frame[:celtLen]
			}
		}
	}

	if redundancy {
		transition = false
	}

	endBand := celtBandwidthEndBand(toc.Bandwidth)

	// Decode 5 ms redundant CELT frame for CELT -> SILK/Hybrid transition before main CELT frame.
	if redundancy && celtToSilk {
		redPayload := frame[len(frame)-redundancyBytes:]
		s.redRD.init(redPayload)
		if err := s.celt.decodeFrame(&s.redRD, opusF5, toc.Stereo, 0, endBand, s.redBuf[:opusF5*s.channels]); err != nil {
			return err
		}
	}

	startBand := 0
	if mode != ModeCELT {
		startBand = 17
	}

	if mode != ModeSILK {
		celtFrameSize := min(960, frameSize)
		if s.hasPrev && mode != s.prevMode && !s.prevRedundancy {
			s.celt.reset()
		}
		if err := s.celt.decodeFrame(&s.rd, celtFrameSize, toc.Stereo, startBand, endBand, out[:celtFrameSize*s.channels]); err != nil {
			return err
		}
	} else {
		clear(out[:n])
		// For Hybrid -> SILK transitions, fade out the CELT MDCT overlap with a 2.5 ms silence frame.
		if s.hasPrev && s.prevMode == ModeHybrid && !(redundancy && celtToSilk && s.prevRedundancy) {
			var silence [2]byte
			silence[0] = 0xff
			silence[1] = 0xff
			s.redRD.init(silence[:])
			if err := s.celt.decodeFrame(&s.redRD, opusF2_5, toc.Stereo, 0, endBand, out[:opusF2_5*s.channels]); err != nil {
				return err
			}
		}
	}

	if mode != ModeCELT {
		const invScale = float32(1.0 / 32768.0)
		for i := range n {
			out[i] += float32(s.silkBuf[i]) * invScale
		}
	}

	// Decode 5 ms redundant CELT frame for SILK/Hybrid -> CELT transition.
	if redundancy && !celtToSilk {
		s.celt.reset()
		redPayload := frame[len(frame)-redundancyBytes:]
		s.redRD.init(redPayload)
		if err := s.celt.decodeFrame(&s.redRD, opusF5, toc.Stereo, 0, endBand, s.redBuf[:opusF5*s.channels]); err != nil {
			return err
		}
		tailOff := (frameSize - opusF2_5) * s.channels
		opusSmoothFade(out[tailOff:], s.redBuf[opusF2_5*s.channels:], out[tailOff:], opusF2_5, s.channels)
	}

	if redundancy && celtToSilk {
		n2_5 := opusF2_5 * s.channels
		copy(out[:n2_5], s.redBuf[:n2_5])
		opusSmoothFade(s.redBuf[n2_5:], out[n2_5:], out[n2_5:], opusF2_5, s.channels)
	}

	if transition {
		fadeLen := min(opusF2_5, frameSize)
		opusSmoothFade(s.prevTail[:fadeLen*s.channels], out[:fadeLen*s.channels], out[:fadeLen*s.channels], fadeLen, s.channels)
	}

	// Save trailing 2.5 ms for potential crossfade on a subsequent non-redundant mode switch.
	if frameSize >= opusF2_5 {
		copy(s.prevTail[:opusF2_5*s.channels], out[(frameSize-opusF2_5)*s.channels:n])
	}

	s.prevMode = mode
	s.hasPrev = true
	s.prevRedundancy = redundancy && !celtToSilk
	return nil
}

// opusSmoothFade crossfades in1 -> in2 over overlap samples using the squared CELT sine window.
func opusSmoothFade(in1, in2, out []float32, overlap, channels int) {
	for i := range overlap {
		w := float32(celtWindow[i] * celtWindow[i])
		omw := 1.0 - w
		base := i * channels
		for c := range channels {
			out[base+c] = omw*in1[base+c] + w*in2[base+c]
		}
	}
}

// parseSelfDelimitingPacket parses an RFC 6716 Appendix B self-delimiting Opus sub-packet
// and returns the parsed packet along with the remaining trailing bytes.
func parseSelfDelimitingPacket(pkt []byte) (ParsedPacket, []byte, error) {
	if len(pkt) < 1 {
		return ParsedPacket{}, nil, ErrInvalidPacket
	}
	toc := ParseTOC(pkt[0])
	data := pkt[1:]

	var (
		count   int
		cbr     bool
		padding int
		lengths [MaxFramesPerPacket]int
	)

	switch toc.FrameCode {
	case 0:
		count = 1
	case 1:
		count = 2
		cbr = true
	case 2:
		count = 2
		n, rest, ok := parseFrameLength(data)
		if !ok || n > len(rest) {
			return ParsedPacket{}, nil, ErrInvalidPacket
		}
		lengths[0] = n
		data = rest
	case 3:
		if len(data) < 1 {
			return ParsedPacket{}, nil, ErrInvalidPacket
		}
		countByte := data[0]
		data = data[1:]
		vbr := countByte&0x80 != 0
		hasPadding := countByte&0x40 != 0
		count = int(countByte & 0x3f)
		if count == 0 || count > MaxFramesPerPacket || count*toc.FrameSize > MaxPacketSamples {
			return ParsedPacket{}, nil, ErrInvalidPacket
		}
		if hasPadding {
			for {
				if len(data) < 1 {
					return ParsedPacket{}, nil, ErrInvalidPacket
				}
				b := int(data[0])
				data = data[1:]
				if b == 255 {
					if len(data)-padding < 254 {
						return ParsedPacket{}, nil, ErrInvalidPacket
					}
					padding += 254
				} else {
					if len(data)-padding < b {
						return ParsedPacket{}, nil, ErrInvalidPacket
					}
					padding += b
					break
				}
			}
		}
		cbr = !vbr
		if vbr {
			for i := range count - 1 {
				n, rest, ok := parseFrameLength(data)
				if !ok {
					return ParsedPacket{}, nil, ErrInvalidPacket
				}
				lengths[i] = n
				data = rest
			}
		}
	default:
		return ParsedPacket{}, nil, ErrInvalidPacket
	}

	// Parse the self-delimiting length of the last frame (or of every frame in CBR mode).
	lastLen, rest, ok := parseFrameLength(data)
	if !ok {
		return ParsedPacket{}, nil, ErrInvalidPacket
	}
	data = rest
	lengths[count-1] = lastLen
	if cbr {
		for i := range count - 1 {
			lengths[i] = lastLen
		}
	}

	totalFrameBytes := 0
	for i := range count {
		if lengths[i] > len(data)-totalFrameBytes {
			return ParsedPacket{}, nil, ErrInvalidPacket
		}
		totalFrameBytes += lengths[i]
	}
	if padding > len(data)-totalFrameBytes {
		return ParsedPacket{}, nil, ErrInvalidPacket
	}

	p := ParsedPacket{
		TOC:        toc,
		FrameCount: count,
	}
	off := 0
	for i := range count {
		n := lengths[i]
		p.frames[i] = data[off : off+n]
		off += n
	}
	return p, data[totalFrameBytes+padding:], nil
}

// Decoder decodes single-stream and multistream RFC 6716 Opus packets to 48 kHz interleaved float32 PCM.
type Decoder struct {
	channels       int
	streamCount    int
	coupledCount   int
	channelMapping []uint8
	outputGain     int16
	gainMul        float32
	identityMap    bool

	streams       []*streamDecoder
	outBuf        []float32
	streamBuf     []float32
	parsedPackets []ParsedPacket
}

// NewDecoder creates a single-stream Opus decoder for 1 or 2 channels.
func NewDecoder(channels int) (*Decoder, error) {
	if channels != 1 && channels != 2 {
		return nil, ErrInvalidConfig
	}
	mapping := make([]uint8, channels)
	for i := range channels {
		mapping[i] = uint8(i)
	}
	return NewDecoderFromHead(Head{
		Version:        1,
		Channels:       channels,
		MappingFamily:  0,
		StreamCount:    1,
		CoupledCount:   channels - 1,
		ChannelMapping: mapping,
	})
}

// NewDecoderFromHead creates an Opus decoder configured from a parsed RFC 7845 OpusHead.
func NewDecoderFromHead(head Head) (*Decoder, error) {
	if head.Channels <= 0 || head.Channels > 255 {
		return nil, ErrInvalidConfig
	}
	if head.StreamCount <= 0 || head.CoupledCount < 0 || head.CoupledCount > head.StreamCount || head.StreamCount+head.CoupledCount > 255 {
		return nil, ErrInvalidConfig
	}
	if len(head.ChannelMapping) != head.Channels {
		return nil, ErrInvalidConfig
	}
	maxCh := head.StreamCount + head.CoupledCount
	for _, m := range head.ChannelMapping {
		if m != 255 && int(m) >= maxCh {
			return nil, ErrInvalidConfig
		}
	}

	mapping := make([]uint8, head.Channels)
	copy(mapping, head.ChannelMapping)

	streams := make([]*streamDecoder, head.StreamCount)
	for i := range head.StreamCount {
		ch := 1
		if i < head.CoupledCount {
			ch = 2
		}
		streams[i] = newStreamDecoder(ch)
	}

	gainMul := float32(1.0)
	if head.OutputGain != 0 {
		gainMul = float32(math.Pow(10, float64(head.OutputGain)/(20.0*256.0)))
	}

	identityMap := head.StreamCount == 1 && head.Channels == streams[0].channels
	if identityMap {
		for i := range head.Channels {
			if mapping[i] != uint8(i) {
				identityMap = false
				break
			}
		}
	}

	d := &Decoder{
		channels:       head.Channels,
		streamCount:    head.StreamCount,
		coupledCount:   head.CoupledCount,
		channelMapping: mapping,
		outputGain:     head.OutputGain,
		gainMul:        gainMul,
		identityMap:    identityMap,
		streams:        streams,
		outBuf:         make([]float32, MaxPacketSamples*head.Channels),
	}
	if !identityMap {
		d.streamBuf = make([]float32, MaxPacketSamples*2)
		d.parsedPackets = make([]ParsedPacket, head.StreamCount)
	}
	return d, nil
}

// SampleRate returns the Opus decoder output sample rate in Hz (always 48000).
func (d *Decoder) SampleRate() int {
	return opusSampleRate
}

// Channels returns the number of output audio channels.
func (d *Decoder) Channels() int {
	return d.channels
}

// Reset clears all internal codec states across all elementary streams.
func (d *Decoder) Reset() {
	for _, s := range d.streams {
		s.reset()
	}
}

// Decode decodes one Opus packet into interleaved 48 kHz float32 PCM samples.
// The returned slice is backed by an internal buffer and remains valid until the next Decode or Reset call.
func (d *Decoder) Decode(pkt []byte) ([]float32, error) {
	if d.identityMap {
		parsed, err := ParsePacket(pkt)
		if err != nil {
			return nil, err
		}
		s := d.streams[0]
		frameSize := parsed.TOC.FrameSize
		totalSamples := parsed.FrameCount * frameSize
		for i, frame := range parsed.Frames() {
			off := i * frameSize * d.channels
			if err := s.decodeFrame(parsed.TOC, frame, d.outBuf[off:off+frameSize*d.channels]); err != nil {
				return nil, err
			}
		}
		out := d.outBuf[:totalSamples*d.channels]
		if d.outputGain != 0 {
			g := d.gainMul
			for i := range out {
				out[i] *= g
			}
		}
		return out, nil
	}

	// Parse all sub-packets first to validate framing and verify equal packet duration.
	rem := pkt
	var totalSamples int
	for sIdx := range d.streamCount {
		var (
			p   ParsedPacket
			err error
		)
		if sIdx < d.streamCount-1 {
			p, rem, err = parseSelfDelimitingPacket(rem)
		} else {
			p, err = ParsePacket(rem)
		}
		if err != nil {
			return nil, err
		}
		samples := p.FrameCount * p.TOC.FrameSize
		if sIdx == 0 {
			totalSamples = samples
		} else if samples != totalSamples {
			return nil, ErrInvalidPacket
		}
		d.parsedPackets[sIdx] = p
	}

	out := d.outBuf[:totalSamples*d.channels]
	// Clear output channels mapped to 255 (silence).
	for outCh, m := range d.channelMapping {
		if m == 255 {
			for i := range totalSamples {
				out[i*d.channels+outCh] = 0
			}
		}
	}

	for sIdx, s := range d.streams {
		p := &d.parsedPackets[sIdx]
		frameSize := p.TOC.FrameSize
		sCh := s.channels
		for fIdx, frame := range p.Frames() {
			off := fIdx * frameSize * sCh
			if err := s.decodeFrame(p.TOC, frame, d.streamBuf[off:off+frameSize*sCh]); err != nil {
				return nil, err
			}
		}

		// Map decoded elementary stream channels into interleaved output buffer.
		if sCh == 2 {
			leftID := uint8(sIdx * 2)
			rightID := uint8(sIdx*2 + 1)
			for outCh, m := range d.channelMapping {
				switch m {
				case leftID:
					for i := range totalSamples {
						out[i*d.channels+outCh] = d.streamBuf[2*i]
					}
				case rightID:
					for i := range totalSamples {
						out[i*d.channels+outCh] = d.streamBuf[2*i+1]
					}
				}
			}
		} else {
			monoID := uint8(sIdx + d.coupledCount)
			for outCh, m := range d.channelMapping {
				if m == monoID {
					for i := range totalSamples {
						out[i*d.channels+outCh] = d.streamBuf[i]
					}
				}
			}
		}
	}

	if d.outputGain != 0 {
		g := d.gainMul
		for i := range out {
			out[i] *= g
		}
	}
	return out, nil
}
