// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package ogg_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"github.com/ebitengine/media/internal/ogg"
)

// referenceCRC32 computes the RFC 3533 Ogg CRC-32 bit by bit to cross-check the table implementation.
func referenceCRC32(p []byte) uint32 {
	const poly = 0x04c11db7
	var crc uint32
	for _, b := range p {
		crc ^= uint32(b) << 24
		for range 8 {
			if crc&0x80000000 != 0 {
				crc = (crc << 1) ^ poly
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

type pageSpec struct {
	headerType byte
	granule    int64
	serial     uint32
	sequence   uint32
	segments   []byte
	payload    []byte
}

func buildPage(spec pageSpec) []byte {
	raw := make([]byte, 27+len(spec.segments)+len(spec.payload))
	copy(raw[0:4], "OggS")
	raw[4] = 0
	raw[5] = spec.headerType
	binary.LittleEndian.PutUint64(raw[6:14], uint64(spec.granule))
	binary.LittleEndian.PutUint32(raw[14:18], spec.serial)
	binary.LittleEndian.PutUint32(raw[18:22], spec.sequence)
	raw[26] = byte(len(spec.segments))
	copy(raw[27:27+len(spec.segments)], spec.segments)
	copy(raw[27+len(spec.segments):], spec.payload)
	crc := referenceCRC32(raw)
	binary.LittleEndian.PutUint32(raw[22:26], crc)
	return raw
}

func lacePackets(packets ...[]byte) ([]byte, []byte) {
	var segs []byte
	var payload []byte
	for _, pkt := range packets {
		rem := len(pkt)
		for rem >= 255 {
			segs = append(segs, 255)
			rem -= 255
		}
		segs = append(segs, byte(rem))
		payload = append(payload, pkt...)
	}
	return segs, payload
}

func buildSinglePagePackets(headerType byte, granule int64, serial, seq uint32, packets ...[]byte) []byte {
	segs, payload := lacePackets(packets...)
	return buildPage(pageSpec{
		headerType: headerType,
		granule:    granule,
		serial:     serial,
		sequence:   seq,
		segments:   segs,
		payload:    payload,
	})
}

type nonSeekableReader struct {
	r io.Reader
}

func (n nonSeekableReader) Read(p []byte) (int, error) {
	return n.r.Read(p)
}

func TestCRC32(t *testing.T) {
	vectors := []struct {
		name string
		data []byte
		want uint32
	}{
		{
			name: "empty",
			data: nil,
			want: 0x00000000,
		},
		{
			name: "single byte 0x01",
			data: []byte{0x01},
			want: 0x04c11db7,
		},
		{
			name: "ascii 123456789",
			data: []byte("123456789"),
			want: 0x89a1897f,
		},
		{
			name: "ogg magic",
			data: []byte("OggS"),
			want: referenceCRC32([]byte("OggS")),
		},
	}

	for _, tc := range vectors {
		t.Run(tc.name, func(t *testing.T) {
			if got := ogg.UpdateCRC(0, tc.data); got != tc.want {
				t.Errorf("UpdateCRC(%q) = 0x%08x, want 0x%08x", tc.data, got, tc.want)
			}
			if got := referenceCRC32(tc.data); got != tc.want {
				t.Errorf("referenceCRC32(%q) = 0x%08x, want 0x%08x", tc.data, got, tc.want)
			}
		})
	}

	t.Run("single bit corruption rejected", func(t *testing.T) {
		valid := buildSinglePagePackets(ogg.FlagBOS|ogg.FlagEOS, 100, 1, 0, []byte("hello world"))
		// Test corruption in header (granule), segment table, and payload.
		corruptOffsets := []struct {
			name   string
			offset int
		}{
			{
				name:   "header",
				offset: 6,
			},
			{
				name:   "segment table",
				offset: 27,
			},
			{
				name:   "payload",
				offset: len(valid) - 1,
			},
		}
		for _, tc := range corruptOffsets {
			t.Run(tc.name, func(t *testing.T) {
				bad := append([]byte(nil), valid...)
				bad[tc.offset] ^= 0x01
				rd, err := ogg.NewReader(bytes.NewReader(bad))
				if err != nil {
					t.Fatalf("NewReader failed: %v", err)
				}
				if _, err := rd.ReadPage(); !errors.Is(err, ogg.ErrChecksum) {
					t.Errorf("ReadPage err = %v, want ErrChecksum", err)
				}
			})
		}
	})
}

func TestPacketReassemblySinglePageMultiPacket(t *testing.T) {
	raw := buildSinglePagePackets(
		ogg.FlagBOS|ogg.FlagEOS,
		48000,
		42,
		0,
		[]byte("first"),
		[]byte("second"),
		[]byte("third"),
	)

	rd, err := ogg.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("NewReader failed: %v", err)
	}

	want := []struct {
		data    string
		granule int64
		bos     bool
		eos     bool
	}{
		{
			data:    "first",
			granule: -1,
			bos:     true,
			eos:     false,
		},
		{
			data:    "second",
			granule: -1,
			bos:     true,
			eos:     false,
		},
		{
			data:    "third",
			granule: 48000,
			bos:     true,
			eos:     true,
		},
	}

	for i, w := range want {
		pkt, err := rd.NextPacket()
		if err != nil {
			t.Fatalf("NextPacket(%d) failed: %v", i, err)
		}
		if pkt.Serial != 42 {
			t.Errorf("pkt[%d].Serial = %d, want 42", i, pkt.Serial)
		}
		if string(pkt.Data) != w.data {
			t.Errorf("pkt[%d].Data = %q, want %q", i, pkt.Data, w.data)
		}
		if pkt.GranulePosition != w.granule {
			t.Errorf("pkt[%d].GranulePosition = %d, want %d", i, pkt.GranulePosition, w.granule)
		}
		if pkt.BOS != w.bos {
			t.Errorf("pkt[%d].BOS = %v, want %v", i, pkt.BOS, w.bos)
		}
		if pkt.EOS != w.eos {
			t.Errorf("pkt[%d].EOS = %v, want %v", i, pkt.EOS, w.eos)
		}
	}

	if _, err := rd.NextPacket(); !errors.Is(err, io.EOF) {
		t.Errorf("final NextPacket err = %v, want io.EOF", err)
	}
}

func TestPacketReassemblySpanningMultiplePages(t *testing.T) {
	part1 := bytes.Repeat([]byte("A"), 255*2)
	part2 := bytes.Repeat([]byte("B"), 255*3)
	part3 := bytes.Repeat([]byte("C"), 100)
	wantData := append(append(append([]byte(nil), part1...), part2...), part3...)

	var stream bytes.Buffer
	stream.Write(buildPage(pageSpec{
		headerType: ogg.FlagBOS,
		granule:    -1,
		serial:     7,
		sequence:   0,
		segments:   []byte{255, 255},
		payload:    part1,
	}))
	stream.Write(buildPage(pageSpec{
		headerType: ogg.FlagContinued,
		granule:    -1,
		serial:     7,
		sequence:   1,
		segments:   []byte{255, 255, 255},
		payload:    part2,
	}))
	stream.Write(buildPage(pageSpec{
		headerType: ogg.FlagContinued | ogg.FlagEOS,
		granule:    9600,
		serial:     7,
		sequence:   2,
		segments:   []byte{100},
		payload:    part3,
	}))

	rd, err := ogg.NewReader(bytes.NewReader(stream.Bytes()))
	if err != nil {
		t.Fatalf("NewReader failed: %v", err)
	}
	pkt, err := rd.NextPacket()
	if err != nil {
		t.Fatalf("NextPacket failed: %v", err)
	}
	if !bytes.Equal(pkt.Data, wantData) {
		t.Errorf("Data len = %d, want %d (mismatch)", len(pkt.Data), len(wantData))
	}
	if pkt.GranulePosition != 9600 {
		t.Errorf("GranulePosition = %d, want 9600", pkt.GranulePosition)
	}
	if !pkt.BOS || !pkt.EOS {
		t.Errorf("BOS=%v EOS=%v, want true, true", pkt.BOS, pkt.EOS)
	}
	if _, err := rd.NextPacket(); !errors.Is(err, io.EOF) {
		t.Errorf("final NextPacket err = %v, want io.EOF", err)
	}
}

func TestPacketReassemblyExactMultiplesAndZeroLength(t *testing.T) {
	pkt255 := bytes.Repeat([]byte{0x2a}, 255)
	pkt510 := bytes.Repeat([]byte{0x5b}, 510)
	pkt0 := []byte{}

	var stream bytes.Buffer
	stream.Write(buildSinglePagePackets(ogg.FlagBOS, 100, 1, 0, pkt0, pkt255, pkt510))
	// Also test a 255-byte packet whose terminating 0 lacing value lands on a continuation page.
	stream.Write(buildPage(pageSpec{
		headerType: 0,
		granule:    -1,
		serial:     1,
		sequence:   1,
		segments:   []byte{255},
		payload:    pkt255,
	}))
	stream.Write(buildPage(pageSpec{
		headerType: ogg.FlagContinued | ogg.FlagEOS,
		granule:    200,
		serial:     1,
		sequence:   2,
		segments:   []byte{0},
		payload:    nil,
	}))

	rd, err := ogg.NewReader(bytes.NewReader(stream.Bytes()))
	if err != nil {
		t.Fatalf("NewReader failed: %v", err)
	}

	wants := [][]byte{pkt0, pkt255, pkt510, pkt255}
	for i, w := range wants {
		pkt, err := rd.NextPacket()
		if err != nil {
			t.Fatalf("NextPacket(%d) failed: %v", i, err)
		}
		if !bytes.Equal(pkt.Data, w) {
			t.Errorf("pkt[%d] len = %d, want %d", i, len(pkt.Data), len(w))
		}
	}
	if _, err := rd.NextPacket(); !errors.Is(err, io.EOF) {
		t.Errorf("final NextPacket err = %v, want io.EOF", err)
	}
}

func TestPacketReassemblyMultiplexedStreams(t *testing.T) {
	aPart1 := bytes.Repeat([]byte("a"), 255)
	aPart2 := []byte("tailA")
	bPart1 := bytes.Repeat([]byte("b"), 255)
	bPart2 := []byte("tailB")

	var stream bytes.Buffer
	stream.Write(buildPage(pageSpec{
		headerType: ogg.FlagBOS,
		granule:    -1,
		serial:     10,
		sequence:   0,
		segments:   []byte{255},
		payload:    aPart1,
	}))
	stream.Write(buildPage(pageSpec{
		headerType: ogg.FlagBOS,
		granule:    -1,
		serial:     20,
		sequence:   0,
		segments:   []byte{255},
		payload:    bPart1,
	}))
	stream.Write(buildPage(pageSpec{
		headerType: ogg.FlagContinued | ogg.FlagEOS,
		granule:    1000,
		serial:     10,
		sequence:   1,
		segments:   []byte{byte(len(aPart2))},
		payload:    aPart2,
	}))
	stream.Write(buildPage(pageSpec{
		headerType: ogg.FlagContinued | ogg.FlagEOS,
		granule:    2000,
		serial:     20,
		sequence:   1,
		segments:   []byte{byte(len(bPart2))},
		payload:    bPart2,
	}))

	rd, err := ogg.NewReader(bytes.NewReader(stream.Bytes()))
	if err != nil {
		t.Fatalf("NewReader failed: %v", err)
	}

	pkt1, err := rd.NextPacket()
	if err != nil {
		t.Fatalf("NextPacket(1) failed: %v", err)
	}
	if pkt1.Serial != 10 || !bytes.Equal(pkt1.Data, append(aPart1, aPart2...)) || pkt1.GranulePosition != 1000 || !pkt1.BOS || !pkt1.EOS {
		t.Errorf("pkt1 = {Serial:%d len:%d Granule:%d BOS:%v EOS:%v}, unexpected", pkt1.Serial, len(pkt1.Data), pkt1.GranulePosition, pkt1.BOS, pkt1.EOS)
	}

	pkt2, err := rd.NextPacket()
	if err != nil {
		t.Fatalf("NextPacket(2) failed: %v", err)
	}
	if pkt2.Serial != 20 || !bytes.Equal(pkt2.Data, append(bPart1, bPart2...)) || pkt2.GranulePosition != 2000 || !pkt2.BOS || !pkt2.EOS {
		t.Errorf("pkt2 = {Serial:%d len:%d Granule:%d BOS:%v EOS:%v}, unexpected", pkt2.Serial, len(pkt2.Data), pkt2.GranulePosition, pkt2.BOS, pkt2.EOS)
	}

	if _, err := rd.NextPacket(); !errors.Is(err, io.EOF) {
		t.Errorf("final NextPacket err = %v, want io.EOF", err)
	}
}

func TestContinuationDiscardMidStream(t *testing.T) {
	var stream bytes.Buffer
	// Page 0: orphaned continuation that spans the entire page (no packet ends).
	stream.Write(buildPage(pageSpec{
		headerType: ogg.FlagContinued,
		granule:    -1,
		serial:     1,
		sequence:   5,
		segments:   []byte{255, 255},
		payload:    bytes.Repeat([]byte("X"), 510),
	}))
	// Page 1: finishes the orphaned continuation, then contains a fresh complete packet.
	fresh := []byte("fresh-packet")
	stream.Write(buildPage(pageSpec{
		headerType: ogg.FlagContinued | ogg.FlagEOS,
		granule:    5000,
		serial:     1,
		sequence:   6,
		segments:   []byte{255, 10, byte(len(fresh))},
		payload:    append(bytes.Repeat([]byte("Y"), 265), fresh...),
	}))

	rd, err := ogg.NewReader(bytes.NewReader(stream.Bytes()))
	if err != nil {
		t.Fatalf("NewReader failed: %v", err)
	}
	pkt, err := rd.NextPacket()
	if err != nil {
		t.Fatalf("NextPacket failed: %v", err)
	}
	if string(pkt.Data) != string(fresh) {
		t.Errorf("Data = %q, want %q", pkt.Data, fresh)
	}
	if pkt.GranulePosition != 5000 || !pkt.EOS {
		t.Errorf("GranulePosition=%d EOS=%v, want 5000, true", pkt.GranulePosition, pkt.EOS)
	}
	if _, err := rd.NextPacket(); !errors.Is(err, io.EOF) {
		t.Errorf("final NextPacket err = %v, want io.EOF", err)
	}
}

func TestBoundaryAndMalformedInputs(t *testing.T) {
	validPage := buildSinglePagePackets(ogg.FlagBOS|ogg.FlagEOS, 10, 1, 0, []byte("payload"))

	badVersion := append([]byte(nil), validPage...)
	badVersion[4] = 1

	badCapture := append([]byte(nil), validPage...)
	copy(badCapture[0:4], "NOPE")

	tests := []struct {
		name    string
		data    []byte
		wantErr error
	}{
		{
			name:    "empty",
			data:    nil,
			wantErr: io.EOF,
		},
		{
			name:    "truncated header",
			data:    validPage[:10],
			wantErr: io.ErrUnexpectedEOF,
		},
		{
			name:    "bad capture pattern",
			data:    badCapture,
			wantErr: ogg.ErrBadCapture,
		},
		{
			name:    "bad version",
			data:    badVersion,
			wantErr: ogg.ErrUnsupportedVersion,
		},
		{
			name:    "truncated segment table",
			data:    validPage[:27],
			wantErr: io.ErrUnexpectedEOF,
		},
		{
			name:    "truncated payload",
			data:    validPage[:len(validPage)-2],
			wantErr: io.ErrUnexpectedEOF,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rd, err := ogg.NewReader(bytes.NewReader(tc.data))
			if err != nil {
				t.Fatalf("NewReader failed: %v", err)
			}
			if _, err := rd.NextPacket(); !errors.Is(err, tc.wantErr) {
				t.Errorf("NextPacket err = %v, want %v", err, tc.wantErr)
			}
		})
	}

	t.Run("packet exceeds maxPacketSize", func(t *testing.T) {
		const segsPerPage = 255
		pagePayload := make([]byte, segsPerPage*255)
		segs := bytes.Repeat([]byte{255}, segsPerPage)

		var stream bytes.Buffer
		pagesNeeded := ogg.MaxPacketSize/len(pagePayload) + 2
		for seq := range pagesNeeded {
			var ht byte
			if seq == 0 {
				ht = ogg.FlagBOS
			} else {
				ht = ogg.FlagContinued
			}
			stream.Write(buildPage(pageSpec{
				headerType: ht,
				granule:    -1,
				serial:     1,
				sequence:   uint32(seq),
				segments:   segs,
				payload:    pagePayload,
			}))
		}

		rd, err := ogg.NewReader(bytes.NewReader(stream.Bytes()))
		if err != nil {
			t.Fatalf("NewReader failed: %v", err)
		}
		if _, err := rd.NextPacket(); !errors.Is(err, ogg.ErrPacketTooLarge) {
			t.Errorf("NextPacket err = %v, want ErrPacketTooLarge", err)
		}
	})
}

func TestNonZeroInitialOffset(t *testing.T) {
	prefix := []byte("GARBAGE-PREFIX-BEFORE-OGG-STREAM")
	var stream bytes.Buffer
	stream.Write(prefix)
	page0 := buildSinglePagePackets(ogg.FlagBOS, 0, 99, 0, []byte("hdr"))
	page1 := buildSinglePagePackets(ogg.FlagEOS, 1234, 99, 1, []byte("data"))
	stream.Write(page0)
	stream.Write(page1)

	br := bytes.NewReader(stream.Bytes())
	if _, err := br.Seek(int64(len(prefix)), io.SeekStart); err != nil {
		t.Fatalf("Seek failed: %v", err)
	}

	rd, err := ogg.NewReader(br)
	if err != nil {
		t.Fatalf("NewReader failed: %v", err)
	}

	p0, err := rd.ReadPage()
	if err != nil {
		t.Fatalf("ReadPage(0) failed: %v", err)
	}
	if p0.Offset != 0 {
		t.Errorf("p0.Offset = %d, want 0", p0.Offset)
	}

	p1, err := rd.ReadPage()
	if err != nil {
		t.Fatalf("ReadPage(1) failed: %v", err)
	}
	if p1.Offset != int64(len(page0)) {
		t.Errorf("p1.Offset = %d, want %d", p1.Offset, len(page0))
	}

	lastGran, err := rd.LastGranulePosition(99)
	if err != nil {
		t.Fatalf("LastGranulePosition failed: %v", err)
	}
	if lastGran != 1234 {
		t.Errorf("LastGranulePosition = %d, want 1234", lastGran)
	}

	landed, err := rd.SeekGranule(99, 1234, int64(len(page0)))
	if err != nil {
		t.Fatalf("SeekGranule failed: %v", err)
	}
	if landed != 1234 {
		t.Errorf("SeekGranule landed = %d, want 1234", landed)
	}
	pkt, err := rd.NextPacket()
	if err != nil {
		t.Fatalf("NextPacket after SeekGranule failed: %v", err)
	}
	if string(pkt.Data) != "data" {
		t.Errorf("Data = %q, want %q", pkt.Data, "data")
	}
}

func TestLastGranulePositionAndSeekGranule(t *testing.T) {
	const serial uint32 = 123
	const otherSerial uint32 = 456

	var stream bytes.Buffer
	// Header page (granule 0).
	stream.Write(buildSinglePagePackets(ogg.FlagBOS, 0, serial, 0, []byte("header")))
	dataStart := int64(stream.Len())

	// Build a multi-hundred-KiB stream with:
	// - literal "OggS" bytes embedded inside payloads (false-sync resistance)
	// - interleaved pages from another serial
	// - a multi-page spanning packet with GranulePosition == -1
	fakeOggPayload := bytes.Repeat([]byte("OggS\x00\x02fake-payload-data"), 200)
	type pageInfo struct {
		granule int64
		tag     byte
	}
	var pages []pageInfo
	seq := uint32(1)
	otherSeq := uint32(0)

	for i := 1; i <= 40; i++ {
		if i == 15 {
			// Insert a 2-page spanning packet where the first page has granule -1.
			stream.Write(buildPage(pageSpec{
				headerType: 0,
				granule:    -1,
				serial:     serial,
				sequence:   seq,
				segments:   []byte{255, 255},
				payload:    bytes.Repeat([]byte("S"), 510),
			}))
			seq++
			gran := int64(i * 1000)
			stream.Write(buildPage(pageSpec{
				headerType: ogg.FlagContinued,
				granule:    gran,
				serial:     serial,
				sequence:   seq,
				segments:   []byte{10},
				payload:    append([]byte{byte(i)}, bytes.Repeat([]byte("E"), 9)...),
			}))
			seq++
			pages = append(pages, pageInfo{
				granule: gran,
				tag:     byte(i),
			})
			continue
		}

		// Interleave another serial periodically.
		if i%7 == 0 {
			stream.Write(buildSinglePagePackets(0, int64(i*9999), otherSerial, otherSeq, fakeOggPayload[:500]))
			otherSeq++
		}

		gran := int64(i * 1000)
		payload := make([]byte, len(fakeOggPayload))
		copy(payload, fakeOggPayload)
		payload[0] = byte(i)
		var ht byte
		if i == 40 {
			ht = ogg.FlagEOS
		}
		stream.Write(buildSinglePagePackets(ht, gran, serial, seq, payload))
		seq++
		pages = append(pages, pageInfo{
			granule: gran,
			tag:     byte(i),
		})
	}

	// Trailing page with GranulePosition == -1 (simulates a page with no completing packet at the end).
	stream.Write(buildPage(pageSpec{
		headerType: 0,
		granule:    -1,
		serial:     serial,
		sequence:   seq,
		segments:   []byte{255},
		payload:    bytes.Repeat([]byte("OggS"), 64)[:255],
	}))

	raw := stream.Bytes()
	if len(raw) < 150*1024 {
		t.Fatalf("test stream len = %d, want >= 150 KiB", len(raw))
	}

	rd, err := ogg.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("NewReader failed: %v", err)
	}

	// Read header packet first, then check LastGranulePosition preserves reader position and state.
	hdrPkt, err := rd.NextPacket()
	if err != nil {
		t.Fatalf("NextPacket(header) failed: %v", err)
	}
	if string(hdrPkt.Data) != "header" {
		t.Errorf("header = %q, want %q", hdrPkt.Data, "header")
	}
	if rd.Offset() != dataStart {
		t.Errorf("Offset after header = %d, want %d", rd.Offset(), dataStart)
	}

	lastGran, err := rd.LastGranulePosition(serial)
	if err != nil {
		t.Fatalf("LastGranulePosition failed: %v", err)
	}
	if lastGran != 40000 {
		t.Errorf("LastGranulePosition = %d, want 40000", lastGran)
	}
	// Missing serial returns -1, nil.
	missingGran, err := rd.LastGranulePosition(999999)
	if err != nil {
		t.Fatalf("LastGranulePosition(missing) failed: %v", err)
	}
	if missingGran != -1 {
		t.Errorf("LastGranulePosition(missing) = %d, want -1", missingGran)
	}

	// Confirm the next packet is still the first data packet (reader position was restored).
	firstDataPkt, err := rd.NextPacket()
	if err != nil {
		t.Fatalf("NextPacket(first data) failed: %v", err)
	}
	if firstDataPkt.GranulePosition != 1000 || firstDataPkt.Data[0] != 1 {
		t.Errorf("firstDataPkt = {Granule:%d tag:%d}, want 1000, 1", firstDataPkt.GranulePosition, firstDataPkt.Data[0])
	}

	// Test SeekGranule across beginning, exact match, between pages, spanning page, near end, and past end.
	seekCases := []struct {
		name         string
		target       int64
		wantLanded   int64
		wantFirstPos int64 // expected granule of first packet for serial read after seek
	}{
		{
			name:         "zero target",
			target:       0,
			wantLanded:   -1,
			wantFirstPos: 1000,
		},
		{
			name:         "negative target",
			target:       -500,
			wantLanded:   -1,
			wantFirstPos: 1000,
		},
		{
			name:         "before first data page",
			target:       500,
			wantLanded:   -1,
			wantFirstPos: 1000,
		},
		{
			name:         "exact match middle",
			target:       20000,
			wantLanded:   20000,
			wantFirstPos: 20000,
		},
		{
			name:         "between pages",
			target:       20500,
			wantLanded:   20000,
			wantFirstPos: 20000,
		},
		{
			name:         "spanning page target",
			target:       15000,
			wantLanded:   15000,
			wantFirstPos: 16000, // landed on continuation page (15000) whose leading fragment is discarded
		},
		{
			name:         "before spanning page",
			target:       14500,
			wantLanded:   14000,
			wantFirstPos: 14000,
		},
		{
			name:         "near end",
			target:       39500,
			wantLanded:   39000,
			wantFirstPos: 39000,
		},
		{
			name:         "past end",
			target:       999999,
			wantLanded:   40000,
			wantFirstPos: 40000,
		},
	}

	for _, tc := range seekCases {
		t.Run(tc.name, func(t *testing.T) {
			landed, err := rd.SeekGranule(serial, tc.target, dataStart)
			if err != nil {
				t.Fatalf("SeekGranule(%d) failed: %v", tc.target, err)
			}
			if landed != tc.wantLanded {
				t.Errorf("SeekGranule(%d) landed = %d, want %d", tc.target, landed, tc.wantLanded)
			}
			// Read until we get a packet belonging to serial.
			for {
				pkt, err := rd.NextPacket()
				if err != nil {
					t.Fatalf("NextPacket after SeekGranule(%d) failed: %v", tc.target, err)
				}
				if pkt.Serial != serial {
					continue
				}
				if pkt.GranulePosition != tc.wantFirstPos {
					t.Errorf("first packet granule after SeekGranule(%d) = %d, want %d", tc.target, pkt.GranulePosition, tc.wantFirstPos)
				}
				break
			}
		})
	}
}

func TestNonSeekableReaderErrors(t *testing.T) {
	raw := buildSinglePagePackets(ogg.FlagBOS|ogg.FlagEOS, 100, 1, 0, []byte("hello"))
	rd, err := ogg.NewReader(nonSeekableReader{r: bytes.NewReader(raw)})
	if err != nil {
		t.Fatalf("NewReader failed: %v", err)
	}

	if _, err := rd.LastGranulePosition(1); !errors.Is(err, ogg.ErrSeekNotSupported) {
		t.Errorf("LastGranulePosition err = %v, want ErrSeekNotSupported", err)
	}
	if _, err := rd.SeekGranule(1, 50, 0); !errors.Is(err, ogg.ErrSeekNotSupported) {
		t.Errorf("SeekGranule err = %v, want ErrSeekNotSupported", err)
	}
	if err := rd.ResetToOffset(0); !errors.Is(err, ogg.ErrSeekNotSupported) {
		t.Errorf("ResetToOffset err = %v, want ErrSeekNotSupported", err)
	}
}

func TestNextPacketZeroAllocs(t *testing.T) {
	var stream bytes.Buffer
	for i := range 16 {
		var ht byte
		if i == 0 {
			ht = ogg.FlagBOS
		}
		if i == 15 {
			ht |= ogg.FlagEOS
		}
		stream.Write(buildSinglePagePackets(ht, int64((i+1)*100), 1, uint32(i), []byte("packet-one"), []byte("packet-two")))
	}
	raw := stream.Bytes()
	rd, err := ogg.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("NewReader failed: %v", err)
	}

	// Warm up pageBuf capacity before measuring steady-state allocations.
	for {
		if _, err := rd.NextPacket(); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("warmup NextPacket failed: %v", err)
		}
	}

	allocs := testing.AllocsPerRun(100, func() {
		if err := rd.ResetToOffset(0); err != nil {
			t.Fatalf("ResetToOffset failed: %v", err)
		}
		for {
			_, err := rd.NextPacket()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("NextPacket failed: %v", err)
			}
		}
	})
	if allocs != 0 {
		t.Errorf("steady-state NextPacket allocs/run = %v, want 0", allocs)
	}
}
