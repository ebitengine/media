// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp9

const (
	cospi1_64  = 16364
	cospi2_64  = 16305
	cospi3_64  = 16207
	cospi4_64  = 16069
	cospi5_64  = 15893
	cospi6_64  = 15679
	cospi7_64  = 15426
	cospi8_64  = 15137
	cospi9_64  = 14811
	cospi10_64 = 14449
	cospi11_64 = 14053
	cospi12_64 = 13623
	cospi13_64 = 13160
	cospi14_64 = 12665
	cospi15_64 = 12140
	cospi16_64 = 11585
	cospi17_64 = 11003
	cospi18_64 = 10394
	cospi19_64 = 9760
	cospi20_64 = 9102
	cospi21_64 = 8423
	cospi22_64 = 7723
	cospi23_64 = 7005
	cospi24_64 = 6270
	cospi25_64 = 5520
	cospi26_64 = 4756
	cospi27_64 = 3981
	cospi28_64 = 3196
	cospi29_64 = 2404
	cospi30_64 = 1606
	cospi31_64 = 804

	sinpi1_9 = 5283
	sinpi2_9 = 9929
	sinpi3_9 = 13377
	sinpi4_9 = 15212
)

func dctConstRoundShift(v int32) int32 {
	return (v + (1 << 13)) >> 14
}

func clamp16(v int32) int32 {
	if v < -32768 {
		return -32768
	}
	if v > 32767 {
		return 32767
	}
	return v
}

func roundShift(v int32, shift uint) int32 {
	return (v + (1 << (shift - 1))) >> shift
}

// 1D inverse transforms (VP9 spec Section 8.7.1).

func idct4(in, out []int32) {
	t0 := dctConstRoundShift((in[0] + in[2]) * cospi16_64)
	t1 := dctConstRoundShift((in[0] - in[2]) * cospi16_64)
	t2 := dctConstRoundShift(in[1]*cospi24_64 - in[3]*cospi8_64)
	t3 := dctConstRoundShift(in[1]*cospi8_64 + in[3]*cospi24_64)

	out[0] = clamp16(t0 + t3)
	out[1] = clamp16(t1 + t2)
	out[2] = clamp16(t1 - t2)
	out[3] = clamp16(t0 - t3)
}

func iadst4(in, out []int32) {
	x0, x1, x2, x3 := in[0], in[1], in[2], in[3]
	s0 := sinpi1_9 * x0
	s1 := sinpi2_9 * x0
	s2 := sinpi3_9 * x1
	s3 := sinpi4_9 * x2
	s4 := sinpi1_9 * x2
	s5 := sinpi2_9 * x3
	s6 := sinpi4_9 * x3
	s7 := x0 - x2 + x3

	x0 = s0 + s3 + s5
	x1 = s1 - s4 - s6
	x2 = sinpi3_9 * s7
	x3 = s2

	s0 = x0 + x3
	s1 = x1 + x3
	s2 = x2
	s3 = x0 + x1 - x3

	out[0] = clamp16(dctConstRoundShift(s0))
	out[1] = clamp16(dctConstRoundShift(s1))
	out[2] = clamp16(dctConstRoundShift(s2))
	out[3] = clamp16(dctConstRoundShift(s3))
}

func idct8(in, out []int32) {
	// Stage 1: even part uses idct4.
	var evenIn [4]int32
	var evenOut [4]int32
	evenIn[0] = in[0]
	evenIn[1] = in[2]
	evenIn[2] = in[4]
	evenIn[3] = in[6]
	idct4(evenIn[:], evenOut[:])

	// Odd part.
	t4 := dctConstRoundShift(in[1]*cospi28_64 - in[7]*cospi4_64)
	t7 := dctConstRoundShift(in[1]*cospi4_64 + in[7]*cospi28_64)
	t5 := dctConstRoundShift(in[5]*cospi12_64 - in[3]*cospi20_64)
	t6 := dctConstRoundShift(in[5]*cospi20_64 + in[3]*cospi12_64)

	s4 := clamp16(t4 + t5)
	s5 := clamp16(t4 - t5)
	s6 := clamp16(t7 - t6)
	s7 := clamp16(t7 + t6)

	u5 := dctConstRoundShift((s6 - s5) * cospi16_64)
	u6 := dctConstRoundShift((s6 + s5) * cospi16_64)

	out[0] = clamp16(evenOut[0] + s7)
	out[1] = clamp16(evenOut[1] + u6)
	out[2] = clamp16(evenOut[2] + u5)
	out[3] = clamp16(evenOut[3] + s4)
	out[4] = clamp16(evenOut[3] - s4)
	out[5] = clamp16(evenOut[2] - u5)
	out[6] = clamp16(evenOut[1] - u6)
	out[7] = clamp16(evenOut[0] - s7)
}

