# AGENTS.md

## Project Overview

`github.com/ebitengine/media` is a pure-Go, zero-dependency (standard library only) media decoding library inspired by Go's standard `image` package. It is designed for Ebitengine and general Go applications.

## Hard Constraints

- **Pure Go / Zero External Dependencies**: Use only the Go standard library. No Cgo, and avoid `unsafe`.
- **Verification**: All changes must pass `gofmt -s`, `go vet ./...`, `go test -race ./...`, and `EBITENGINE_MEDIA_FFMPEG_DIFF=1 go test -v -run TestFFmpegDiff ./...` (when `ffmpeg` is available, and on Linux CI).

## Package Structure

- `media` (root): Minimal public API with `Decoder` interface, `DecoderOptions`, `StreamInfo`, `Frame`, `MediaType`, `Codec` (`CodecPCM`, `CodecVorbis`, `CodecOpus`, `CodecVP8`, `CodecUnknown`), sentinel errors (`ErrFormat`, `ErrSeekNotSupported`), format registry (`RegisterFormat`), and entry point (`NewDecoder`). Must have zero imports of subpackages.
- `media/<format>`: Format decoder packages (`wav`, `ogg`, and planned `webm`). Register via `media.RegisterFormat` in `init()` and expose `NewDecoder(r io.Reader, opts *media.DecoderOptions) (media.Decoder, error)`.
- `media/internal/<pkg>`: Shared internal container parsers and codec decoders (`internal/riff`, `internal/pcm`, `internal/ogg`, `internal/vorbis`, `internal/opus`, and planned `internal/ebml`, `internal/vp8`).

## Architecture & Design Decisions

### 1. Minimal Single-Layer Public API
Modeled after Go's standard `image` package, the public API exposes a single `Decoder` layer:
- `NewDecoder(r io.Reader, opts *DecoderOptions) (Decoder, string, error)` sniffs registered formats and returns a `Decoder` and format name. `DecoderOptions{StreamEnabled func(StreamInfo) bool}` lets callers selectively enable or disable streams (with `nil` decoding all supported streams).
- `Decoder` remains minimal with 3 methods: `Streams() []StreamInfo`, `NextFrame() (Frame, error)`, and `Seek(ts time.Duration) error`.
- For audio-only decoders, `Seek(ts)` positions sample-accurately at `ts`. For containers with keyframe-based video streams, `Seek(ts)` positions at the nearest keyframe at or before `ts` (`PTS <= ts`) and resumes decoding from there.
- Real formats (such as Ogg/Vorbis/Opus and WebM/VP8) tightly couple container framing, headers, granule positions, and seek pre-roll to codec details. Keeping the public API single-layer avoids leaking format-specific codec/container boundaries while allowing a low-level API to be added non-breakingly later if needed.

### 2. Internal Container and Codec Separation
- Container parsers and codec decoders remain cleanly separated under `internal/` (`internal/riff`, `internal/pcm`, etc.) so multiple top-level format packages can share parsers and codecs (for example, `internal/pcm` across WAV, AIFF, and WebM).
- This internal separation also supports future `//go:build js` WebCodecs implementations that wrap browser decoders without changing the public `media.Decoder` API.

### 3. Unified `Frame` Value Struct
- `NextFrame()` returns a unified `Frame` value struct covering both audio (`Samples`, `SampleRate`, `Channels`) and video (`Image`) fields, avoiding interface boxing allocations and matching `StreamInfo`'s flat design.
- `Frame.Samples` is fixed to interleaved `[]float32` normalized to `[-1.0, 1.0]`. High-bit-depth formats (e.g., 32-bit int, 64-bit float) are intentionally rounded to `float32` for playback ergonomics and compatibility with modern audio backends.
- `Frame` carries `SampleRate` and `Channels` per frame because real-world streams (e.g., chained Ogg, broadcast streams) can change parameters mid-stream.

### 4. Memory & Buffer Reuse Contract
- `Frame.Samples` and `Frame.Image` pixel data returned by `NextFrame()` are valid only until the next `NextFrame()` call that returns a frame with the same `StreamIndex`, or until `Seek()` is called.
- Implementations should reuse internal buffers to achieve zero allocations per `NextFrame()` call in steady state.

### 5. Idiomatic Go API Conventions
- `Decoder.Streams()` must return a defensive copy safe for callers to mutate.
- `NewDecoder(r io.Reader, opts *DecoderOptions)` must preserve seekability when `r` implements `io.ReadSeeker` (including at non-zero initial offsets). If `r` is not seekable, `Decoder.Seek` returns `media.ErrSeekNotSupported`.
