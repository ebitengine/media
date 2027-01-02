// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp8

func avg2(x, y uint8) uint8 {
	return uint8((uint16(x) + uint16(y) + 1) >> 1)
}

func avg3(x, y, z uint8) uint8 {
	return uint8((uint16(x) + 2*uint16(y) + uint16(z) + 2) >> 2)
}

// predictIntra16x16 fills a 16x16 luma block using RFC 6386 Section 12.3.
func predictIntra16x16(plane []byte, stride, mbRow, mbCol int, mode uint8) {
	x := mbCol * 16
	y := mbRow * 16
	dst := plane[y*stride+x:]

	switch mode {
	case modeDC:
		var dc uint8
		switch {
		case mbRow > 0 && mbCol > 0:
			var sum int
			above := plane[(y-1)*stride+x : (y-1)*stride+x+16]
			for i := range 16 {
				sum += int(above[i])
				sum += int(plane[(y+i)*stride+x-1])
			}
			dc = uint8((sum + 16) >> 5)
		case mbRow > 0:
			var sum int
			above := plane[(y-1)*stride+x : (y-1)*stride+x+16]
			for i := range 16 {
				sum += int(above[i])
			}
			dc = uint8((sum + 8) >> 4)
		case mbCol > 0:
			var sum int
			for i := range 16 {
				sum += int(plane[(y+i)*stride+x-1])
			}
			dc = uint8((sum + 8) >> 4)
		default:
			dc = 128
		}
		for r := range 16 {
			row := dst[r*stride : r*stride+16]
			for c := range 16 {
				row[c] = dc
			}
		}

	case modeV:
		var top [16]byte
		if mbRow > 0 {
			copy(top[:], plane[(y-1)*stride+x:])
		} else {
			for i := range 16 {
				top[i] = 127
			}
		}
		for r := range 16 {
			copy(dst[r*stride:r*stride+16], top[:])
		}

	case modeH:
		for r := range 16 {
			var v uint8 = 129
			if mbCol > 0 {
				v = plane[(y+r)*stride+x-1]
			}
			row := dst[r*stride : r*stride+16]
			for c := range 16 {
				row[c] = v
			}
		}

	case modeTM:
		var top [16]byte
		var topLeft int32
		if mbRow > 0 {
			copy(top[:], plane[(y-1)*stride+x:])
			if mbCol > 0 {
				topLeft = int32(plane[(y-1)*stride+x-1])
			} else {
				topLeft = 129
			}
		} else {
			for i := range 16 {
				top[i] = 127
			}
			topLeft = 127
		}
		for r := range 16 {
			var left int32 = 129
			if mbCol > 0 {
				left = int32(plane[(y+r)*stride+x-1])
			}
			base := left - topLeft
			row := dst[r*stride : r*stride+16]
			for c := range 16 {
				row[c] = clamp255(base + int32(top[c]))
			}
		}
	}
}

// predictIntra8x8 fills an 8x8 chroma block using RFC 6386 Section 12.2.
func predictIntra8x8(plane []byte, stride, mbRow, mbCol int, mode uint8) {
	x := mbCol * 8
	y := mbRow * 8
	dst := plane[y*stride+x:]

	switch mode {
	case modeDC:
		var dc uint8
		switch {
		case mbRow > 0 && mbCol > 0:
			var sum int
			above := plane[(y-1)*stride+x : (y-1)*stride+x+8]
			for i := range 8 {
				sum += int(above[i])
				sum += int(plane[(y+i)*stride+x-1])
			}
			dc = uint8((sum + 8) >> 4)
		case mbRow > 0:
			var sum int
			above := plane[(y-1)*stride+x : (y-1)*stride+x+8]
			for i := range 8 {
				sum += int(above[i])
			}
			dc = uint8((sum + 4) >> 3)
		case mbCol > 0:
			var sum int
			for i := range 8 {
				sum += int(plane[(y+i)*stride+x-1])
			}
			dc = uint8((sum + 4) >> 3)
		default:
			dc = 128
		}
		for r := range 8 {
			row := dst[r*stride : r*stride+8]
			for c := range 8 {
				row[c] = dc
			}
		}

	case modeV:
		var top [8]byte
		if mbRow > 0 {
			copy(top[:], plane[(y-1)*stride+x:])
		} else {
			for i := range 8 {
				top[i] = 127
			}
		}
		for r := range 8 {
			copy(dst[r*stride:r*stride+8], top[:])
		}

	case modeH:
		for r := range 8 {
			var v uint8 = 129
			if mbCol > 0 {
				v = plane[(y+r)*stride+x-1]
			}
			row := dst[r*stride : r*stride+8]
			for c := range 8 {
				row[c] = v
			}
		}

	case modeTM:
		var top [8]byte
		var topLeft int32
		if mbRow > 0 {
			copy(top[:], plane[(y-1)*stride+x:])
			if mbCol > 0 {
				topLeft = int32(plane[(y-1)*stride+x-1])
			} else {
				topLeft = 129
			}
		} else {
			for i := range 8 {
				top[i] = 127
			}
			topLeft = 127
		}
		for r := range 8 {
			var left int32 = 129
			if mbCol > 0 {
				left = int32(plane[(y+r)*stride+x-1])
			}
			base := left - topLeft
			row := dst[r*stride : r*stride+8]
			for c := range 8 {
				row[c] = clamp255(base + int32(top[c]))
			}
		}
	}
}

