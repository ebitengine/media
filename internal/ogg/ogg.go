// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package ogg

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"slices"
)

const (
	// FlagContinued indicates the page continues a packet from the previous page.
	FlagContinued byte = 0x01
	// FlagBOS indicates the first page of a logical bitstream.
	FlagBOS byte = 0x02
	// FlagEOS indicates the last page of a logical bitstream.
	FlagEOS byte = 0x04
)

const (
	pageHeaderSize = 27
	maxPageSize    = pageHeaderSize + 255 + 255*255
	maxPacketSize  = 16 << 20
	seekChunkSize  = 64 * 1024
)

var (
	// ErrSeekNotSupported is returned when a seek operation is requested on a non-seekable reader.
	ErrSeekNotSupported = errors.New("ogg: seek not supported")
	// ErrBadCapture is returned when an Ogg page does not begin with the "OggS" capture pattern.
	ErrBadCapture = errors.New("ogg: invalid capture pattern")
	// ErrUnsupportedVersion is returned when an Ogg page has a stream structure version other than 0.
	ErrUnsupportedVersion = errors.New("ogg: unsupported stream structure version")
	// ErrChecksum is returned when an Ogg page fails CRC-32 validation.
	ErrChecksum = errors.New("ogg: invalid page checksum")
	// ErrPacketTooLarge is returned when a reassembled packet exceeds the maximum allowed size.
	ErrPacketTooLarge = errors.New("ogg: packet exceeds maximum size")
)

var oggMagic = []byte{'O', 'g', 'g', 'S'}

// Page represents a single validated RFC 3533 Ogg page.
type Page struct {
	// Offset is the byte offset of "OggS" relative to the start of the Ogg stream.
	Offset int64
	// HeaderType is a bitmask of FlagContinued, FlagBOS, and FlagEOS.
	HeaderType byte
	// GranulePosition is the page granule position, or -1 when no packet finishes on this page.
	GranulePosition int64
	// Serial is the logical bitstream serial number.
	Serial uint32
	// Sequence is the page sequence number.
	Sequence uint32
	// Segments holds the lacing values (length 0..255).
	Segments []byte
	// Payload holds the raw page body bytes.
	Payload []byte
}

// Packet represents a reassembled Ogg packet.
type Packet struct {
	// Serial is the logical bitstream serial number.
	Serial uint32
	// Data holds the reassembled packet payload, valid only until the next NextPacket or Seek call.
	Data []byte
	// GranulePosition is the page granule position if this is the last packet completing on its page, or -1 otherwise.
	GranulePosition int64
	// BOS reports whether this packet started on a BOS page.
	BOS bool
	// EOS reports whether this is the final packet completing on an EOS page.
	EOS bool
}

type partialPacket struct {
	buf    []byte
	active bool
	bos    bool
}

// Reader reads Ogg pages and reassembles packets from an io.Reader.
type Reader struct {
	r          io.Reader
	rs         io.ReadSeeker
	baseOffset int64
	pos        int64

	hdrBuf  [pageHeaderSize]byte
	segBuf  [255]byte
	pageBuf []byte
	seekBuf []byte

	page            Page
	hasPage         bool
	segIdx          int
	payloadPos      int
	lastCompleteSeg int

	partials map[uint32]*partialPacket
}

// NewReader returns a new Ogg Reader reading from r.
// If r implements io.ReadSeeker, its current position is recorded as stream offset 0.
func NewReader(r io.Reader) (*Reader, error) {
	if r == nil {
		return nil, errors.New("ogg: nil reader")
	}
	rd := &Reader{
		r:               r,
		lastCompleteSeg: -1,
	}
	if rs, ok := r.(io.ReadSeeker); ok {
		base, err := rs.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, err
		}
		rd.rs = rs
		rd.baseOffset = base
	}
	return rd, nil
}

// Offset returns the current byte offset relative to the start of the Ogg stream.
func (r *Reader) Offset() int64 {
	return r.pos
}

// ReadPage reads and validates the next Ogg page from the stream.
// The returned Page's Segments and Payload slices are valid until the next ReadPage, NextPacket, or seek call.
func (r *Reader) ReadPage() (Page, error) {
	r.hasPage = false
	r.segIdx = 0
	r.payloadPos = 0
	r.lastCompleteSeg = -1
	return r.readPage()
}

