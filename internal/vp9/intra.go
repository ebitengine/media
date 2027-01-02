// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp9

func clampByte(v int) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

func avg2(a, b uint8) uint8 {
	return uint8((int(a) + int(b) + 1) >> 1)
}

func avg3(a, b, c uint8) uint8 {
	return uint8((int(a) + 2*int(b) + int(c) + 2) >> 2)
}

// predictIntra fills an n x n block (n in {4, 8, 16, 32}) at (x, y) in dst
// using the given VP9 intra prediction mode (VP9 spec Section 8.5.1).
func predictIntra(dst []byte, stride, x, y, n, mode int, haveAbove, haveLeft, haveAboveRight bool, rightEdge int) {
	var above [64]uint8
	var left [32]uint8
	var aboveLeft uint8

	if haveAbove {
		rowOff := (y - 1) * stride
		for i := range n {
			above[i] = dst[rowOff+x+i]
		}
		if haveAboveRight {
			for i := range n {
				px := x + n + i
				if px >= rightEdge {
					px = rightEdge - 1
				}
				above[n+i] = dst[rowOff+px]
			}
		} else {
			last := above[n-1]
			for i := range n {
				above[n+i] = last
			}
		}
		if haveLeft {
			aboveLeft = dst[rowOff+x-1]
		} else {
			aboveLeft = 129
		}
	} else {
		for i := range 2 * n {
			above[i] = 127
		}
		aboveLeft = 127
	}

	if haveLeft {
		for i := range n {
			left[i] = dst[(y+i)*stride+x-1]
		}
	} else {
		for i := range n {
			left[i] = 129
		}
	}

	switch mode {
	case dcPred:
		predictDC(dst, stride, x, y, n, above[:n], left[:n], haveAbove, haveLeft)
	case vPred:
		predictV(dst, stride, x, y, n, above[:n])
	case hPred:
		predictH(dst, stride, x, y, n, left[:n])
	case tmPred:
		predictTM(dst, stride, x, y, n, above[:n], left[:n], aboveLeft)
	case d45Pred:
		predictD45(dst, stride, x, y, n, above[:2*n])
	case d135Pred:
		predictD135(dst, stride, x, y, n, above[:n], left[:n], aboveLeft)
	case d117Pred:
		predictD117(dst, stride, x, y, n, above[:n], left[:n], aboveLeft)
	case d153Pred:
		predictD153(dst, stride, x, y, n, above[:n], left[:n], aboveLeft)
	case d207Pred:
		predictD207(dst, stride, x, y, n, left[:n])
	case d63Pred:
		predictD63(dst, stride, x, y, n, above[:2*n])
	}
}

func predictDC(dst []byte, stride, x, y, n int, above, left []uint8, haveAbove, haveLeft bool) {
	var dc uint8
	switch {
	case haveAbove && haveLeft:
		var sum int
		for i := range n {
			sum += int(above[i]) + int(left[i])
		}
		dc = uint8((sum + n) / (2 * n))
	case haveAbove:
		var sum int
		for i := range n {
			sum += int(above[i])
		}
		dc = uint8((sum + (n >> 1)) / n)
	case haveLeft:
		var sum int
		for i := range n {
			sum += int(left[i])
		}
		dc = uint8((sum + (n >> 1)) / n)
	default:
		dc = 128
	}
	for r := range n {
		row := dst[(y+r)*stride+x : (y+r)*stride+x+n]
		for c := range n {
			row[c] = dc
		}
	}
}

func predictV(dst []byte, stride, x, y, n int, above []uint8) {
	for r := range n {
		copy(dst[(y+r)*stride+x:(y+r)*stride+x+n], above)
	}
}

func predictH(dst []byte, stride, x, y, n int, left []uint8) {
	for r := range n {
		v := left[r]
		row := dst[(y+r)*stride+x : (y+r)*stride+x+n]
		for c := range n {
			row[c] = v
		}
	}
}

func predictTM(dst []byte, stride, x, y, n int, above, left []uint8, aboveLeft uint8) {
	al := int(aboveLeft)
	for r := range n {
		l := int(left[r]) - al
		row := dst[(y+r)*stride+x : (y+r)*stride+x+n]
		for c := range n {
			row[c] = clampByte(int(above[c]) + l)
		}
	}
}

func predictD45(dst []byte, stride, x, y, n int, above []uint8) {
	last := above[2*n-1]
	for r := range n {
		row := dst[(y+r)*stride+x : (y+r)*stride+x+n]
		for c := range n {
			idx := r + c
			if idx+2 < 2*n {
				row[c] = avg3(above[idx], above[idx+1], above[idx+2])
			} else {
				row[c] = last
			}
		}
	}
}

