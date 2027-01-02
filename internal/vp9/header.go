// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp9

import "errors"

var (
	errUnsupportedProfile  = errors.New("vp9: unsupported profile (only Profile 0 is supported)")
	errInvalidFrameMarker  = errors.New("vp9: invalid frame marker")
	errInvalidSyncCode     = errors.New("vp9: invalid frame sync code")
	errInvalidColorSpace   = errors.New("vp9: RGB color space not allowed in Profile 0")
	errInvalidDimensions   = errors.New("vp9: invalid frame dimensions")
	errInvalidHeaderSize   = errors.New("vp9: invalid compressed header size")
	errInterNotImplemented = errors.New("vp9: inter frame decoding not yet implemented")
	errNoKeyframe          = errors.New("vp9: reference frame not initialized")
)

const (
	singleReference     = 0
	compoundReference   = 1
	referenceModeSelect = 2
)

type loopFilterParams struct {
	level        int
	sharpness    int
	deltaEnabled bool
	deltaUpdate  bool
	refDeltas    [4]int
	modeDeltas   [2]int
}

type quantParams struct {
	baseQIdx   int
	deltaQYDC  int
	deltaQUVDC int
	deltaQUVAC int
	lossless   bool
}

type segParams struct {
	enabled          bool
	updateMap        bool
	temporalUpdate   bool
	updateData       bool
	absOrDeltaUpdate bool
	treeProbs        [7]uint8
	predProbs        [3]uint8
	featureEnabled   [8][segLvlMax]bool
	featureData      [8][segLvlMax]int
}

type frameHeader struct {
	profile             int
	showExistingFrame   bool
	frameToShowMapIdx   int
	frameType           int
	showFrame           bool
	errorResilientMode  bool
	intraOnly           bool
	resetFrameContext   int
	refreshFrameFlags   int
	refFrameIdx         [3]int
	refFrameSignBias    [4]bool
	allowHighPrecision  bool
	interpFilter        int
	refreshFrameContext bool
	frameParallelMode   bool
	frameContextIdx     int
	colorSpace          int
	colorRange          int
	width               int
	height              int
	renderWidth         int
	renderHeight        int
	miCols              int
	miRows              int
	sb64Cols            int
	sb64Rows            int
	tileColsLog2        int
	tileRowsLog2        int
	headerSizeInBytes   int
	txMode              int
	referenceMode       int
	compFixedRef        int
	compVarRef          [2]int
	tileDataOffset      int
}

func (h *frameHeader) isIntraOnly() bool {
	return h.frameType == keyFrame || h.intraOnly
}

type frameContext struct {
	txProbs8x8        [2][1]uint8
	txProbs16x16      [2][2]uint8
	txProbs32x32      [2][3]uint8
	coefProbs         [4][2][2][6][6][3]uint8
	skipProbs         [3]uint8
	interModeProbs    [7][3]uint8
	interpFilterProbs [4][2]uint8
	isInterProbs      [4]uint8
	compModeProbs     [5]uint8
	singleRefProbs    [5][2]uint8
	compRefProbs      [5]uint8
	yModeProbs        [4][9]uint8
	uvModeProbs       [10][9]uint8
	partitionProbs    [16][3]uint8
	mvJointProbs      [3]uint8
	mvSignProbs       [2]uint8
	mvClassProbs      [2][10]uint8
	mvClass0Probs     [2]uint8
	mvBitsProbs       [2][10]uint8
	mvClass0FPProbs   [2][2][3]uint8
	mvFPProbs         [2][3]uint8
	mvClass0HPProbs   [2]uint8
	mvHPProbs         [2]uint8
}

