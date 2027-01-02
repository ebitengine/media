// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package ebml

import (
	"errors"
	"io"
	"math"
	"math/bits"
	"slices"
	"time"
)

// EBML and Matroska element IDs (with VINT marker bits preserved).
const (
	idEBML               uint32 = 0x1A45DFA3
	idEBMLReadVersion    uint32 = 0x42F7
	idDocType            uint32 = 0x4282
	idVoid               uint32 = 0xEC
	idCRC32              uint32 = 0xBF
	idSegment            uint32 = 0x18538067
	idSeekHead           uint32 = 0x114D9B74
	idSeek               uint32 = 0x4DBB
	idSeekID             uint32 = 0x53AB
	idSeekPosition       uint32 = 0x53AC
	idInfo               uint32 = 0x1549A966
	idTimestampScale     uint32 = 0x2AD7B1
	idDuration           uint32 = 0x4489
	idTracks             uint32 = 0x1654AE6B
	idTrackEntry         uint32 = 0xAE
	idTrackNumber        uint32 = 0xD7
	idTrackType          uint32 = 0x83
	idCodecID            uint32 = 0x86
	idCodecPrivate       uint32 = 0x63A2
	idDefaultDuration    uint32 = 0x23E383
	idCodecDelay         uint32 = 0x56AA
	idSeekPreRoll        uint32 = 0x56BB
	idVideo              uint32 = 0xE0
	idPixelWidth         uint32 = 0xB0
	idPixelHeight        uint32 = 0xBA
	idAudio              uint32 = 0xE1
	idSamplingFrequency  uint32 = 0xB5
	idOutputSamplingFreq uint32 = 0x78B5
	idChannels           uint32 = 0x9F
	idBitDepth           uint32 = 0x6264
	idCluster            uint32 = 0x1F43B675
	idClusterTimestamp   uint32 = 0xE7
	idSimpleBlock        uint32 = 0xA3
	idBlockGroup         uint32 = 0xA0
	idBlock              uint32 = 0xA1
	idReferenceBlock     uint32 = 0xFB
	idDiscardPadding     uint32 = 0x75A2
	idCues               uint32 = 0x1C53BB6B
	idCuePoint           uint32 = 0xBB
	idCueTime            uint32 = 0xB3
	idCueTrackPositions  uint32 = 0xB7
	idCueTrack           uint32 = 0xF7
	idCueClusterPosition uint32 = 0xF1
	idCueRelativePos     uint32 = 0xF0
	idChapters           uint32 = 0x1043A770
	idTags               uint32 = 0x1254C367
	idAttachments        uint32 = 0x1941A469
)

const (
	defaultTimestampScale = 1_000_000 // 1 ms in nanoseconds.
	maxMetadataSize       = 4 << 20   // 4 MiB for metadata elements.
	maxBlockSize          = 64 << 20  // 64 MiB for a single block payload.
	maxReadChunk          = 64 << 10  // 64 KiB per incremental read.
	readBufSize           = 4096
)

// TrackType identifies the kind of a Matroska track.
type TrackType uint64

const (
	TrackTypeVideo TrackType = 1
	TrackTypeAudio TrackType = 2
)

// Track describes a single track from the Matroska Tracks element.
type Track struct {
	Number                  uint64
	Type                    TrackType
	CodecID                 string
	CodecPrivate            []byte
	DefaultDuration         time.Duration
	CodecDelay              time.Duration
	SeekPreRoll             time.Duration
	PixelWidth              int
	PixelHeight             int
	SamplingFrequency       float64
	OutputSamplingFrequency float64
	Channels                int
	BitDepth                int
}

// Packet holds a single demuxed frame from a Matroska SimpleBlock or BlockGroup.
type Packet struct {
	TrackNumber    uint64
	Timestamp      time.Duration
	Keyframe       bool
	Invisible      bool
	DiscardPadding time.Duration
	// Data holds the frame payload, valid only until the next NextPacket or Seek call.
	Data []byte
}

type elemHeader struct {
	id          uint32
	size        uint64
	unknown     bool
	startOffset int64
	valid       bool
}

type seekEntry struct {
	id       uint32
	position uint64
}

type cueTrackPosition struct {
	track            uint64
	clusterPosition  uint64
	relativePosition uint64
	hasRelativePos   bool
}

type cuePoint struct {
	time      uint64
	positions []cueTrackPosition
}

// Reader demuxes EBML / Matroska / WebM streams into sequential Packets.
type Reader struct {
	r          io.Reader
	rs         io.ReadSeeker
	baseOffset int64
	pos        int64

	// Internal read buffer to avoid 1-byte reads on underlying io.Reader.
	rbuf    [readBufSize]byte
	rpos    int
	rend    int
	vintBuf [8]byte

	docType        string
	timestampScale uint64
	duration       time.Duration
	tracks         []Track

	segmentDataOffset  int64
	segmentUnknownSize bool
	segmentEndOffset   int64
	firstClusterOffset int64
	hasFirstCluster    bool

	seekEntries []seekEntry
	cues        []cuePoint
	cuesParsed  bool

	pendingHeader elemHeader

	// Active cluster state.
	inCluster          bool
	clusterTimestamp   uint64
	clusterUnknownSize bool
	clusterEndOffset   int64
	atEOF              bool

	// Reusable block buffer and laced frame queue.
	blockBuf     []byte
	lacedFrames  []frameSpan
	lacedIdx     int
	lacedTrack   uint64
	lacedTS      time.Duration
	lacedKey     bool
	lacedInvis   bool
	lacedDiscard time.Duration
	scratchBuf   []byte
	laceSizesBuf []int
}

