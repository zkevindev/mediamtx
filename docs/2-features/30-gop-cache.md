# GOP cache and fast start

Enable `gopCache` on a path with a single H.264 or H.265 video track to start new viewers at a cached keyframe. The cache is off by default. You can also set these options in `pathDefaults` or edit a path in the dashboard under **配置管理 → 直播流**. Changing them keeps the publisher connected and affects new viewers.

## Configuration

```yaml
paths:
  live/cam:
    gopCache: true
    gopCacheMaxDuration: 10s
    gopCacheMaxSize: 16M
    gopCacheFastSend: 3s
```

## Behavior

- `gopCacheFastSend: 0s` (the default) sends the current GOP. A positive duration sends recent audio and video immediately from the closest keyframe at or before the requested start. With keyframes at 0, 2, 4 and 6 seconds and a live position of 6.5 seconds, a 3-second request starts at 2 seconds and sends 4.5 seconds of media. If less history is available, playback starts at the oldest retained keyframe.
- Override the duration for one viewer with `?fastsend=3` (seconds), `?fastsend=1500ms` or `?fastsend=0`. For example, open `http://127.0.0.1:8080/live/cam.flv?fastsend=3`. Invalid values use the path setting. A query cannot enable a disabled cache.
- The server retains whole GOPs within the configured duration and media byte limits, with a hard cap of 16,384 units per path. Allow room for an extra keyframe interval. If a single GOP exceeds a limit, new viewers wait for the next keyframe. Cache size counts media bytes. Memory also includes packet structures and snapshots in flight.
- Source changes, parameter set changes, video packet loss and clock discontinuities invalidate cached history. A cold cache needs a new keyframe. Cached and live units use one timeline per viewer. The server sends the backlog without pacing, so a player that presents every frame at normal speed can remain behind live.

## Supported outputs

Supported outputs are [HTTP-FLV](../4-read/15-http-flv.md), [HTTP-fMP4](../4-read/16-http-fmp4.md), [RTMP](../4-read/05-rtmp.md), unicast [RTSP](../4-read/04-rtsp.md), [WebRTC](../4-read/03-webrtc.md) and [SRT](../4-read/02-srt.md). RTSP resumes after `PAUSE` without another burst.

HLS, MoQ, RTSP multicast, recording, forwarding and GB/T 28181 cascade senders keep their existing behavior.