func (fc *frameContext) resetDefaults() {
	fc.txProbs8x8 = defaultTxProbs8x8
	fc.txProbs16x16 = defaultTxProbs16x16
	fc.txProbs32x32 = defaultTxProbs32x32
	fc.coefProbs = defaultCoefProbs
	fc.skipProbs = defaultSkipProbs
	fc.interModeProbs = defaultInterModeProbs
	fc.interpFilterProbs = defaultInterpFilterProbs
	fc.isInterProbs = defaultIsInterProbs
	fc.compModeProbs = defaultCompModeProbs
	fc.singleRefProbs = defaultSingleRefProbs
	fc.compRefProbs = defaultCompRefProbs
	fc.yModeProbs = defaultYModeProbs
	fc.uvModeProbs = defaultUVModeProbs
	fc.partitionProbs = defaultPartitionProbs
	fc.mvJointProbs = defaultMVJointProbs
	fc.mvSignProbs = defaultMVSignProbs
	fc.mvClassProbs = defaultMVClassProbs
	fc.mvClass0Probs = defaultMVClass0Probs
	fc.mvBitsProbs = defaultMVBitsProbs
	fc.mvClass0FPProbs = defaultMVClass0FPProbs
	fc.mvFPProbs = defaultMVFPProbs
	fc.mvClass0HPProbs = defaultMVClass0HPProbs
	fc.mvHPProbs = defaultMVHPProbs
}

// probCounts accumulates symbol counts during tile decoding for backward
// probability adaptation (VP9 spec Section 8.4).
type probCounts struct {
	tx8x8      [2][2]uint32
	tx16x16    [2][3]uint32
	tx32x32    [2][4]uint32
	coef       [4][2][2][6][6][4]uint32 // [0]=zero, [1]=one, [2]=gt1, [3]=eob
	eobBranch  [4][2][2][6][6]uint32
	skip       [3][2]uint32
	yMode      [4][10]uint32
	uvMode     [10][10]uint32
	partition  [16][4]uint32
	isInter    [4][2]uint32
	compMode   [5][2]uint32
	singleRef  [5][2][2]uint32
	compRef    [5][2]uint32
	interMode  [7][4]uint32
	interpFilt [4][3]uint32
}

func (d *Decoder) setupPastIndependence() {
	d.seg = segParams{}
	d.lf.refDeltas = [4]int{1, 0, -1, -1}
	d.lf.modeDeltas = [2]int{0, 0}
	d.fc.resetDefaults()
}

func calcMinLog2TileCols(sb64Cols int) int {
	var minLog2 int
	for (64 << minLog2) < sb64Cols {
		minLog2++
	}
	return minLog2
}

func calcMaxLog2TileCols(sb64Cols int) int {
	maxLog2 := 1
	for (sb64Cols >> maxLog2) >= 4 {
		maxLog2++
	}
	return maxLog2 - 1
}

func readDeltaQ(br *bitReader) int {
	if br.readBool() {
		return int(br.readSignedLiteral(4))
	}
	return 0
}

