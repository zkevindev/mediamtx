# Unified HTTP live playback

By default, each HTTP playback protocol keeps its own listener. Set `httpLive: true` to add a single playback-only HTTP entry point for all enabled HTTP protocols.

## Configuration

The example below keeps the individual HTTP listeners on loopback and exposes a single unified HTTP address.

```yaml
httpLive: true
httpLiveAddress: 127.0.0.1:8082
httpFLV: true
httpFLVAddress: 127.0.0.1:8080
httpFMP4: true
httpFMP4Address: 127.0.0.1:8081
hls: true
hlsAddress: 127.0.0.1:8888
webrtc: true
webrtcAddress: 127.0.0.1:8889
```

## Playback URLs

| Protocol                                | Unified playback URL                            |
| --------------------------------------- | ----------------------------------------------- |
| [HTTP-FLV](../4-read/15-http-flv.md)    | `http://127.0.0.1:8082/flv/live/cam.flv`        |
| [HTTP-fMP4](../4-read/16-http-fmp4.md)  | `http://127.0.0.1:8082/fmp4/live/cam.mp4`       |
| [HLS](../4-read/06-hls.md)              | `http://127.0.0.1:8082/hls/live/cam/index.m3u8` |
| [WebRTC](../4-read/03-webrtc.md) player | `http://127.0.0.1:8082/webrtc/live/cam/`        |
| WHEP                                    | `http://127.0.0.1:8082/webrtc/live/cam/whep`    |

## Behavior and security

- The unified listener preserves per-protocol authentication, CORS and trusted proxy settings.
- It excludes WHIP publishing, the [dashboard](32-dashboard.md), the [Control API](20-control-api.md) and recording playback.
- WebRTC media still requires ICE connectivity (UDP port 8189 by default).
- The dashboard uses unified addresses when copying playback URLs if this listener is enabled.
- For remote viewers, configure `read` permissions and expose only the desired listeners. Set `httpLiveAddress` to the desired interface and use `httpLiveEncryption`, `httpLiveServerCert` and `httpLiveServerKey` for HTTPS. Each listener needs its own free address. Disable response buffering on reverse proxies.