func iadst8(in, out []int32) {
	x0, x1, x2, x3, x4, x5, x6, x7 := in[7], in[0], in[5], in[2], in[3], in[4], in[1], in[6]

	// Stage 1.
	s0 := cospi2_64*x0 + cospi30_64*x1
	s1 := cospi30_64*x0 - cospi2_64*x1
	s2 := cospi10_64*x2 + cospi22_64*x3
	s3 := cospi22_64*x2 - cospi10_64*x3
	s4 := cospi18_64*x4 + cospi14_64*x5
	s5 := cospi14_64*x4 - cospi18_64*x5
	s6 := cospi26_64*x6 + cospi6_64*x7
	s7 := cospi6_64*x6 - cospi26_64*x7

	x0 = dctConstRoundShift(s0 + s4)
	x1 = dctConstRoundShift(s1 + s5)
	x2 = dctConstRoundShift(s2 + s6)
	x3 = dctConstRoundShift(s3 + s7)
	x4 = dctConstRoundShift(s0 - s4)
	x5 = dctConstRoundShift(s1 - s5)
	x6 = dctConstRoundShift(s2 - s6)
	x7 = dctConstRoundShift(s3 - s7)

	// Stage 2.
	s0 = x0
	s1 = x1
	s2 = x2
	s3 = x3
	s4 = cospi8_64*x4 + cospi24_64*x5
	s5 = cospi24_64*x4 - cospi8_64*x5
	s6 = -cospi24_64*x6 + cospi8_64*x7
	s7 = cospi8_64*x6 + cospi24_64*x7

	x0 = clamp16(s0 + s2)
	x1 = clamp16(s1 + s3)
	x2 = clamp16(s0 - s2)
	x3 = clamp16(s1 - s3)
	x4 = dctConstRoundShift(s4 + s6)
	x5 = dctConstRoundShift(s5 + s7)
	x6 = dctConstRoundShift(s4 - s6)
	x7 = dctConstRoundShift(s5 - s7)

	// Stage 3.
	s2 = cospi16_64 * (x2 + x3)
	s3 = cospi16_64 * (x2 - x3)
	s6 = cospi16_64 * (x6 + x7)
	s7 = cospi16_64 * (x6 - x7)

	x2 = dctConstRoundShift(s2)
	x3 = dctConstRoundShift(s3)
	x6 = dctConstRoundShift(s6)
	x7 = dctConstRoundShift(s7)

	out[0] = clamp16(x0)
	out[1] = clamp16(-x4)
	out[2] = clamp16(x6)
	out[3] = clamp16(-x2)
	out[4] = clamp16(x3)
	out[5] = clamp16(-x7)
	out[6] = clamp16(x5)
	out[7] = clamp16(-x1)
}