// NewReader creates a new EBML / Matroska / WebM demuxer reading from r.
// If r implements io.ReadSeeker, its current offset is recorded as stream offset 0.
func NewReader(r io.Reader) (*Reader, error) {
	if r == nil {
		return nil, errors.New("ebml: nil reader")
	}
	rd := &Reader{
		r:              r,
		timestampScale: defaultTimestampScale,
		duration:       -1,
	}
	if rs, ok := r.(io.ReadSeeker); ok {
		base, err := rs.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, err
		}
		rd.rs = rs
		rd.baseOffset = base
	}

	if err := rd.parseEBMLHeader(); err != nil {
		return nil, err
	}
	if err := rd.enterSegment(); err != nil {
		return nil, err
	}
	if err := rd.parseSegmentHeaders(); err != nil {
		return nil, err
	}
	if err := rd.loadTrailingCues(); err != nil {
		return nil, err
	}
	return rd, nil
}

// DocType returns the EBML DocType string (for example "webm" or "matroska").
func (r *Reader) DocType() string {
	return r.docType
}

// Duration returns the total duration from the Info element, or -1 if unknown.
func (r *Reader) Duration() time.Duration {
	return r.duration
}

// TimestampScale returns the segment timestamp scale in nanoseconds per tick.
func (r *Reader) TimestampScale() uint64 {
	return r.timestampScale
}

// Tracks returns a defensive copy of the parsed tracks.
func (r *Reader) Tracks() []Track {
	if len(r.tracks) == 0 {
		return nil
	}
	out := make([]Track, len(r.tracks))
	for i, tr := range r.tracks {
		if len(tr.CodecPrivate) > 0 {
			cp := make([]byte, len(tr.CodecPrivate))
			copy(cp, tr.CodecPrivate)
			tr.CodecPrivate = cp
		}
		out[i] = tr
	}
	return out
}

// Seekable reports whether the underlying reader supports seeking.
func (r *Reader) Seekable() bool {
	return r.rs != nil
}

func (r *Reader) readByte() (byte, error) {
	if r.rpos < r.rend {
		b := r.rbuf[r.rpos]
		r.rpos++
		r.pos++
		return b, nil
	}
	for {
		n, err := r.r.Read(r.rbuf[:])
		if n > 0 {
			r.rpos = 1
			r.rend = n
			r.pos++
			return r.rbuf[0], nil
		}
		if err != nil {
			return 0, err
		}
	}
}

func (r *Reader) readFull(dst []byte) error {
	for len(dst) > 0 {
		if r.rpos < r.rend {
			n := copy(dst, r.rbuf[r.rpos:r.rend])
			r.rpos += n
			r.pos += int64(n)
			dst = dst[n:]
			continue
		}
		if len(dst) >= len(r.rbuf) {
			chunk := min(len(dst), maxReadChunk)
			n, err := r.r.Read(dst[:chunk])
			r.pos += int64(n)
			dst = dst[n:]
			if err != nil {
				if len(dst) == 0 && errors.Is(err, io.EOF) {
					return nil
				}
				if errors.Is(err, io.EOF) {
					return io.ErrUnexpectedEOF
				}
				return err
			}
			continue
		}
		n, err := r.r.Read(r.rbuf[:])
		if n > 0 {
			copied := copy(dst, r.rbuf[:n])
			r.rpos = copied
			r.rend = n
			r.pos += int64(copied)
			dst = dst[copied:]
			continue
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return io.ErrUnexpectedEOF
			}
			return err
		}
	}
	return nil
}

func (r *Reader) readElementID() (uint32, error) {
	b0, err := r.readByte()
	if err != nil {
		return 0, err
	}
	if b0 == 0 {
		return 0, ErrInvalidVINT
	}
	n := bits.LeadingZeros8(b0) + 1
	if n > 4 {
		return 0, ErrInvalidVINT
	}
	r.vintBuf[0] = b0
	if n > 1 {
		if err := r.readFull(r.vintBuf[1:n]); err != nil {
			return 0, err
		}
	}
	var id uint32
	for i := range n {
		id = (id << 8) | uint32(r.vintBuf[i])
	}
	dataMask := (uint32(1) << (7 * n)) - 1
	data := id & dataMask
	if data == 0 || data == dataMask {
		return 0, ErrInvalidVINT
	}
	return id, nil
}

func (r *Reader) readDataSize() (uint64, bool, error) {
	b0, err := r.readByte()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return 0, false, io.ErrUnexpectedEOF
		}
		return 0, false, err
	}
	if b0 == 0 {
		return 0, false, ErrInvalidVINT
	}
	n := bits.LeadingZeros8(b0) + 1
	r.vintBuf[0] = b0
	if n > 1 {
		if err := r.readFull(r.vintBuf[1:n]); err != nil {
			return 0, false, err
		}
	}
	mask := byte(0xFF >> n)
	val := uint64(b0 & mask)
	for i := 1; i < n; i++ {
		val = (val << 8) | uint64(r.vintBuf[i])
	}
	allOnes := (uint64(1) << (7 * n)) - 1
	if val == allOnes {
		return 0, true, nil
	}
	return val, false, nil
}