// predictIntra4x4 fills a 4x4 luma subblock using RFC 6386 Section 12.3.
// topRight holds the 4 extra pixels at (-1, 16..19) relative to the macroblock origin.
func predictIntra4x4(plane []byte, stride, mbRow, mbCol, sbRow, sbCol int, topRight [4]byte, mode uint8) {
	x := mbCol*16 + sbCol*4
	y := mbRow*16 + sbRow*4
	dst := plane[y*stride+x:]

	// Assemble above[0..8] where above[0] = P (-1,-1), above[1..4] = A[0..3], above[5..8] = A[4..7].
	var above [9]uint8
	var left [4]uint8

	if y == 0 {
		for i := range 9 {
			above[i] = 127
		}
	} else {
		if x == 0 {
			above[0] = 129
		} else {
			above[0] = plane[(y-1)*stride+x-1]
		}
		copy(above[1:5], plane[(y-1)*stride+x:])
		if sbCol == 3 {
			copy(above[5:9], topRight[:])
		} else {
			copy(above[5:9], plane[(y-1)*stride+x+4:])
		}
	}

	if x == 0 {
		left[0], left[1], left[2], left[3] = 129, 129, 129, 129
	} else {
		left[0] = plane[(y+0)*stride+x-1]
		left[1] = plane[(y+1)*stride+x-1]
		left[2] = plane[(y+2)*stride+x-1]
		left[3] = plane[(y+3)*stride+x-1]
	}

	// a points to A[0] (above[1]); A[-1] is above[0].
	switch mode {
	case bModeDC:
		sum := 4 +
			int(above[1]) + int(above[2]) + int(above[3]) + int(above[4]) +
			int(left[0]) + int(left[1]) + int(left[2]) + int(left[3])
		dc := uint8(sum >> 3)
		for r := range 4 {
			row := dst[r*stride : r*stride+4]
			row[0], row[1], row[2], row[3] = dc, dc, dc, dc
		}

	case bModeTM:
		tl := int32(above[0])
		for r := range 4 {
			base := int32(left[r]) - tl
			row := dst[r*stride : r*stride+4]
			row[0] = clamp255(base + int32(above[1]))
			row[1] = clamp255(base + int32(above[2]))
			row[2] = clamp255(base + int32(above[3]))
			row[3] = clamp255(base + int32(above[4]))
		}

	case bModeVE:
		v0 := avg3(above[0], above[1], above[2])
		v1 := avg3(above[1], above[2], above[3])
		v2 := avg3(above[2], above[3], above[4])
		v3 := avg3(above[3], above[4], above[5])
		for r := range 4 {
			row := dst[r*stride : r*stride+4]
			row[0], row[1], row[2], row[3] = v0, v1, v2, v3
		}

	case bModeHE:
		v0 := avg3(above[0], left[0], left[1])
		v1 := avg3(left[0], left[1], left[2])
		v2 := avg3(left[1], left[2], left[3])
		v3 := avg3(left[2], left[3], left[3])
		r0 := dst[0:4]
		r1 := dst[stride : stride+4]
		r2 := dst[2*stride : 2*stride+4]
		r3 := dst[3*stride : 3*stride+4]
		r0[0], r0[1], r0[2], r0[3] = v0, v0, v0, v0
		r1[0], r1[1], r1[2], r1[3] = v1, v1, v1, v1
		r2[0], r2[1], r2[2], r2[3] = v2, v2, v2, v2
		r3[0], r3[1], r3[2], r3[3] = v3, v3, v3, v3

	case bModeLD:
		d0 := avg3(above[1], above[2], above[3])
		d1 := avg3(above[2], above[3], above[4])
		d2 := avg3(above[3], above[4], above[5])
		d3 := avg3(above[4], above[5], above[6])
		d4 := avg3(above[5], above[6], above[7])
		d5 := avg3(above[6], above[7], above[8])
		d6 := avg3(above[7], above[8], above[8])
		r0 := dst[0:4]
		r1 := dst[stride : stride+4]
		r2 := dst[2*stride : 2*stride+4]
		r3 := dst[3*stride : 3*stride+4]
		r0[0], r0[1], r0[2], r0[3] = d0, d1, d2, d3
		r1[0], r1[1], r1[2], r1[3] = d1, d2, d3, d4
		r2[0], r2[1], r2[2], r2[3] = d2, d3, d4, d5
		r3[0], r3[1], r3[2], r3[3] = d3, d4, d5, d6

	case bModeRD:
		// E = {L[3], L[2], L[1], L[0], P, A[0], A[1], A[2], A[3]}
		e0, e1, e2, e3 := left[3], left[2], left[1], left[0]
		e4 := above[0]
		e5, e6, e7, e8 := above[1], above[2], above[3], above[4]
		d0 := avg3(e0, e1, e2)
		d1 := avg3(e1, e2, e3)
		d2 := avg3(e2, e3, e4)
		d3 := avg3(e3, e4, e5)
		d4 := avg3(e4, e5, e6)
		d5 := avg3(e5, e6, e7)
		d6 := avg3(e6, e7, e8)
		r0 := dst[0:4]
		r1 := dst[stride : stride+4]
		r2 := dst[2*stride : 2*stride+4]
		r3 := dst[3*stride : 3*stride+4]
		r3[0] = d0
		r3[1], r2[0] = d1, d1
		r3[2], r2[1], r1[0] = d2, d2, d2
		r3[3], r2[2], r1[1], r0[0] = d3, d3, d3, d3
		r2[3], r1[2], r0[1] = d4, d4, d4
		r1[3], r0[2] = d5, d5
		r0[3] = d6

	case bModeVR:
		e1, e2, e3 := left[2], left[1], left[0]
		e4 := above[0]
		e5, e6, e7, e8 := above[1], above[2], above[3], above[4]
		r0 := dst[0:4]
		r1 := dst[stride : stride+4]
		r2 := dst[2*stride : 2*stride+4]
		r3 := dst[3*stride : 3*stride+4]
		r3[0] = avg3(e1, e2, e3)
		r2[0] = avg3(e2, e3, e4)
		v0 := avg3(e3, e4, e5)
		r3[1], r1[0] = v0, v0
		v1 := avg2(e4, e5)
		r2[1], r0[0] = v1, v1
		v2 := avg3(e4, e5, e6)
		r3[2], r1[1] = v2, v2
		v3 := avg2(e5, e6)
		r2[2], r0[1] = v3, v3
		v4 := avg3(e5, e6, e7)
		r3[3], r1[2] = v4, v4
		v5 := avg2(e6, e7)
		r2[3], r0[2] = v5, v5
		r1[3] = avg3(e6, e7, e8)
		r0[3] = avg2(e7, e8)

	case bModeVL:
		a0, a1, a2, a3, a4, a5, a6, a7 := above[1], above[2], above[3], above[4], above[5], above[6], above[7], above[8]
		r0 := dst[0:4]
		r1 := dst[stride : stride+4]
		r2 := dst[2*stride : 2*stride+4]
		r3 := dst[3*stride : 3*stride+4]
		r0[0] = avg2(a0, a1)
		r1[0] = avg3(a0, a1, a2)
		v0 := avg2(a1, a2)
		r2[0], r0[1] = v0, v0
		v1 := avg3(a1, a2, a3)
		r1[1], r3[0] = v1, v1
		v2 := avg2(a2, a3)
		r2[1], r0[2] = v2, v2
		v3 := avg3(a2, a3, a4)
		r3[1], r1[2] = v3, v3
		v4 := avg2(a3, a4)
		r2[2], r0[3] = v4, v4
		v5 := avg3(a3, a4, a5)
		r3[2], r1[3] = v5, v5
		r2[3] = avg3(a4, a5, a6)
		r3[3] = avg3(a5, a6, a7)

	case bModeHD:
		e0, e1, e2, e3 := left[3], left[2], left[1], left[0]
		e4 := above[0]
		e5, e6, e7 := above[1], above[2], above[3]
		r0 := dst[0:4]
		r1 := dst[stride : stride+4]
		r2 := dst[2*stride : 2*stride+4]
		r3 := dst[3*stride : 3*stride+4]
		r3[0] = avg2(e0, e1)
		r3[1] = avg3(e0, e1, e2)
		v0 := avg2(e1, e2)
		r2[0], r3[2] = v0, v0
		v1 := avg3(e1, e2, e3)
		r2[1], r3[3] = v1, v1
		v2 := avg2(e2, e3)
		r2[2], r1[0] = v2, v2
		v3 := avg3(e2, e3, e4)
		r2[3], r1[1] = v3, v3
		v4 := avg2(e3, e4)
		r1[2], r0[0] = v4, v4
		v5 := avg3(e3, e4, e5)
		r1[3], r0[1] = v5, v5
		r0[2] = avg3(e4, e5, e6)
		r0[3] = avg3(e5, e6, e7)

	case bModeHU:
		l0, l1, l2, l3 := left[0], left[1], left[2], left[3]
		r0 := dst[0:4]
		r1 := dst[stride : stride+4]
		r2 := dst[2*stride : 2*stride+4]
		r3 := dst[3*stride : 3*stride+4]
		r0[0] = avg2(l0, l1)
		r0[1] = avg3(l0, l1, l2)
		v0 := avg2(l1, l2)
		r0[2], r1[0] = v0, v0
		v1 := avg3(l1, l2, l3)
		r0[3], r1[1] = v1, v1
		v2 := avg2(l2, l3)
		r1[2], r2[0] = v2, v2
		v3 := avg3(l2, l3, l3)
		r1[3], r2[1] = v3, v3
		r2[2], r2[3] = l3, l3
		r3[0], r3[1], r3[2], r3[3] = l3, l3, l3, l3
	}
}