func (d *Decoder) parseUncompressedHeader(data []byte) error {
	var br bitReader
	br.init(data)

	d.hdr = frameHeader{}
	h := &d.hdr

	frameMarker := br.readLiteral(2)
	if br.err != nil {
		return br.err
	}
	if frameMarker != 2 {
		return errInvalidFrameMarker
	}

	profileLow := br.readBit()
	profileHigh := br.readBit()
	h.profile = int((profileHigh << 1) | profileLow)
	if h.profile == 3 {
		if br.readBit() != 0 {
			return errUnsupportedProfile
		}
	}
	if br.err != nil {
		return br.err
	}
	if h.profile != 0 {
		return errUnsupportedProfile
	}

	h.showExistingFrame = br.readBool()
	if h.showExistingFrame {
		h.frameToShowMapIdx = int(br.readLiteral(3))
		return br.err
	}

	h.frameType = int(br.readBit())
	h.showFrame = br.readBool()
	h.errorResilientMode = br.readBool()

	if h.frameType == keyFrame {
		if err := readSyncCode(&br); err != nil {
			return err
		}
		if err := readColorConfigProfile0(&br, h); err != nil {
			return err
		}
		readFrameSize(&br, h)
		readRenderSize(&br, h)
		h.refreshFrameFlags = 0xff
		h.intraOnly = false
	} else {
		if !h.showFrame {
			h.intraOnly = br.readBool()
		}
		if !h.errorResilientMode {
			h.resetFrameContext = int(br.readLiteral(2))
		}
		if h.intraOnly {
			if err := readSyncCode(&br); err != nil {
				return err
			}
			// Profile 0 intra-only frames omit color_config and default to BT.601 4:2:0.
			h.colorSpace = csBT601
			h.refreshFrameFlags = int(br.readLiteral(8))
			readFrameSize(&br, h)
			readRenderSize(&br, h)
		} else {
			h.refreshFrameFlags = int(br.readLiteral(8))
			for i := range 3 {
				h.refFrameIdx[i] = int(br.readLiteral(3))
				h.refFrameSignBias[lastFrame+i] = br.readBool()
			}
			foundRef := false
			for i := range 3 {
				if br.readBool() {
					refIdx := h.refFrameIdx[i]
					if !d.refValid[refIdx] {
						return errNoKeyframe
					}
					h.width = d.refFrames[refIdx].width
					h.height = d.refFrames[refIdx].height
					computeFrameDims(h)
					foundRef = true
					break
				}
			}
			if !foundRef {
				readFrameSize(&br, h)
			}
			readRenderSize(&br, h)
			h.allowHighPrecision = br.readBool()
			if br.readBool() {
				h.interpFilter = interpSwitchable
			} else {
				h.interpFilter = literalToInterpFilter[br.readLiteral(2)]
			}
		}
	}

	if br.err != nil {
		return br.err
	}
	if h.width <= 0 || h.height <= 0 {
		return errInvalidDimensions
	}

	if !h.errorResilientMode {
		h.refreshFrameContext = br.readBool()
		h.frameParallelMode = br.readBool()
	} else {
		h.refreshFrameContext = false
		h.frameParallelMode = true
	}

	h.frameContextIdx = int(br.readLiteral(2))

	if h.isIntraOnly() || h.errorResilientMode {
		d.setupPastIndependence()
		if h.frameType == keyFrame || h.errorResilientMode || h.resetFrameContext == 3 {
			for i := range d.frameContexts {
				d.frameContexts[i] = d.fc
			}
		} else if h.resetFrameContext == 2 {
			d.frameContexts[h.frameContextIdx] = d.fc
		}
		h.frameContextIdx = 0
	} else {
		d.fc = d.frameContexts[h.frameContextIdx]
	}

	// Loop filter params (VP9 spec Section 6.2.8).
	d.lf.level = int(br.readLiteral(6))
	d.lf.sharpness = int(br.readLiteral(3))
	d.lf.deltaEnabled = br.readBool()
	d.lf.deltaUpdate = false
	if d.lf.deltaEnabled {
		d.lf.deltaUpdate = br.readBool()
		if d.lf.deltaUpdate {
			for i := range 4 {
				if br.readBool() {
					d.lf.refDeltas[i] = int(br.readSignedLiteral(6))
				}
			}
			for i := range 2 {
				if br.readBool() {
					d.lf.modeDeltas[i] = int(br.readSignedLiteral(6))
				}
			}
		}
	}

	// Quantization params (VP9 spec Section 6.2.9).
	d.quant.baseQIdx = int(br.readLiteral(8))
	d.quant.deltaQYDC = readDeltaQ(&br)
	d.quant.deltaQUVDC = readDeltaQ(&br)
	d.quant.deltaQUVAC = readDeltaQ(&br)
	d.quant.lossless = d.quant.baseQIdx == 0 &&
		d.quant.deltaQYDC == 0 &&
		d.quant.deltaQUVDC == 0 &&
		d.quant.deltaQUVAC == 0

	// Segmentation params (VP9 spec Section 6.2.11).
	d.seg.updateMap = false
	d.seg.temporalUpdate = false
	d.seg.updateData = false
	d.seg.enabled = br.readBool()
	if d.seg.enabled {
		d.seg.updateMap = br.readBool()
		if d.seg.updateMap {
			for i := range 7 {
				if br.readBool() {
					d.seg.treeProbs[i] = uint8(br.readLiteral(8))
				} else {
					d.seg.treeProbs[i] = 255
				}
			}
			d.seg.temporalUpdate = br.readBool()
			for i := range 3 {
				if d.seg.temporalUpdate && br.readBool() {
					d.seg.predProbs[i] = uint8(br.readLiteral(8))
				} else {
					d.seg.predProbs[i] = 255
				}
			}
		}
		d.seg.updateData = br.readBool()
		if d.seg.updateData {
			d.seg.absOrDeltaUpdate = br.readBool()
			d.seg.featureEnabled = [8][segLvlMax]bool{}
			d.seg.featureData = [8][segLvlMax]int{}
			for i := range 8 {
				for j := range segLvlMax {
					if br.readBool() {
						d.seg.featureEnabled[i][j] = true
						nBits := segFeatureBits[j]
						var val int
						if nBits > 0 {
							val = int(br.readLiteral(nBits))
						}
						if segFeatureSigned[j] && br.readBool() {
							val = -val
						}
						d.seg.featureData[i][j] = val
					}
				}
			}
		}
	}

	// Tile info (VP9 spec Section 6.2.15).
	minLog2 := calcMinLog2TileCols(h.sb64Cols)
	maxLog2 := calcMaxLog2TileCols(h.sb64Cols)
	h.tileColsLog2 = minLog2
	for h.tileColsLog2 < maxLog2 && br.readBool() {
		h.tileColsLog2++
	}
	h.tileRowsLog2 = int(br.readBit())
	if h.tileRowsLog2 != 0 {
		h.tileRowsLog2 += int(br.readBit())
	}

	h.headerSizeInBytes = int(br.readLiteral(16))
	br.byteAlign()
	if br.err != nil {
		return br.err
	}

	uncompEnd := br.byteOffset()
	if h.headerSizeInBytes == 0 || uncompEnd+h.headerSizeInBytes > len(data) {
		return errInvalidHeaderSize
	}
	h.tileDataOffset = uncompEnd + h.headerSizeInBytes
	return nil
}