func (r *Reader) seekTo(logicalOffset int64) error {
	if r.rs == nil {
		return ErrSeekNotSupported
	}
	if logicalOffset < 0 {
		return ErrInvalidFormat
	}
	if _, err := r.rs.Seek(r.baseOffset+logicalOffset, io.SeekStart); err != nil {
		return err
	}
	r.rpos = 0
	r.rend = 0
	r.pos = logicalOffset
	return nil
}

func (r *Reader) skip(n uint64) error {
	if n == 0 {
		return nil
	}
	if n > uint64(math.MaxInt64-r.pos) {
		return ErrElementTooLarge
	}
	if r.rs != nil {
		return r.seekTo(r.pos + int64(n))
	}
	remaining := int64(n)
	if buffered := int64(r.rend - r.rpos); buffered > 0 {
		if buffered >= remaining {
			r.rpos += int(remaining)
			r.pos += remaining
			return nil
		}
		r.rpos = 0
		r.rend = 0
		r.pos += buffered
		remaining -= buffered
	}
	copied, err := io.CopyN(io.Discard, r.r, remaining)
	r.pos += copied
	if err != nil {
		if errors.Is(err, io.EOF) {
			return io.ErrUnexpectedEOF
		}
		return err
	}
	return nil
}

// readPayload reads exactly size bytes into dst (reusing its capacity) in bounded chunks
// so a malformed stream declaring a huge size cannot trigger an oversized upfront allocation.
func (r *Reader) readPayload(size uint64, maxSize uint64, dst []byte) ([]byte, error) {
	if size > maxSize {
		return dst[:0], ErrElementTooLarge
	}
	target := int(size)
	if target == 0 {
		return dst[:0], nil
	}
	if cap(dst) >= target {
		dst = dst[:target]
		if err := r.readFull(dst); err != nil {
			return dst[:0], err
		}
		return dst, nil
	}

	dst = dst[:0]
	remaining := target
	for remaining > 0 {
		chunk := min(remaining, maxReadChunk)
		oldLen := len(dst)
		dst = slices.Grow(dst, chunk)[:oldLen+chunk]
		if err := r.readFull(dst[oldLen : oldLen+chunk]); err != nil {
			return dst[:0], err
		}
		remaining -= chunk
	}
	return dst, nil
}

func (r *Reader) readHeader() (elemHeader, error) {
	if r.pendingHeader.valid {
		h := r.pendingHeader
		r.pendingHeader = elemHeader{}
		return h, nil
	}
	start := r.pos
	id, err := r.readElementID()
	if err != nil {
		return elemHeader{}, err
	}
	size, unknown, err := r.readDataSize()
	if err != nil {
		return elemHeader{}, err
	}
	return elemHeader{
		id:          id,
		size:        size,
		unknown:     unknown,
		startOffset: start,
		valid:       true,
	}, nil
}

func (r *Reader) parseEBMLHeader() error {
	h, err := r.readHeader()
	if err != nil {
		return err
	}
	if h.id != idEBML || h.unknown {
		return ErrInvalidFormat
	}
	if h.size > maxMetadataSize {
		return ErrElementTooLarge
	}
	end := r.pos + int64(h.size)
	for r.pos < end {
		ch, err := r.readHeader()
		if err != nil {
			return err
		}
		if ch.unknown || ch.size > uint64(end-r.pos) {
			return ErrInvalidFormat
		}
		switch ch.id {
		case idDocType:
			r.scratchBuf, err = r.readPayload(ch.size, maxMetadataSize, r.scratchBuf)
			if err != nil {
				return err
			}
			r.docType = ParseString(r.scratchBuf)
		case idEBMLReadVersion:
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return err
			}
			v, err := ParseUint(r.scratchBuf)
			if err != nil {
				return err
			}
			if v > 1 {
				return ErrInvalidFormat
			}
		default:
			if err := r.skip(ch.size); err != nil {
				return err
			}
		}
	}
	if r.docType != "webm" && r.docType != "matroska" {
		return ErrUnsupportedDocType
	}
	return nil
}

func (r *Reader) enterSegment() error {
	for {
		h, err := r.readHeader()
		if err != nil {
			return err
		}
		if h.id == idVoid || h.id == idCRC32 {
			if h.unknown {
				return ErrInvalidFormat
			}
			if err := r.skip(h.size); err != nil {
				return err
			}
			continue
		}
		if h.id != idSegment {
			return ErrInvalidFormat
		}
		r.segmentDataOffset = r.pos
		r.segmentUnknownSize = h.unknown
		if !h.unknown {
			if h.size > uint64(math.MaxInt64-r.pos) {
				return ErrElementTooLarge
			}
			r.segmentEndOffset = r.pos + int64(h.size)
		}
		return nil
	}
}

func (r *Reader) atSegmentEnd() bool {
	return !r.segmentUnknownSize && r.pos >= r.segmentEndOffset
}

func (r *Reader) parseSegmentHeaders() error {
	for {
		if r.atSegmentEnd() {
			r.atEOF = true
			return nil
		}
		h, err := r.readHeader()
		if errors.Is(err, io.EOF) {
			r.atEOF = true
			return nil
		}
		if err != nil {
			return err
		}
		if h.id == idCluster {
			r.firstClusterOffset = h.startOffset
			r.hasFirstCluster = true
			r.pendingHeader = h
			return nil
		}
		if h.unknown {
			return ErrInvalidFormat
		}
		if !r.segmentUnknownSize && h.size > uint64(r.segmentEndOffset-r.pos) {
			return ErrInvalidFormat
		}
		switch h.id {
		case idInfo:
			if err := r.parseInfo(h.size); err != nil {
				return err
			}
		case idTracks:
			if err := r.parseTracks(h.size); err != nil {
				return err
			}
		case idSeekHead:
			if err := r.parseSeekHead(h.size); err != nil {
				return err
			}
		case idCues:
			if err := r.parseCues(h.size); err != nil {
				return err
			}
			r.cuesParsed = true
		default:
			if err := r.skip(h.size); err != nil {
				return err
			}
		}
	}
}

