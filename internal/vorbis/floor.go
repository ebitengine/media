// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package vorbis

import (
	"errors"
	"fmt"
	"math"
	"slices"
)

// floor1FromDBLookup is the 256-entry Vorbis I Section 9.2.8 dB-to-linear lookup table.
var floor1FromDBLookup [256]float32

func init() {
	for i := range 256 {
		floor1FromDBLookup[i] = float32(math.Pow(10.0, float64(i-255)*7.0/256.0))
	}
}

var floor1RangeVals = [4]int{256, 128, 86, 64}

type floorConfig struct {
	floorType int
	floor0    *floor0Config
	floor1    *floor1Config
}

type floor0Config struct {
	order           int
	rate            int
	barkMapSize     int
	amplitudeBits   uint
	amplitudeOffset int
	bookList        []int
	mapShort        []int // length blockSize0/2 + 1
	mapLong         []int // length blockSize1/2 + 1
}

type floor1Config struct {
	partitions         int
	partitionClassList []int
	classDimensions    []int
	classSubclasses    []int
	classMasterbooks   []int
	subclassBooks      [][]int
	multiplier         int
	rangeBits          uint
	xList              []int
	lowNeighbor        []int
	highNeighbor       []int
	sortedOrder        []int
}

type floorScratch struct {
	// Floor 0 scratch.
	coeffs    []float32
	cosCoeffs []float64
	vqTmp     []float32

	// Floor 1 scratch.
	y         [65]int
	finalY    [65]int
	step2Flag [65]bool
	floorInt  []int
}

func parseFloor(br *bitReader, codebooks []codebook, blockSize0, blockSize1 int) (floorConfig, error) {
	ftU, ok := br.readBits(16)
	if !ok {
		return floorConfig{}, errors.New("vorbis: truncated floor type")
	}
	switch ftU {
	case 0:
		f0, err := parseFloor0(br, codebooks, blockSize0, blockSize1)
		if err != nil {
			return floorConfig{}, err
		}
		return floorConfig{
			floorType: 0,
			floor0:    f0,
		}, nil
	case 1:
		f1, err := parseFloor1(br, codebooks)
		if err != nil {
			return floorConfig{}, err
		}
		return floorConfig{
			floorType: 1,
			floor1:    f1,
		}, nil
	default:
		return floorConfig{}, fmt.Errorf("vorbis: invalid floor type %d", ftU)
	}
}

func parseFloor0(br *bitReader, codebooks []codebook, blockSize0, blockSize1 int) (*floor0Config, error) {
	orderU, ok := br.readBits(8)
	if !ok {
		return nil, errors.New("vorbis: truncated floor0 order")
	}
	rateU, ok := br.readBits(16)
	if !ok {
		return nil, errors.New("vorbis: truncated floor0 rate")
	}
	barkMapSizeU, ok := br.readBits(16)
	if !ok {
		return nil, errors.New("vorbis: truncated floor0 bark map size")
	}
	ampBitsU, ok := br.readBits(6)
	if !ok {
		return nil, errors.New("vorbis: truncated floor0 amplitude bits")
	}
	ampOffU, ok := br.readBits(8)
	if !ok {
		return nil, errors.New("vorbis: truncated floor0 amplitude offset")
	}
	numBooksU, ok := br.readBits(4)
	if !ok {
		return nil, errors.New("vorbis: truncated floor0 book count")
	}

	order := int(orderU)
	rate := int(rateU)
	barkMapSize := int(barkMapSizeU)
	numBooks := int(numBooksU) + 1

	if order < 1 || rate < 1 || barkMapSize < 1 {
		return nil, errors.New("vorbis: invalid floor0 parameters")
	}
	if ampBitsU > 32 {
		return nil, errors.New("vorbis: floor0 amplitude bits exceeds 32")
	}

	bookList := make([]int, numBooks)
	for i := range numBooks {
		bU, ok := br.readBits(8)
		if !ok {
			return nil, errors.New("vorbis: truncated floor0 book list")
		}
		b := int(bU)
		if b >= len(codebooks) {
			return nil, fmt.Errorf("vorbis: floor0 book index %d out of range", b)
		}
		if codebooks[b].lookupType == 0 || codebooks[b].dimensions == 0 {
			return nil, fmt.Errorf("vorbis: floor0 book %d is not a VQ codebook", b)
		}
		bookList[i] = b
	}

	f0 := &floor0Config{
		order:           order,
		rate:            rate,
		barkMapSize:     barkMapSize,
		amplitudeBits:   uint(ampBitsU),
		amplitudeOffset: int(ampOffU),
		bookList:        bookList,
		mapShort:        buildBarkMap(blockSize0/2, rate, barkMapSize),
		mapLong:         buildBarkMap(blockSize1/2, rate, barkMapSize),
	}
	return f0, nil
}