func idct16(in, out []int32) {
	// Even part uses idct8.
	var evenIn [8]int32
	var evenOut [8]int32
	for i := range 8 {
		evenIn[i] = in[2*i]
	}
	idct8(evenIn[:], evenOut[:])

	// Odd part.
	t8 := dctConstRoundShift(in[1]*cospi30_64 - in[15]*cospi2_64)
	t15 := dctConstRoundShift(in[1]*cospi2_64 + in[15]*cospi30_64)
	t9 := dctConstRoundShift(in[9]*cospi14_64 - in[7]*cospi18_64)
	t14 := dctConstRoundShift(in[9]*cospi18_64 + in[7]*cospi14_64)
	t10 := dctConstRoundShift(in[5]*cospi22_64 - in[11]*cospi10_64)
	t13 := dctConstRoundShift(in[5]*cospi10_64 + in[11]*cospi22_64)
	t11 := dctConstRoundShift(in[13]*cospi6_64 - in[3]*cospi26_64)
	t12 := dctConstRoundShift(in[13]*cospi26_64 + in[3]*cospi6_64)

	s8 := clamp16(t8 + t9)
	s9 := clamp16(t8 - t9)
	s10 := clamp16(t11 - t10)
	s11 := clamp16(t11 + t10)
	s12 := clamp16(t12 + t13)
	s13 := clamp16(t12 - t13)
	s14 := clamp16(t15 - t14)
	s15 := clamp16(t15 + t14)

	u9 := dctConstRoundShift(s14*cospi24_64 - s9*cospi8_64)
	u14 := dctConstRoundShift(s14*cospi8_64 + s9*cospi24_64)
	u10 := dctConstRoundShift(-s13*cospi8_64 - s10*cospi24_64)
	u13 := dctConstRoundShift(s13*cospi24_64 - s10*cospi8_64)

	v8 := clamp16(s8 + s11)
	v11 := clamp16(s8 - s11)
	v9 := clamp16(u9 + u10)
	v10 := clamp16(u9 - u10)
	v12 := clamp16(s15 - s12)
	v15 := clamp16(s15 + s12)
	v13 := clamp16(u14 - u13)
	v14 := clamp16(u14 + u13)

	w10 := dctConstRoundShift((v13 - v10) * cospi16_64)
	w13 := dctConstRoundShift((v13 + v10) * cospi16_64)
	w11 := dctConstRoundShift((v12 - v11) * cospi16_64)
	w12 := dctConstRoundShift((v12 + v11) * cospi16_64)

	out[0] = clamp16(evenOut[0] + v15)
	out[1] = clamp16(evenOut[1] + v14)
	out[2] = clamp16(evenOut[2] + w13)
	out[3] = clamp16(evenOut[3] + w12)
	out[4] = clamp16(evenOut[4] + w11)
	out[5] = clamp16(evenOut[5] + w10)
	out[6] = clamp16(evenOut[6] + v9)
	out[7] = clamp16(evenOut[7] + v8)
	out[8] = clamp16(evenOut[7] - v8)
	out[9] = clamp16(evenOut[6] - v9)
	out[10] = clamp16(evenOut[5] - w10)
	out[11] = clamp16(evenOut[4] - w11)
	out[12] = clamp16(evenOut[3] - w12)
	out[13] = clamp16(evenOut[2] - w13)
	out[14] = clamp16(evenOut[1] - v14)
	out[15] = clamp16(evenOut[0] - v15)
}