func (r *Reader) parseInfo(size uint64) error {
	if size > maxMetadataSize {
		return ErrElementTooLarge
	}
	end := r.pos + int64(size)
	scale := uint64(defaultTimestampScale)
	var rawDuration float64
	var hasDuration bool

	for r.pos < end {
		ch, err := r.readHeader()
		if err != nil {
			return err
		}
		if ch.unknown || ch.size > uint64(end-r.pos) {
			return ErrInvalidFormat
		}
		switch ch.id {
		case idTimestampScale:
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return err
			}
			v, err := ParseUint(r.scratchBuf)
			if err != nil {
				return err
			}
			if v == 0 {
				return ErrInvalidFormat
			}
			scale = v
		case idDuration:
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return err
			}
			d, err := ParseFloat(r.scratchBuf)
			if err != nil {
				return err
			}
			rawDuration = d
			hasDuration = true
		default:
			if err := r.skip(ch.size); err != nil {
				return err
			}
		}
	}

	r.timestampScale = scale
	if hasDuration {
		ns := rawDuration * float64(scale)
		if math.IsNaN(ns) || math.IsInf(ns, 0) || ns < 0 || ns > float64(math.MaxInt64) {
			r.duration = -1
		} else {
			r.duration = time.Duration(ns)
		}
	}
	return nil
}

func (r *Reader) parseTracks(size uint64) error {
	if size > maxMetadataSize {
		return ErrElementTooLarge
	}
	end := r.pos + int64(size)
	for r.pos < end {
		ch, err := r.readHeader()
		if err != nil {
			return err
		}
		if ch.unknown || ch.size > uint64(end-r.pos) {
			return ErrInvalidFormat
		}
		if ch.id == idTrackEntry {
			tr, err := r.parseTrackEntry(ch.size)
			if err != nil {
				return err
			}
			r.tracks = append(r.tracks, tr)
		} else {
			if err := r.skip(ch.size); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *Reader) parseTrackEntry(size uint64) (Track, error) {
	end := r.pos + int64(size)
	var tr Track
	for r.pos < end {
		ch, err := r.readHeader()
		if err != nil {
			return Track{}, err
		}
		if ch.unknown || ch.size > uint64(end-r.pos) {
			return Track{}, ErrInvalidFormat
		}
		switch ch.id {
		case idTrackNumber:
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return Track{}, err
			}
			v, err := ParseUint(r.scratchBuf)
			if err != nil {
				return Track{}, err
			}
			tr.Number = v
		case idTrackType:
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return Track{}, err
			}
			v, err := ParseUint(r.scratchBuf)
			if err != nil {
				return Track{}, err
			}
			tr.Type = TrackType(v)
		case idCodecID:
			r.scratchBuf, err = r.readPayload(ch.size, maxMetadataSize, r.scratchBuf)
			if err != nil {
				return Track{}, err
			}
			tr.CodecID = ParseString(r.scratchBuf)
		case idCodecPrivate:
			buf, err := r.readPayload(ch.size, maxMetadataSize, nil)
			if err != nil {
				return Track{}, err
			}
			tr.CodecPrivate = buf
		case idDefaultDuration:
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return Track{}, err
			}
			v, err := ParseUint(r.scratchBuf)
			if err != nil {
				return Track{}, err
			}
			if v <= math.MaxInt64 {
				tr.DefaultDuration = time.Duration(v)
			}
		case idCodecDelay:
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return Track{}, err
			}
			v, err := ParseUint(r.scratchBuf)
			if err != nil {
				return Track{}, err
			}
			if v <= math.MaxInt64 {
				tr.CodecDelay = time.Duration(v)
			}
		case idSeekPreRoll:
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return Track{}, err
			}
			v, err := ParseUint(r.scratchBuf)
			if err != nil {
				return Track{}, err
			}
			if v <= math.MaxInt64 {
				tr.SeekPreRoll = time.Duration(v)
			}
		case idVideo:
			if err := r.parseVideo(ch.size, &tr); err != nil {
				return Track{}, err
			}
		case idAudio:
			if err := r.parseAudio(ch.size, &tr); err != nil {
				return Track{}, err
			}
		default:
			if err := r.skip(ch.size); err != nil {
				return Track{}, err
			}
		}
	}
	return tr, nil
}

