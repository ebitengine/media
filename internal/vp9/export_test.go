// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp9

var (
	ErrTruncated           = errTruncated
	ErrInvalidSuperframe   = errInvalidSuperframe
	ErrInvalidFrameMarker  = errInvalidFrameMarker
	ErrUnsupportedProfile  = errUnsupportedProfile
	ErrInvalidSyncCode     = errInvalidSyncCode
	ErrInvalidColorSpace   = errInvalidColorSpace
	ErrInvalidDimensions   = errInvalidDimensions
	ErrInvalidHeaderSize   = errInvalidHeaderSize
	ErrInvalidTile         = errInvalidTile
	ErrInterNotImplemented = errInterNotImplemented
	ErrNoKeyframe          = errNoKeyframe
)

// ParseSuperframe exposes parseSuperframe for unit tests.
func ParseSuperframe(data []byte) ([][]byte, error) {
	var dst [8][]byte
	frames, err := parseSuperframe(data, &dst)
	if err != nil {
		return nil, err
	}
	out := make([][]byte, len(frames))
	copy(out, frames)
	return out, nil
}