func iadst16(in, out []int32) {
	x0, x1 := in[15], in[0]
	x2, x3 := in[13], in[2]
	x4, x5 := in[11], in[4]
	x6, x7 := in[9], in[6]
	x8, x9 := in[7], in[8]
	x10, x11 := in[5], in[10]
	x12, x13 := in[3], in[12]
	x14, x15 := in[1], in[14]

	// Stage 1.
	s0 := x0*cospi1_64 + x1*cospi31_64
	s1 := x0*cospi31_64 - x1*cospi1_64
	s2 := x2*cospi5_64 + x3*cospi27_64
	s3 := x2*cospi27_64 - x3*cospi5_64
	s4 := x4*cospi9_64 + x5*cospi23_64
	s5 := x4*cospi23_64 - x5*cospi9_64
	s6 := x6*cospi13_64 + x7*cospi19_64
	s7 := x6*cospi19_64 - x7*cospi13_64
	s8 := x8*cospi17_64 + x9*cospi15_64
	s9 := x8*cospi15_64 - x9*cospi17_64
	s10 := x10*cospi21_64 + x11*cospi11_64
	s11 := x10*cospi11_64 - x11*cospi21_64
	s12 := x12*cospi25_64 + x13*cospi7_64
	s13 := x12*cospi7_64 - x13*cospi25_64
	s14 := x14*cospi29_64 + x15*cospi3_64
	s15 := x14*cospi3_64 - x15*cospi29_64

	x0 = dctConstRoundShift(s0 + s8)
	x1 = dctConstRoundShift(s1 + s9)
	x2 = dctConstRoundShift(s2 + s10)
	x3 = dctConstRoundShift(s3 + s11)
	x4 = dctConstRoundShift(s4 + s12)
	x5 = dctConstRoundShift(s5 + s13)
	x6 = dctConstRoundShift(s6 + s14)
	x7 = dctConstRoundShift(s7 + s15)
	x8 = dctConstRoundShift(s0 - s8)
	x9 = dctConstRoundShift(s1 - s9)
	x10 = dctConstRoundShift(s2 - s10)
	x11 = dctConstRoundShift(s3 - s11)
	x12 = dctConstRoundShift(s4 - s12)
	x13 = dctConstRoundShift(s5 - s13)
	x14 = dctConstRoundShift(s6 - s14)
	x15 = dctConstRoundShift(s7 - s15)

	// Stage 2.
	s0, s1, s2, s3 = x0, x1, x2, x3
	s4, s5, s6, s7 = x4, x5, x6, x7
	s8 = x8*cospi4_64 + x9*cospi28_64
	s9 = x8*cospi28_64 - x9*cospi4_64
	s10 = x10*cospi20_64 + x11*cospi12_64
	s11 = x10*cospi12_64 - x11*cospi20_64
	s12 = -x12*cospi28_64 + x13*cospi4_64
	s13 = x12*cospi4_64 + x13*cospi28_64
	s14 = -x14*cospi12_64 + x15*cospi20_64
	s15 = x14*cospi20_64 + x15*cospi12_64

	x0 = clamp16(s0 + s4)
	x1 = clamp16(s1 + s5)
	x2 = clamp16(s2 + s6)
	x3 = clamp16(s3 + s7)
	x4 = clamp16(s0 - s4)
	x5 = clamp16(s1 - s5)
	x6 = clamp16(s2 - s6)
	x7 = clamp16(s3 - s7)
	x8 = dctConstRoundShift(s8 + s12)
	x9 = dctConstRoundShift(s9 + s13)
	x10 = dctConstRoundShift(s10 + s14)
	x11 = dctConstRoundShift(s11 + s15)
	x12 = dctConstRoundShift(s8 - s12)
	x13 = dctConstRoundShift(s9 - s13)
	x14 = dctConstRoundShift(s10 - s14)
	x15 = dctConstRoundShift(s11 - s15)

	// Stage 3.
	s0, s1, s2, s3 = x0, x1, x2, x3
	s4 = x4*cospi8_64 + x5*cospi24_64
	s5 = x4*cospi24_64 - x5*cospi8_64
	s6 = -x6*cospi24_64 + x7*cospi8_64
	s7 = x6*cospi8_64 + x7*cospi24_64
	s8, s9, s10, s11 = x8, x9, x10, x11
	s12 = x12*cospi8_64 + x13*cospi24_64
	s13 = x12*cospi24_64 - x13*cospi8_64
	s14 = -x14*cospi24_64 + x15*cospi8_64
	s15 = x14*cospi8_64 + x15*cospi24_64

	x0 = clamp16(s0 + s2)
	x1 = clamp16(s1 + s3)
	x2 = clamp16(s0 - s2)
	x3 = clamp16(s1 - s3)
	x4 = dctConstRoundShift(s4 + s6)
	x5 = dctConstRoundShift(s5 + s7)
	x6 = dctConstRoundShift(s4 - s6)
	x7 = dctConstRoundShift(s5 - s7)
	x8 = clamp16(s8 + s10)
	x9 = clamp16(s9 + s11)
	x10 = clamp16(s8 - s10)
	x11 = clamp16(s9 - s11)
	x12 = dctConstRoundShift(s12 + s14)
	x13 = dctConstRoundShift(s13 + s15)
	x14 = dctConstRoundShift(s12 - s14)
	x15 = dctConstRoundShift(s13 - s15)

	// Stage 4.
	x2, x3 = dctConstRoundShift((x2+x3)*cospi16_64), dctConstRoundShift((x2-x3)*cospi16_64)
	x6, x7 = dctConstRoundShift((x6+x7)*cospi16_64), dctConstRoundShift((x6-x7)*cospi16_64)
	x10, x11 = dctConstRoundShift((x10+x11)*cospi16_64), dctConstRoundShift((x10-x11)*cospi16_64)
	x14, x15 = dctConstRoundShift((x14+x15)*cospi16_64), dctConstRoundShift((x14-x15)*cospi16_64)

	out[0] = clamp16(x0)
	out[1] = clamp16(-x8)
	out[2] = clamp16(x12)
	out[3] = clamp16(-x4)
	out[4] = clamp16(x6)
	out[5] = clamp16(-x14)
	out[6] = clamp16(x10)
	out[7] = clamp16(-x2)
	out[8] = clamp16(x3)
	out[9] = clamp16(-x11)
	out[10] = clamp16(x15)
	out[11] = clamp16(-x7)
	out[12] = clamp16(x5)
	out[13] = clamp16(-x13)
	out[14] = clamp16(x9)
	out[15] = clamp16(-x1)
}