func (r *Reader) parseVideo(size uint64, tr *Track) error {
	end := r.pos + int64(size)
	for r.pos < end {
		ch, err := r.readHeader()
		if err != nil {
			return err
		}
		if ch.unknown || ch.size > uint64(end-r.pos) {
			return ErrInvalidFormat
		}
		switch ch.id {
		case idPixelWidth:
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return err
			}
			v, err := ParseUint(r.scratchBuf)
			if err != nil {
				return err
			}
			if v <= math.MaxInt {
				tr.PixelWidth = int(v)
			}
		case idPixelHeight:
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return err
			}
			v, err := ParseUint(r.scratchBuf)
			if err != nil {
				return err
			}
			if v <= math.MaxInt {
				tr.PixelHeight = int(v)
			}
		default:
			if err := r.skip(ch.size); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *Reader) parseAudio(size uint64, tr *Track) error {
	end := r.pos + int64(size)
	// Per Matroska spec, SamplingFrequency defaults to 8000 Hz and Channels defaults to 1.
	tr.SamplingFrequency = 8000
	tr.Channels = 1
	for r.pos < end {
		ch, err := r.readHeader()
		if err != nil {
			return err
		}
		if ch.unknown || ch.size > uint64(end-r.pos) {
			return ErrInvalidFormat
		}
		switch ch.id {
		case idSamplingFrequency:
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return err
			}
			v, err := ParseFloat(r.scratchBuf)
			if err != nil {
				return err
			}
			tr.SamplingFrequency = v
		case idOutputSamplingFreq:
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return err
			}
			v, err := ParseFloat(r.scratchBuf)
			if err != nil {
				return err
			}
			tr.OutputSamplingFrequency = v
		case idChannels:
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return err
			}
			v, err := ParseUint(r.scratchBuf)
			if err != nil {
				return err
			}
			if v <= math.MaxInt {
				tr.Channels = int(v)
			}
		case idBitDepth:
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return err
			}
			v, err := ParseUint(r.scratchBuf)
			if err != nil {
				return err
			}
			if v <= math.MaxInt {
				tr.BitDepth = int(v)
			}
		default:
			if err := r.skip(ch.size); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *Reader) parseSeekHead(size uint64) error {
	if size > maxMetadataSize {
		return ErrElementTooLarge
	}
	end := r.pos + int64(size)
	for r.pos < end {
		ch, err := r.readHeader()
		if err != nil {
			return err
		}
		if ch.unknown || ch.size > uint64(end-r.pos) {
			return ErrInvalidFormat
		}
		if ch.id == idSeek {
			if err := r.parseSeekEntry(ch.size); err != nil {
				return err
			}
		} else {
			if err := r.skip(ch.size); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *Reader) parseSeekEntry(size uint64) error {
	end := r.pos + int64(size)
	var entry seekEntry
	var hasID, hasPos bool
	for r.pos < end {
		ch, err := r.readHeader()
		if err != nil {
			return err
		}
		if ch.unknown || ch.size > uint64(end-r.pos) {
			return ErrInvalidFormat
		}
		switch ch.id {
		case idSeekID:
			if ch.size < 1 || ch.size > 4 {
				if err := r.skip(ch.size); err != nil {
					return err
				}
				continue
			}
			r.scratchBuf, err = r.readPayload(ch.size, 4, r.scratchBuf)
			if err != nil {
				return err
			}
			v, err := ParseUint(r.scratchBuf)
			if err != nil {
				return err
			}
			entry.id = uint32(v)
			hasID = true
		case idSeekPosition:
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return err
			}
			v, err := ParseUint(r.scratchBuf)
			if err != nil {
				return err
			}
			entry.position = v
			hasPos = true
		default:
			if err := r.skip(ch.size); err != nil {
				return err
			}
		}
	}
	if hasID && hasPos {
		r.seekEntries = append(r.seekEntries, entry)
	}
	return nil
}

func (r *Reader) parseCues(size uint64) error {
	if size > maxMetadataSize {
		return ErrElementTooLarge
	}
	end := r.pos + int64(size)
	for r.pos < end {
		ch, err := r.readHeader()
		if err != nil {
			return err
		}
		if ch.unknown || ch.size > uint64(end-r.pos) {
			return ErrInvalidFormat
		}
		if ch.id == idCuePoint {
			cp, ok, err := r.parseCuePoint(ch.size)
			if err != nil {
				return err
			}
			if ok {
				r.cues = append(r.cues, cp)
			}
		} else {
			if err := r.skip(ch.size); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *Reader) parseCuePoint(size uint64) (cuePoint, bool, error) {
	end := r.pos + int64(size)
	var cp cuePoint
	var hasTime bool
	for r.pos < end {
		ch, err := r.readHeader()
		if err != nil {
			return cuePoint{}, false, err
		}
		if ch.unknown || ch.size > uint64(end-r.pos) {
			return cuePoint{}, false, ErrInvalidFormat
		}
		switch ch.id {
		case idCueTime:
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return cuePoint{}, false, err
			}
			v, err := ParseUint(r.scratchBuf)
			if err != nil {
				return cuePoint{}, false, err
			}
			cp.time = v
			hasTime = true
		case idCueTrackPositions:
			pos, ok, err := r.parseCueTrackPositions(ch.size)
			if err != nil {
				return cuePoint{}, false, err
			}
			if ok {
				cp.positions = append(cp.positions, pos)
			}
		default:
			if err := r.skip(ch.size); err != nil {
				return cuePoint{}, false, err
			}
		}
	}
	return cp, hasTime && len(cp.positions) > 0, nil
}

func (r *Reader) parseCueTrackPositions(size uint64) (cueTrackPosition, bool, error) {
	end := r.pos + int64(size)
	var p cueTrackPosition
	var hasTrack, hasClusterPos bool
	for r.pos < end {
		ch, err := r.readHeader()
		if err != nil {
			return cueTrackPosition{}, false, err
		}
		if ch.unknown || ch.size > uint64(end-r.pos) {
			return cueTrackPosition{}, false, ErrInvalidFormat
		}
		switch ch.id {
		case idCueTrack:
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return cueTrackPosition{}, false, err
			}
			v, err := ParseUint(r.scratchBuf)
			if err != nil {
				return cueTrackPosition{}, false, err
			}
			p.track = v
			hasTrack = true
		case idCueClusterPosition:
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return cueTrackPosition{}, false, err
			}
			v, err := ParseUint(r.scratchBuf)
			if err != nil {
				return cueTrackPosition{}, false, err
			}
			p.clusterPosition = v
			hasClusterPos = true
		case idCueRelativePos:
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return cueTrackPosition{}, false, err
			}
			v, err := ParseUint(r.scratchBuf)
			if err != nil {
				return cueTrackPosition{}, false, err
			}
			p.relativePosition = v
			p.hasRelativePos = true
		default:
			if err := r.skip(ch.size); err != nil {
				return cueTrackPosition{}, false, err
			}
		}
	}
	return p, hasTrack && hasClusterPos, nil
}

