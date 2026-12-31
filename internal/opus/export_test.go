// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package opus

// Exported bridges for black-box unit tests in package opus_test.

type RangeDecoder struct {
	d rangeDecoder
}

func (r *RangeDecoder) Init(buf []byte) {
	r.d.init(buf)
}

func (r *RangeDecoder) Decode(ft uint32) uint32 {
	return r.d.decode(ft)
}

func (r *RangeDecoder) DecodeBin(bits uint) uint32 {
	return r.d.decodeBin(bits)
}

func (r *RangeDecoder) Update(fl, fh, ft uint32) {
	r.d.update(fl, fh, ft)
}

func (r *RangeDecoder) DecBitLogP(logp uint) int {
	return r.d.decBitLogP(logp)
}

func (r *RangeDecoder) DecICDF(icdf []uint8, ftb uint) int {
	return r.d.decICDF(icdf, ftb)
}

func (r *RangeDecoder) DecICDF16(icdf []uint16, ftb uint) int {
	return r.d.decICDF16(icdf, ftb)
}

func (r *RangeDecoder) DecRawBits(n uint) uint32 {
	return r.d.decRawBits(n)
}

func (r *RangeDecoder) DecUint(ft uint32) uint32 {
	return r.d.decUint(ft)
}

func (r *RangeDecoder) Tell() int {
	return r.d.tell()
}

func (r *RangeDecoder) TellFrac() int {
	return r.d.tellFrac()
}

func (r *RangeDecoder) Err() bool {
	return r.d.err
}

func (r *RangeDecoder) Rng() uint32 {
	return r.d.rng
}

func (r *RangeDecoder) SetStateForTellFrac(rng uint32, nbitsTotal int) {
	r.d.rng = rng
	r.d.nbitsTotal = nbitsTotal
}

type CELTDecoder struct {
	d *celtDecoder
}

func NewCELTDecoder(channels int) *CELTDecoder {
	return &CELTDecoder{
		d: newCELTDecoder(channels),
	}
}

func (c *CELTDecoder) Reset() {
	c.d.reset()
}

func (c *CELTDecoder) DecodeFrame(rd *RangeDecoder, frameSize int, codedStereo bool, startBand, endBand int, out []float32) error {
	return c.d.decodeFrame(&rd.d, frameSize, codedStereo, startBand, endBand, out)
}

func CELTBandwidthEndBand(bw Bandwidth) int {
	return celtBandwidthEndBand(bw)
}

func CELTIMDCTFull(lm int, x []float64, stride int, y []float64) {
	var sc celtIMDCTScratch
	celtIMDCTPlans[lm].imdctFull(x, stride, y, &sc)
}

func CELTIMDCTOverlapAdd(lm, shortBlocks int, x, prevOverlap, out []float64) {
	var sc celtIMDCTScratch
	celtIMDCTOverlapAdd(lm, shortBlocks, x, prevOverlap, out, &sc)
}

func CELTWindow() []float64 {
	out := make([]float64, len(celtWindow))
	copy(out, celtWindow[:])
	return out
}

func CELTNCWRS(n, k int) uint32 {
	var u [celtMaxPulses + 2]uint32
	celtCWRSDecodeRow(n, k, u[:k+2])
	return u[k] + u[k+1]
}

func CELTCWRSI(n, k int, idx uint32) []int {
	var u [celtMaxPulses + 2]uint32
	celtCWRSDecodeRow(n, k, u[:k+2])
	y := make([]int, n)
	celtCWRSI(n, k, idx, y, u[:k+2])
	return y
}

func CELTNormaliseResidual(y []int) []float64 {
	x := make([]float64, len(y))
	celtNormaliseResidual(y, x, len(y))
	return x
}

func CELTDecLaplace(rd *RangeDecoder, fs, decay uint32) int {
	return celtDecLaplace(&rd.d, fs, decay)
}
