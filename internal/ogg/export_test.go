// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package ogg

const MaxPacketSize = maxPacketSize

func UpdateCRC(crc uint32, p []byte) uint32 {
	return updateCRC(crc, p)
}