func idct32(in, out []int32) {
	// Even part uses idct16.
	var evenIn [16]int32
	var evenOut [16]int32
	for i := range 16 {
		evenIn[i] = in[2*i]
	}
	idct16(evenIn[:], evenOut[:])

	// Odd part: Stage 1.
	t16 := dctConstRoundShift(in[1]*cospi31_64 - in[31]*cospi1_64)
	t31 := dctConstRoundShift(in[1]*cospi1_64 + in[31]*cospi31_64)
	t17 := dctConstRoundShift(in[17]*cospi15_64 - in[15]*cospi17_64)
	t30 := dctConstRoundShift(in[17]*cospi17_64 + in[15]*cospi15_64)
	t18 := dctConstRoundShift(in[9]*cospi23_64 - in[23]*cospi9_64)
	t29 := dctConstRoundShift(in[9]*cospi9_64 + in[23]*cospi23_64)
	t19 := dctConstRoundShift(in[25]*cospi7_64 - in[7]*cospi25_64)
	t28 := dctConstRoundShift(in[25]*cospi25_64 + in[7]*cospi7_64)
	t20 := dctConstRoundShift(in[5]*cospi27_64 - in[27]*cospi5_64)
	t27 := dctConstRoundShift(in[5]*cospi5_64 + in[27]*cospi27_64)
	t21 := dctConstRoundShift(in[21]*cospi11_64 - in[11]*cospi21_64)
	t26 := dctConstRoundShift(in[21]*cospi21_64 + in[11]*cospi11_64)
	t22 := dctConstRoundShift(in[13]*cospi19_64 - in[19]*cospi13_64)
	t25 := dctConstRoundShift(in[13]*cospi13_64 + in[19]*cospi19_64)
	t23 := dctConstRoundShift(in[29]*cospi3_64 - in[3]*cospi29_64)
	t24 := dctConstRoundShift(in[29]*cospi29_64 + in[3]*cospi3_64)

	// Stage 2.
	s16 := clamp16(t16 + t17)
	s17 := clamp16(t16 - t17)
	s18 := clamp16(t19 - t18)
	s19 := clamp16(t19 + t18)
	s20 := clamp16(t20 + t21)
	s21 := clamp16(t20 - t21)
	s22 := clamp16(t23 - t22)
	s23 := clamp16(t23 + t22)
	s24 := clamp16(t24 + t25)
	s25 := clamp16(t24 - t25)
	s26 := clamp16(t27 - t26)
	s27 := clamp16(t27 + t26)
	s28 := clamp16(t28 + t29)
	s29 := clamp16(t28 - t29)
	s30 := clamp16(t31 - t30)
	s31 := clamp16(t31 + t30)

	// Stage 3.
	u17 := dctConstRoundShift(s30*cospi28_64 - s17*cospi4_64)
	u30 := dctConstRoundShift(s30*cospi4_64 + s17*cospi28_64)
	u18 := dctConstRoundShift(-s29*cospi4_64 - s18*cospi28_64)
	u29 := dctConstRoundShift(s29*cospi28_64 - s18*cospi4_64)
	u21 := dctConstRoundShift(s26*cospi12_64 - s21*cospi20_64)
	u26 := dctConstRoundShift(s26*cospi20_64 + s21*cospi12_64)
	u22 := dctConstRoundShift(-s25*cospi20_64 - s22*cospi12_64)
	u25 := dctConstRoundShift(s25*cospi12_64 - s22*cospi20_64)

	// Stage 4.
	v16 := clamp16(s16 + s19)
	v19 := clamp16(s16 - s19)
	v17 := clamp16(u17 + u18)
	v18 := clamp16(u17 - u18)
	v20 := clamp16(s23 - s20)
	v23 := clamp16(s23 + s20)
	v21 := clamp16(u22 - u21)
	v22 := clamp16(u22 + u21)
	v24 := clamp16(s24 + s27)
	v27 := clamp16(s24 - s27)
	v25 := clamp16(u25 + u26)
	v26 := clamp16(u25 - u26)
	v28 := clamp16(s31 - s28)
	v31 := clamp16(s31 + s28)
	v29 := clamp16(u30 - u29)
	v30 := clamp16(u30 + u29)

	// Stage 5.
	w18 := dctConstRoundShift(v29*cospi24_64 - v18*cospi8_64)
	w29 := dctConstRoundShift(v29*cospi8_64 + v18*cospi24_64)
	w19 := dctConstRoundShift(v28*cospi24_64 - v19*cospi8_64)
	w28 := dctConstRoundShift(v28*cospi8_64 + v19*cospi24_64)
	w20 := dctConstRoundShift(-v27*cospi8_64 - v20*cospi24_64)
	w27 := dctConstRoundShift(v27*cospi24_64 - v20*cospi8_64)
	w21 := dctConstRoundShift(-v26*cospi8_64 - v21*cospi24_64)
	w26 := dctConstRoundShift(v26*cospi24_64 - v21*cospi8_64)

	// Stage 6.
	y16 := clamp16(v16 + v23)
	y23 := clamp16(v16 - v23)
	y17 := clamp16(v17 + v22)
	y22 := clamp16(v17 - v22)
	y18 := clamp16(w18 + w21)
	y21 := clamp16(w18 - w21)
	y19 := clamp16(w19 + w20)
	y20 := clamp16(w19 - w20)
	y24 := clamp16(v31 - v24)
	y31 := clamp16(v31 + v24)
	y25 := clamp16(v30 - v25)
	y30 := clamp16(v30 + v25)
	y26 := clamp16(w29 - w26)
	y29 := clamp16(w29 + w26)
	y27 := clamp16(w28 - w27)
	y28 := clamp16(w28 + w27)

	// Stage 7.
	z20 := dctConstRoundShift((y27 - y20) * cospi16_64)
	z27 := dctConstRoundShift((y27 + y20) * cospi16_64)
	z21 := dctConstRoundShift((y26 - y21) * cospi16_64)
	z26 := dctConstRoundShift((y26 + y21) * cospi16_64)
	z22 := dctConstRoundShift((y25 - y22) * cospi16_64)
	z25 := dctConstRoundShift((y25 + y22) * cospi16_64)
	z23 := dctConstRoundShift((y24 - y23) * cospi16_64)
	z24 := dctConstRoundShift((y24 + y23) * cospi16_64)

	out[0] = clamp16(evenOut[0] + y31)
	out[1] = clamp16(evenOut[1] + y30)
	out[2] = clamp16(evenOut[2] + y29)
	out[3] = clamp16(evenOut[3] + y28)
	out[4] = clamp16(evenOut[4] + z27)
	out[5] = clamp16(evenOut[5] + z26)
	out[6] = clamp16(evenOut[6] + z25)
	out[7] = clamp16(evenOut[7] + z24)
	out[8] = clamp16(evenOut[8] + z23)
	out[9] = clamp16(evenOut[9] + z22)
	out[10] = clamp16(evenOut[10] + z21)
	out[11] = clamp16(evenOut[11] + z20)
	out[12] = clamp16(evenOut[12] + y19)
	out[13] = clamp16(evenOut[13] + y18)
	out[14] = clamp16(evenOut[14] + y17)
	out[15] = clamp16(evenOut[15] + y16)
	out[16] = clamp16(evenOut[15] - y16)
	out[17] = clamp16(evenOut[14] - y17)
	out[18] = clamp16(evenOut[13] - y18)
	out[19] = clamp16(evenOut[12] - y19)
	out[20] = clamp16(evenOut[11] - z20)
	out[21] = clamp16(evenOut[10] - z21)
	out[22] = clamp16(evenOut[9] - z22)
	out[23] = clamp16(evenOut[8] - z23)
	out[24] = clamp16(evenOut[7] - z24)
	out[25] = clamp16(evenOut[6] - z25)
	out[26] = clamp16(evenOut[5] - z26)
	out[27] = clamp16(evenOut[4] - z27)
	out[28] = clamp16(evenOut[3] - y28)
	out[29] = clamp16(evenOut[2] - y29)
	out[30] = clamp16(evenOut[1] - y30)
	out[31] = clamp16(evenOut[0] - y31)
}