func (r *Reader) loadTrailingCues() error {
	if r.rs == nil || r.cuesParsed || !r.hasFirstCluster {
		return nil
	}
	var cuesPos uint64
	var found bool
	for _, se := range r.seekEntries {
		if se.id == idCues {
			cuesPos = se.position
			found = true
			break
		}
	}
	if !found {
		return nil
	}
	if cuesPos > uint64(math.MaxInt64-r.segmentDataOffset) {
		return nil
	}
	target := r.segmentDataOffset + int64(cuesPos)
	if !r.segmentUnknownSize && target >= r.segmentEndOffset {
		return nil
	}
	if err := r.seekTo(target); err != nil {
		return err
	}
	r.pendingHeader = elemHeader{}

	h, err := r.readHeader()
	if err == nil && h.id == idCues && !h.unknown {
		if r.segmentUnknownSize || h.size <= uint64(r.segmentEndOffset-r.pos) {
			if parseErr := r.parseCues(h.size); parseErr == nil {
				r.cuesParsed = true
			} else {
				r.cues = nil
			}
		}
	}

	// Seek back to the first Cluster so sequential reading starts at the beginning.
	r.pendingHeader = elemHeader{}
	return r.seekTo(r.firstClusterOffset)
}

func isTopLevelElement(id uint32) bool {
	switch id {
	case idEBML, idSegment, idSeekHead, idInfo, idTracks, idCluster, idCues, idChapters, idTags, idAttachments:
		return true
	default:
		return false
	}
}

// NextPacket reads and returns the next media packet from the stream.
// It returns io.EOF when the end of the segment is reached.
func (r *Reader) NextPacket() (Packet, error) {
	if r.lacedIdx < len(r.lacedFrames) {
		return r.popLacedPacket(), nil
	}
	if r.atEOF {
		return Packet{}, io.EOF
	}

	for {
		if r.inCluster {
			if !r.clusterUnknownSize && r.pos >= r.clusterEndOffset {
				r.inCluster = false
				continue
			}
			if r.atSegmentEnd() {
				r.inCluster = false
				r.atEOF = true
				return Packet{}, io.EOF
			}
			h, err := r.readHeader()
			if errors.Is(err, io.EOF) {
				r.inCluster = false
				r.atEOF = true
				return Packet{}, io.EOF
			}
			if err != nil {
				return Packet{}, err
			}
			// An unknown-size Cluster ends when a top-level element begins.
			if r.clusterUnknownSize && isTopLevelElement(h.id) {
				r.inCluster = false
				r.pendingHeader = h
				continue
			}
			if h.unknown {
				return Packet{}, ErrInvalidFormat
			}
			if !r.clusterUnknownSize && h.size > uint64(r.clusterEndOffset-r.pos) {
				return Packet{}, ErrInvalidFormat
			}
			if !r.segmentUnknownSize && h.size > uint64(r.segmentEndOffset-r.pos) {
				return Packet{}, ErrInvalidFormat
			}

			switch h.id {
			case idClusterTimestamp:
				r.scratchBuf, err = r.readPayload(h.size, 8, r.scratchBuf)
				if err != nil {
					return Packet{}, err
				}
				ts, err := ParseUint(r.scratchBuf)
				if err != nil {
					return Packet{}, err
				}
				r.clusterTimestamp = ts

			case idSimpleBlock:
				if err := r.readSimpleBlock(h.size); err != nil {
					return Packet{}, err
				}
				if r.lacedIdx < len(r.lacedFrames) {
					return r.popLacedPacket(), nil
				}

			case idBlockGroup:
				if err := r.readBlockGroup(h.size); err != nil {
					return Packet{}, err
				}
				if r.lacedIdx < len(r.lacedFrames) {
					return r.popLacedPacket(), nil
				}

			default:
				if err := r.skip(h.size); err != nil {
					return Packet{}, err
				}
			}
			continue
		}

		// Not currently inside a Cluster: advance to the next Cluster in the Segment.
		if r.atSegmentEnd() {
			r.atEOF = true
			return Packet{}, io.EOF
		}
		h, err := r.readHeader()
		if errors.Is(err, io.EOF) {
			r.atEOF = true
			return Packet{}, io.EOF
		}
		if err != nil {
			return Packet{}, err
		}
		if h.id == idEBML || h.id == idSegment {
			// Stop at the start of a chained segment or EBML header.
			r.atEOF = true
			return Packet{}, io.EOF
		}
		if h.id == idCluster {
			r.inCluster = true
			r.clusterTimestamp = 0
			r.clusterUnknownSize = h.unknown
			if !h.unknown {
				if h.size > uint64(math.MaxInt64-r.pos) {
					return Packet{}, ErrElementTooLarge
				}
				r.clusterEndOffset = r.pos + int64(h.size)
				if !r.segmentUnknownSize && r.clusterEndOffset > r.segmentEndOffset {
					return Packet{}, ErrInvalidFormat
				}
			}
			continue
		}
		if h.unknown {
			return Packet{}, ErrInvalidFormat
		}
		if !r.segmentUnknownSize && h.size > uint64(r.segmentEndOffset-r.pos) {
			return Packet{}, ErrInvalidFormat
		}
		if err := r.skip(h.size); err != nil {
			return Packet{}, err
		}
	}
}