func readSyncCode(br *bitReader) error {
	b0 := br.readLiteral(8)
	b1 := br.readLiteral(8)
	b2 := br.readLiteral(8)
	if br.err != nil {
		return br.err
	}
	if b0 != 0x49 || b1 != 0x83 || b2 != 0x42 {
		return errInvalidSyncCode
	}
	return nil
}

func readColorConfigProfile0(br *bitReader, h *frameHeader) error {
	h.colorSpace = int(br.readLiteral(3))
	if br.err != nil {
		return br.err
	}
	if h.colorSpace == csRGB {
		return errInvalidColorSpace
	}
	h.colorRange = int(br.readBit())
	return br.err
}

func computeFrameDims(h *frameHeader) {
	h.miCols = (h.width + 7) >> 3
	h.miRows = (h.height + 7) >> 3
	h.sb64Cols = (h.miCols + 7) >> 3
	h.sb64Rows = (h.miRows + 7) >> 3
}

func readFrameSize(br *bitReader, h *frameHeader) {
	h.width = int(br.readLiteral(16)) + 1
	h.height = int(br.readLiteral(16)) + 1
	computeFrameDims(h)
}

func readRenderSize(br *bitReader, h *frameHeader) {
	if br.readBool() {
		h.renderWidth = int(br.readLiteral(16)) + 1
		h.renderHeight = int(br.readLiteral(16)) + 1
	} else {
		h.renderWidth = h.width
		h.renderHeight = h.height
	}
}

func updateMVProb(bd *boolDecoder, prob uint8) uint8 {
	if bd.readBool(252) {
		return uint8((bd.readLit(7) << 1) | 1)
	}
	return prob
}