func (r *Reader) readPage() (Page, error) {
	pageOffset := r.pos

	hdr := &r.hdrBuf
	n, err := io.ReadFull(r.r, hdr[:])
	r.pos += int64(n)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return Page{}, io.EOF
		}
		return Page{}, err
	}

	if hdr[0] != 'O' || hdr[1] != 'g' || hdr[2] != 'g' || hdr[3] != 'S' {
		return Page{}, ErrBadCapture
	}
	if hdr[4] != 0 {
		return Page{}, ErrUnsupportedVersion
	}

	headerType := hdr[5]
	granule := int64(binary.LittleEndian.Uint64(hdr[6:14]))
	serial := binary.LittleEndian.Uint32(hdr[14:18])
	sequence := binary.LittleEndian.Uint32(hdr[18:22])
	wantCRC := binary.LittleEndian.Uint32(hdr[22:26])
	numSegs := int(hdr[26])

	segs := r.segBuf[:numSegs]
	if numSegs > 0 {
		n, err = io.ReadFull(r.r, segs)
		r.pos += int64(n)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return Page{}, io.ErrUnexpectedEOF
			}
			return Page{}, err
		}
	}

	var bodyLen int
	for _, l := range segs {
		bodyLen += int(l)
	}

	if cap(r.pageBuf) < bodyLen {
		r.pageBuf = make([]byte, bodyLen)
	} else {
		r.pageBuf = r.pageBuf[:bodyLen]
	}
	if bodyLen > 0 {
		n, err = io.ReadFull(r.r, r.pageBuf)
		r.pos += int64(n)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return Page{}, io.ErrUnexpectedEOF
			}
			return Page{}, err
		}
	}

	hdr[22], hdr[23], hdr[24], hdr[25] = 0, 0, 0, 0
	gotCRC := updateCRC(0, hdr[:])
	gotCRC = updateCRC(gotCRC, segs)
	gotCRC = updateCRC(gotCRC, r.pageBuf)
	if gotCRC != wantCRC {
		return Page{}, ErrChecksum
	}

	return Page{
		Offset:          pageOffset,
		HeaderType:      headerType,
		GranulePosition: granule,
		Serial:          serial,
		Sequence:        sequence,
		Segments:        segs,
		Payload:         r.pageBuf,
	}, nil
}

// NextPacket returns the next complete reassembled packet from the stream.
// The returned Packet.Data slice is valid only until the next NextPacket, ReadPage, or seek call.
func (r *Reader) NextPacket() (Packet, error) {
	for {
		if !r.hasPage || r.segIdx >= len(r.page.Segments) {
			p, err := r.readPage()
			if err != nil {
				return Packet{}, err
			}
			r.page = p
			r.hasPage = true
			r.segIdx = 0
			r.payloadPos = 0
			r.lastCompleteSeg = -1
			for i, v := range slices.Backward(p.Segments) {
				if v < 255 {
					r.lastCompleteSeg = i
					break
				}
			}

			if err := r.handlePageStart(); err != nil {
				return Packet{}, err
			}
			if r.segIdx >= len(r.page.Segments) {
				continue
			}
		}

		pkt, ok, err := r.nextPacketFromPage()
		if err != nil {
			return Packet{}, err
		}
		if ok {
			return pkt, nil
		}
	}
}

func (r *Reader) handlePageStart() error {
	continued := r.page.HeaderType&FlagContinued != 0
	var partial *partialPacket
	if len(r.partials) > 0 {
		partial = r.partials[r.page.Serial]
	}

	if continued {
		if partial == nil || !partial.active {
			// Discard the orphaned leading continuation sequence (for example, after a mid-stream seek).
			for r.segIdx < len(r.page.Segments) {
				l := int(r.page.Segments[r.segIdx])
				r.payloadPos += l
				r.segIdx++
				if l < 255 {
					break
				}
			}
		}
		return nil
	}

	// A non-continued page begins a fresh packet; drop any incomplete partial packet for this serial.
	if partial != nil && partial.active {
		partial.active = false
		partial.buf = partial.buf[:0]
		partial.bos = false
	}
	return nil
}

