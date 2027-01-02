// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

// Package vp9 implements a pure-Go VP9 Profile 0 (8-bit 4:2:0) video decoder.
package vp9

import (
	"encoding/binary"
	"errors"
	"image"
)

var errInvalidTile = errors.New("vp9: invalid tile data")

type frameBuf struct {
	img    image.YCbCr
	width  int
	height int
}

func (f *frameBuf) ensureSize(width, height int) {
	miCols := (width + 7) >> 3
	miRows := (height + 7) >> 3
	sb64Cols := (miCols + 7) >> 3
	sb64Rows := (miRows + 7) >> 3

	yStride := sb64Cols * 64
	cStride := sb64Cols * 32
	yLen := yStride * sb64Rows * 64
	cLen := cStride * sb64Rows * 32

	if cap(f.img.Y) < yLen {
		f.img.Y = make([]byte, yLen)
	} else {
		f.img.Y = f.img.Y[:yLen]
	}
	if cap(f.img.Cb) < cLen {
		f.img.Cb = make([]byte, cLen)
	} else {
		f.img.Cb = f.img.Cb[:cLen]
	}
	if cap(f.img.Cr) < cLen {
		f.img.Cr = make([]byte, cLen)
	} else {
		f.img.Cr = f.img.Cr[:cLen]
	}
	f.img.YStride = yStride
	f.img.CStride = cStride
	f.img.SubsampleRatio = image.YCbCrSubsampleRatio420
	f.img.Rect = image.Rect(0, 0, width, height)
	f.width = width
	f.height = height
}

type modeInfo struct {
	bsize    uint8
	txSize   uint8
	yMode    uint8
	uvMode   uint8
	subModes [4]uint8
	refFrame uint8
	segID    uint8
	skip     bool
}

// Decoder decodes raw VP9 frame or superframe payloads into YCbCr images.
type Decoder struct {
	// 9 frame buffers: up to 8 reference slots plus 1 active decode buffer.
	bufs      [9]frameBuf
	refMap    [8]int
	refValid  [8]bool
	refFrames [8]struct {
		width  int
		height int
	}

	hdr           frameHeader
	lf            loopFilterParams
	quant         quantParams
	seg           segParams
	fc            frameContext
	frameContexts [4]frameContext
	counts        probCounts

	miGrid    []modeInfo
	abovePart []uint8
	aboveCtxY []uint8
	aboveCtxU []uint8
	aboveCtxV []uint8
	leftPart  [8]uint8
	leftCtxY  [16]uint8
	leftCtxU  [8]uint8
	leftCtxV  [8]uint8

	coefBuf    [1024]int32
	tmpBuf     [1024]int32
	tokenCache [1024]uint8
}

// NewDecoder returns a new VP9 Profile 0 decoder.
func NewDecoder() *Decoder {
	d := &Decoder{}
	d.Reset()
	return d
}

// Reset clears reference frame state and decoder contexts.
func (d *Decoder) Reset() {
	for i := range d.refMap {
		d.refMap[i] = i
		d.refValid[i] = false
		d.refFrames[i].width = 0
		d.refFrames[i].height = 0
	}
	d.hdr = frameHeader{}
	d.lf = loopFilterParams{}
	d.quant = quantParams{}
	d.seg = segParams{}
	d.fc.resetDefaults()
	for i := range d.frameContexts {
		d.frameContexts[i].resetDefaults()
	}
}

func (d *Decoder) ensureFrameState(miCols, miRows int) {
	sb64Cols := (miCols + 7) >> 3
	sb64Rows := (miRows + 7) >> 3
	gridLen := sb64Cols * 8 * sb64Rows * 8
	if cap(d.miGrid) < gridLen {
		d.miGrid = make([]modeInfo, gridLen)
	} else {
		d.miGrid = d.miGrid[:gridLen]
	}

	partLen := sb64Cols * 8
	if cap(d.abovePart) < partLen {
		d.abovePart = make([]uint8, partLen)
	} else {
		d.abovePart = d.abovePart[:partLen]
	}

	yCtxLen := sb64Cols * 16
	if cap(d.aboveCtxY) < yCtxLen {
		d.aboveCtxY = make([]uint8, yCtxLen)
	} else {
		d.aboveCtxY = d.aboveCtxY[:yCtxLen]
	}

	cCtxLen := sb64Cols * 8
	if cap(d.aboveCtxU) < cCtxLen {
		d.aboveCtxU = make([]uint8, cCtxLen)
	} else {
		d.aboveCtxU = d.aboveCtxU[:cCtxLen]
	}
	if cap(d.aboveCtxV) < cCtxLen {
		d.aboveCtxV = make([]uint8, cCtxLen)
	} else {
		d.aboveCtxV = d.aboveCtxV[:cCtxLen]
	}
}

