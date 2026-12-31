// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

// Package vorbis implements a pure-Go Vorbis I audio decoder.
package vorbis

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
)

const (
	packetTypeID      = 1
	packetTypeComment = 3
	packetTypeSetup   = 5

	maxSampleRate = 1 << 24
)

// Header holds metadata parsed from a Vorbis identification header packet.
type Header struct {
	Channels   int
	SampleRate int
	BlockSize0 int // Short block size (64..8192, power of 2)
	BlockSize1 int // Long block size (BlockSize0..8192, power of 2)
}

// ParseIdentificationHeader validates and parses a Vorbis identification header packet.
func ParseIdentificationHeader(pkt []byte) (Header, error) {
	if len(pkt) < 30 {
		return Header{}, errors.New("vorbis: identification header too short")
	}
	if pkt[0] != packetTypeID || string(pkt[1:7]) != "vorbis" {
		return Header{}, errors.New("vorbis: invalid identification header signature")
	}
	if binary.LittleEndian.Uint32(pkt[7:11]) != 0 {
		return Header{}, errors.New("vorbis: unsupported vorbis version")
	}
	channels := int(pkt[11])
	if channels < 1 {
		return Header{}, errors.New("vorbis: invalid channel count")
	}
	sampleRate := binary.LittleEndian.Uint32(pkt[12:16])
	if sampleRate == 0 || sampleRate > maxSampleRate {
		return Header{}, errors.New("vorbis: invalid sample rate")
	}
	bs := pkt[28]
	bs0Exp := bs & 0x0f
	bs1Exp := bs >> 4
	if bs0Exp < 6 || bs0Exp > 13 || bs1Exp < bs0Exp || bs1Exp > 13 {
		return Header{}, errors.New("vorbis: invalid block sizes")
	}
	if pkt[29]&1 == 0 {
		return Header{}, errors.New("vorbis: invalid identification header framing bit")
	}
	return Header{
		Channels:   channels,
		SampleRate: int(sampleRate),
		BlockSize0: 1 << bs0Exp,
		BlockSize1: 1 << bs1Exp,
	}, nil
}

func validateCommentHeader(pkt []byte) error {
	if len(pkt) < 7 {
		return errors.New("vorbis: comment header too short")
	}
	if pkt[0] != packetTypeComment || string(pkt[1:7]) != "vorbis" {
		return errors.New("vorbis: invalid comment header signature")
	}
	pos := uint64(7)
	total := uint64(len(pkt))
	if pos+4 > total {
		return errors.New("vorbis: truncated comment vendor length")
	}
	vendorLen := uint64(binary.LittleEndian.Uint32(pkt[pos : pos+4]))
	pos += 4
	if vendorLen > total-pos {
		return errors.New("vorbis: comment vendor string exceeds packet")
	}
	pos += vendorLen

	if pos+4 > total {
		return errors.New("vorbis: truncated comment list count")
	}
	commentCount := uint64(binary.LittleEndian.Uint32(pkt[pos : pos+4]))
	pos += 4
	if commentCount > (total-pos)/4 {
		return errors.New("vorbis: comment count exceeds packet size")
	}
	for range commentCount {
		cLen := uint64(binary.LittleEndian.Uint32(pkt[pos : pos+4]))
		pos += 4
		if cLen > total-pos {
			return errors.New("vorbis: comment string exceeds packet")
		}
		pos += cLen
	}
	if pos >= total || pkt[pos]&1 == 0 {
		return errors.New("vorbis: invalid comment header framing bit")
	}
	return nil
}

type couplingStep struct {
	magnitude int
	angle     int
}

type mappingConfig struct {
	submaps       int
	couplingSteps []couplingStep
	mux           []int
	submapFloor   []int
	submapResidue []int
}

type modeConfig struct {
	blockFlag bool
	mapping   int
}

// Decoder decodes Vorbis I audio packets into interleaved float32 PCM samples.
type Decoder struct {
	header Header

	codebooks []codebook
	floors    []floorConfig
	residues  []residueConfig
	mappings  []mappingConfig
	modes     []modeConfig
	modeBits  uint

	imdctShort imdctPlan
	imdctLong  imdctPlan
	slopeShort []float32
	slopeLong  []float32

	// Overlap-add state.
	hasPrev   bool
	prevN     int
	prevRight [][]float32

	// Reusable per-packet scratch buffers for zero-allocation steady-state decoding.
	floorBuf          [][]float32
	chanBuf           [][]float32
	noResidue         []bool
	submapOut         [][]float32
	submapDoNotDecode []bool
	floorScratch      floorScratch
	residueScratch    residueScratch
	outBuf            []float32
}