func bark(x float64) float64 {
	return 13.1*math.Atan(0.00074*x) + 2.24*math.Atan(1.85e-8*x*x) + 1e-4*x
}

func buildBarkMap(n, rate, barkMapSize int) []int {
	m := make([]int, n+1)
	scale := float64(barkMapSize) / bark(0.5*float64(rate))
	for i := range n {
		foobar := int(math.Floor(bark(float64(rate)*float64(i)/(2.0*float64(n))) * scale))
		if foobar >= barkMapSize {
			foobar = barkMapSize - 1
		}
		if foobar < 0 {
			foobar = 0
		}
		m[i] = foobar
	}
	m[n] = -1
	return m
}

func parseFloor1(br *bitReader, codebooks []codebook) (*floor1Config, error) {
	partitionsU, ok := br.readBits(5)
	if !ok {
		return nil, errors.New("vorbis: truncated floor1 partitions")
	}
	partitions := int(partitionsU)

	partClassList := make([]int, partitions)
	maxClass := -1
	for i := range partitions {
		cU, ok := br.readBits(4)
		if !ok {
			return nil, errors.New("vorbis: truncated floor1 partition class")
		}
		c := int(cU)
		partClassList[i] = c
		if c > maxClass {
			maxClass = c
		}
	}

	numClasses := maxClass + 1
	classDims := make([]int, numClasses)
	classSubs := make([]int, numClasses)
	classMasterbooks := make([]int, numClasses)
	subclassBooks := make([][]int, numClasses)

	for i := range numClasses {
		dU, ok := br.readBits(3)
		if !ok {
			return nil, errors.New("vorbis: truncated floor1 class dimensions")
		}
		sU, ok := br.readBits(2)
		if !ok {
			return nil, errors.New("vorbis: truncated floor1 class subclasses")
		}
		classDims[i] = int(dU) + 1
		classSubs[i] = int(sU)
		if classSubs[i] != 0 {
			mbU, ok := br.readBits(8)
			if !ok {
				return nil, errors.New("vorbis: truncated floor1 masterbook")
			}
			mb := int(mbU)
			if mb >= len(codebooks) {
				return nil, fmt.Errorf("vorbis: floor1 masterbook %d out of range", mb)
			}
			classMasterbooks[i] = mb
		}
		subCount := 1 << classSubs[i]
		subclassBooks[i] = make([]int, subCount)
		for j := range subCount {
			sbU, ok := br.readBits(8)
			if !ok {
				return nil, errors.New("vorbis: truncated floor1 subclass book")
			}
			sb := int(sbU) - 1
			if sb >= len(codebooks) {
				return nil, fmt.Errorf("vorbis: floor1 subclass book %d out of range", sb)
			}
			subclassBooks[i][j] = sb
		}
	}

	multU, ok := br.readBits(2)
	if !ok {
		return nil, errors.New("vorbis: truncated floor1 multiplier")
	}
	rangeBitsU, ok := br.readBits(4)
	if !ok {
		return nil, errors.New("vorbis: truncated floor1 rangebits")
	}
	multiplier := int(multU) + 1
	rangeBits := uint(rangeBitsU)

	xList := make([]int, 2, 65)
	xList[0] = 0
	xList[1] = 1 << rangeBits

	for i := range partitions {
		cls := partClassList[i]
		for range classDims[cls] {
			if len(xList) >= 65 {
				return nil, errors.New("vorbis: floor1 x_list exceeds 65 entries")
			}
			xU, ok := br.readBits(rangeBits)
			if !ok {
				return nil, errors.New("vorbis: truncated floor1 x_list")
			}
			xList = append(xList, int(xU))
		}
	}

	values := len(xList)
	sortedOrder := make([]int, values)
	for i := range values {
		sortedOrder[i] = i
	}
	slices.SortFunc(sortedOrder, func(a, b int) int {
		return xList[a] - xList[b]
	})

	// Reject duplicate X coordinates per Vorbis I Section 7.2.2.
	for i := 1; i < values; i++ {
		if xList[sortedOrder[i]] == xList[sortedOrder[i-1]] {
			return nil, errors.New("vorbis: duplicate floor1 x coordinate")
		}
	}

	lowNeighbor := make([]int, values)
	highNeighbor := make([]int, values)
	for i := 2; i < values; i++ {
		xi := xList[i]
		loIdx := 0
		loVal := -1
		hiIdx := 1
		hiVal := math.MaxInt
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

	return &floor1Config{
		partitions:         partitions,
		partitionClassList: partClassList,
		classDimensions:    classDims,
		classSubclasses:    classSubs,
		classMasterbooks:   classMasterbooks,
		subclassBooks:      subclassBooks,
		multiplier:         multiplier,
		rangeBits:          rangeBits,
		xList:              xList,
		lowNeighbor:        lowNeighbor,
		highNeighbor:       highNeighbor,
		sortedOrder:        sortedOrder,
	}, nil
}

// decode decodes and synthesizes the floor curve into out[:n].
// Returns (noResidue, err). If noResidue is true, the channel is unused for this packet.
func (fc *floorConfig) decode(br *bitReader, codebooks []codebook, n int, isLong bool, scratch *floorScratch, out []float32) (bool, error) {
	if fc.floorType == 0 {
		return fc.floor0.decode(br, codebooks, n, isLong, scratch, out)
	}
	return fc.floor1.decode(br, codebooks, n, scratch, out)
}

func (f0 *floor0Config) decode(br *bitReader, codebooks []codebook, n int, isLong bool, scratch *floorScratch, out []float32) (bool, error) {
	amp, ok := br.readBits(f0.amplitudeBits)
	if !ok || amp == 0 {
		return true, nil
	}

	bookBits := uint(ilog(len(f0.bookList)))
	bookNum, ok := br.readBits(bookBits)
	if !ok {
		return true, nil
	}
	if int(bookNum) >= len(f0.bookList) {
		return false, fmt.Errorf("vorbis: floor0 book number %d out of range", bookNum)
	}

	cb := &codebooks[f0.bookList[bookNum]]
	if cap(scratch.coeffs) < f0.order {
		scratch.coeffs = make([]float32, f0.order)
	}
	coeffs := scratch.coeffs[:f0.order]
	if cap(scratch.vqTmp) < cb.dimensions {
		scratch.vqTmp = make([]float32, cb.dimensions)
	}
	vqTmp := scratch.vqTmp[:cb.dimensions]

	var last float32
	var count int
	for count < f0.order {
		if !cb.decodeVQ(br, vqTmp) {
			return true, nil
		}
		for i := 0; i < cb.dimensions && count < f0.order; i++ {
			val := vqTmp[i] + last
			coeffs[count] = val
			count++
		}
		last = coeffs[count-1]
	}

	f0.synthesize(amp, coeffs, n, isLong, scratch, out)
	return false, nil
}

func (f0 *floor0Config) synthesize(amp uint32, coeffs []float32, n int, isLong bool, scratch *floorScratch, out []float32) {
	order := f0.order
	if cap(scratch.cosCoeffs) < order {
		scratch.cosCoeffs = make([]float64, order)
	}
	cosCoeffs := scratch.cosCoeffs[:order]
	for i := range order {
		cosCoeffs[i] = math.Cos(float64(coeffs[i]))
	}

	barkMap := f0.mapShort
	if isLong {
		barkMap = f0.mapLong
	}

	maxAmp := float64((uint64(1) << f0.amplitudeBits) - 1)
	ampDB := float64(amp) * float64(f0.amplitudeOffset) / maxAmp
	invBarkMapSize := math.Pi / float64(f0.barkMapSize)
	ampOffset := float64(f0.amplitudeOffset)

	var i int
	for i < n {
		mapVal := barkMap[i]
		omega := float64(mapVal) * invBarkMapSize
		cosOmega := math.Cos(omega)

		var p, q float64
		if order&1 == 1 {
			p = 1.0 - cosOmega*cosOmega
			q = 0.25
			for j := 0; 2*j+1 < order; j++ {
				d := cosCoeffs[2*j+1] - cosOmega
				p *= 4.0 * d * d
			}
			for j := 0; 2*j < order; j++ {
				d := cosCoeffs[2*j] - cosOmega
				q *= 4.0 * d * d
			}
		} else {
			p = (1.0 - cosOmega) * 0.5
			q = (1.0 + cosOmega) * 0.5
			for j := 0; 2*j+1 < order; j++ {
				d1 := cosCoeffs[2*j+1] - cosOmega
				p *= 4.0 * d1 * d1
				d0 := cosCoeffs[2*j] - cosOmega
				q *= 4.0 * d0 * d0
			}
		}

		var linear float32
		if pq := p + q; pq > 0 {
			linear = float32(math.Exp(0.11512925 * (ampDB/math.Sqrt(pq) - ampOffset)))
		}
		for i < n && barkMap[i] == mapVal {
			out[i] = linear
			i++
		}
	}
}

func (f1 *floor1Config) decode(br *bitReader, codebooks []codebook, n int, scratch *floorScratch, out []float32) (bool, error) {
	nonzero, ok := br.readBit()
	if !ok || nonzero == 0 {
		return true, nil
	}

	rng := floor1RangeVals[f1.multiplier-1]
	yBits := uint(ilog(rng - 1))

	y0, ok := br.readBits(yBits)
	if !ok {
		return true, nil
	}
	y1, ok := br.readBits(yBits)
	if !ok {
		return true, nil
	}
	scratch.y[0] = int(y0)
	scratch.y[1] = int(y1)

	offset := 2
	for i := range f1.partitions {
		cls := f1.partitionClassList[i]
		cdim := f1.classDimensions[cls]
		cbits := f1.classSubclasses[cls]
		csub := uint32((1 << cbits) - 1)
		var cval uint32
		if cbits > 0 {
			var ok bool
			cval, ok = codebooks[f1.classMasterbooks[cls]].decodeScalar(br)
			if !ok {
				return true, nil
			}
		}
		for j := range cdim {
			book := f1.subclassBooks[cls][cval&csub]
			cval >>= uint(cbits)
			if book >= 0 {
				v, ok := codebooks[book].decodeScalar(br)
				if !ok {
					return true, nil
				}
				scratch.y[offset+j] = int(v)
			} else {
				scratch.y[offset+j] = 0
			}
		}
		offset += cdim
	}

	f1.synthesize(scratch.y[:len(f1.xList)], n, scratch, out)
	return false, nil
}

func (f1 *floor1Config) synthesize(y []int, n int, scratch *floorScratch, out []float32) {
	values := len(f1.xList)
	rng := floor1RangeVals[f1.multiplier-1]

	// Step 1: amplitude value synthesis (Vorbis I Section 7.2.4).
	scratch.step2Flag[0] = true
	scratch.step2Flag[1] = true
	scratch.finalY[0] = y[0]
	scratch.finalY[1] = y[1]

	for i := 2; i < values; i++ {
		lo := f1.lowNeighbor[i]
		hi := f1.highNeighbor[i]
		predicted := renderPoint(f1.xList[lo], scratch.finalY[lo], f1.xList[hi], scratch.finalY[hi], f1.xList[i])
		val := y[i]
		highroom := rng - predicted
		lowroom := predicted
		room := min(highroom, lowroom) * 2
		if val != 0 {
			scratch.step2Flag[lo] = true
			scratch.step2Flag[hi] = true
			scratch.step2Flag[i] = true
			if val >= room {
				if highroom > lowroom {
					scratch.finalY[i] = val - lowroom + predicted
				} else {
					scratch.finalY[i] = predicted - val + highroom - 1
				}
			} else {
				if val&1 == 1 {
					scratch.finalY[i] = predicted - (val+1)/2
				} else {
					scratch.finalY[i] = predicted + val/2
				}
			}
		} else {
			scratch.step2Flag[i] = false
			scratch.finalY[i] = predicted
		}
	}

	// Step 2: curve synthesis.
	if cap(scratch.floorInt) < n {
		scratch.floorInt = make([]int, n)
	}
	floorInt := scratch.floorInt[:n]

	var hx, lx int
	ly := scratch.finalY[0] * f1.multiplier
	for k := 1; k < values; k++ {
		idx := f1.sortedOrder[k]
		if scratch.step2Flag[idx] {
			hy := scratch.finalY[idx] * f1.multiplier
			hx = f1.xList[idx]
			renderLine(lx, ly, hx, hy, floorInt)
			lx = hx
			ly = hy
		}
	}
	if hx < n {
		renderLine(hx, ly, n, ly, floorInt)
	}

	for i := range n {
		v := floorInt[i]
		if v < 0 {
			v = 0
		} else if v > 255 {
			v = 255
		}
		out[i] = floor1FromDBLookup[v]
	}
}

// renderPoint interpolates Y at x along the segment (x0, y0)-(x1, y1) per Vorbis I Section 9.2.6.
func renderPoint(x0, y0, x1, y1, x int) int {
	dy := y1 - y0
	adx := x1 - x0
	ady := dy
	if ady < 0 {
		ady = -ady
	}
	off := (ady * (x - x0)) / adx
	if dy < 0 {
		return y0 - off
	}
	return y0 + off
}

// renderLine draws the integer floor curve segment [x0, x1) into v per Vorbis I Section 9.2.7.
func renderLine(x0, y0, x1, y1 int, v []int) {
	if x0 >= x1 || x0 >= len(v) {
		return
	}
	dy := y1 - y0
	adx := x1 - x0
	ady := dy
	if ady < 0 {
		ady = -ady
	}
	base := dy / adx
	x := x0
	y := y0
	var err int
	sy := base + 1
	if dy < 0 {
		sy = base - 1
	}
	absBase := base
	if absBase < 0 {
		absBase = -absBase
	}
	ady -= absBase * adx
	v[x] = y
	limit := min(x1, len(v))
	for x = x0 + 1; x < limit; x++ {
		err += ady
		if err >= adx {
			err -= adx
			y += sy
		} else {
			y += base
		}
		v[x] = y
	}
}
