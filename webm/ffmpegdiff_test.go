// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package webm_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/ebitengine/media"
	"github.com/ebitengine/media/webm"
)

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

func generateWebM(t testing.TB, ffmpegPath, outPath string, args []string) {
	t.Helper()
	fullArgs := append([]string{"-v", "error", "-y"}, args...)
	fullArgs = append(fullArgs, "-f", "webm", outPath)
	cmd := exec.Command(ffmpegPath, fullArgs...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("ffmpeg generate %s failed: %v (stderr: %s)", outPath, err, stderr.String())
	}
}

func decodeVideoWithFFmpeg(t *testing.T, ffmpegPath, inputPath string) []byte {
	t.Helper()
	cmd := exec.Command(
		ffmpegPath, "-v", "error",
		"-i", inputPath,
		"-fps_mode", "passthrough",
		"-f", "rawvideo",
		"-pix_fmt", "yuv420p",
		"pipe:1",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("ffmpeg video decode of %s failed: %v (stderr: %s)", inputPath, err, stderr.String())
	}
	return stdout.Bytes()
}

func decodeAudioWithFFmpeg(t *testing.T, ffmpegPath, inputPath string, codec media.Codec) []float32 {
	t.Helper()
	args := []string{"-v", "error"}
	if codec == media.CodecOpus {
		// Use the reference libopus decoder so SILK resampling delay matches RFC 6716.
		args = append(args, "-c:a", "libopus")
	}
	args = append(args, "-i", inputPath, "-f", "f32le", "-acodec", "pcm_f32le", "pipe:1")
	cmd := exec.Command(ffmpegPath, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("ffmpeg audio decode of %s failed: %v (stderr: %s)", inputPath, err, stderr.String())
	}
	raw := stdout.Bytes()
	if len(raw)%4 != 0 {
		t.Fatalf("ffmpeg audio output length %d is not a multiple of 4", len(raw))
	}
	samples := make([]float32, len(raw)/4)
	for i := range samples {
		samples[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
	}
	return samples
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

func copyYCbCrPacked(img *image.YCbCr) []byte {
	w := img.Rect.Dx()
	h := img.Rect.Dy()
	cw := (w + 1) / 2
	ch := (h + 1) / 2
	out := make([]byte, 0, w*h+2*cw*ch)
	for y := range h {
		out = append(out, img.Y[y*img.YStride:y*img.YStride+w]...)
	}
	for y := range ch {
		out = append(out, img.Cb[y*img.CStride:y*img.CStride+cw]...)
	}
	for y := range ch {
		out = append(out, img.Cr[y*img.CStride:y*img.CStride+cw]...)
	}
	return out
}

func hasFFmpegEncoder(ffmpegPath, name string) bool {
	out, err := exec.Command(ffmpegPath, "-v", "error", "-encoders").Output()
	if err != nil {
		return false
	}
	return bytes.Contains(out, []byte(" "+name+" "))
}

func TestFFmpegDiff(t *testing.T) {
	ffmpegPath := lookPathFFmpeg(t)
	tmpDir := t.TempDir()

	vorbisArgs := []string{
		"-f", "lavfi", "-i", "testsrc2=size=160x120:rate=15:duration=1.0",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100:duration=1.0",
		"-pix_fmt", "yuv420p",
		"-c:v", "libvpx", "-g", "15", "-b:v", "250k",
	}
	if hasFFmpegEncoder(ffmpegPath, "libvorbis") {
		vorbisArgs = append(vorbisArgs, "-c:a", "libvorbis", "-ar", "44100", "-ac", "2", "-q:a", "4")
	} else {
		vorbisArgs = append(vorbisArgs, "-c:a", "vorbis", "-strict", "-2", "-ar", "44100", "-ac", "2")
	}

	cases := []struct {
		name         string
		args         []string
		hasVideo     bool
		audioCodec   media.Codec
		checkSeek    bool
		checkNonSeek bool
	}{
		{
			name: "vp8_opus",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=160x120:rate=15:duration=1.2",
				"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=1.2",
				"-pix_fmt", "yuv420p",
				"-c:v", "libvpx", "-g", "15", "-b:v", "250k",
				"-c:a", "libopus", "-ar", "48000", "-ac", "2", "-b:a", "64k",
			},
			hasVideo:     true,
			audioCodec:   media.CodecOpus,
			checkSeek:    true,
			checkNonSeek: true,
		},
		{
			name:       "vp8_vorbis",
			args:       vorbisArgs,
			hasVideo:   true,
			audioCodec: media.CodecVorbis,
		},
		{
			name: "vp8_opus_altref",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=160x120:rate=15:duration=1.5",
				"-f", "lavfi", "-i", "sine=frequency=523:sample_rate=48000:duration=1.5",
				"-pix_fmt", "yuv420p",
				"-c:v", "libvpx", "-g", "30", "-auto-alt-ref", "1", "-lag-in-frames", "16", "-b:v", "200k",
				"-c:a", "libopus", "-ar", "48000", "-ac", "2", "-b:a", "64k",
			},
			hasVideo:   true,
			audioCodec: media.CodecOpus,
		},
		{
			name: "vp8_only",
			args: []string{
				"-f", "lavfi", "-i", "testsrc2=size=160x120:rate=15:duration=0.8",
				"-an",
				"-pix_fmt", "yuv420p",
				"-c:v", "libvpx", "-g", "15", "-b:v", "250k",
			},
			hasVideo: true,
		},
		{
			name: "opus_only",
			args: []string{
				"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=1.0",
				"-vn",
				"-c:a", "libopus", "-ar", "48000", "-ac", "2", "-b:a", "64k",
			},
			audioCodec: media.CodecOpus,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(tmpDir, tc.name+".webm")
			generateWebM(t, ffmpegPath, path, tc.args)

			rawFile, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("ReadFile(%q) failed: %v", path, err)
			}

			d, format, err := media.NewDecoder(bytes.NewReader(rawFile), nil)
			if err != nil {
				t.Fatalf("media.NewDecoder failed: %v", err)
			}
			if format != "webm" {
				t.Errorf("format = %q, want %q", format, "webm")
			}

			var width, height int
			for _, s := range d.Streams() {
				if s.Type == media.MediaTypeVideo {
					width = s.Width
					height = s.Height
				}
			}

			var wantVideo []byte
			var frameBytes, wantVideoFrames int
			if tc.hasVideo {
				wantVideo = decodeVideoWithFFmpeg(t, ffmpegPath, path)
				cw := (width + 1) / 2
				ch := (height + 1) / 2
				frameBytes = width*height + 2*cw*ch
				if len(wantVideo)%frameBytes != 0 {
					t.Fatalf("ffmpeg video size %d is not a multiple of frame size %d", len(wantVideo), frameBytes)
				}
				wantVideoFrames = len(wantVideo) / frameBytes
			}

			var wantAudio []float32
			if tc.audioCodec != media.CodecUnknown {
				wantAudio = decodeAudioWithFFmpeg(t, ffmpegPath, path, tc.audioCodec)
			}

			var gotVideoFrames int
			var gotAudio []float32
			var gotVideoPacked [][]byte

			for {
				frame, err := d.NextFrame()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("NextFrame failed: %v", err)
				}
				switch frame.Type {
				case media.MediaTypeVideo:
					ycbcr, ok := frame.Image.(*image.YCbCr)
					if !ok {
						t.Fatalf("video frame Image has type %T, want *image.YCbCr", frame.Image)
					}
					if gotVideoFrames >= wantVideoFrames {
						t.Fatalf("more video frames (%d) than ffmpeg output (%d)", gotVideoFrames+1, wantVideoFrames)
					}
					compareYCbCrExact(t, gotVideoFrames, ycbcr, wantVideo[gotVideoFrames*frameBytes:(gotVideoFrames+1)*frameBytes], width, height)
					if tc.checkNonSeek || tc.checkSeek {
						gotVideoPacked = append(gotVideoPacked, copyYCbCrPacked(ycbcr))
					}
					gotVideoFrames++

				case media.MediaTypeAudio:
					gotAudio = append(gotAudio, frame.Samples...)
				}
			}

			if tc.hasVideo {
				if gotVideoFrames != wantVideoFrames {
					t.Errorf("video frame count = %d, want %d", gotVideoFrames, wantVideoFrames)
				}
				t.Logf("%s video: %dx%d, %d frames, bit-exact match", tc.name, width, height, gotVideoFrames)
			}

			if tc.audioCodec != media.CodecUnknown {
				if len(gotAudio) != len(wantAudio) {
					t.Errorf("audio sample count = %d, want %d", len(gotAudio), len(wantAudio))
				} else {
					var sumSq, maxErr float64
					for i := range wantAudio {
						diff := math.Abs(float64(gotAudio[i]) - float64(wantAudio[i]))
						if diff > maxErr {
							maxErr = diff
						}
						sumSq += diff * diff
					}
					rmse := math.Sqrt(sumSq / float64(len(wantAudio)))
					t.Logf("%s audio (%s): %d samples, RMSE = %g, maxErr = %g", tc.name, tc.audioCodec, len(gotAudio), rmse, maxErr)

					maxRMSE := 1e-4
					maxSampleErr := 1e-4
					if tc.audioCodec == media.CodecOpus {
						maxRMSE = 2e-3
						maxSampleErr = 2e-2
					}
					if rmse >= maxRMSE {
						t.Errorf("audio RMSE = %g, want < %g", rmse, maxRMSE)
					}
					if maxErr >= maxSampleErr {
						t.Errorf("audio maxErr = %g, want < %g", maxErr, maxSampleErr)
					}
				}
			}

			if tc.checkSeek {
				target := 500 * time.Millisecond
				if err := d.Seek(target); err != nil {
					t.Fatalf("Seek(%v) failed: %v", target, err)
				}
				var sawVideo bool
				var seekVideoCount int
				for {
					frame, err := d.NextFrame()
					if errors.Is(err, io.EOF) {
						break
					}
					if err != nil {
						t.Fatalf("NextFrame after Seek(%v) failed: %v", target, err)
					}
					if frame.Type == media.MediaTypeVideo {
						if !sawVideo {
							sawVideo = true
							if frame.PTS > target {
								t.Errorf("first video frame PTS after Seek(%v) = %v, want <= %v", target, frame.PTS, target)
							}
						}
						seekVideoCount++
					}
				}
				if !sawVideo || seekVideoCount == 0 {
					t.Errorf("expected video frames after Seek(%v), got %d", target, seekVideoCount)
				}

				// Seek(0) must reproduce the stream from the beginning.
				if err := d.Seek(0); err != nil {
					t.Fatalf("Seek(0) failed: %v", err)
				}
				var rewindVideo int
				var rewindAudio []float32
				for {
					frame, err := d.NextFrame()
					if errors.Is(err, io.EOF) {
						break
					}
					if err != nil {
						t.Fatalf("NextFrame after Seek(0) failed: %v", err)
					}
					switch frame.Type {
					case media.MediaTypeVideo:
						ycbcr := frame.Image.(*image.YCbCr)
						if rewindVideo < len(gotVideoPacked) && !bytes.Equal(copyYCbCrPacked(ycbcr), gotVideoPacked[rewindVideo]) {
							t.Errorf("video frame %d after Seek(0) differs from initial pass", rewindVideo)
						}
						rewindVideo++
					case media.MediaTypeAudio:
						rewindAudio = append(rewindAudio, frame.Samples...)
					}
				}
				if rewindVideo != gotVideoFrames {
					t.Errorf("video count after Seek(0) = %d, want %d", rewindVideo, gotVideoFrames)
				}
				if len(rewindAudio) != len(gotAudio) {
					t.Errorf("audio count after Seek(0) = %d, want %d", len(rewindAudio), len(gotAudio))
				}
			}

			if tc.checkNonSeek {
				nsDec, err := webm.NewDecoder(readerOnly{r: bytes.NewReader(rawFile)}, nil)
				if err != nil {
					t.Fatalf("NewDecoder(non-seekable) failed: %v", err)
				}
				var nsVideo int
				var nsAudio []float32
				for {
					frame, err := nsDec.NextFrame()
					if errors.Is(err, io.EOF) {
						break
					}
					if err != nil {
						t.Fatalf("non-seekable NextFrame failed: %v", err)
					}
					switch frame.Type {
					case media.MediaTypeVideo:
						ycbcr := frame.Image.(*image.YCbCr)
						if nsVideo < len(gotVideoPacked) && !bytes.Equal(copyYCbCrPacked(ycbcr), gotVideoPacked[nsVideo]) {
							t.Errorf("non-seekable video frame %d differs from seekable pass", nsVideo)
						}
						nsVideo++
					case media.MediaTypeAudio:
						nsAudio = append(nsAudio, frame.Samples...)
					}
				}
				if nsVideo != gotVideoFrames {
					t.Errorf("non-seekable video count = %d, want %d", nsVideo, gotVideoFrames)
				}
				if len(nsAudio) != len(gotAudio) {
					t.Errorf("non-seekable audio count = %d, want %d", len(nsAudio), len(gotAudio))
				}
			}
		})
	}
}

