// SPDX-License-Identifier: 0BSD
// SPDX-FileCopyrightText: 2027 Hajime Hoshi

package ebml_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/ebitengine/media/internal/ebml"
)

func TestFFmpegWebMDemux(t *testing.T) {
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

	outPath := filepath.Join(t.TempDir(), "sample.webm")
	cmd := exec.Command(
		ffmpegPath,
		"-v", "error",
		"-y",
		"-f", "lavfi", "-i", "testsrc=duration=2:size=64x48:rate=15",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2:sample_rate=48000",
		"-c:v", "libvpx",
		"-g", "15",
		"-c:a", "libopus",
		outPath,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("ffmpeg generate failed: %v (stderr: %s)", err, stderr.String())
	}

	f, err := os.Open(outPath)
	if err != nil {
		t.Fatalf("Open(%q) failed: %v", outPath, err)
	}
	defer f.Close()

	rd, err := ebml.NewReader(f)
	if err != nil {
		t.Fatalf("NewReader failed: %v", err)
	}

	if got := rd.DocType(); got != "webm" {
		t.Errorf("DocType = %q, want %q", got, "webm")
	}
	if !rd.Seekable() {
		t.Errorf("Seekable = false, want true")
	}
	if dur := rd.Duration(); dur <= 0 {
		t.Errorf("Duration = %v, want > 0", dur)
	}

	tracks := rd.Tracks()
	var videoTrack, audioTrack ebml.Track
	var hasVideo, hasAudio bool
	for _, tr := range tracks {
		switch tr.Type {
		case ebml.TrackTypeVideo:
			videoTrack = tr
			hasVideo = true
		case ebml.TrackTypeAudio:
			audioTrack = tr
			hasAudio = true
		}
	}
	if !hasVideo {
		t.Fatalf("no video track found in %+v", tracks)
	}
	if !hasAudio {
		t.Fatalf("no audio track found in %+v", tracks)
	}
	if videoTrack.CodecID != "V_VP8" || videoTrack.PixelWidth != 64 || videoTrack.PixelHeight != 48 {
		t.Errorf("unexpected video track: %+v", videoTrack)
	}
	if audioTrack.CodecID != "A_OPUS" || audioTrack.SamplingFrequency != 48000 || len(audioTrack.CodecPrivate) == 0 {
		t.Errorf("unexpected audio track: %+v", audioTrack)
	}

	var videoPackets, videoKeyframes, audioPackets int
	var lastVideoTS, lastAudioTS time.Duration
	for {
		pkt, err := rd.NextPacket()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("NextPacket failed: %v", err)
		}
		if len(pkt.Data) == 0 {
			t.Errorf("empty packet payload on track %d", pkt.TrackNumber)
		}
		switch pkt.TrackNumber {
		case videoTrack.Number:
			if videoPackets > 0 && pkt.Timestamp < lastVideoTS {
				t.Errorf("video timestamp went backwards: %v < %v", pkt.Timestamp, lastVideoTS)
			}
			lastVideoTS = pkt.Timestamp
			videoPackets++
			if pkt.Keyframe {
				videoKeyframes++
			}
		case audioTrack.Number:
			if audioPackets > 0 && pkt.Timestamp < lastAudioTS {
				t.Errorf("audio timestamp went backwards: %v < %v", pkt.Timestamp, lastAudioTS)
			}
			lastAudioTS = pkt.Timestamp
			audioPackets++
		}
	}

	if videoPackets < 20 {
		t.Errorf("videoPackets = %d, want >= 20", videoPackets)
	}
	if videoKeyframes < 2 {
		t.Errorf("videoKeyframes = %d, want >= 2", videoKeyframes)
	}
	if audioPackets < 50 {
		t.Errorf("audioPackets = %d, want >= 50", audioPackets)
	}

	// Verify Seek to 1s lands on a video keyframe at or before 1s.
	target := 1 * time.Second
	if err := rd.Seek(target, videoTrack.Number); err != nil {
		t.Fatalf("Seek(%v) failed: %v", target, err)
	}
	var foundVideoAfterSeek bool
	for {
		pkt, err := rd.NextPacket()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("NextPacket after Seek failed: %v", err)
		}
		if pkt.TrackNumber == videoTrack.Number {
			foundVideoAfterSeek = true
			if !pkt.Keyframe {
				t.Errorf("first video packet after Seek is not a keyframe")
			}
			if pkt.Timestamp > target {
				t.Errorf("first video packet timestamp after Seek = %v, want <= %v", pkt.Timestamp, target)
			}
			break
		}
	}
	if !foundVideoAfterSeek {
		t.Errorf("no video packet found after Seek(%v)", target)
	}
}