func (r *Reader) readSimpleBlock(size uint64) error {
	var err error
	r.blockBuf, err = r.readPayload(size, maxBlockSize, r.blockBuf)
	if err != nil {
		return err
	}
	hdr, spans, sizesBuf, err := parseBlock(r.blockBuf, true, r.lacedFrames, r.laceSizesBuf)
	r.laceSizesBuf = sizesBuf
	if err != nil {
		return err
	}
	ts, err := ticksToDuration(r.clusterTimestamp, hdr.relTS, r.timestampScale)
	if err != nil {
		return err
	}
	r.lacedFrames = spans
	r.lacedIdx = 0
	r.lacedTrack = hdr.trackNumber
	r.lacedTS = ts
	r.lacedKey = hdr.keyframe
	r.lacedInvis = hdr.invisible
	r.lacedDiscard = 0
	return nil
}

func (r *Reader) readBlockGroup(size uint64) error {
	if size > maxBlockSize {
		return ErrElementTooLarge
	}
	end := r.pos + int64(size)
	var hasBlock bool
	var hasRefBlock bool
	var discardPadding time.Duration

	for r.pos < end {
		ch, err := r.readHeader()
		if err != nil {
			return err
		}
		if ch.unknown || ch.size > uint64(end-r.pos) {
			return ErrInvalidFormat
		}
		switch ch.id {
		case idBlock:
			r.blockBuf, err = r.readPayload(ch.size, maxBlockSize, r.blockBuf)
			if err != nil {
				return err
			}
			hasBlock = true
		case idReferenceBlock:
			if err := r.skip(ch.size); err != nil {
				return err
			}
			hasRefBlock = true
		case idDiscardPadding:
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return err
			}
			v, err := ParseInt(r.scratchBuf)
			if err != nil {
				return err
			}
			discardPadding = time.Duration(v)
		default:
			if err := r.skip(ch.size); err != nil {
				return err
			}
		}
	}

	if !hasBlock {
		return nil
	}
	hdr, spans, sizesBuf, err := parseBlock(r.blockBuf, false, r.lacedFrames, r.laceSizesBuf)
	r.laceSizesBuf = sizesBuf
	if err != nil {
		return err
	}
	ts, err := ticksToDuration(r.clusterTimestamp, hdr.relTS, r.timestampScale)
	if err != nil {
		return err
	}
	r.lacedFrames = spans
	r.lacedIdx = 0
	r.lacedTrack = hdr.trackNumber
	r.lacedTS = ts
	r.lacedKey = !hasRefBlock
	r.lacedInvis = hdr.invisible
	r.lacedDiscard = discardPadding
	return nil
}

func (r *Reader) popLacedPacket() Packet {
	span := r.lacedFrames[r.lacedIdx]
	r.lacedIdx++
	var discard time.Duration
	if r.lacedIdx == len(r.lacedFrames) {
		discard = r.lacedDiscard
	}
	return Packet{
		TrackNumber:    r.lacedTrack,
		Timestamp:      r.lacedTS,
		Keyframe:       r.lacedKey,
		Invisible:      r.lacedInvis,
		DiscardPadding: discard,
		Data:           r.blockBuf[span.start:span.end],
	}
}

func (r *Reader) resetPlaybackState() {
	r.inCluster = false
	r.clusterTimestamp = 0
	r.clusterUnknownSize = false
	r.clusterEndOffset = 0
	r.pendingHeader = elemHeader{}
	r.lacedFrames = r.lacedFrames[:0]
	r.lacedIdx = 0
	r.atEOF = false
}

// Seek positions the demuxer at the latest keyframe cluster at or before ts.
// When videoTrackNumber is non-zero and Cues are present, cue entries matching
// videoTrackNumber are preferred.
func (r *Reader) Seek(ts time.Duration, videoTrackNumber uint64) error {
	if r.rs == nil {
		return ErrSeekNotSupported
	}
	r.resetPlaybackState()
	if !r.hasFirstCluster {
		r.atEOF = true
		return nil
	}
	if ts <= 0 {
		return r.seekTo(r.firstClusterOffset)
	}

	if len(r.cues) > 0 {
		offset, ok := r.findCueClusterOffset(ts, videoTrackNumber)
		if ok {
			return r.seekTo(offset)
		}
		return r.seekTo(r.firstClusterOffset)
	}

	return r.seekByClusterScan(ts)
}

func (r *Reader) findCueClusterOffset(ts time.Duration, videoTrackNumber uint64) (int64, bool) {
	if videoTrackNumber != 0 {
		if off, ok := r.findCueClusterOffsetForTrack(ts, videoTrackNumber); ok {
			return off, true
		}
	}
	return r.findCueClusterOffsetForTrack(ts, 0)
}