func BenchmarkNextFrame(b *testing.B) {
	ffmpegPath := lookPathFFmpeg(b)
	path := filepath.Join(b.TempDir(), "bench.webm")
	generateWebM(b, ffmpegPath, path, []string{
		"-f", "lavfi", "-i", "testsrc2=size=160x120:rate=15:duration=1.0",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=1.0",
		"-pix_fmt", "yuv420p",
		"-c:v", "libvpx", "-g", "15", "-b:v", "250k",
		"-c:a", "libopus", "-ar", "48000", "-ac", "2", "-b:a", "64k",
	})

	rawFile, err := os.ReadFile(path)
	if err != nil {
		b.Fatalf("ReadFile failed: %v", err)
	}

	d, err := webm.NewDecoder(bytes.NewReader(rawFile), nil)
	if err != nil {
		b.Fatalf("NewDecoder failed: %v", err)
	}

	// Warm up internal buffers outside timer.
	for {
		_, err := d.NextFrame()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			b.Fatalf("warm-up NextFrame failed: %v", err)
		}
	}
	if err := d.Seek(0); err != nil {
		b.Fatalf("warm-up Seek(0) failed: %v", err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, err := d.NextFrame()
		if errors.Is(err, io.EOF) {
			if err := d.Seek(0); err != nil {
				b.Fatalf("Seek(0) failed: %v", err)
			}
			_, err = d.NextFrame()
		}
		if err != nil {
			b.Fatalf("NextFrame failed: %v", err)
		}
	}
}