// NewDecoder initializes a Vorbis I decoder from the identification, comment, and setup header packets.
func NewDecoder(idHeader, commentHeader, setupHeader []byte) (*Decoder, error) {
	hdr, err := ParseIdentificationHeader(idHeader)
	if err != nil {
		return nil, err
	}
	if err := validateCommentHeader(commentHeader); err != nil {
		return nil, err
	}

	d := &Decoder{
		header: hdr,
	}
	if err := d.parseSetupHeader(setupHeader); err != nil {
		return nil, err
	}

	d.imdctShort = newIMDCTPlan(hdr.BlockSize0)
	if hdr.BlockSize1 == hdr.BlockSize0 {
		d.imdctLong = d.imdctShort
	} else {
		d.imdctLong = newIMDCTPlan(hdr.BlockSize1)
	}
	d.slopeShort = vorbisSlope(hdr.BlockSize0 / 2)
	if hdr.BlockSize1 == hdr.BlockSize0 {
		d.slopeLong = d.slopeShort
	} else {
		d.slopeLong = vorbisSlope(hdr.BlockSize1 / 2)
	}

	ch := hdr.Channels
	halfMax := hdr.BlockSize1 / 2
	d.prevRight = make([][]float32, ch)
	d.floorBuf = make([][]float32, ch)
	d.chanBuf = make([][]float32, ch)
	for c := range ch {
		d.prevRight[c] = make([]float32, halfMax)
		d.floorBuf[c] = make([]float32, halfMax)
		d.chanBuf[c] = make([]float32, hdr.BlockSize1)
	}
	d.noResidue = make([]bool, ch)
	d.submapOut = make([][]float32, ch)
	d.submapDoNotDecode = make([]bool, ch)
	d.floorScratch.floorInt = make([]int, halfMax)
	var maxFloor0Order, maxFloor0VQDim int
	for _, fc := range d.floors {
		if fc.floorType == 0 && fc.floor0 != nil {
			if fc.floor0.order > maxFloor0Order {
				maxFloor0Order = fc.floor0.order
			}
			for _, b := range fc.floor0.bookList {
				if d.codebooks[b].dimensions > maxFloor0VQDim {
					maxFloor0VQDim = d.codebooks[b].dimensions
				}
			}
		}
	}
	if maxFloor0Order > 0 {
		d.floorScratch.coeffs = make([]float32, maxFloor0Order)
		d.floorScratch.cosCoeffs = make([]float64, maxFloor0Order)
	}
	if maxFloor0VQDim > 0 {
		d.floorScratch.vqTmp = make([]float32, maxFloor0VQDim)
	}
	d.outBuf = make([]float32, 0, halfMax*ch)

	// Preallocate residue scratch for worst-case submap size to avoid allocations during Decode.
	d.residueScratch.res2Buf = make([]float32, ch*halfMax)
	var maxParts int
	for _, rc := range d.residues {
		actual := halfMax
		if rc.residueType == 2 {
			actual = ch * halfMax
		}
		lb := min(rc.begin, actual)
		le := min(rc.end, actual)
		if le > lb {
			p := (le - lb) / rc.partitionSize
			if rc.residueType != 2 {
				p *= ch
			}
			if p > maxParts {
				maxParts = p
			}
		}
	}
	if maxParts > 0 {
		d.residueScratch.classifications = make([]int, maxParts)
	}

	return d, nil
}