func (d *Decoder) pickFreeBuf() int {
	var used [9]bool
	for i := range 8 {
		if d.refValid[i] {
			used[d.refMap[i]] = true
		}
	}
	for i := range 9 {
		if !used[i] {
			return i
		}
	}
	return 0
}

// Decode decodes a single VP9 packet (raw frame or superframe).
// The returned image is owned by Decoder and remains valid until the next Decode or Reset call.
func (d *Decoder) Decode(pkt []byte) (img *image.YCbCr, show bool, err error) {
	var frameBufs [8][]byte
	frames, err := parseSuperframe(pkt, &frameBufs)
	if err != nil {
		return nil, false, err
	}

	var lastImg *image.YCbCr
	var lastShow bool
	for _, frame := range frames {
		lastImg, lastShow, err = d.decodeFrame(frame)
		if err != nil {
			return nil, false, err
		}
	}
	return lastImg, lastShow, nil
}

func (d *Decoder) decodeFrame(data []byte) (*image.YCbCr, bool, error) {
	if err := d.parseUncompressedHeader(data); err != nil {
		return nil, false, err
	}

	if d.hdr.showExistingFrame {
		slot := d.hdr.frameToShowMapIdx
		if !d.refValid[slot] {
			return nil, false, errNoKeyframe
		}
		return &d.bufs[d.refMap[slot]].img, true, nil
	}

	compStart := d.hdr.tileDataOffset - d.hdr.headerSizeInBytes
	if err := d.parseCompressedHeader(data[compStart:d.hdr.tileDataOffset]); err != nil {
		return nil, false, err
	}

	if !d.hdr.isIntraOnly() {
		return nil, false, errInterNotImplemented
	}

	d.ensureFrameState(d.hdr.miCols, d.hdr.miRows)

	curIdx := d.pickFreeBuf()
	cur := &d.bufs[curIdx]
	cur.ensureSize(d.hdr.width, d.hdr.height)

	d.counts = probCounts{}

	if err := d.decodeTiles(data[d.hdr.tileDataOffset:], cur); err != nil {
		return nil, false, err
	}

	if d.lf.level > 0 {
		d.applyLoopFilter(cur)
	}

	if !d.hdr.frameParallelMode && !d.hdr.errorResilientMode {
		d.adaptProbs()
	}
	if d.hdr.refreshFrameContext {
		d.frameContexts[d.hdr.frameContextIdx] = d.fc
	}

	// Update reference frame slots.
	for i := range 8 {
		if (d.hdr.refreshFrameFlags & (1 << i)) != 0 {
			d.refMap[i] = curIdx
			d.refValid[i] = true
			d.refFrames[i].width = d.hdr.width
			d.refFrames[i].height = d.hdr.height
		}
	}

	return &cur.img, d.hdr.showFrame, nil
}

func getTileOffset(idx, miSize, log2 int) int {
	sb64s := (miSize + 7) >> 3
	off := min(((idx*sb64s)>>log2)<<3, miSize)
	return off
}