func iwht4(in, out []int32) {
	a := in[0] + in[1]
	d := in[2] - in[3]
	e := (a - d) >> 1
	b := e - in[3]
	c := e - in[1]
	a -= b
	d += c
	out[0] = a
	out[1] = b
	out[2] = c
	out[3] = d
}

// inverseWHT4x4Add performs the VP9 lossless 4x4 Walsh-Hadamard inverse
// transform and adds the result to dst (VP9 spec Section 8.7.1.10).
func inverseWHT4x4Add(coef []int32, dst []byte, stride int) {
	var tmp [16]int32
	var rowIn [4]int32
	var rowOut [4]int32
	for r := range 4 {
		rowIn[0] = coef[r*4+0] >> 2
		rowIn[1] = coef[r*4+1] >> 2
		rowIn[2] = coef[r*4+2] >> 2
		rowIn[3] = coef[r*4+3] >> 2
		iwht4(rowIn[:], rowOut[:])
		tmp[r*4+0] = rowOut[0]
		tmp[r*4+1] = rowOut[1]
		tmp[r*4+2] = rowOut[2]
		tmp[r*4+3] = rowOut[3]
	}
	var colIn [4]int32
	var colOut [4]int32
	for c := range 4 {
		colIn[0] = tmp[0*4+c]
		colIn[1] = tmp[1*4+c]
		colIn[2] = tmp[2*4+c]
		colIn[3] = tmp[3*4+c]
		iwht4(colIn[:], colOut[:])
		for r := range 4 {
			off := r*stride + c
			dst[off] = clampByte(int(dst[off]) + int(colOut[r]))
		}
	}
}

