// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp9_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ebitengine/media/internal/vp9"
)

type ivfFrame struct {
	payload []byte
}

func parseIVF(t *testing.T, data []byte) (width, height int, frames []ivfFrame) {
	t.Helper()
	if len(data) < 32 {
		t.Fatalf("IVF data too short: %d bytes", len(data))
	}
	if string(data[0:4]) != "DKIF" {
		t.Fatalf("IVF magic = %q, want DKIF", string(data[0:4]))
	}
	if string(data[8:12]) != "VP90" {
		t.Fatalf("IVF FourCC = %q, want VP90", string(data[8:12]))
	}
	width = int(binary.LittleEndian.Uint16(data[12:14]))
	height = int(binary.LittleEndian.Uint16(data[14:16]))

	off := 32
	for off < len(data) {
		if off+12 > len(data) {
			t.Fatalf("truncated IVF frame header at offset %d", off)
		}
		sz := int(binary.LittleEndian.Uint32(data[off : off+4]))
		off += 12
		if off+sz > len(data) {
			t.Fatalf("truncated IVF frame payload at offset %d (need %d, have %d)", off, sz, len(data)-off)
		}
		frames = append(frames, ivfFrame{
			payload: data[off : off+sz],
		})
		off += sz
	}
	return width, height, frames
}

func generateVP9IVF(t testing.TB, ffmpegPath, outPath string, extraArgs []string) {
	t.Helper()
	args := append([]string{"-v", "error", "-y"}, extraArgs...)
	args = append(args, "-f", "ivf", outPath)
	cmd := exec.Command(ffmpegPath, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("ffmpeg encode failed: %v (stderr: %s)", err, stderr.String())
	}
}

func decodeIVFWithFFmpeg(t *testing.T, ffmpegPath, ivfPath string) []byte {
	t.Helper()
	cmd := exec.Command(ffmpegPath, "-v", "error", "-i", ivfPath, "-fps_mode", "passthrough", "-f", "rawvideo", "-pix_fmt", "yuv420p", "pipe:1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("ffmpeg decode failed: %v (stderr: %s)", err, stderr.String())
	}
	return stdout.Bytes()
}

func compareYCbCrExact(t *testing.T, frameIdx int, got *image.YCbCr, wantRaw []byte, width, height int) {
	t.Helper()
	if got.Rect != image.Rect(0, 0, width, height) {
		t.Errorf("frame %d: Rect = %v, want %v", frameIdx, got.Rect, image.Rect(0, 0, width, height))
		return
	}
	if got.SubsampleRatio != image.YCbCrSubsampleRatio420 {
		t.Errorf("frame %d: SubsampleRatio = %v, want 420", frameIdx, got.SubsampleRatio)
		return
	}

	cw := (width + 1) / 2
	ch := (height + 1) / 2
	ySize := width * height
	cSize := cw * ch
	wantY := wantRaw[:ySize]
	wantCb := wantRaw[ySize : ySize+cSize]
	wantCr := wantRaw[ySize+cSize : ySize+2*cSize]

	for y := range height {
		gotRow := got.Y[y*got.YStride : y*got.YStride+width]
		wantRow := wantY[y*width : (y+1)*width]
		if !bytes.Equal(gotRow, wantRow) {
			for x := range width {
				if gotRow[x] != wantRow[x] {
					t.Errorf("frame %d: Y mismatch at (%d,%d): got %d, want %d", frameIdx, x, y, gotRow[x], wantRow[x])
					return
				}
			}
		}
	}
	for y := range ch {
		gotRow := got.Cb[y*got.CStride : y*got.CStride+cw]
		wantRow := wantCb[y*cw : (y+1)*cw]
		if !bytes.Equal(gotRow, wantRow) {
			for x := range cw {
				if gotRow[x] != wantRow[x] {
					t.Errorf("frame %d: Cb mismatch at (%d,%d): got %d, want %d", frameIdx, x, y, gotRow[x], wantRow[x])
					return
				}
			}
		}
	}
	for y := range ch {
		gotRow := got.Cr[y*got.CStride : y*got.CStride+cw]
		wantRow := wantCr[y*cw : (y+1)*cw]
		if !bytes.Equal(gotRow, wantRow) {
			for x := range cw {
				if gotRow[x] != wantRow[x] {
					t.Errorf("frame %d: Cr mismatch at (%d,%d): got %d, want %d", frameIdx, x, y, gotRow[x], wantRow[x])
					return
				}
			}
		}
	}
}

func lookPathFFmpeg(t testing.TB) string {
	t.Helper()
	if runtime.GOOS == "js" || runtime.GOOS == "wasip1" {
		t.Skipf("ffmpeg test not supported on %s", runtime.GOOS)
	}
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		if os.Getenv("EBITENGINE_MEDIA_FFMPEG_DIFF") == "1" {
			t.Fatalf("EBITENGINE_MEDIA_FFMPEG_DIFF=1 is set, but ffmpeg was not found in PATH: %v", err)
		}
		t.Skip("ffmpeg not found in PATH")
	}
	return ffmpegPath
}