func (r *Reader) findCueClusterOffsetForTrack(ts time.Duration, trackNumber uint64) (int64, bool) {
	var bestTime time.Duration
	var bestOffset int64
	var found bool

	for _, cp := range r.cues {
		cueTS, err := ticksToDuration(cp.time, 0, r.timestampScale)
		if err != nil || cueTS > ts {
			continue
		}
		for _, pos := range cp.positions {
			if trackNumber != 0 && pos.track != trackNumber {
				continue
			}
			if pos.clusterPosition > uint64(math.MaxInt64-r.segmentDataOffset) {
				continue
			}
			off := r.segmentDataOffset + int64(pos.clusterPosition)
			if !r.segmentUnknownSize && off >= r.segmentEndOffset {
				continue
			}
			if !found || cueTS >= bestTime {
				bestTime = cueTS
				bestOffset = off
				found = true
			}
			break
		}
	}
	return bestOffset, found
}

func (r *Reader) seekByClusterScan(ts time.Duration) error {
	if err := r.seekTo(r.firstClusterOffset); err != nil {
		return err
	}
	bestOffset := r.firstClusterOffset

	for {
		if r.atSegmentEnd() {
			break
		}
		h, err := r.readHeader()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if h.id == idEBML || h.id == idSegment {
			break
		}
		if h.id != idCluster {
			if h.unknown {
				break
			}
			if !r.segmentUnknownSize && h.size > uint64(r.segmentEndOffset-r.pos) {
				break
			}
			if err := r.skip(h.size); err != nil {
				break
			}
			continue
		}

		clusterEnd := int64(0)
		if !h.unknown {
			if h.size > uint64(math.MaxInt64-r.pos) {
				return ErrElementTooLarge
			}
			clusterEnd = r.pos + int64(h.size)
			if !r.segmentUnknownSize && clusterEnd > r.segmentEndOffset {
				return ErrInvalidFormat
			}
		}

		clusterTS, err := r.scanClusterTimestamp(h.unknown, clusterEnd)
		if err != nil {
			return err
		}
		clusterDur, err := ticksToDuration(clusterTS, 0, r.timestampScale)
		if err != nil {
			return err
		}
		if clusterDur <= ts {
			bestOffset = h.startOffset
		} else {
			break
		}

		if !h.unknown {
			if err := r.seekTo(clusterEnd); err != nil {
				return err
			}
		} else {
			if err := r.skipUnknownClusterRest(); err != nil {
				break
			}
		}
	}

	r.resetPlaybackState()
	return r.seekTo(bestOffset)
}

func (r *Reader) scanClusterTimestamp(unknown bool, clusterEnd int64) (uint64, error) {
	for {
		if !unknown && r.pos >= clusterEnd {
			return 0, nil
		}
		if r.atSegmentEnd() {
			return 0, nil
		}
		ch, err := r.readHeader()
		if errors.Is(err, io.EOF) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		if unknown && isTopLevelElement(ch.id) {
			r.pendingHeader = ch
			return 0, nil
		}
		if ch.id == idClusterTimestamp {
			if ch.unknown || ch.size > 8 {
				return 0, ErrInvalidFormat
			}
			r.scratchBuf, err = r.readPayload(ch.size, 8, r.scratchBuf)
			if err != nil {
				return 0, err
			}
			return ParseUint(r.scratchBuf)
		}
		if ch.id == idSimpleBlock || ch.id == idBlockGroup {
			// Cluster Timestamp precedes blocks; if absent, default is 0.
			if ch.unknown {
				return 0, ErrInvalidFormat
			}
			if err := r.skip(ch.size); err != nil {
				return 0, err
			}
			return 0, nil
		}
		if ch.unknown {
			return 0, ErrInvalidFormat
		}
		if !unknown && ch.size > uint64(clusterEnd-r.pos) {
			return 0, ErrInvalidFormat
		}
		if err := r.skip(ch.size); err != nil {
			return 0, err
		}
	}
}

func (r *Reader) skipUnknownClusterRest() error {
	for {
		if r.atSegmentEnd() {
			return nil
		}
		ch, err := r.readHeader()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if isTopLevelElement(ch.id) {
			r.pendingHeader = ch
			return nil
		}
		if ch.unknown {
			return ErrInvalidFormat
		}
		if err := r.skip(ch.size); err != nil {
			return err
		}
	}
}

func ticksToDuration(clusterTS uint64, relTS int16, scale uint64) (time.Duration, error) {
	var absTicks uint64
	var neg bool
	if relTS >= 0 {
		uRel := uint64(relTS)
		if clusterTS > math.MaxUint64-uRel {
			return 0, ErrInvalidFormat
		}
		absTicks = clusterTS + uRel
	} else {
		uRel := uint64(-int64(relTS))
		if clusterTS >= uRel {
			absTicks = clusterTS - uRel
		} else {
			absTicks = uRel - clusterTS
			neg = true
		}
	}

	hi, lo := bits.Mul64(absTicks, scale)
	if hi != 0 {
		return 0, ErrInvalidFormat
	}
	if neg {
		if lo > uint64(math.MaxInt64)+1 {
			return 0, ErrInvalidFormat
		}
		if lo == uint64(math.MaxInt64)+1 {
			return math.MinInt64, nil
		}
		return -time.Duration(lo), nil
	}
	if lo > math.MaxInt64 {
		return 0, ErrInvalidFormat
	}
	return time.Duration(lo), nil
}