func (d *Decoder) decodeTiles(tileData []byte, cur *frameBuf) error {
	h := &d.hdr
	tileCols := 1 << h.tileColsLog2
	tileRows := 1 << h.tileRowsLog2

	pos := 0
	var bd boolDecoder

	for tileRow := range tileRows {
		miRowStart := getTileOffset(tileRow, h.miRows, h.tileRowsLog2)
		miRowEnd := getTileOffset(tileRow+1, h.miRows, h.tileRowsLog2)

		for tileCol := range tileCols {
			miColStart := getTileOffset(tileCol, h.miCols, h.tileColsLog2)
			miColEnd := getTileOffset(tileCol+1, h.miCols, h.tileColsLog2)
			lastTile := tileRow == tileRows-1 && tileCol == tileCols-1

			var slice []byte
			if lastTile {
				if pos >= len(tileData) {
					return errInvalidTile
				}
				slice = tileData[pos:]
				pos = len(tileData)
			} else {
				if pos+4 > len(tileData) {
					return errInvalidTile
				}
				tileSize := int(binary.BigEndian.Uint32(tileData[pos : pos+4]))
				pos += 4
				if tileSize <= 0 || pos+tileSize > len(tileData) {
					return errInvalidTile
				}
				slice = tileData[pos : pos+tileSize]
				pos += tileSize
			}

			if err := bd.init(slice); err != nil {
				return err
			}

			// Clear above contexts for this tile's column range.
			clear(d.abovePart[miColStart:miColEnd])
			clear(d.aboveCtxY[miColStart*2 : miColEnd*2])
			clear(d.aboveCtxU[miColStart:miColEnd])
			clear(d.aboveCtxV[miColStart:miColEnd])

			for miRow := miRowStart; miRow < miRowEnd; miRow += 8 {
				clear(d.leftPart[:])
				clear(d.leftCtxY[:])
				clear(d.leftCtxU[:])
				clear(d.leftCtxV[:])

				for miCol := miColStart; miCol < miColEnd; miCol += 8 {
					d.decodePartition(&bd, cur, miRow, miCol, block64x64, miRowStart, miColStart, miColEnd)
				}
			}
		}
	}

	return nil
}

func (d *Decoder) decodePartition(bd *boolDecoder, cur *frameBuf, miRow, miCol, bsize, tileRowStart, tileColStart, tileColEnd int) {
	h := &d.hdr
	if miRow >= h.miRows || miCol >= h.miCols {
		return
	}

	bsl := miWidthLog2[bsize]
	half := num8x8BlocksWide[bsize] >> 1
	hasRows := (miRow + half) < h.miRows
	hasCols := (miCol + half) < h.miCols

	above := int((d.abovePart[miCol] >> bsl) & 1)
	left := int((d.leftPart[miRow&7] >> bsl) & 1)
	ctx := bsl*4 + left*2 + above

	var probs []uint8
	if h.isIntraOnly() {
		probs = kfPartitionProbs[ctx][:]
	} else {
		probs = d.fc.partitionProbs[ctx][:]
	}

	var partition int
	if bsize == block8x8 {
		partition = bd.readTree(partitionTree, probs)
	} else if hasRows && hasCols {
		partition = bd.readTree(partitionTree, probs)
	} else if hasCols {
		if bd.readBool(probs[1]) {
			partition = partitionSplit
		} else {
			partition = partitionHorz
		}
	} else if hasRows {
		if bd.readBool(probs[2]) {
			partition = partitionSplit
		} else {
			partition = partitionVert
		}
	} else {
		partition = partitionSplit
	}

	if !h.isIntraOnly() && !h.frameParallelMode && !h.errorResilientMode {
		d.counts.partition[ctx][partition]++
	}

	subsize := subsizeLookup[partition][bsize]
	if bsize == block8x8 {
		d.decodeBlock(bd, cur, miRow, miCol, subsize, tileRowStart, tileColStart, tileColEnd)
		return
	}

	switch partition {
	case partitionNone:
		d.decodeBlock(bd, cur, miRow, miCol, subsize, tileRowStart, tileColStart, tileColEnd)
	case partitionHorz:
		d.decodeBlock(bd, cur, miRow, miCol, subsize, tileRowStart, tileColStart, tileColEnd)
		if hasRows {
			d.decodeBlock(bd, cur, miRow+half, miCol, subsize, tileRowStart, tileColStart, tileColEnd)
		}
	case partitionVert:
		d.decodeBlock(bd, cur, miRow, miCol, subsize, tileRowStart, tileColStart, tileColEnd)
		if hasCols {
			d.decodeBlock(bd, cur, miRow, miCol+half, subsize, tileRowStart, tileColStart, tileColEnd)
		}
	case partitionSplit:
		d.decodePartition(bd, cur, miRow, miCol, subsize, tileRowStart, tileColStart, tileColEnd)
		d.decodePartition(bd, cur, miRow, miCol+half, subsize, tileRowStart, tileColStart, tileColEnd)
		d.decodePartition(bd, cur, miRow+half, miCol, subsize, tileRowStart, tileColStart, tileColEnd)
		d.decodePartition(bd, cur, miRow+half, miCol+half, subsize, tileRowStart, tileColStart, tileColEnd)
	}
}