func predictD135(dst []byte, stride, x, y, n int, above, left []uint8, aboveLeft uint8) {
	var ref [65]uint8
	for i := range n {
		ref[n-1-i] = left[i]
	}
	ref[n] = aboveLeft
	for i := range n {
		ref[n+1+i] = above[i]
	}
	for r := range n {
		row := dst[(y+r)*stride+x : (y+r)*stride+x+n]
		for c := range n {
			idx := n + c - r
			row[c] = avg3(ref[idx-1], ref[idx], ref[idx+1])
		}
	}
}

func predictD117(dst []byte, stride, x, y, n int, above, left []uint8, aboveLeft uint8) {
	// Row 0.
	row0 := dst[y*stride+x : y*stride+x+n]
	row0[0] = avg2(aboveLeft, above[0])
	for c := 1; c < n; c++ {
		row0[c] = avg2(above[c-1], above[c])
	}

	// Row 1.
	row1 := dst[(y+1)*stride+x : (y+1)*stride+x+n]
	row1[0] = avg3(left[0], aboveLeft, above[0])
	row1[1] = avg3(aboveLeft, above[0], above[1])
	for c := 2; c < n; c++ {
		row1[c] = avg3(above[c-2], above[c-1], above[c])
	}

	// Rows 2..n-1.
	for r := 2; r < n; r++ {
		row := dst[(y+r)*stride+x : (y+r)*stride+x+n]
		if r == 2 {
			row[0] = avg3(left[1], left[0], aboveLeft)
		} else {
			row[0] = avg3(left[r-1], left[r-2], left[r-3])
		}
		prevRow := dst[(y+r-2)*stride+x : (y+r-2)*stride+x+n]
		for c := 1; c < n; c++ {
			row[c] = prevRow[c-1]
		}
	}
}

func predictD153(dst []byte, stride, x, y, n int, above, left []uint8, aboveLeft uint8) {
	// Column 0.
	dst[y*stride+x] = avg2(aboveLeft, left[0])
	for r := 1; r < n; r++ {
		dst[(y+r)*stride+x] = avg2(left[r-1], left[r])
	}

	// Column 1.
	dst[y*stride+x+1] = avg3(above[0], aboveLeft, left[0])
	dst[(y+1)*stride+x+1] = avg3(aboveLeft, left[0], left[1])
	for r := 2; r < n; r++ {
		dst[(y+r)*stride+x+1] = avg3(left[r-2], left[r-1], left[r])
	}

	// Row 0, columns 2..n-1.
	row0 := dst[y*stride+x : y*stride+x+n]
	row0[2] = avg3(above[1], above[0], aboveLeft)
	for c := 3; c < n; c++ {
		row0[c] = avg3(above[c-1], above[c-2], above[c-3])
	}

	// Rows 1..n-1, columns 2..n-1.
	for r := 1; r < n; r++ {
		row := dst[(y+r)*stride+x : (y+r)*stride+x+n]
		prevRow := dst[(y+r-1)*stride+x : (y+r-1)*stride+x+n]
		for c := 2; c < n; c++ {
			row[c] = prevRow[c-2]
		}
	}
}

func predictD207(dst []byte, stride, x, y, n int, left []uint8) {
	last := left[n-1]
	// Column 0.
	for r := range n - 1 {
		dst[(y+r)*stride+x] = avg2(left[r], left[r+1])
	}
	dst[(y+n-1)*stride+x] = last

	// Column 1.
	for r := range n - 2 {
		dst[(y+r)*stride+x+1] = avg3(left[r], left[r+1], left[r+2])
	}
	dst[(y+n-2)*stride+x+1] = avg3(left[n-2], last, last)
	dst[(y+n-1)*stride+x+1] = last

	// Columns 2..n-1.
	for c := 2; c < n; c++ {
		for r := range n - 1 {
			dst[(y+r)*stride+x+c] = dst[(y+r+1)*stride+x+c-2]
		}
		dst[(y+n-1)*stride+x+c] = last
	}
}

func predictD63(dst []byte, stride, x, y, n int, above []uint8) {
	for r := range n {
		row := dst[(y+r)*stride+x : (y+r)*stride+x+n]
		base := r >> 1
		if r&1 == 0 {
			for c := range n {
				row[c] = avg2(above[base+c], above[base+c+1])
			}
		} else {
			for c := range n {
				row[c] = avg3(above[base+c], above[base+c+1], above[base+c+2])
			}
		}
	}
}