func (r *Reader) nextPacketFromPage() (Packet, bool, error) {
	segs := r.page.Segments
	startPayload := r.payloadPos
	var partial *partialPacket
	if len(r.partials) > 0 {
		partial = r.partials[r.page.Serial]
	}
	continuing := partial != nil && partial.active

	for r.segIdx < len(segs) {
		idx := r.segIdx
		l := int(segs[idx])
		r.payloadPos += l
		r.segIdx++

		if l < 255 {
			chunk := r.page.Payload[startPayload:r.payloadPos]
			var data []byte
			var bos bool
			if continuing {
				if len(partial.buf)+len(chunk) > maxPacketSize {
					partial.active = false
					partial.buf = partial.buf[:0]
					partial.bos = false
					return Packet{}, false, ErrPacketTooLarge
				}
				partial.buf = append(partial.buf, chunk...)
				data = partial.buf
				bos = partial.bos
				partial.active = false
				partial.bos = false
			} else {
				data = chunk
				bos = r.page.HeaderType&FlagBOS != 0
			}

			isLast := idx == r.lastCompleteSeg
			granule := int64(-1)
			var eos bool
			if isLast {
				granule = r.page.GranulePosition
				eos = r.page.HeaderType&FlagEOS != 0
			}
			return Packet{
				Serial:          r.page.Serial,
				Data:            data,
				GranulePosition: granule,
				BOS:             bos,
				EOS:             eos,
			}, true, nil
		}
	}

	// Reached end of page while packet is still open (last lacing value was 255).
	chunk := r.page.Payload[startPayload:r.payloadPos]
	if !continuing {
		if len(chunk) > maxPacketSize {
			return Packet{}, false, ErrPacketTooLarge
		}
		if r.partials == nil {
			r.partials = make(map[uint32]*partialPacket)
		}
		if partial == nil {
			partial = &partialPacket{}
			r.partials[r.page.Serial] = partial
		}
		partial.buf = append(partial.buf[:0], chunk...)
		partial.active = true
		partial.bos = r.page.HeaderType&FlagBOS != 0
	} else {
		if len(partial.buf)+len(chunk) > maxPacketSize {
			partial.active = false
			partial.buf = partial.buf[:0]
			partial.bos = false
			return Packet{}, false, ErrPacketTooLarge
		}
		partial.buf = append(partial.buf, chunk...)
	}
	return Packet{}, false, nil
}

// ResetToOffset seeks to a stream-relative byte offset and clears all buffered page and packet state.
func (r *Reader) ResetToOffset(offset int64) error {
	if r.rs == nil {
		return ErrSeekNotSupported
	}
	if offset < 0 {
		return errors.New("ogg: negative seek offset")
	}
	if _, err := r.rs.Seek(r.baseOffset+offset, io.SeekStart); err != nil {
		return err
	}
	r.pos = offset
	r.hasPage = false
	r.segIdx = 0
	r.payloadPos = 0
	r.lastCompleteSeg = -1
	for _, p := range r.partials {
		p.active = false
		p.buf = p.buf[:0]
		p.bos = false
	}
	return nil
}

// LastGranulePosition returns the granule position of the last valid page for serial with GranulePosition >= 0.
// It returns -1, nil if no such page exists.
// The underlying reader position and Reader packet state are preserved.
func (r *Reader) LastGranulePosition(serial uint32) (granule int64, err error) {
	if r.rs == nil {
		return -1, ErrSeekNotSupported
	}

	var savedPos int64
	savedPos, err = r.rs.Seek(0, io.SeekCurrent)
	if err != nil {
		return -1, err
	}
	defer func() {
		if _, restoreErr := r.rs.Seek(savedPos, io.SeekStart); restoreErr != nil && err == nil {
			err = restoreErr
		}
	}()

	var endPos int64
	endPos, err = r.rs.Seek(0, io.SeekEnd)
	if err != nil {
		return -1, err
	}
	streamLen := endPos - r.baseOffset
	if streamLen < pageHeaderSize {
		return -1, nil
	}

	buf := r.getSeekBuf(int(min(streamLen, int64(seekChunkSize+maxPageSize))))

	searchEnd := streamLen
	for searchEnd > 0 {
		readStart := max(int64(0), searchEnd-seekChunkSize)
		readEnd := min(streamLen, searchEnd+maxPageSize)
		readLen := int(readEnd - readStart)

		if _, err = r.rs.Seek(r.baseOffset+readStart, io.SeekStart); err != nil {
			return -1, err
		}
		if _, err = io.ReadFull(r.rs, buf[:readLen]); err != nil {
			return -1, err
		}

		// Search for any "OggS" starting in [0, searchEnd-readStart).
		searchCount := int(searchEnd - readStart)
		searchLimit := min(readLen, searchCount+3)
		for searchLimit >= 4 {
			idx := bytes.LastIndex(buf[:searchLimit], oggMagic)
			if idx < 0 {
				break
			}
			_, pageGranule, pageSerial, _, ok := parsePageInSlice(buf[:readLen], idx)
			if ok && pageSerial == serial && pageGranule >= 0 {
				return pageGranule, nil
			}
			searchLimit = idx
		}

		searchEnd = readStart
	}

	return -1, nil
}