func (d *Decoder) miStride() int {
	return d.hdr.sb64Cols * 8
}

func (d *Decoder) decodeBlock(bd *boolDecoder, cur *frameBuf, miRow, miCol, bsize, tileRowStart, tileColStart, tileColEnd int) {
	h := &d.hdr
	miStride := d.miStride()

	haveAbove := miRow > tileRowStart
	haveLeft := miCol > tileColStart

	var aboveMI, leftMI modeInfo
	if haveAbove {
		aboveMI = d.miGrid[(miRow-1)*miStride+miCol]
	}
	if haveLeft {
		leftMI = d.miGrid[miRow*miStride+miCol-1]
	}

	var mi modeInfo
	mi.bsize = uint8(bsize)
	mi.refFrame = intraFrame

	// Segment ID.
	if d.seg.enabled && d.seg.updateMap {
		mi.segID = uint8(bd.readTree(segTree, d.seg.treeProbs[:]))
	}

	updateCounts := !h.frameParallelMode && !h.errorResilientMode

	// Skip flag.
	if d.seg.enabled && d.seg.featureEnabled[mi.segID][segLvlSkip] {
		mi.skip = true
	} else {
		var skipCtx int
		if haveAbove && aboveMI.skip {
			skipCtx++
		}
		if haveLeft && leftMI.skip {
			skipCtx++
		}
		mi.skip = bd.readBool(d.fc.skipProbs[skipCtx])
		if updateCounts {
			if mi.skip {
				d.counts.skip[skipCtx][1]++
			} else {
				d.counts.skip[skipCtx][0]++
			}
		}
	}

	// Transform size (VP9 spec Section 6.4.5: intra blocks always allow tx_size selection even if skip is set).
	maxTx := maxTxSizeLookup[bsize]
	if d.quant.lossless {
		mi.txSize = tx4x4
	} else if h.txMode == txModeSelect && bsize >= block8x8 {
		aboveTx := maxTx
		leftTx := maxTx
		if haveAbove && !aboveMI.skip {
			aboveTx = int(aboveMI.txSize)
		}
		if haveLeft && !leftMI.skip {
			leftTx = int(leftMI.txSize)
		}
		if !haveLeft {
			leftTx = aboveTx
		}
		if !haveAbove {
			aboveTx = leftTx
		}
		var txCtx int
		if aboveTx+leftTx > maxTx {
			txCtx = 1
		}
		var txSz int
		switch maxTx {
		case tx8x8:
			txSz = bd.readTree(txSize8x8Tree, d.fc.txProbs8x8[txCtx][:])
			if updateCounts {
				d.counts.tx8x8[txCtx][txSz]++
			}
		case tx16x16:
			txSz = bd.readTree(txSize16x16Tree, d.fc.txProbs16x16[txCtx][:])
			if updateCounts {
				d.counts.tx16x16[txCtx][txSz]++
			}
		case tx32x32:
			txSz = bd.readTree(txSize32x32Tree, d.fc.txProbs32x32[txCtx][:])
			if updateCounts {
				d.counts.tx32x32[txCtx][txSz]++
			}
		}
		mi.txSize = uint8(txSz)
	} else {
		txSz := min(h.txMode, maxTx)
		mi.txSize = uint8(txSz)
	}

	// Intra modes (keyframe / intra-only).
	if bsize >= block8x8 {
		aboveMode := dcPred
		leftMode := dcPred
		if haveAbove {
			aboveMode = int(aboveMI.subModes[2])
		}
		if haveLeft {
			leftMode = int(leftMI.subModes[1])
		}
		yMode := uint8(bd.readTree(intraModeTree, kfYModeProbs[aboveMode][leftMode][:]))
		mi.yMode = yMode
		mi.subModes = [4]uint8{yMode, yMode, yMode, yMode}
	} else {
		above0, above1 := dcPred, dcPred
		left0, left2 := dcPred, dcPred
		if haveAbove {
			above0 = int(aboveMI.subModes[2])
			above1 = int(aboveMI.subModes[3])
		}
		if haveLeft {
			left0 = int(leftMI.subModes[1])
			left2 = int(leftMI.subModes[3])
		}
		switch bsize {
		case block4x4:
			m0 := uint8(bd.readTree(intraModeTree, kfYModeProbs[above0][left0][:]))
			m1 := uint8(bd.readTree(intraModeTree, kfYModeProbs[above1][m0][:]))
			m2 := uint8(bd.readTree(intraModeTree, kfYModeProbs[m0][left2][:]))
			m3 := uint8(bd.readTree(intraModeTree, kfYModeProbs[m1][m2][:]))
			mi.subModes = [4]uint8{m0, m1, m2, m3}
		case block4x8:
			m0 := uint8(bd.readTree(intraModeTree, kfYModeProbs[above0][left0][:]))
			m1 := uint8(bd.readTree(intraModeTree, kfYModeProbs[above1][m0][:]))
			mi.subModes = [4]uint8{m0, m1, m0, m1}
		case block8x4:
			m0 := uint8(bd.readTree(intraModeTree, kfYModeProbs[above0][left0][:]))
			m2 := uint8(bd.readTree(intraModeTree, kfYModeProbs[m0][left2][:]))
			mi.subModes = [4]uint8{m0, m0, m2, m2}
		}
		mi.yMode = mi.subModes[3]
	}
	mi.uvMode = uint8(bd.readTree(intraModeTree, kfUVModeProbs[mi.yMode][:]))

	// Populate MI grid.
	bw := num8x8BlocksWide[bsize]
	bh := num8x8BlocksHigh[bsize]
	for r := range bh {
		if miRow+r >= h.miRows {
			break
		}
		rowOff := (miRow + r) * miStride
		for c := range bw {
			if miCol+c >= h.miCols {
				break
			}
			d.miGrid[rowOff+miCol+c] = mi
		}
	}

	// Update partition context.
	var aboveMask, leftMask uint8
	if bsize == block4x4 || bsize == block4x8 {
		aboveMask = 0x0f
	} else {
		aboveMask = uint8(0x0f &^ ((1 << (miWidthLog2[bsize] + 1)) - 1))
	}
	if bsize == block4x4 || bsize == block8x4 {
		leftMask = 0x0f
	} else {
		leftMask = uint8(0x0f &^ ((1 << (miHeightLog2[bsize] + 1)) - 1))
	}
	for c := range bw {
		if miCol+c < len(d.abovePart) {
			d.abovePart[miCol+c] = aboveMask
		}
	}
	for r := range bh {
		if (miRow&7)+r < 8 {
			d.leftPart[(miRow&7)+r] = leftMask
		}
	}

	// Decode residuals and reconstruct Y, Cb, Cr planes.
	d.decodeBlockPlane(bd, cur, 0, miRow, miCol, &mi, tileRowStart, tileColStart, tileColEnd)
	d.decodeBlockPlane(bd, cur, 1, miRow, miCol, &mi, tileRowStart, tileColStart, tileColEnd)
	d.decodeBlockPlane(bd, cur, 2, miRow, miCol, &mi, tileRowStart, tileColStart, tileColEnd)
}

