// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp8

const (
	cospi8sqrt2minus1 = 20091
	sinpi8sqrt2       = 35468
)

func clamp255(v int32) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

// inverseWHT4x4 computes the RFC 6386 Section 14.3 4x4 inverse Walsh-Hadamard transform.
func inverseWHT4x4(in *[16]int16, out *[16]int16) {
	var tmp [16]int16
	for i := range 4 {
		a1 := int32(in[i]) + int32(in[i+12])
		b1 := int32(in[i+4]) + int32(in[i+8])
		c1 := int32(in[i+4]) - int32(in[i+8])
		d1 := int32(in[i]) - int32(in[i+12])

		tmp[i] = int16(a1 + b1)
		tmp[i+4] = int16(c1 + d1)
		tmp[i+8] = int16(a1 - b1)
		tmp[i+12] = int16(d1 - c1)
	}
	for i := 0; i < 16; i += 4 {
		a1 := int32(tmp[i]) + int32(tmp[i+3])
		b1 := int32(tmp[i+1]) + int32(tmp[i+2])
		c1 := int32(tmp[i+1]) - int32(tmp[i+2])
		d1 := int32(tmp[i]) - int32(tmp[i+3])

		a2 := a1 + b1
		b2 := c1 + d1
		c2 := a1 - b1
		d2 := d1 - c1

		out[i] = int16((a2 + 3) >> 3)
		out[i+1] = int16((b2 + 3) >> 3)
		out[i+2] = int16((c2 + 3) >> 3)
		out[i+3] = int16((d2 + 3) >> 3)
	}
}

// inverseWHT4x4DC computes the DC-only 4x4 inverse Walsh-Hadamard transform.
func inverseWHT4x4DC(dc int16, out *[16]int16) {
	v := int16((int32(dc) + 3) >> 3)
	for i := range 16 {
		out[i] = v
	}
}

// inverseDCT4x4Add computes the RFC 6386 Section 14.4 4x4 inverse DCT and adds it to dst.
func inverseDCT4x4Add(in *[16]int16, dst []byte, stride int) {
	var tmp [16]int16
	for i := range 4 {
		p0 := int32(in[i])
		p4 := int32(in[i+4])
		p8 := int32(in[i+8])
		p12 := int32(in[i+12])

		a1 := p0 + p8
		b1 := p0 - p8

		t1 := (p4 * sinpi8sqrt2) >> 16
		t2 := p12 + ((p12 * cospi8sqrt2minus1) >> 16)
		c1 := t1 - t2

		t1 = p4 + ((p4 * cospi8sqrt2minus1) >> 16)
		t2 = (p12 * sinpi8sqrt2) >> 16
		d1 := t1 + t2

		tmp[i] = int16(a1 + d1)
		tmp[i+4] = int16(b1 + c1)
		tmp[i+8] = int16(b1 - c1)
		tmp[i+12] = int16(a1 - d1)
	}

	off := 0
	for i := 0; i < 16; i += 4 {
		p0 := int32(tmp[i])
		p1 := int32(tmp[i+1])
		p2 := int32(tmp[i+2])
		p3 := int32(tmp[i+3])

		a1 := p0 + p2
		b1 := p0 - p2

		t1 := (p1 * sinpi8sqrt2) >> 16
		t2 := p3 + ((p3 * cospi8sqrt2minus1) >> 16)
		c1 := t1 - t2

		t1 = p1 + ((p1 * cospi8sqrt2minus1) >> 16)
		t2 = (p3 * sinpi8sqrt2) >> 16
		d1 := t1 + t2

		row := dst[off : off+4]
		row[0] = clamp255(int32(row[0]) + ((a1 + d1 + 4) >> 3))
		row[1] = clamp255(int32(row[1]) + ((b1 + c1 + 4) >> 3))
		row[2] = clamp255(int32(row[2]) + ((b1 - c1 + 4) >> 3))
		row[3] = clamp255(int32(row[3]) + ((a1 - d1 + 4) >> 3))
		off += stride
	}
}

// inverseDCT4x4DCAdd adds a DC-only 4x4 inverse DCT residual to dst.
func inverseDCT4x4DCAdd(dc int16, dst []byte, stride int) {
	v := (int32(dc) + 4) >> 3
	if v == 0 {
		return
	}
	off := 0
	for range 4 {
		row := dst[off : off+4]
		row[0] = clamp255(int32(row[0]) + v)
		row[1] = clamp255(int32(row[1]) + v)
		row[2] = clamp255(int32(row[2]) + v)
		row[3] = clamp255(int32(row[3]) + v)
		off += stride
	}
}
