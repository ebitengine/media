// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp8

import "errors"

const maxDimension = 16384

var (
	errInvalidStartCode  = errors.New("vp8: invalid keyframe start code")
	errInvalidDimensions = errors.New("vp8: invalid frame dimensions")
	errInvalidPartition  = errors.New("vp8: invalid partition size")
	errInvalidVersion    = errors.New("vp8: unsupported bitstream version")
)

type frameHeader struct {
	keyFrame       bool
	version        uint8
	showFrame      bool
	firstPartSize  int
	width          int
	height         int
	horizScale     uint8
	vertScale      uint8
	colorSpace     uint8
	clampType      uint8
	filterType     uint8
	lfLevel        uint8
	sharpness      uint8
	numPartitions  int
	yACQI          int32
	yDCDelta       int32
	y2DCDelta      int32
	y2ACDelta      int32
	uvDCDelta      int32
	uvACDelta      int32
	refreshEntropy bool
	refreshGolden  bool
	refreshAltRef  bool
	copyToGolden   uint8
	copyToAltRef   uint8
	refreshLast    bool
	mbNoSkipCoeff  bool
	probSkipFalse  uint8
	probIntra      uint8
	probLast       uint8
	probGolden     uint8
}

type segmentState struct {
	enabled   bool
	updateMap bool
	absMode   bool
	quantIdx  [4]int8
	lfLevel   [4]int8
	treeProbs [3]uint8
}

type lfDeltaState struct {
	enabled   bool
	refDelta  [4]int8
	modeDelta [4]int8
}

type entropyState struct {
	coeffProbs  [4][8][3][11]uint8
	yModeProbs  [4]uint8
	uvModeProbs [3]uint8
	mvProbs     [2][19]uint8
}

type dequantFactors struct {
	y1DC int32
	y1AC int32
	y2DC int32
	y2AC int32
	uvDC int32
	uvAC int32
}

func (e *entropyState) resetDefaults() {
	e.coeffProbs = defaultCoeffProbs
	e.yModeProbs = defaultYModeProbs
	e.uvModeProbs = defaultUVModeProbs
	e.mvProbs = defaultMVProbs
}

func clampQ(q int32) int32 {
	if q < 0 {
		return 0
	}
	if q > 127 {
		return 127
	}
	return q
}

func (d *Decoder) initDequant() {
	count := 1
	if d.seg.enabled {
		count = 4
	}
	for i := range count {
		q := d.hdr.yACQI
		if d.seg.enabled {
			if d.seg.absMode {
				q = int32(d.seg.quantIdx[i])
			} else {
				q += int32(d.seg.quantIdx[i])
			}
		}
		y2AC := max(acQLookup[clampQ(q+d.hdr.y2ACDelta)]*155/100, 8)
		uvDC := min(dcQLookup[clampQ(q+d.hdr.uvDCDelta)], 132)
		d.dequant[i] = dequantFactors{
			y1DC: dcQLookup[clampQ(q+d.hdr.yDCDelta)],
			y1AC: acQLookup[clampQ(q)],
			y2DC: dcQLookup[clampQ(q+d.hdr.y2DCDelta)] * 2,
			y2AC: y2AC,
			uvDC: uvDC,
			uvAC: acQLookup[clampQ(q+d.hdr.uvACDelta)],
		}
	}
}