func (d *Decoder) parseSetupHeader(pkt []byte) error {
	if len(pkt) < 7 {
		return errors.New("vorbis: setup header too short")
	}
	if pkt[0] != packetTypeSetup || string(pkt[1:7]) != "vorbis" {
		return errors.New("vorbis: invalid setup header signature")
	}

	br := newBitReader(pkt[7:])

	// Codebooks.
	cbCountU, ok := br.readBits(8)
	if !ok {
		return errors.New("vorbis: truncated codebook count")
	}
	cbCount := int(cbCountU) + 1
	d.codebooks = make([]codebook, cbCount)
	for i := range cbCount {
		cb, err := parseCodebook(&br)
		if err != nil {
			return err
		}
		d.codebooks[i] = cb
	}

	// Time domain transforms (placeholder zeros).
	timeCountU, ok := br.readBits(6)
	if !ok {
		return errors.New("vorbis: truncated time domain transform count")
	}
	for range int(timeCountU) + 1 {
		v, ok := br.readBits(16)
		if !ok || v != 0 {
			return errors.New("vorbis: invalid time domain transform value")
		}
	}

	// Floors.
	floorCountU, ok := br.readBits(6)
	if !ok {
		return errors.New("vorbis: truncated floor count")
	}
	floorCount := int(floorCountU) + 1
	d.floors = make([]floorConfig, floorCount)
	for i := range floorCount {
		fc, err := parseFloor(&br, d.codebooks, d.header.BlockSize0, d.header.BlockSize1)
		if err != nil {
			return err
		}
		d.floors[i] = fc
	}

	// Residues.
	resCountU, ok := br.readBits(6)
	if !ok {
		return errors.New("vorbis: truncated residue count")
	}
	resCount := int(resCountU) + 1
	d.residues = make([]residueConfig, resCount)
	for i := range resCount {
		rc, err := parseResidue(&br, d.codebooks)
		if err != nil {
			return err
		}
		d.residues[i] = rc
	}

	// Mappings.
	mapCountU, ok := br.readBits(6)
	if !ok {
		return errors.New("vorbis: truncated mapping count")
	}
	mapCount := int(mapCountU) + 1
	d.mappings = make([]mappingConfig, mapCount)
	chBits := uint(ilog(d.header.Channels - 1))
	for i := range mapCount {
		mt, ok := br.readBits(16)
		if !ok || mt != 0 {
			return errors.New("vorbis: invalid mapping type")
		}
		submaps := 1
		subFlag, ok := br.readBit()
		if !ok {
			return errors.New("vorbis: truncated mapping submap flag")
		}
		if subFlag != 0 {
			smU, ok := br.readBits(4)
			if !ok {
				return errors.New("vorbis: truncated mapping submap count")
			}
			submaps = int(smU) + 1
		}

		var couplingSteps []couplingStep
		polarFlag, ok := br.readBit()
		if !ok {
			return errors.New("vorbis: truncated mapping polar flag")
		}
		if polarFlag != 0 {
			stepsU, ok := br.readBits(8)
			if !ok {
				return errors.New("vorbis: truncated mapping coupling steps")
			}
			steps := int(stepsU) + 1
			couplingSteps = make([]couplingStep, steps)
			for j := range steps {
				magU, ok := br.readBits(chBits)
				if !ok {
					return errors.New("vorbis: truncated mapping magnitude channel")
				}
				angU, ok := br.readBits(chBits)
				if !ok {
					return errors.New("vorbis: truncated mapping angle channel")
				}
				mag := int(magU)
				ang := int(angU)
				if mag == ang || mag >= d.header.Channels || ang >= d.header.Channels {
					return errors.New("vorbis: invalid channel coupling pair")
				}
				couplingSteps[j] = couplingStep{
					magnitude: mag,
					angle:     ang,
				}
			}
		}

		reserved, ok := br.readBits(2)
		if !ok || reserved != 0 {
			return errors.New("vorbis: invalid mapping reserved bits")
		}

		mux := make([]int, d.header.Channels)
		if submaps > 1 {
			for c := range d.header.Channels {
				mU, ok := br.readBits(4)
				if !ok {
					return errors.New("vorbis: truncated mapping mux")
				}
				if int(mU) >= submaps {
					return errors.New("vorbis: mapping mux exceeds submap count")
				}
				mux[c] = int(mU)
			}
		}

		submapFloor := make([]int, submaps)
		submapResidue := make([]int, submaps)
		for s := range submaps {
			if _, ok := br.readBits(8); !ok {
				return errors.New("vorbis: truncated mapping time placeholder")
			}
			flU, ok := br.readBits(8)
			if !ok || int(flU) >= floorCount {
				return errors.New("vorbis: invalid mapping floor index")
			}
			reU, ok := br.readBits(8)
			if !ok || int(reU) >= resCount {
				return errors.New("vorbis: invalid mapping residue index")
			}
			submapFloor[s] = int(flU)
			submapResidue[s] = int(reU)
		}

		d.mappings[i] = mappingConfig{
			submaps:       submaps,
			couplingSteps: couplingSteps,
			mux:           mux,
			submapFloor:   submapFloor,
			submapResidue: submapResidue,
		}
	}

	// Modes.
	modeCountU, ok := br.readBits(6)
	if !ok {
		return errors.New("vorbis: truncated mode count")
	}
	modeCount := int(modeCountU) + 1
	d.modes = make([]modeConfig, modeCount)
	for i := range modeCount {
		bf, ok := br.readBit()
		if !ok {
			return errors.New("vorbis: truncated mode blockflag")
		}
		wt, ok := br.readBits(16)
		if !ok || wt != 0 {
			return errors.New("vorbis: invalid mode window type")
		}
		tt, ok := br.readBits(16)
		if !ok || tt != 0 {
			return errors.New("vorbis: invalid mode transform type")
		}
		mp, ok := br.readBits(8)
		if !ok || int(mp) >= mapCount {
			return errors.New("vorbis: invalid mode mapping index")
		}
		d.modes[i] = modeConfig{
			blockFlag: bf != 0,
			mapping:   int(mp),
		}
	}
	d.modeBits = uint(ilog(modeCount - 1))

	framing, ok := br.readBit()
	if !ok || framing != 1 {
		return errors.New("vorbis: invalid setup header framing bit")
	}

	return nil
}

