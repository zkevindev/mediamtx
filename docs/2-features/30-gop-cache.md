# GOP cache and fast start

Enable `gopCache` on a path with a single H.264 or H.265 video track to start new viewers at a cached keyframe. The cache is off by default. You can also set these options in `pathDefaults` or edit a path in the dashboard under **配置管理 → 直播流**. Changing them keeps the publisher connected and affects new viewers.

## Configuration

```yaml
paths:
  live/cam:
    gopCache: true
    gopCacheMaxDuration: 10s
    gopCacheMaxSize: 16M
    gopCacheMaxGroups: 0
    gopCacheFastSend: 3s
```

## Limit history for live viewing

If viewers only need the latest keyframe, set `gopCacheMaxGroups` to `1`. Keep the duration and size limits high enough for the longest expected keyframe interval. A four-second GOP can still serve new viewers three seconds after its keyframe with these settings.

```yaml
paths:
  live/cam:
    gopCache: true
    gopCacheMaxDuration: 10s
    gopCacheMaxSize: 16M
    gopCacheMaxGroups: 1
```

The count includes the current GOP. A value of `0` (default) leaves the count unrestricted within the other limits. A positive count limits the history available to both `gopCacheFastSend` and `?fastsend=`. Lowering the count immediately trims older groups. Increasing it allows more history to accumulate from that point onward. Existing viewers can finish playing snapshots they already received.

## Behavior

- `gopCacheFastSend: 0s` (the default) sends the current GOP. A positive duration sends recent audio and video immediately from the closest keyframe at or before the requested start. With keyframes at 0, 2, 4 and 6 seconds and a live position of 6.5 seconds, a 3-second request starts at 2 seconds and sends 4.5 seconds of media. If less history is available, playback starts at the oldest retained keyframe.
- Override the duration for one viewer with `?fastsend=3` (seconds), `?fastsend=1500ms` or `?fastsend=0`. For example, open `http://127.0.0.1:8080/live/cam.flv?fastsend=3`. Invalid values use the path setting. A query cannot enable a disabled cache.
- The server retains whole GOPs within the configured count, duration and media byte limits, with a hard cap of 16,384 units per path. Allow room for an extra keyframe interval. If a single GOP exceeds a limit, new viewers wait for the next keyframe. Cache size counts media bytes. Memory also includes packet structures and snapshots in flight.
- Source changes, parameter set changes, video packet loss and clock discontinuities invalidate cached history. A cold cache needs a new keyframe. Cached and live units use one timeline per viewer. A player that presents every buffered frame at normal speed can remain behind live.
- When at least eight HTTP-FLV, HTTP-fMP4 or RTMP viewers on the same path are replaying multiple GOPs concurrently, the server briefly spaces out writes after sending the first batch. This reduces pressure on socket buffers. Single-GOP playback and live delivery keep their usual timing.

## Supported outputs

Supported outputs are [HTTP-FLV](../4-read/15-http-flv.md), [HTTP-fMP4](../4-read/16-http-fmp4.md), [RTMP](../4-read/05-rtmp.md), unicast [RTSP](../4-read/04-rtsp.md), [WebRTC](../4-read/03-webrtc.md) and [SRT](../4-read/02-srt.md). RTSP resumes after `PAUSE` without another burst.

HLS, MoQ, RTSP multicast, recording, forwarding and GB/T 28181 cascade senders keep their existing behavior.

## Larger RTP packets for RTSP over TCP

A player that accepts larger interleaved frames can request fewer packets per video frame on a GOP-enabled path. For example, test a 4096-byte RTP limit with FFmpeg.

```sh
ffplay -rtsp_transport tcp 'rtsp://localhost:8554/cam?rtpPacketSize=4096'
```

The value is a decimal byte count from 1500 to 8192, including the 12-byte RTP header and excluding the 4-byte interleaved header. Omitted, repeated or invalid values keep the standard packet size. You can combine this option with `fastsend` using `?fastsend=3&rtpPacketSize=4096`.

The option applies to one plain RTSP/TCP session using the Fusion playback writer. The writer can combine fragments of a single non-key H.264 or H.265 NAL unit during replay and live delivery. Keyframes, multi-NAL units and audio retain their usual packetization. UDP, multicast, encrypted sessions and tunnels keep their existing limits.

Larger packets can reduce receiver CPU use. Check the maximum packet size supported by the player and any intermediaries before enabling this option. Remove the parameter if playback breaks.
