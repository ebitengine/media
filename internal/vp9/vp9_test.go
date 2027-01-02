// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp9_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/ebitengine/media/internal/vp9"
)

func TestParseSuperframe(t *testing.T) {
	t.Run("raw_frame", func(t *testing.T) {
		raw := []byte{0x82, 0x49, 0x83, 0x42, 0x01, 0x02}
		frames, err := vp9.ParseSuperframe(raw)
		if err != nil {
			t.Fatalf("ParseSuperframe failed: %v", err)
		}
		if len(frames) != 1 || !bytes.Equal(frames[0], raw) {
			t.Errorf("got %d frames, want 1 equal to input", len(frames))
		}
	})

	t.Run("two_frames_1byte_sizes", func(t *testing.T) {
		f0 := []byte{0x82, 0x01, 0x02}
		f1 := []byte{0x86, 0x03, 0x04, 0x05}
		// marker: 0b110_00_001 = 0xc1 (bytesPerSize=1, numFrames=2)
		marker := byte(0xc1)
		pkt := append([]byte{}, f0...)
		pkt = append(pkt, f1...)
		pkt = append(pkt, marker, byte(len(f0)), byte(len(f1)), marker)

		frames, err := vp9.ParseSuperframe(pkt)
		if err != nil {
			t.Fatalf("ParseSuperframe failed: %v", err)
		}
		if len(frames) != 2 {
			t.Fatalf("got %d frames, want 2", len(frames))
		}
		if !bytes.Equal(frames[0], f0) {
			t.Errorf("frame[0] = %x, want %x", frames[0], f0)
		}
		if !bytes.Equal(frames[1], f1) {
			t.Errorf("frame[1] = %x, want %x", frames[1], f1)
		}
	})

	t.Run("non_matching_leading_marker_treated_as_raw", func(t *testing.T) {
		// Ends with 0xc0 but lacks matching leading marker.
		raw := []byte{0x82, 0x11, 0x22, 0xc0}
		frames, err := vp9.ParseSuperframe(raw)
		if err != nil {
			t.Fatalf("ParseSuperframe failed: %v", err)
		}
		if len(frames) != 1 || !bytes.Equal(frames[0], raw) {
			t.Errorf("got %d frames, want 1 raw frame", len(frames))
		}
	})

	t.Run("oversized_frame_size_rejected", func(t *testing.T) {
		// marker 0xc1: 2 frames, 1-byte sizes; claims sizes 10 + 10 in a 4-byte payload.
		marker := byte(0xc1)
		pkt := []byte{0x01, 0x02, marker, 10, 10, marker}
		if _, err := vp9.ParseSuperframe(pkt); !errors.Is(err, vp9.ErrInvalidSuperframe) {
			t.Errorf("ParseSuperframe err = %v, want %v", err, vp9.ErrInvalidSuperframe)
		}
	})

	t.Run("empty", func(t *testing.T) {
		if _, err := vp9.ParseSuperframe(nil); !errors.Is(err, vp9.ErrTruncated) {
			t.Errorf("ParseSuperframe(nil) err = %v, want %v", err, vp9.ErrTruncated)
		}
	})
}

func TestIsKeyframe(t *testing.T) {
	tests := []struct {
		name string
		pkt  []byte
		want bool
	}{
		{
			name: "empty",
			pkt:  nil,
			want: false,
		},
		{
			name: "profile0_keyframe",
			// frame_marker=10, profile=00, show_existing=0, frame_type=0 -> 0b1000_0000 = 0x80
			pkt:  []byte{0x82, 0x49, 0x83, 0x42},
			want: true,
		},
		{
			name: "profile0_inter",
			// frame_marker=10, profile=00, show_existing=0, frame_type=1 -> 0b1000_0100 = 0x84
			pkt:  []byte{0x86, 0x00},
			want: false,
		},
		{
			name: "profile0_show_existing",
			// frame_marker=10, profile=00, show_existing=1 -> 0b1000_1000 = 0x88
			pkt:  []byte{0x88, 0x00},
			want: false,
		},
		{
			name: "bad_frame_marker",
			pkt:  []byte{0x00, 0x00},
			want: false,
		},
		{
			name: "superframe_starting_with_keyframe",
			// f0 = [0x82, 0x00], f1 = [0x86, 0x00], marker 0xc1
			pkt:  []byte{0x82, 0x00, 0x86, 0x00, 0xc1, 2, 2, 0xc1},
			want: true,
		},
		{
			name: "superframe_starting_with_inter",
			pkt:  []byte{0x86, 0x00, 0x82, 0x00, 0xc1, 2, 2, 0xc1},
			want: false,
		},
		{
			name: "malformed_superframe",
			pkt:  []byte{0x82, 0xc1, 20, 20, 0xc1},
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := vp9.IsKeyframe(tc.pkt); got != tc.want {
				t.Errorf("IsKeyframe(%x) = %v, want %v", tc.pkt, got, tc.want)
			}
		})
	}
}

func TestMalformedAndUnsupportedInputs(t *testing.T) {
	tests := []struct {
		name    string
		pkt     []byte
		wantErr error
	}{
		{
			name:    "empty",
			pkt:     nil,
			wantErr: vp9.ErrTruncated,
		},
		{
			name:    "invalid_frame_marker",
			pkt:     []byte{0x00, 0x00, 0x00},
			wantErr: vp9.ErrInvalidFrameMarker,
		},
		{
			name: "profile_1",
			// marker=10, profile_low=1, profile_high=0 -> 0b1010_0000 = 0xa0
			pkt:     []byte{0xa0, 0x00},
			wantErr: vp9.ErrUnsupportedProfile,
		},
		{
			name: "profile_2",
			// marker=10, profile_low=0, profile_high=1 -> 0b1001_0000 = 0x90
			pkt:     []byte{0x90, 0x00},
			wantErr: vp9.ErrUnsupportedProfile,
		},
		{
			name: "profile_3",
			// marker=10, profile_low=1, profile_high=1, reserved=0 -> 0b1011_0000 = 0xb0
			pkt:     []byte{0xb0, 0x00},
			wantErr: vp9.ErrUnsupportedProfile,
		},
		{
			name: "show_existing_before_keyframe",
			// marker=10, profile=00, show_existing=1, idx=0 -> 0b1000_1000 = 0x88
			pkt:     []byte{0x88},
			wantErr: vp9.ErrNoKeyframe,
		},
		{
			name: "bad_sync_code",
			// marker=10, profile=00, show_existing=0, keyframe=0, show=1, err_res=0 -> 0b1000_0010 = 0x82
			pkt:     []byte{0x82, 0x00, 0x00, 0x00},
			wantErr: vp9.ErrInvalidSyncCode,
		},
		{
			name: "rgb_color_space_in_profile_0",
			// 0x82 followed by sync code 0x49,0x83,0x42, then color_space=7 (111) -> 0xe0
			pkt:     []byte{0x82, 0x49, 0x83, 0x42, 0xe0},
			wantErr: vp9.ErrInvalidColorSpace,
		},
		{
			name:    "truncated_after_sync_code",
			pkt:     []byte{0x82, 0x49, 0x83, 0x42},
			wantErr: vp9.ErrTruncated,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := vp9.NewDecoder()
			_, _, err := d.Decode(tc.pkt)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("Decode() err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}