// SampleRate returns the audio sample rate in Hz.
func (d *Decoder) SampleRate() int {
	return d.header.SampleRate
}

// Channels returns the number of audio channels.
func (d *Decoder) Channels() int {
	return d.header.Channels
}

// BlockSizes returns the short and long block sizes.
func (d *Decoder) BlockSizes() (short, long int) {
	return d.header.BlockSize0, d.header.BlockSize1
}

// PacketBlockSize returns the block size (BlockSize0 or BlockSize1) of an audio packet
// without modifying decoder state.
func (d *Decoder) PacketBlockSize(pkt []byte) (int, error) {
	if len(pkt) == 0 {
		return 0, errors.New("vorbis: empty audio packet")
	}
	br := newBitReader(pkt)
	pktType, ok := br.readBit()
	if !ok || pktType != 0 {
		return 0, errors.New("vorbis: not an audio packet")
	}
	modeIdx, ok := br.readBits(d.modeBits)
	if !ok || int(modeIdx) >= len(d.modes) {
		return 0, fmt.Errorf("vorbis: invalid mode index %d", modeIdx)
	}
	if d.modes[modeIdx].blockFlag {
		return d.header.BlockSize1, nil
	}
	return d.header.BlockSize0, nil
}

// Reset clears overlap-add state so decoding can resume cleanly after a seek.
func (d *Decoder) Reset() {
	d.hasPrev = false
	d.prevN = 0
}