func apply1DTransform(in, out []int32, txSize int, useADST bool) {
	switch txSize {
	case tx4x4:
		if useADST {
			iadst4(in, out)
		} else {
			idct4(in, out)
		}
	case tx8x8:
		if useADST {
			iadst8(in, out)
		} else {
			idct8(in, out)
		}
	case tx16x16:
		if useADST {
			iadst16(in, out)
		} else {
			idct16(in, out)
		}
	case tx32x32:
		idct32(in, out)
	}
}

// inverseTransform2DAdd performs the 2D VP9 inverse transform (row pass then
// column pass) and adds the residual to dst.
func inverseTransform2DAdd(coef, tmp []int32, txSize, txType int, lossless bool, dst []byte, stride int) {
	if lossless {
		inverseWHT4x4Add(coef, dst, stride)
		return
	}

	var n int
	var shift uint
	switch txSize {
	case tx4x4:
		n = 4
		shift = 4
	case tx8x8:
		n = 8
		shift = 5
	case tx16x16:
		n = 16
		shift = 6
	case tx32x32:
		n = 32
		shift = 6
	}

	rowADST := txSize < tx32x32 && (txType == dctADST || txType == adstADST)
	colADST := txSize < tx32x32 && (txType == adstDCT || txType == adstADST)

	// Row pass.
	for r := range n {
		apply1DTransform(coef[r*n:r*n+n], tmp[r*n:r*n+n], txSize, rowADST)
	}

	// Column pass and accumulate into dst.
	var colIn [32]int32
	var colOut [32]int32
	for c := range n {
		for r := range n {
			colIn[r] = tmp[r*n+c]
		}
		apply1DTransform(colIn[:n], colOut[:n], txSize, colADST)
		for r := range n {
			off := r*stride + c
			dst[off] = clampByte(int(dst[off]) + int(roundShift(colOut[r], shift)))
		}
	}
}
