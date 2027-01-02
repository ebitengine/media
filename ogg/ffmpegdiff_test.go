// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2026 Hajime Hoshi

package ogg_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ebitengine/media/ogg"
)

func decodeWithFFmpeg(t *testing.T, ffmpegPath, inputPath string) []float32 {
	t.Helper()
	args := []string{"-v", "error"}
	if filepath.Ext(inputPath) == ".opus" {
		// Use the reference libopus decoder so SILK resampling delay matches RFC 6716.
		args = append(args, "-c:a", "libopus")
	}
	args = append(args, "-i", inputPath, "-f", "f32le", "-acodec", "pcm_f32le", "pipe:1")
	cmd := exec.Command(ffmpegPath, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("ffmpeg decode of %s failed: %v (stderr: %s)", inputPath, err, stderr.String())
	}
	raw := stdout.Bytes()
	if len(raw)%4 != 0 {
		t.Fatalf("ffmpeg output length %d is not a multiple of 4", len(raw))
	}
	samples := make([]float32, len(raw)/4)
	for i := range samples {
		samples[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
	}
	return samples
}

func TestFFmpegDiff(t *testing.T) {
	if runtime.GOOS == "js" || runtime.GOOS == "wasip1" {
		t.Skipf("ffmpeg diff test not supported on %s", runtime.GOOS)
	}

	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		if os.Getenv("EBITENGINE_MEDIA_FFMPEG_DIFF") == "1" {
			t.Fatalf("EBITENGINE_MEDIA_FFMPEG_DIFF=1 is set, but ffmpeg was not found in PATH: %v", err)
		}
		t.Skip("ffmpeg not found in PATH")
	}

	oggMatches, err := filepath.Glob(filepath.Join("testdata", "*.ogg"))
	if err != nil {
		t.Fatalf("Glob(*.ogg) failed: %v", err)
	}
	if len(oggMatches) == 0 {
		t.Fatalf("no .ogg fixtures found in testdata")
	}

	opusMatches, err := filepath.Glob(filepath.Join("testdata", "*.opus"))
	if err != nil {
		t.Fatalf("Glob(*.opus) failed: %v", err)
	}
	if len(opusMatches) == 0 {
		t.Fatalf("no .opus fixtures found in testdata")
	}

	matches := append(oggMatches, opusMatches...)
	for _, path := range matches {
		t.Run(filepath.Base(path), func(t *testing.T) {
			want := decodeWithFFmpeg(t, ffmpegPath, path)

			f, err := os.Open(path)
			if err != nil {
				t.Fatalf("Open(%q) failed: %v", path, err)
			}
			defer f.Close()

			d, err := ogg.NewDecoder(f, nil)
			if err != nil {
				t.Fatalf("NewDecoder failed: %v", err)
			}

			var got []float32
			for {
				frame, err := d.NextFrame()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("NextFrame failed: %v", err)
				}
				got = append(got, frame.Samples...)
			}

			if len(got) != len(want) {
				t.Fatalf("sample count = %d, want %d", len(got), len(want))
			}

			var sumSq, maxErr float64
			for i := range want {
				diff := math.Abs(float64(got[i]) - float64(want[i]))
				if diff > maxErr {
					maxErr = diff
				}
				sumSq += diff * diff
			}
			rmse := math.Sqrt(sumSq / float64(len(want)))
			t.Logf("RMSE = %g, maxErr = %g", rmse, maxErr)

			maxRMSE := 1e-4
			maxSampleErr := 1e-4
			if filepath.Ext(path) == ".opus" {
				maxRMSE = 2e-3
				maxSampleErr = 2e-2
			}
			if rmse >= maxRMSE {
				t.Errorf("RMSE = %g, want < %g", rmse, maxRMSE)
			}
			if maxErr >= maxSampleErr {
				t.Errorf("maxErr = %g, want < %g", maxErr, maxSampleErr)
			}
		})
	}
}