func (d *Decoder) parseFrameHeader(pkt []byte) error {
	if len(pkt) < 3 {
		return errTruncated
	}

	tag := uint32(pkt[0]) | uint32(pkt[1])<<8 | uint32(pkt[2])<<16
	h := frameHeader{
		keyFrame:      (tag & 1) == 0,
		version:       uint8((tag >> 1) & 7),
		showFrame:     ((tag >> 4) & 1) != 0,
		firstPartSize: int(tag >> 5),
	}
	if h.version > 3 {
		return errInvalidVersion
	}

	part0Start := 3
	if h.keyFrame {
		if len(pkt) < 10 {
			return errTruncated
		}
		if pkt[3] != 0x9d || pkt[4] != 0x01 || pkt[5] != 0x2a {
			return errInvalidStartCode
		}
		rawW := uint16(pkt[6]) | uint16(pkt[7])<<8
		rawH := uint16(pkt[8]) | uint16(pkt[9])<<8
		h.width = int(rawW & 0x3fff)
		h.horizScale = uint8(rawW >> 14)
		h.height = int(rawH & 0x3fff)
		h.vertScale = uint8(rawH >> 14)
		if h.width < 1 || h.width > maxDimension || h.height < 1 || h.height > maxDimension {
			return errInvalidDimensions
		}
		part0Start = 10
	} else {
		h.width = d.width
		h.height = d.height
	}

	part0End := part0Start + h.firstPartSize
	if h.firstPartSize == 0 || part0End > len(pkt) {
		return errInvalidPartition
	}

	if err := d.part0.init(pkt[part0Start:part0End]); err != nil {
		return err
	}
	bd := &d.part0

	if h.keyFrame {
		h.colorSpace = uint8(bd.readLit(1))
		h.clampType = uint8(bd.readLit(1))

		// Reset persistent state on keyframes (RFC 6386 Sections 9, 10, 13.4, 17.2).
		d.seg = segmentState{
			treeProbs: [3]uint8{255, 255, 255},
		}
		d.lfDelta = lfDeltaState{}
		d.signBias = [4]bool{}
		d.entropy.resetDefaults()
	}

	// Segmentation header (RFC 6386 Section 9.3).
	d.seg.enabled = bd.readFlag()
	if d.seg.enabled {
		d.seg.updateMap = bd.readFlag()
		updateData := bd.readFlag()
		if updateData {
			d.seg.absMode = bd.readFlag()
			for i := range 4 {
				if bd.readFlag() {
					d.seg.quantIdx[i] = int8(bd.readSigned(7))
				} else {
					d.seg.quantIdx[i] = 0
				}
			}
			for i := range 4 {
				if bd.readFlag() {
					d.seg.lfLevel[i] = int8(bd.readSigned(6))
				} else {
					d.seg.lfLevel[i] = 0
				}
			}
		}
		if d.seg.updateMap {
			for i := range 3 {
				if bd.readFlag() {
					d.seg.treeProbs[i] = uint8(bd.readLit(8))
				} else {
					d.seg.treeProbs[i] = 255
				}
			}
		}
	} else {
		d.seg.updateMap = false
	}

	// Loop filter header (RFC 6386 Section 9.4).
	h.filterType = uint8(bd.readLit(1))
	h.lfLevel = uint8(bd.readLit(6))
	h.sharpness = uint8(bd.readLit(3))

	d.lfDelta.enabled = bd.readFlag()
	if d.lfDelta.enabled {
		if bd.readFlag() { // mode_ref_lf_delta_update
			for i := range 4 {
				if bd.readFlag() {
					d.lfDelta.refDelta[i] = int8(bd.readSigned(6))
				}
			}
			for i := range 4 {
				if bd.readFlag() {
					d.lfDelta.modeDelta[i] = int8(bd.readSigned(6))
				}
			}
		}
	}

	// Token partitions (RFC 6386 Section 9.5).
	log2Parts := bd.readLit(2)
	h.numPartitions = 1 << log2Parts

	// Quantizer indices (RFC 6386 Section 9.6).
	h.yACQI = int32(bd.readLit(7))
	if bd.readFlag() {
		h.yDCDelta = bd.readSigned(4)
	}
	if bd.readFlag() {
		h.y2DCDelta = bd.readSigned(4)
	}
	if bd.readFlag() {
		h.y2ACDelta = bd.readSigned(4)
	}
	if bd.readFlag() {
		h.uvDCDelta = bd.readSigned(4)
	}
	if bd.readFlag() {
		h.uvACDelta = bd.readSigned(4)
	}

	// Reference frame refresh flags (RFC 6386 Sections 9.7, 9.8, 19.2).
	if h.keyFrame {
		h.refreshEntropy = bd.readFlag()
		h.refreshGolden = true
		h.refreshAltRef = true
		h.refreshLast = true
	} else {
		h.refreshGolden = bd.readFlag()
		h.refreshAltRef = bd.readFlag()
		if !h.refreshGolden {
			h.copyToGolden = uint8(bd.readLit(2))
		}
		if !h.refreshAltRef {
			h.copyToAltRef = uint8(bd.readLit(2))
		}
		d.signBias[refGolden] = bd.readFlag()
		d.signBias[refAltRef] = bd.readFlag()
		h.refreshEntropy = bd.readFlag()
		h.refreshLast = bd.readFlag()
	}

	// Save entropy state before frame-specific updates when refresh_entropy_probs == 0.
	if !h.refreshEntropy {
		d.savedEntropy = d.entropy
	}

	// DCT coefficient probability updates (RFC 6386 Section 13.4).
	for i := range 4 {
		for j := range 8 {
			for k := range 3 {
				for t := range 11 {
					if bd.readBool(coeffUpdateProbs[i][j][k][t]) {
						d.entropy.coeffProbs[i][j][k][t] = uint8(bd.readLit(8))
					}
				}
			}
		}
	}

	// Remaining frame header (RFC 6386 Sections 9.10, 9.11).
	h.mbNoSkipCoeff = bd.readFlag()
	if h.mbNoSkipCoeff {
		h.probSkipFalse = uint8(bd.readLit(8))
	}

	if !h.keyFrame {
		h.probIntra = uint8(bd.readLit(8))
		h.probLast = uint8(bd.readLit(8))
		h.probGolden = uint8(bd.readLit(8))

		if bd.readFlag() {
			for i := range 4 {
				d.entropy.yModeProbs[i] = uint8(bd.readLit(8))
			}
		}
		if bd.readFlag() {
			for i := range 3 {
				d.entropy.uvModeProbs[i] = uint8(bd.readLit(8))
			}
		}
		for i := range 2 {
			for j := range 19 {
				if bd.readBool(mvUpdateProbs[i][j]) {
					x := uint8(bd.readLit(7))
					if x == 0 {
						d.entropy.mvProbs[i][j] = 1
					} else {
						d.entropy.mvProbs[i][j] = x << 1
					}
				}
			}
		}
	}

	// Parse token partition offsets and initialize token bool decoders.
	sizeTableBytes := 3 * (h.numPartitions - 1)
	if part0End+sizeTableBytes > len(pkt) {
		return errInvalidPartition
	}
	off := part0End + sizeTableBytes
	for i := range h.numPartitions - 1 {
		p := part0End + i*3
		sz := int(pkt[p]) | int(pkt[p+1])<<8 | int(pkt[p+2])<<16
		if off+sz > len(pkt) {
			return errInvalidPartition
		}
		if err := d.tokenDec[i].init(pkt[off : off+sz]); err != nil {
			return err
		}
		off += sz
	}
	if err := d.tokenDec[h.numPartitions-1].init(pkt[off:]); err != nil {
		return err
	}

	d.hdr = h
	d.initDequant()
	return nil
}
