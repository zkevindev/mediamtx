# HTTP-fMP4

HTTP-fMP4 streams live H.264/H.265 video and AAC audio as continuous fragmented MP4 over HTTP. It is disabled by default.

## Enable and play

Enable the listener via environment variables or [mediamtx.yml](../../mediamtx.yml), then publish to `live/cam` from a second terminal:

```sh
MTX_HTTPFMP4=true MTX_HTTPFMP4ADDRESS=127.0.0.1:8081 ./tmp/mediamtx mediamtx.yml
```

```sh
ffplay http://127.0.0.1:8081/live/cam.mp4
```

To enable it permanently:

```yaml
httpFMP4: true
httpFMP4Address: 127.0.0.1:8081
```

## Stream selection and behavior

- `GET /<path>.mp4` returns one continuous HTTP response containing an initialization segment and successive fragmented MP4 media segments. No recording or HLS playlist is required. Seeking and byte ranges are unavailable.
- Without a [cached GOP](../2-features/30-gop-cache.md), video starts at the next random access frame. The server selects the first H.264 track, falling back to H.265, plus the first AAC track if present. [GB/T 28181](../3-publish/23-gb28181.md#media-requirements) and [JT/T 1078](../3-publish/24-jt1078.md) sources with mono 8 kHz G.711 share the same AAC encoder as [HTTP-FLV](15-http-flv.md), [HLS](06-hls.md) and [SRT](02-srt.md) playback. Audio-only and video-only streams work. Unsupported tracks are skipped. A stream with no compatible tracks returns HTTP 415.
- The listener uses the same `read` permissions, Basic or Bearer authentication and read hooks as HTTP-FLV. The external authentication protocol is `httpfmp4` and the reader type is `httpFmp4Conn`. For HTTPS, CORS and forwarded client addresses, see the `httpFMP4` settings in [mediamtx.yml](../../mediamtx.yml).
- The [dashboard](../2-features/32-dashboard.md) uses Media Source Extensions to play this response. Browser support depends on the codec, especially for H.265. For a single H.264 source shared with WebRTC, disable B-frames (for example, use `-bf 0` with FFmpeg).