func (d *Decoder) decodeBlockPlane(bd *boolDecoder, cur *frameBuf, plane, miRow, miCol int, mi *modeInfo, tileRowStart, tileColStart, tileColEnd int) {
	h := &d.hdr
	bsize := int(mi.bsize)

	var dst []byte
	var stride int
	var aboveCtx, leftCtx []uint8
	var txSz, bw4, bh4, maxWide, maxHigh, baseX, baseY, rightEdge int
	var ctxColBase, ctxRowBase int

	if plane == 0 {
		dst = cur.img.Y
		stride = cur.img.YStride
		aboveCtx = d.aboveCtxY
		leftCtx = d.leftCtxY[:]
		txSz = int(mi.txSize)
		if bsize < block8x8 {
			bw4, bh4 = 2, 2
		} else {
			bw4 = num4x4BlocksWide[bsize]
			bh4 = num4x4BlocksHigh[bsize]
		}
		maxWide = (h.miCols - miCol) * 2
		maxHigh = (h.miRows - miRow) * 2
		baseX = miCol * 8
		baseY = miRow * 8
		rightEdge = min(h.miCols*8, tileColEnd*8)
		ctxColBase = miCol * 2
		ctxRowBase = (miRow & 7) * 2
	} else {
		if plane == 1 {
			dst = cur.img.Cb
			aboveCtx = d.aboveCtxU
			leftCtx = d.leftCtxU[:]
		} else {
			dst = cur.img.Cr
			aboveCtx = d.aboveCtxV
			leftCtx = d.leftCtxV[:]
		}
		stride = cur.img.CStride
		txSz = int(mi.txSize)
		if maxUV := maxUVTxSizeLookup[bsize]; txSz > maxUV {
			txSz = maxUV
		}
		if bsize < block8x8 {
			bw4, bh4 = 1, 1
		} else {
			bw4 = num4x4BlocksWide[bsize] >> 1
			bh4 = num4x4BlocksHigh[bsize] >> 1
		}
		maxWide = h.miCols - miCol
		maxHigh = h.miRows - miRow
		baseX = miCol * 4
		baseY = miRow * 4
		rightEdge = min(h.miCols*4, tileColEnd*4)
		ctxColBase = miCol
		ctxRowBase = miRow & 7
	}

	txStep := 1 << txSz
	txPx := 4 << txSz

	if mi.skip {
		// Clear non-zero token contexts for skipped blocks.
		for c := 0; c < bw4 && c < maxWide; c++ {
			aboveCtx[ctxColBase+c] = 0
		}
		for r := 0; r < bh4 && r < maxHigh; r++ {
			leftCtx[ctxRowBase+r] = 0
		}
	}

	for blkRow := 0; blkRow < bh4 && blkRow < maxHigh; blkRow += txStep {
		for blkCol := 0; blkCol < bw4 && blkCol < maxWide; blkCol += txStep {
			px := baseX + blkCol*4
			py := baseY + blkRow*4

			var mode int
			if plane == 0 {
				if bsize < block8x8 {
					mode = int(mi.subModes[blkRow*2+blkCol])
				} else {
					mode = int(mi.yMode)
				}
			} else {
				mode = int(mi.uvMode)
			}

			haveAbove := (miRow > tileRowStart) || (blkRow > 0)
			haveLeft := (miCol > tileColStart) || (blkCol > 0)
			haveAboveRight := haveAbove && blkCol+txStep < bw4 && px+txPx < rightEdge

			predictIntra(dst, stride, px, py, txPx, mode, haveAbove, haveLeft, haveAboveRight, rightEdge)

			if mi.skip {
				continue
			}

			var aNZ, lNZ int
			for i := range txStep {
				if ctxColBase+blkCol+i < len(aboveCtx) && aboveCtx[ctxColBase+blkCol+i] != 0 {
					aNZ = 1
					break
				}
			}
			for i := range txStep {
				if ctxRowBase+blkRow+i < len(leftCtx) && leftCtx[ctxRowBase+blkRow+i] != 0 {
					lNZ = 1
					break
				}
			}
			ctx0 := aNZ + lNZ

			txType := dctDCT
			if plane == 0 && !d.quant.lossless && txSz < tx32x32 {
				txType = intraModeToTxType[mode]
			}

			eob := d.decodeTokens(bd, plane, txSz, txType, int(mi.segID), 0, ctx0)
			var nz uint8
			if eob > 0 {
				nz = 1
				inverseTransform2DAdd(d.coefBuf[:txPx*txPx], d.tmpBuf[:txPx*txPx], txSz, txType, d.quant.lossless, dst[py*stride+px:], stride)
			}

			for i := range txStep {
				if ctxColBase+blkCol+i < len(aboveCtx) {
					aboveCtx[ctxColBase+blkCol+i] = nz
				}
				if ctxRowBase+blkRow+i < len(leftCtx) {
					leftCtx[ctxRowBase+blkRow+i] = nz
				}
			}
		}
	}
}