// Decode decodes a single Vorbis audio packet and returns interleaved float32 samples.
// The first audio packet after NewDecoder or Reset initializes the overlap buffer and returns an empty slice.
// The returned slice is valid only until the next Decode or Reset call.
func (d *Decoder) Decode(pkt []byte) ([]float32, error) {
	if len(pkt) == 0 {
		return nil, errors.New("vorbis: empty audio packet")
	}
	br := newBitReader(pkt)
	pktType, ok := br.readBit()
	if !ok || pktType != 0 {
		return nil, errors.New("vorbis: not an audio packet")
	}
	modeIdx, ok := br.readBits(d.modeBits)
	if !ok || int(modeIdx) >= len(d.modes) {
		return nil, fmt.Errorf("vorbis: invalid mode index %d", modeIdx)
	}

	mode := d.modes[modeIdx]
	isLong := mode.blockFlag
	n := d.header.BlockSize0
	if isLong {
		n = d.header.BlockSize1
	}
	halfN := n / 2

	var prevWindowFlag, nextWindowFlag uint32
	if isLong {
		prevWindowFlag, ok = br.readBit()
		if !ok {
			return nil, errors.New("vorbis: truncated previous window flag")
		}
		nextWindowFlag, ok = br.readBit()
		if !ok {
			return nil, errors.New("vorbis: truncated next window flag")
		}
	}

	m := &d.mappings[mode.mapping]
	ch := d.header.Channels

	// 1. Floor curve decode per channel.
	for c := range ch {
		submap := m.mux[c]
		fc := &d.floors[m.submapFloor[submap]]
		noRes, err := fc.decode(&br, d.codebooks, halfN, isLong, &d.floorScratch, d.floorBuf[c])
		if err != nil {
			return nil, err
		}
		if noRes {
			clear(d.floorBuf[c][:halfN])
		}
		d.noResidue[c] = noRes
	}

	// 2. Nonzero vector propagation across coupled channel pairs.
	for _, step := range m.couplingSteps {
		if !d.noResidue[step.magnitude] || !d.noResidue[step.angle] {
			d.noResidue[step.magnitude] = false
			d.noResidue[step.angle] = false
		}
	}

	// 3. Residue decode per submap.
	for s := range m.submaps {
		var subCh int
		for c := range ch {
			if m.mux[c] == s {
				d.submapOut[subCh] = d.chanBuf[c]
				d.submapDoNotDecode[subCh] = d.noResidue[c]
				subCh++
			}
		}
		rc := &d.residues[m.submapResidue[s]]
		rc.decode(&br, d.codebooks, halfN, d.submapOut[:subCh], d.submapDoNotDecode[:subCh], &d.residueScratch)
	}

	// 4. Inverse polar channel coupling in reverse order.
	for _, step := range slices.Backward(m.couplingSteps) {
		inverseCoupling(d.chanBuf[step.magnitude][:halfN], d.chanBuf[step.angle][:halfN])
	}

	// 5. Dot product of residue and floor curve.
	for c := range ch {
		if d.noResidue[c] {
			clear(d.chanBuf[c][:halfN])
		} else {
			buf := d.chanBuf[c]
			fl := d.floorBuf[c]
			for i := range halfN {
				buf[i] *= fl[i]
			}
		}
	}

	// 6. Inverse MDCT and windowing.
	plan := &d.imdctShort
	if isLong {
		plan = &d.imdctLong
	}
	for c := range ch {
		plan.backward(d.chanBuf[c][:halfN], d.chanBuf[c][:n])
		d.applyWindow(d.chanBuf[c][:n], isLong, prevWindowFlag != 0, nextWindowFlag != 0)
	}

	// 7. Overlap-add and interleave.
	if !d.hasPrev {
		for c := range ch {
			copy(d.prevRight[c][:halfN], d.chanBuf[c][halfN:n])
		}
		d.prevN = n
		d.hasPrev = true
		return d.outBuf[:0], nil
	}

	outSamples := (d.prevN + n) / 4
	totalOut := outSamples * ch
	if cap(d.outBuf) < totalOut {
		d.outBuf = make([]float32, totalOut)
	}
	out := d.outBuf[:totalOut]

	prevHalf := d.prevN / 2
	if d.prevN <= n {
		curStart := (n - d.prevN) / 4
		for c := range ch {
			prev := d.prevRight[c]
			cur := d.chanBuf[c]
			for i := range prevHalf {
				out[i*ch+c] = prev[i] + cur[curStart+i]
			}
			for i := prevHalf; i < outSamples; i++ {
				out[i*ch+c] = cur[curStart+i]
			}
		}
	} else {
		prevOverlapStart := (d.prevN - n) / 4
		for c := range ch {
			prev := d.prevRight[c]
			cur := d.chanBuf[c]
			for i := range prevOverlapStart {
				out[i*ch+c] = prev[i]
			}
			for i := range halfN {
				out[(prevOverlapStart+i)*ch+c] = prev[prevOverlapStart+i] + cur[i]
			}
		}
	}

	for c := range ch {
		copy(d.prevRight[c][:halfN], d.chanBuf[c][halfN:n])
	}
	d.prevN = n

	return out, nil
}

func (d *Decoder) applyWindow(samples []float32, isLong, prevLong, nextLong bool) {
	n := len(samples)
	var leftStart, leftEnd, rightStart, rightEnd int
	var leftSlope, rightSlope []float32

	if !isLong {
		leftStart = 0
		leftEnd = n / 2
		leftSlope = d.slopeShort
		rightStart = n / 2
		rightEnd = n
		rightSlope = d.slopeShort
	} else {
		if prevLong {
			leftStart = 0
			leftEnd = n / 2
			leftSlope = d.slopeLong
		} else {
			leftStart = n/4 - d.header.BlockSize0/4
			leftEnd = n/4 + d.header.BlockSize0/4
			leftSlope = d.slopeShort
		}
		if nextLong {
			rightStart = n / 2
			rightEnd = n
			rightSlope = d.slopeLong
		} else {
			rightStart = 3*n/4 - d.header.BlockSize0/4
			rightEnd = 3*n/4 + d.header.BlockSize0/4
			rightSlope = d.slopeShort
		}
	}

	clear(samples[:leftStart])
	for i := range len(leftSlope) {
		samples[leftStart+i] *= leftSlope[i]
	}
	_ = leftEnd
	rightLen := len(rightSlope)
	for i := range rightLen {
		samples[rightStart+i] *= rightSlope[rightLen-1-i]
	}
	clear(samples[rightEnd:])
}

// inverseCoupling applies Vorbis I Section 4.3.4 inverse polar channel coupling in place.
func inverseCoupling(mag, ang []float32) {
	for i := range mag {
		m := mag[i]
		a := ang[i]
		if m > 0 {
			if a > 0 {
				ang[i] = m - a
			} else {
				mag[i] = m + a
				ang[i] = m
			}
		} else {
			if a > 0 {
				ang[i] = m + a
			} else {
				mag[i] = m - a
				ang[i] = m
			}
		}
	}
}
