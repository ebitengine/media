// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package codec

// ID identifies an audio or video codec.
type ID string

const (
	PCM_U8    ID = "pcm_u8"
	PCM_S16LE ID = "pcm_s16le"
	PCM_S16BE ID = "pcm_s16be"
	PCM_S24LE ID = "pcm_s24le"
	PCM_S24BE ID = "pcm_s24be"
	PCM_S32LE ID = "pcm_s32le"
	PCM_S32BE ID = "pcm_s32be"
	PCM_F32LE ID = "pcm_f32le"
	PCM_F32BE ID = "pcm_f32be"
	PCM_F64LE ID = "pcm_f64le"
	PCM_F64BE ID = "pcm_f64be"
)
