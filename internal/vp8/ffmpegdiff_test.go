// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package vp8_test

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

	"github.com/ebitengine/media/internal/vp8"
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
	if string(data[8:12]) != "VP80" {
		t.Fatalf("IVF FourCC = %q, want VP80", string(data[8:12]))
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

func generateVP8IVF(t testing.TB, ffmpegPath, outPath string, extraArgs []string, twoPass bool) {
	t.Helper()
	if twoPass {
		passLog := outPath + ".passlog"
		args1 := append([]string{"-v", "error", "-y"}, extraArgs...)
		args1 = append(args1, "-pass", "1", "-passlogfile", passLog, "-f", "null", os.DevNull)
		cmd1 := exec.Command(ffmpegPath, args1...)
		var stderr1 bytes.Buffer
		cmd1.Stderr = &stderr1
		if err := cmd1.Run(); err != nil {
			t.Fatalf("ffmpeg pass 1 failed: %v (stderr: %s)", err, stderr1.String())
		}
		args2 := append([]string{"-v", "error", "-y"}, extraArgs...)
		args2 = append(args2, "-pass", "2", "-passlogfile", passLog, "-f", "ivf", outPath)
		cmd2 := exec.Command(ffmpegPath, args2...)
		var stderr2 bytes.Buffer
		cmd2.Stderr = &stderr2
		if err := cmd2.Run(); err != nil {
			t.Fatalf("ffmpeg pass 2 failed: %v (stderr: %s)", err, stderr2.String())
		}
		return
	}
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
		twoPass        bool
		expectHidden   bool
		checkZeroAlloc bool
		checkReset     bool
	}{
		{
			name: "keyframe_only",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=160x120:rate=15:duration=0.4",
				"-pix_fmt", "yuv420p", "-c:v", "libvpx", "-g", "1", "-b:v", "400k",
			},
		},
		{
			name: "inter_motion",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=160x120:rate=15:duration=1.2",
				"-pix_fmt", "yuv420p", "-c:v", "libvpx", "-g", "30", "-b:v", "300k",
			},
			checkZeroAlloc: true,
			checkReset:     true,
		},
		{
			name: "altref_enabled",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=160x120:rate=15:duration=2.0",
				"-pix_fmt", "yuv420p", "-c:v", "libvpx", "-g", "30",
				"-auto-alt-ref", "1", "-lag-in-frames", "16", "-b:v", "200k",
			},
			twoPass:      true,
			expectHidden: true,
		},
		{
			name: "multi_partition_4",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=160x120:rate=15:duration=0.8",
				"-pix_fmt", "yuv420p", "-c:v", "libvpx", "-g", "15", "-slices", "2", "-b:v", "300k",
			},
		},
		{
			name: "odd_dimensions_173x97",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=176x112:rate=15:duration=0.8",
				"-vf", "crop=173:97:0:0:exact=1",
				"-pix_fmt", "yuv420p", "-c:v", "libvpx", "-g", "15", "-b:v", "300k",
			},
		},
		{
			name: "odd_dimensions_65x49",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=80x64:rate=15:duration=0.8",
				"-vf", "crop=65:49:0:0:exact=1",
				"-pix_fmt", "yuv420p", "-c:v", "libvpx", "-g", "15", "-b:v", "200k",
			},
		},
		{
			name: "profile_0",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=128x96:rate=15:duration=0.8",
				"-pix_fmt", "yuv420p", "-c:v", "libvpx", "-profile:v", "0", "-g", "15", "-b:v", "250k",
			},
		},
		{
			name: "profile_1",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=128x96:rate=15:duration=0.8",
				"-pix_fmt", "yuv420p", "-c:v", "libvpx", "-profile:v", "1", "-g", "15", "-b:v", "250k",
			},
		},
		{
			name: "profile_2",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=128x96:rate=15:duration=0.8",
				"-pix_fmt", "yuv420p", "-c:v", "libvpx", "-profile:v", "2", "-g", "15", "-b:v", "250k",
			},
		},
		{
			name: "profile_3",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=128x96:rate=15:duration=0.8",
				"-pix_fmt", "yuv420p", "-c:v", "libvpx", "-profile:v", "3", "-g", "15", "-b:v", "250k",
			},
		},
		{
			name: "low_bitrate_high_compression",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=160x120:rate=15:duration=1.0",
				"-pix_fmt", "yuv420p", "-c:v", "libvpx", "-g", "30", "-b:v", "30k", "-qmin", "40", "-qmax", "63", "-sharpness", "3",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ivfPath := filepath.Join(tmpDir, tc.name+".ivf")
			generateVP8IVF(t, ffmpegPath, ivfPath, tc.args, tc.twoPass)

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

			dec := vp8.NewDecoder()
			var visibleIdx int
			var hiddenCount int
			for i, f := range frames {
				img, show, err := dec.Decode(f.payload)
				if err != nil {
					t.Fatalf("Decode(frame %d) failed: %v", i, err)
				}
				if !show {
					hiddenCount++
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
			if tc.expectHidden && hiddenCount == 0 {
				t.Errorf("expected at least one hidden (show == false) AltRef frame, got 0")
			}
			t.Logf("%s: %dx%d, %d packets (%d visible, %d hidden), bit-exact match", tc.name, width, height, len(frames), visibleIdx, hiddenCount)

			if tc.checkReset && len(frames) >= 2 {
				dec.Reset()
				if _, _, err := dec.Decode(frames[1].payload); !errors.Is(err, vp8.ErrNoKeyframe) {
					t.Errorf("after Reset, Decode(inter) err = %v, want %v", err, vp8.ErrNoKeyframe)
				}
				if _, _, err := dec.Decode(frames[0].payload); err != nil {
					t.Errorf("after Reset, Decode(keyframe) err = %v", err)
				}
			}

			if tc.checkZeroAlloc {
				// Warm up buffers once, then assert 0 allocs/op across a full GOP.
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

func BenchmarkDecode(b *testing.B) {
	ffmpegPath := lookPathFFmpeg(b)
	ivfPath := filepath.Join(b.TempDir(), "bench.ivf")
	generateVP8IVF(b, ffmpegPath, ivfPath, []string{
		"-f", "lavfi", "-i", "testsrc2=size=320x240:rate=30:duration=1.0",
		"-pix_fmt", "yuv420p", "-c:v", "libvpx", "-g", "30", "-b:v", "500k",
	}, false)

	ivfBytes, err := os.ReadFile(ivfPath)
	if err != nil {
		b.Fatalf("ReadFile failed: %v", err)
	}
	if len(ivfBytes) < 32 {
		b.Fatalf("IVF too short")
	}
	var frames [][]byte
	off := 32
	for off+12 <= len(ivfBytes) {
		sz := int(binary.LittleEndian.Uint32(ivfBytes[off : off+4]))
		off += 12
		if off+sz > len(ivfBytes) {
			break
		}
		frames = append(frames, ivfBytes[off:off+sz])
		off += sz
	}
	if len(frames) == 0 {
		b.Fatalf("no frames")
	}

	dec := vp8.NewDecoder()
	// Warm up allocation outside timer.
	for _, f := range frames {
		if _, _, err := dec.Decode(f); err != nil {
			b.Fatalf("warm-up Decode failed: %v", err)
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := dec.Decode(frames[i%len(frames)]); err != nil {
			b.Fatalf("Decode failed: %v", err)
		}
	}
}