func TestFFmpegDiff(t *testing.T) {
	ffmpegPath := lookPathFFmpeg(t)
	tmpDir := t.TempDir()

	cases := []struct {
		name           string
		args           []string
		checkZeroAlloc bool
		checkReset     bool
	}{
		{
			name: "intra_keyframe_only",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=160x120:rate=15:duration=0.4",
				"-pix_fmt", "yuv420p", "-c:v", "libvpx-vp9", "-g", "1", "-b:v", "400k",
			},
			checkZeroAlloc: true,
			checkReset:     true,
		},
		{
			name: "intra_lossless",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=128x96:rate=15:duration=0.3",
				"-pix_fmt", "yuv420p", "-c:v", "libvpx-vp9", "-g", "1", "-lossless", "1",
			},
		},
		{
			name: "intra_multi_tile",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=512x256:rate=15:duration=0.2",
				"-pix_fmt", "yuv420p", "-c:v", "libvpx-vp9", "-g", "1", "-tile-columns", "2", "-b:v", "400k",
			},
		},
		{
			name: "intra_odd_dimensions_173x97",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=176x112:rate=15:duration=0.3",
				"-vf", "crop=173:97:0:0:exact=1",
				"-pix_fmt", "yuv420p", "-c:v", "libvpx-vp9", "-g", "1", "-b:v", "300k",
			},
		},
		{
			name: "intra_odd_dimensions_65x49",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=80x64:rate=15:duration=0.3",
				"-vf", "crop=65:49:0:0:exact=1",
				"-pix_fmt", "yuv420p", "-c:v", "libvpx-vp9", "-g", "1", "-b:v", "200k",
			},
		},
		{
			name: "intra_low_bitrate_high_q",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=160x120:rate=15:duration=0.4",
				"-pix_fmt", "yuv420p", "-c:v", "libvpx-vp9", "-g", "1", "-crf", "58", "-b:v", "0",
			},
		},
		{
			name: "intra_high_bitrate_low_q",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=160x120:rate=15:duration=0.4",
				"-pix_fmt", "yuv420p", "-c:v", "libvpx-vp9", "-g", "1", "-crf", "10", "-b:v", "0",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ivfPath := filepath.Join(tmpDir, tc.name+".ivf")
			generateVP9IVF(t, ffmpegPath, ivfPath, tc.args)

			ivfBytes, err := os.ReadFile(ivfPath)
			if err != nil {
				t.Fatalf("ReadFile(%q) failed: %v", ivfPath, err)
			}
			width, height, frames := parseIVF(t, ivfBytes)
			if len(frames) == 0 {
				t.Fatalf("no frames in generated IVF")
			}

			wantRaw := decodeIVFWithFFmpeg(t, ffmpegPath, ivfPath)
			cw := (width + 1) / 2
			ch := (height + 1) / 2
			frameBytes := width*height + 2*cw*ch
			if len(wantRaw)%frameBytes != 0 {
				t.Fatalf("ffmpeg raw output size %d is not a multiple of frame size %d", len(wantRaw), frameBytes)
			}
			wantFrames := len(wantRaw) / frameBytes

			dec := vp9.NewDecoder()
			var visibleIdx int
			for i, f := range frames {
				if !vp9.IsKeyframe(f.payload) {
					t.Errorf("frame %d: IsKeyframe = false, want true", i)
				}
				img, show, err := dec.Decode(f.payload)
				if err != nil {
					t.Fatalf("Decode(frame %d) failed: %v", i, err)
				}
				if !show {
					continue
				}
				if visibleIdx >= wantFrames {
					t.Fatalf("more visible frames (%d) than ffmpeg output (%d)", visibleIdx+1, wantFrames)
				}
				compareYCbCrExact(t, visibleIdx, img, wantRaw[visibleIdx*frameBytes:(visibleIdx+1)*frameBytes], width, height)
				visibleIdx++
			}

			if visibleIdx != wantFrames {
				t.Errorf("visible frame count = %d, want %d", visibleIdx, wantFrames)
			}
			t.Logf("%s: %dx%d, %d packets (%d visible), bit-exact match", tc.name, width, height, len(frames), visibleIdx)

			if tc.checkReset {
				dec.Reset()
				// show_existing_frame (slot 0) must fail after Reset.
				if _, _, err := dec.Decode([]byte{0x88}); !errors.Is(err, vp9.ErrNoKeyframe) {
					t.Errorf("after Reset, show_existing_frame err = %v, want %v", err, vp9.ErrNoKeyframe)
				}
				if _, _, err := dec.Decode(frames[0].payload); err != nil {
					t.Errorf("after Reset, Decode(keyframe) err = %v", err)
				}
				// Now show_existing_frame (slot 0) must succeed and return the keyframe.
				img, show, err := dec.Decode([]byte{0x88})
				if err != nil {
					t.Errorf("show_existing_frame after keyframe err = %v", err)
				} else if !show {
					t.Errorf("show_existing_frame show = false, want true")
				} else {
					compareYCbCrExact(t, 0, img, wantRaw[:frameBytes], width, height)
				}
			}

			if tc.checkZeroAlloc {
				for _, f := range frames {
					if _, _, err := dec.Decode(f.payload); err != nil {
						t.Fatalf("warm-up Decode failed: %v", err)
					}
				}
				allocs := testing.AllocsPerRun(5, func() {
					for _, f := range frames {
						if _, _, err := dec.Decode(f.payload); err != nil {
							panic(fmt.Sprintf("Decode failed: %v", err))
						}
					}
				})
				if allocs != 0 {
					t.Errorf("steady-state Decode allocs/run = %v, want 0", allocs)
				}
			}
		})
	}
}
