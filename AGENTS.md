# AGENTS.md

## Project Overview

`github.com/ebitengine/media` is a pure-Go, zero-dependency (standard library only) media demuxing and decoding library inspired by Go's standard `image` package. It is designed for Ebitengine and general Go applications.

## Hard Constraints

- **Pure Go / Zero External Dependencies**: Use only the Go standard library. No Cgo, and avoid `unsafe`.
- **Verification**: All changes must pass `gofmt -s`, `go vet ./...`, and `go test -race ./...`.

## Package Structure

- `media` (root): Core interfaces (`Demuxer`, `AudioDecoder`, `VideoDecoder`), data types (`StreamInfo`, `Packet`, `AudioFrame`, `VideoFrame`), registries, and entry points (`NewDemuxer`, `NewAudioDecoder`, `NewVideoDecoder`).
- `media/codec`: Shared `codec.ID` type and constants. Must NOT import `media`.
- `media/container/<format>`: Container demuxers (e.g., `container/wav`). Register via `media.RegisterFormat` in `init()`.
- `media/codec/<codec>`: Audio/video decoders (e.g., `codec/pcm`). Register via `media.RegisterAudioDecoder` / `media.RegisterVideoDecoder` in `init()`.
- `media/internal/<pkg>`: Shared internal helpers (e.g., `internal/riff`).

## Architecture & Design Decisions

### 1. Two-Layer Architecture (Container vs. Codec)
Unlike `image` (where container and compression are 1:1), audio/video formats pair containers and codecs many-to-many.
- `Demuxer` extracts compressed `Packet`s from a container and exposes track metadata via `Streams() []StreamInfo`.
- `AudioDecoder` / `VideoDecoder` decode `Packet`s into `AudioFrame` / `VideoFrame`.
- Audio and video registries/decoders are split for compile-time type safety.

### 2. Codec Identification (`media/codec`)
- `codec.ID` is a `string`-based type (not an `int` enum) so known codecs are type-safe constants while third-party packages can still define custom IDs without modifying the core package.
- Naming follows **FFmpeg (`libavcodec`) conventions** (e.g., `PCM_S16LE = "pcm_s16le"`, `Opus = "opus"`, `VP8 = "vp8"`), chosen over the W3C WebCodecs registry for broader format coverage (especially PCM variants).
- Constant names use underscores for PCM variants (`PCM_U8`, `PCM_S16LE`, `PCM_F32LE`) for readability and omit any `ID` prefix because the `codec` package name already provides context.
- **Mapping responsibility**: Each `container/*` package is responsible for mapping container-specific metadata (WAV format tags, WebM CodecIDs, Ogg BOS packets, etc.) to standardized `codec.ID` values.

### 3. Future Wasm / WebCodecs Compatibility
- The two-layer `Demuxer` → `Packet` → `Decoder` design intentionally mirrors the browser WebCodecs API (`EncodedAudioChunk` / `EncodedVideoChunk` → `AudioDecoder` / `VideoDecoder`).
- Keep the core interfaces clean enough that future `//go:build js` packages can wrap WebCodecs decoders without changing the core API.

### 4. Audio Output Format (`AudioFrame`)
- `AudioFrame.Samples` is fixed to interleaved `[]float32` normalized to `[-1.0, 1.0]`.
- High-bit-depth formats (e.g., `PCM_S32LE`, `PCM_F64LE`) are intentionally rounded to `float32` for playback ergonomics and compatibility with modern audio backends. Callers needing bit-exact lossless access can read raw bytes directly from `Demuxer.NextPacket()`.
- `AudioFrame` carries `SampleRate` and `Channels` per frame because real-world streams (e.g., chained Ogg, broadcast streams) can change parameters mid-stream.

### 5. Memory & Buffer Reuse Contract
- `Packet.Data` returned by `NextPacket()` is valid only until the next `NextPacket()` or `Seek()` call.
- `AudioFrame.Samples` and `VideoFrame.Image` pixel data returned by `Decode()` are valid only until the next `Decode()` or `Reset()` call.
- Implementations should reuse internal buffers to minimize per-frame/per-packet allocations.

### 6. Idiomatic Go API Conventions
- Decoder constructors accept `*StreamInfo` (pointer).
- `Demuxer.Streams()` must return a defensive copy safe for callers to mutate.
- `NewDemuxer(r io.Reader)` must preserve seekability when `r` implements `io.ReadSeeker`. If `r` is not seekable, `Demuxer.Seek` returns `media.ErrSeekNotSupported`.
