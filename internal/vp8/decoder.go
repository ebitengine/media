// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

// Package vp8 implements a pure-Go RFC 6386 VP8 video decoder.
package vp8

import (
	"errors"
	"image"
)

var errNoKeyframe = errors.New("vp8: inter frame received before keyframe")

type frameBuf struct {
	img image.YCbCr
}

func (f *frameBuf) ensureSize(width, height, mbCols, mbRows int) {
	yStride := mbCols * 16
	cStride := mbCols * 8
	yLen := yStride * mbRows * 16
	cLen := cStride * mbRows * 8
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
}

// Decoder decodes raw VP8 frame payloads into YCbCr images.
type Decoder struct {
	width  int
	height int
	mbCols int
	mbRows int

	bufs      [4]frameBuf
	lastIdx   int
	goldenIdx int
	altRefIdx int

	hdr          frameHeader
	seg          segmentState
	lfDelta      lfDeltaState
	signBias     [4]bool
	entropy      entropyState
	savedEntropy entropyState
	dequant      [4]dequantFactors

	part0    boolDecoder
	tokenDec [8]boolDecoder

	mbInfo      []mbData
	aboveNZ     []nzContext
	aboveBModes []uint8
}

// NewDecoder returns a new VP8 decoder.
func NewDecoder() *Decoder {
	d := &Decoder{
		lastIdx:   -1,
		goldenIdx: -1,
		altRefIdx: -1,
	}
	return d
}

// Reset clears reference frame state and decoder context.
func (d *Decoder) Reset() {
	d.lastIdx = -1
	d.goldenIdx = -1
	d.altRefIdx = -1
	d.seg = segmentState{}
	d.lfDelta = lfDeltaState{}
	d.signBias = [4]bool{}
	d.entropy.resetDefaults()
}

func (d *Decoder) allocateFrameState(width, height int) {
	mbCols := (width + 15) >> 4
	mbRows := (height + 15) >> 4

	d.width = width
	d.height = height
	d.mbCols = mbCols
	d.mbRows = mbRows

	for i := range d.bufs {
		d.bufs[i].ensureSize(width, height, mbCols, mbRows)
	}

	numMBs := mbCols * mbRows
	if cap(d.mbInfo) < numMBs {
		d.mbInfo = make([]mbData, numMBs)
	} else {
		d.mbInfo = d.mbInfo[:numMBs]
	}

	if cap(d.aboveNZ) < mbCols {
		d.aboveNZ = make([]nzContext, mbCols)
	} else {
		d.aboveNZ = d.aboveNZ[:mbCols]
	}

	bModeLen := mbCols * 4
	if cap(d.aboveBModes) < bModeLen {
		d.aboveBModes = make([]uint8, bModeLen)
	} else {
		d.aboveBModes = d.aboveBModes[:bModeLen]
	}
}

func (d *Decoder) pickFreeBuf() int {
	for i := range 4 {
		if i != d.lastIdx && i != d.goldenIdx && i != d.altRefIdx {
			return i
		}
	}
	return 0
}

// Decode decodes a single raw VP8 frame payload.
// The returned image is owned by Decoder and remains valid until the next Decode or Reset call.
func (d *Decoder) Decode(pkt []byte) (img *image.YCbCr, show bool, err error) {
	if len(pkt) < 3 {
		return nil, false, errTruncated
	}
	isKeyframe := (pkt[0] & 1) == 0
	if !isKeyframe && (d.lastIdx < 0 || d.goldenIdx < 0 || d.altRefIdx < 0) {
		return nil, false, errNoKeyframe
	}

	if err := d.parseFrameHeader(pkt); err != nil {
		return nil, false, err
	}

	if d.hdr.keyFrame {
		if d.width != d.hdr.width || d.height != d.hdr.height || d.mbCols == 0 {
			d.allocateFrameState(d.hdr.width, d.hdr.height)
		}
	}

	curIdx := d.pickFreeBuf()
	cur := &d.bufs[curIdx]

	clear(d.aboveNZ)
	clear(d.aboveBModes)

	for mbRow := range d.mbRows {
		var leftNZ nzContext
		var leftBModes [4]uint8
		for mbCol := range d.mbCols {
			d.decodeMacroblock(cur, mbRow, mbCol, &leftNZ, &leftBModes)
		}
	}

	d.applyLoopFilter(cur)

	if !d.hdr.refreshEntropy {
		d.entropy = d.savedEntropy
	}

	if d.hdr.keyFrame {
		d.lastIdx = curIdx
		d.goldenIdx = curIdx
		d.altRefIdx = curIdx
	} else {
		oldLast := d.lastIdx
		oldGolden := d.goldenIdx
		oldAltRef := d.altRefIdx

		if d.hdr.refreshGolden {
			d.goldenIdx = curIdx
		} else {
			switch d.hdr.copyToGolden {
			case 1:
				d.goldenIdx = oldLast
			case 2:
				d.goldenIdx = oldAltRef
			}
		}

		if d.hdr.refreshAltRef {
			d.altRefIdx = curIdx
		} else {
			switch d.hdr.copyToAltRef {
			case 1:
				d.altRefIdx = oldLast
			case 2:
				d.altRefIdx = oldGolden
			}
		}

		if d.hdr.refreshLast {
			d.lastIdx = curIdx
		}
	}

	return &cur.img, d.hdr.showFrame, nil
}
