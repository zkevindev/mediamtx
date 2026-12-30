# HTTP-FLV

HTTP-FLV streams live H.264/H.265 video and AAC audio over a persistent HTTP connection. It is disabled by default and runs independently of HLS and RTMP.

## Enable and play

Build from source with the Go version specified in [go.mod](../../go.mod), Node.js 22.12+ and npm. The frontend is compiled during `go generate` and embedded in the binary. Running MediaMTX does not require Node.js.

```sh
go generate ./...
go build -o ./tmp/mediamtx .
MTX_HTTPFLV=true MTX_HTTPFLVADDRESS=127.0.0.1:8080 ./tmp/mediamtx mediamtx.yml
```

To enable it permanently, edit [mediamtx.yml](../../mediamtx.yml):

```yaml
httpFLV: true
httpFLVAddress: 127.0.0.1:8080
```

Publish a stream to `live/cam` from a second terminal, or use any existing MediaMTX path:

```sh
ffmpeg -re -stream_loop -1 -i input.mp4 -c:v libx264 -g 50 -c:a aac -f flv rtmp://127.0.0.1/live/cam
```

Read it with FFplay or a browser player such as `mpegts.js` in live FLV mode:

```sh
ffplay http://127.0.0.1:8080/live/cam.flv
```

## Stream selection and access

- `GET /<path>.flv` streams the first H.264 track (falling back to H.265) and the first AAC (MPEG4Audio) track. [GB/T 28181](../3-publish/23-gb28181.md#media-requirements) and [JT/T 1078](../3-publish/24-jt1078.md) sources can also supply mono 8 kHz G.711 through a shared AAC encoder. Video-only and audio-only streams work. Without a [cached GOP](../2-features/30-gop-cache.md), video playback starts at the next keyframe. Other tracks are skipped. A stream with no compatible tracks returns HTTP 415.
- The listener uses the existing `read` permission, HTTP Basic or Bearer credentials, and `runOnRead` / `runOnUnread` hooks. External authentication receives protocol `httpflv`. Path readers appear as `httpFlvConn`.
- For remote access, set `httpFLVAddress` to the desired interface (`:8080` listens on all interfaces). Configure read permissions and HTTPS with `httpFLVEncryption`, `httpFLVServerCert` and `httpFLVServerKey`. Set `httpFLVAllowOrigins` for browser clients and `httpFLVTrustedProxies` for trusted reverse proxies. Disable proxy response buffering for live playback.

## HEVC over RTMP and HTTP-FLV

MediaMTX Fusion accepts both the unofficial **CodecID 12** convention and Enhanced RTMP (`hvc1`) on RTMP input. Choose the output framing independently of the source. The server repackages compressed HEVC without transcoding, using the upstream `gortmplib` dependency unchanged.

```yaml
rtmp: true
rtmpHEVCMode: auto
httpFLV: true
httpFLVHEVCMode: legacy
```

| Setting           | Mode                             | Behavior                                                                                                                                                                                               |
| ----------------- | -------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `rtmpHEVCMode`    | `auto` (default)                 | Use Enhanced RTMP if the player advertises `hvc1`. Without a FourCC list, prefer H.264 if available, otherwise use CodecID 12 for HEVC. An explicit list without `hvc1` excludes HEVC.                 |
| `rtmpHEVCMode`    | `legacy`                         | Force CodecID 12 when HEVC is present. Select a single HEVC track and at most one legacy-compatible audio track.                                                                                       |
| `rtmpHEVCMode`    | `enhanced`                       | Send HEVC as `hvc1` even if the client omits it from its capabilities.                                                                                                                                 |
| `httpFLVHEVCMode` | `legacy` (default) or `enhanced` | Send HEVC as CodecID 12 or `hvc1` respectively. Applies to the dedicated listener, [unified HTTP route](../2-features/31-unified-http-live.md) and [dashboard](../2-features/32-dashboard.md) preview. |

For clients that specifically require CodecID 12, set both modes to `legacy`. Players must support the chosen framing and HEVC profile. Some FFmpeg builds support only Enhanced FLV for HEVC. The dashboard checks browser HEVC playback support before starting an HEVC-only video preview. In **配置管理 → 协议设置**, change either mode and reconnect the player. Mode-only changes apply to new sessions and keep current publishers and readers connected.

RTMP and RTMPS **forwarding** use Enhanced HEVC by default. Configure individual destinations that require CodecID 12 under the relevant path:

```yaml
paths:
  live/cam:
    forward:
      - dest: rtmp://relay.example.com/live/cam
        rtmpHEVCMode: legacy
```

For a quick test with an FFmpeg build that supports publishing HEVC over Enhanced RTMP, publish an HEVC file and open `http://127.0.0.1:8080/live/cam.flv` in a CodecID 12 player. Use `rtmp://127.0.0.1/live/cam` to test RTMP playback.

```sh
ffmpeg -re -stream_loop -1 -i hevc.mp4 -c:v copy -c:a aac -f flv rtmp://127.0.0.1/live/cam
```