func (d *Decoder) parseCompressedHeader(data []byte) error {
	var bd boolDecoder
	if err := bd.init(data); err != nil {
		return err
	}

	h := &d.hdr
	fc := &d.fc

	// tx_mode (VP9 spec Section 6.3.1).
	if d.quant.lossless {
		h.txMode = txModeOnly4x4
	} else {
		h.txMode = int(bd.readLit(2))
		if h.txMode == txModeAllow32x32 {
			h.txMode += int(bd.readLit(1))
		}
	}

	// tx_mode_probs (VP9 spec Section 6.3.2).
	if h.txMode == txModeSelect {
		for i := range 2 {
			fc.txProbs8x8[i][0] = bd.readDiffUpdateProb(fc.txProbs8x8[i][0])
		}
		for i := range 2 {
			for j := range 2 {
				fc.txProbs16x16[i][j] = bd.readDiffUpdateProb(fc.txProbs16x16[i][j])
			}
		}
		for i := range 2 {
			for j := range 3 {
				fc.txProbs32x32[i][j] = bd.readDiffUpdateProb(fc.txProbs32x32[i][j])
			}
		}
	}

	// read_coef_probs (VP9 spec Section 6.3.3).
	maxTxSize := min(h.txMode, tx32x32)
	for txSz := 0; txSz <= maxTxSize; txSz++ {
		if !bd.readFlag() {
			continue
		}
		for plane := range 2 {
			for ref := range 2 {
				for band := range 6 {
					maxCtx := 6
					if band == 0 {
						maxCtx = 3
					}
					for ctx := range maxCtx {
						for node := range 3 {
							fc.coefProbs[txSz][plane][ref][band][ctx][node] =
								bd.readDiffUpdateProb(fc.coefProbs[txSz][plane][ref][band][ctx][node])
						}
					}
				}
			}
		}
	}

	// read_skip_prob (VP9 spec Section 6.3.4).
	for i := range 3 {
		fc.skipProbs[i] = bd.readDiffUpdateProb(fc.skipProbs[i])
	}

	if !h.isIntraOnly() {
		// read_inter_mode_probs (Section 6.3.5).
		for i := range 7 {
			for j := range 3 {
				fc.interModeProbs[i][j] = bd.readDiffUpdateProb(fc.interModeProbs[i][j])
			}
		}
		// read_interp_filter_probs (Section 6.3.6).
		if h.interpFilter == interpSwitchable {
			for i := range 4 {
				for j := range 2 {
					fc.interpFilterProbs[i][j] = bd.readDiffUpdateProb(fc.interpFilterProbs[i][j])
				}
			}
		}
		// read_is_inter_probs (Section 6.3.7).
		for i := range 4 {
			fc.isInterProbs[i] = bd.readDiffUpdateProb(fc.isInterProbs[i])
		}
		// frame_reference_mode (Section 6.3.8).
		allowComp := !(h.refFrameSignBias[lastFrame] == h.refFrameSignBias[goldenFrame] &&
			h.refFrameSignBias[lastFrame] == h.refFrameSignBias[altRefFrame])
		if allowComp {
			if bd.readFlag() {
				if bd.readFlag() {
					h.referenceMode = referenceModeSelect
				} else {
					h.referenceMode = compoundReference
				}
			} else {
				h.referenceMode = singleReference
			}
		} else {
			h.referenceMode = singleReference
		}
		// frame_reference_mode_probs (Section 6.3.9).
		if h.referenceMode == referenceModeSelect {
			for i := range 5 {
				fc.compModeProbs[i] = bd.readDiffUpdateProb(fc.compModeProbs[i])
			}
		}
		if h.referenceMode != compoundReference {
			for i := range 5 {
				fc.singleRefProbs[i][0] = bd.readDiffUpdateProb(fc.singleRefProbs[i][0])
				fc.singleRefProbs[i][1] = bd.readDiffUpdateProb(fc.singleRefProbs[i][1])
			}
		}
		if h.referenceMode != singleReference {
			for i := range 5 {
				fc.compRefProbs[i] = bd.readDiffUpdateProb(fc.compRefProbs[i])
			}
		}
		// read_y_mode_probs (Section 6.3.10).
		for i := range 4 {
			for j := range 9 {
				fc.yModeProbs[i][j] = bd.readDiffUpdateProb(fc.yModeProbs[i][j])
			}
		}
		// read_partition_probs (Section 6.3.11).
		for i := range 16 {
			for j := range 3 {
				fc.partitionProbs[i][j] = bd.readDiffUpdateProb(fc.partitionProbs[i][j])
			}
		}
		// mv_probs (Section 6.3.12).
		for i := range 3 {
			fc.mvJointProbs[i] = updateMVProb(&bd, fc.mvJointProbs[i])
		}
		for i := range 2 {
			fc.mvSignProbs[i] = updateMVProb(&bd, fc.mvSignProbs[i])
			for j := range 10 {
				fc.mvClassProbs[i][j] = updateMVProb(&bd, fc.mvClassProbs[i][j])
			}
			fc.mvClass0Probs[i] = updateMVProb(&bd, fc.mvClass0Probs[i])
			for j := range 10 {
				fc.mvBitsProbs[i][j] = updateMVProb(&bd, fc.mvBitsProbs[i][j])
			}
		}
		for i := range 2 {
			for j := range 2 {
				for k := range 3 {
					fc.mvClass0FPProbs[i][j][k] = updateMVProb(&bd, fc.mvClass0FPProbs[i][j][k])
				}
			}
			for j := range 3 {
				fc.mvFPProbs[i][j] = updateMVProb(&bd, fc.mvFPProbs[i][j])
			}
		}
		if h.allowHighPrecision {
			for i := range 2 {
				fc.mvClass0HPProbs[i] = updateMVProb(&bd, fc.mvClass0HPProbs[i])
				fc.mvHPProbs[i] = updateMVProb(&bd, fc.mvHPProbs[i])
			}
		}
	}

	return nil
}

