// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package vorbis

// Exported bridges for black-box unit tests in package vorbis_test.

const MaxSampleRate = maxSampleRate

type BitReader struct {
	r bitReader
}

func NewBitReader(data []byte) *BitReader {
	return &BitReader{
		r: newBitReader(data),
	}
}

func (b *BitReader) ReadBits(n uint) (uint32, bool) {
	return b.r.readBits(n)
}

func (b *BitReader) EOF() bool {
	return b.r.eof
}

func Ilog(x int) int {
	return ilog(x)
}

func Float32Unpack(x uint32) float32 {
	return float32Unpack(x)
}

type Codebook struct {
	cb codebook
}

func ParseCodebook(data []byte) (*Codebook, error) {
	br := newBitReader(data)
	cb, err := parseCodebook(&br)
	if err != nil {
		return nil, err
	}
	return &Codebook{
		cb: cb,
	}, nil
}

func (c *Codebook) Dimensions() int {
	return c.cb.dimensions
}

func (c *Codebook) DecodeScalar(br *BitReader) (uint32, bool) {
	return c.cb.decodeScalar(&br.r)
}

func (c *Codebook) DecodeVQ(br *BitReader, dst []float32) bool {
	return c.cb.decodeVQ(&br.r, dst)
}

func IMDCTBackward(n int, in []float32) []float32 {
	plan := newIMDCTPlan(n)
	out := make([]float32, n)
	plan.backward(in, out)
	return out
}

func Floor1FromDBLookup(idx int) float32 {
	return floor1FromDBLookup[idx]
}

func RenderPoint(x0, y0, x1, y1, x int) int {
	return renderPoint(x0, y0, x1, y1, x)
}

func RenderLine(x0, y0, x1, y1 int, v []int) {
	renderLine(x0, y0, x1, y1, v)
}

func SynthesizeFloor0(order, rate, barkMapSize int, ampBits uint, ampOffset int, amp uint32, coeffs []float32, n int) []float32 {
	f0 := &floor0Config{
		order:           order,
		rate:            rate,
		barkMapSize:     barkMapSize,
		amplitudeBits:   ampBits,
		amplitudeOffset: ampOffset,
		mapShort:        buildBarkMap(n, rate, barkMapSize),
	}
	var scratch floorScratch
	out := make([]float32, n)
	f0.synthesize(amp, coeffs, n, false, &scratch, out)
	return out
}

func SynthesizeFloor1(xList []int, multiplier int, y []int, n int) []float32 {
	values := len(xList)
	sortedOrder := make([]int, values)
	for i := range values {
		sortedOrder[i] = i
	}
	for i := 1; i < values; i++ {
		for j := i; j > 0 && xList[sortedOrder[j]] < xList[sortedOrder[j-1]]; j-- {
			sortedOrder[j], sortedOrder[j-1] = sortedOrder[j-1], sortedOrder[j]
		}
	}
	lowNeighbor := make([]int, values)
	highNeighbor := make([]int, values)
	for i := 2; i < values; i++ {
		xi := xList[i]
		loIdx, loVal := 0, -1
		hiIdx, hiVal := 1, 1<<30
		for j := range i {
			xj := xList[j]
			if xj < xi && xj > loVal {
				loVal = xj
				loIdx = j
			}
			if xj > xi && xj < hiVal {
				hiVal = xj
				hiIdx = j
			}
		}
		lowNeighbor[i] = loIdx
		highNeighbor[i] = hiIdx
	}
	f1 := &floor1Config{
		multiplier:   multiplier,
		xList:        xList,
		lowNeighbor:  lowNeighbor,
		highNeighbor: highNeighbor,
		sortedOrder:  sortedOrder,
	}
	var scratch floorScratch
	out := make([]float32, n)
	f1.synthesize(y, n, &scratch, out)
	return out
}

func InverseCoupling(mag, ang []float32) {
	inverseCoupling(mag, ang)
}