// SeekGranule positions the reader at the last valid page for serial at or after dataStartOffset
// whose GranulePosition is non-negative and at most targetGranule, and returns that page's GranulePosition.
// If targetGranule <= 0 or no such page exists, it positions the reader at dataStartOffset and returns -1.
func (r *Reader) SeekGranule(serial uint32, targetGranule int64, dataStartOffset int64) (int64, error) {
	if r.rs == nil {
		return -1, ErrSeekNotSupported
	}
	if dataStartOffset < 0 {
		return -1, errors.New("ogg: negative data start offset")
	}
	if targetGranule <= 0 {
		if err := r.ResetToOffset(dataStartOffset); err != nil {
			return -1, err
		}
		return -1, nil
	}

	endPos, err := r.rs.Seek(0, io.SeekEnd)
	if err != nil {
		return -1, err
	}
	streamLen := endPos - r.baseOffset

	lo := dataStartOffset
	hi := streamLen
	bestOffset := int64(-1)
	bestGranule := int64(-1)

	for lo < hi {
		mid := lo + (hi-lo)/2
		pageOff, gran, nextOff, found, err := r.nextValidPage(mid, hi, serial, streamLen)
		if err != nil {
			return -1, err
		}
		if !found {
			hi = mid
			continue
		}
		if gran <= targetGranule {
			bestOffset = pageOff
			bestGranule = gran
			lo = nextOff
		} else {
			hi = mid
		}
	}

	if bestOffset >= 0 {
		if err := r.ResetToOffset(bestOffset); err != nil {
			return -1, err
		}
		return bestGranule, nil
	}
	if err := r.ResetToOffset(dataStartOffset); err != nil {
		return -1, err
	}
	return -1, nil
}

func (r *Reader) nextValidPage(startOffset, limitOffset int64, serial uint32, streamLen int64) (pageOff, granule, nextOff int64, found bool, err error) {
	buf := r.getSeekBuf(int(min(streamLen-startOffset, int64(seekChunkSize+maxPageSize))))

	scanPos := startOffset
	for scanPos < limitOffset {
		readEnd := min(streamLen, scanPos+seekChunkSize+maxPageSize)
		readLen := int(readEnd - scanPos)
		if readLen < pageHeaderSize {
			break
		}

		if _, err := r.rs.Seek(r.baseOffset+scanPos, io.SeekStart); err != nil {
			return 0, -1, 0, false, err
		}
		if _, err := io.ReadFull(r.rs, buf[:readLen]); err != nil {
			return 0, -1, 0, false, err
		}

		searchLimit := int(min(limitOffset-scanPos, seekChunkSize))
		windowEnd := min(readLen, searchLimit+3)
		var pos int
		for pos < searchLimit {
			rel := bytes.Index(buf[pos:windowEnd], oggMagic)
			if rel < 0 {
				pos = searchLimit
				break
			}
			idx := pos + rel
			_, pageGranule, pageSerial, pageLen, ok := parsePageInSlice(buf[:readLen], idx)
			if !ok {
				pos = idx + 1
				continue
			}
			if pageSerial == serial && pageGranule >= 0 {
				absOff := scanPos + int64(idx)
				return absOff, pageGranule, absOff + int64(pageLen), true, nil
			}
			pos = idx + pageLen
		}

		scanPos += int64(pos)
	}

	return 0, -1, 0, false, nil
}

func (r *Reader) getSeekBuf(size int) []byte {
	if size <= 0 {
		return nil
	}
	if cap(r.seekBuf) < size {
		r.seekBuf = make([]byte, size)
	}
	return r.seekBuf[:size]
}

func parsePageInSlice(buf []byte, i int) (headerType byte, granule int64, serial uint32, pageLen int, ok bool) {
	if len(buf)-i < pageHeaderSize {
		return 0, 0, 0, 0, false
	}
	if buf[i] != 'O' || buf[i+1] != 'g' || buf[i+2] != 'g' || buf[i+3] != 'S' || buf[i+4] != 0 {
		return 0, 0, 0, 0, false
	}
	numSegs := int(buf[i+26])
	hdrLen := pageHeaderSize + numSegs
	if len(buf)-i < hdrLen {
		return 0, 0, 0, 0, false
	}
	var bodyLen int
	for _, l := range buf[i+pageHeaderSize : i+hdrLen] {
		bodyLen += int(l)
	}
	pageLen = hdrLen + bodyLen
	if len(buf)-i < pageLen {
		return 0, 0, 0, 0, false
	}

	wantCRC := binary.LittleEndian.Uint32(buf[i+22 : i+26])
	var hdr [pageHeaderSize]byte
	copy(hdr[:], buf[i:i+pageHeaderSize])
	hdr[22], hdr[23], hdr[24], hdr[25] = 0, 0, 0, 0
	gotCRC := updateCRC(0, hdr[:])
	gotCRC = updateCRC(gotCRC, buf[i+pageHeaderSize:i+pageLen])
	if gotCRC != wantCRC {
		return 0, 0, 0, 0, false
	}

	headerType = buf[i+5]
	granule = int64(binary.LittleEndian.Uint64(buf[i+6 : i+14]))
	serial = binary.LittleEndian.Uint32(buf[i+14 : i+18])
	return headerType, granule, serial, pageLen, true
}