// adaptProbs performs backward probability adaptation at the end of frame decoding
// when frame_parallel_decoding_mode == 0 and error_resilient_mode == 0.
func (d *Decoder) adaptProbs() {
	fc := &d.fc
	ct := &d.counts

	// Adapt coefficient probabilities (VP9 spec Section 8.4.1).
	maxTxSize := min(d.hdr.txMode, tx32x32)
	countSat := uint32(24)
	updateFactor := uint32(112)
	if d.hdr.isIntraOnly() {
		updateFactor = 128
	}
	for txSz := 0; txSz <= maxTxSize; txSz++ {
		for plane := range 2 {
			for ref := range 2 {
				for band := range 6 {
					maxCtx := 6
					if band == 0 {
						maxCtx = 3
					}
					for ctx := range maxCtx {
						n0 := ct.coef[txSz][plane][ref][band][ctx][0]
						n1 := ct.coef[txSz][plane][ref][band][ctx][1]
						n2 := ct.coef[txSz][plane][ref][band][ctx][2]
						neob := ct.coef[txSz][plane][ref][band][ctx][3]
						eobBranch := ct.eobBranch[txSz][plane][ref][band][ctx]

						var branchCt [3][2]uint32
						branchCt[0] = [2]uint32{neob, eobBranch - neob}
						branchCt[1] = [2]uint32{n0, n1 + n2}
						branchCt[2] = [2]uint32{n1, n2}

						for node := range 3 {
							c0 := branchCt[node][0]
							c1 := branchCt[node][1]
							tot := c0 + c1
							if tot == 0 {
								continue
							}
							prob := (c0*256 + (tot >> 1)) / tot
							if prob < 1 {
								prob = 1
							} else if prob > 255 {
								prob = 255
							}
							count := min(tot, countSat)
							factor := (updateFactor * count) / countSat
							pre := uint32(fc.coefProbs[txSz][plane][ref][band][ctx][node])
							fc.coefProbs[txSz][plane][ref][band][ctx][node] = uint8((pre*(256-factor) + prob*factor + 128) >> 8)
						}
					}
				}
			}
		}
	}

	// Adapt skip probs.
	for i := range 3 {
		fc.skipProbs[i] = mergeProb(fc.skipProbs[i], ct.skip[i][0], ct.skip[i][1])
	}

	// Adapt tx probs.
	if d.hdr.txMode == txModeSelect {
		for i := range 2 {
			fc.txProbs8x8[i][0] = mergeProb(fc.txProbs8x8[i][0], ct.tx8x8[i][0], ct.tx8x8[i][1])
			fc.txProbs16x16[i][0] = mergeProb(fc.txProbs16x16[i][0], ct.tx16x16[i][0], ct.tx16x16[i][1]+ct.tx16x16[i][2])
			fc.txProbs16x16[i][1] = mergeProb(fc.txProbs16x16[i][1], ct.tx16x16[i][1], ct.tx16x16[i][2])
			fc.txProbs32x32[i][0] = mergeProb(fc.txProbs32x32[i][0], ct.tx32x32[i][0], ct.tx32x32[i][1]+ct.tx32x32[i][2]+ct.tx32x32[i][3])
			fc.txProbs32x32[i][1] = mergeProb(fc.txProbs32x32[i][1], ct.tx32x32[i][1], ct.tx32x32[i][2]+ct.tx32x32[i][3])
			fc.txProbs32x32[i][2] = mergeProb(fc.txProbs32x32[i][2], ct.tx32x32[i][2], ct.tx32x32[i][3])
		}
	}

	if !d.hdr.isIntraOnly() {
		for i := range 4 {
			fc.isInterProbs[i] = mergeProb(fc.isInterProbs[i], ct.isInter[i][0], ct.isInter[i][1])
		}
		for i := range 5 {
			fc.compModeProbs[i] = mergeProb(fc.compModeProbs[i], ct.compMode[i][0], ct.compMode[i][1])
			fc.compRefProbs[i] = mergeProb(fc.compRefProbs[i], ct.compRef[i][0], ct.compRef[i][1])
			fc.singleRefProbs[i][0] = mergeProb(fc.singleRefProbs[i][0], ct.singleRef[i][0][0], ct.singleRef[i][0][1])
			fc.singleRefProbs[i][1] = mergeProb(fc.singleRefProbs[i][1], ct.singleRef[i][1][0], ct.singleRef[i][1][1])
		}
		for i := range 16 {
			c := ct.partition[i]
			fc.partitionProbs[i][0] = mergeProb(fc.partitionProbs[i][0], c[0], c[1]+c[2]+c[3])
			fc.partitionProbs[i][1] = mergeProb(fc.partitionProbs[i][1], c[1], c[2]+c[3])
			fc.partitionProbs[i][2] = mergeProb(fc.partitionProbs[i][2], c[2], c[3])
		}
		for i := range 4 {
			adaptIntraModeProbs(&fc.yModeProbs[i], &ct.yMode[i])
		}
		for i := range 10 {
			adaptIntraModeProbs(&fc.uvModeProbs[i], &ct.uvMode[i])
		}
	}
}

func adaptIntraModeProbs(probs *[9]uint8, c *[10]uint32) {
	// Matches intraModeTree structure.
	b0 := c[dcPred]
	b1 := c[tmPred]
	b2 := c[vPred]
	b3 := c[hPred] + c[d135Pred] + c[d117Pred]
	b4 := c[d45Pred] + c[d63Pred] + c[d153Pred] + c[d207Pred]
	probs[0] = mergeProb(probs[0], b0, b1+b2+b3+b4)
	probs[1] = mergeProb(probs[1], b1, b2+b3+b4)
	probs[2] = mergeProb(probs[2], b2, b3+b4)
	probs[3] = mergeProb(probs[3], b3, b4)
	probs[4] = mergeProb(probs[4], c[hPred], c[d135Pred]+c[d117Pred])
	probs[5] = mergeProb(probs[5], c[d135Pred], c[d117Pred])
	probs[6] = mergeProb(probs[6], c[d45Pred], c[d63Pred]+c[d153Pred]+c[d207Pred])
	probs[7] = mergeProb(probs[7], c[d63Pred], c[d153Pred]+c[d207Pred])
	probs[8] = mergeProb(probs[8], c[d153Pred], c[d207Pred])
}
