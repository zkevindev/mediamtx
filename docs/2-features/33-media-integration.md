# Media events and on-demand streams

MediaMTX can notify an external controller about media state changes. The controller decides how to start a publisher, open a [temporary receiver](../3-publish/23-gb28181.md) or stop a session. All settings below are optional.

```yaml
mediaWebhook: http://127.0.0.1:18080/media-events
mediaDemandPrefix: gb/
paths:
  ~^gb/.*$:
    runOnDemandStartTimeout: 10s
```

Set `MTX_MEDIAWEBHOOKSECRET` in the server environment to a shared random secret. Use HTTPS outside a trusted local network. The destination must be an HTTP(S) URL without credentials, query or fragment. Changing these settings rebuilds the path manager and interrupts active paths.

## Delivery

Each POST contains a JSON object with `event`, `eventId` (UUID), `time` (UTC), `stream` and, when available, `sessionId`. With `mediaWebhookSecret` set, verify `X-MTX-Signature` against the lowercase hex HMAC-SHA256 of the exact request body before decoding it. Deduplicate by event ID and return a 2xx response promptly.

| Event                             | Meaning                                                                        |
| --------------------------------- | ------------------------------------------------------------------------------ |
| `stream.notFound`                 | An authorized reader requested a missing path under the demand prefix.         |
| `stream.online`, `stream.offline` | A source went online or offline.                                               |
| `stream.noReaders`                | The last reader detached. A new reader can arrive before delivery.             |
| `stream.trackChanged`             | A camera source replaced its track description.                                |
| `stream.waitingKeyFrame`          | A dynamic GB receiver entered a sampled keyframe wait.                         |
| `receiver.expired`                | A dynamic GB receiver reached its idle timeout.                                |
| `sender.stopped`                  | A GB sender stopped. The session ID identifies the sender.                     |
| `record.segmentCompleted`         | A segment closed. Includes the local `segment` path and `duration` in seconds. |

Delivery uses a bounded in-memory queue of 1024 events, with up to three attempts per event and a two-second timeout per attempt. Redirects are disabled. Events can be lost on overload or shutdown. Use the Control API to reconcile current state before taking action.

## Demand

Only missing publisher paths matched by a regular expression under the configured prefix participate. An existing path, a static source or a path with its own `runOnDemand` command uses normal path handling. Grant read access only to callers allowed to trigger this operation.

Concurrent lookups share a wait until the path becomes available or `runOnDemandStartTimeout` expires. At most 1024 different paths can be pending. The server leaves the name free for the controller. A timeout or full queue returns a stream-unavailable error. The controller owns idle policy and cleanup. See the [independent SIP demo](https://github.com/zkevindev/mediamtx-fusion/blob/main/demo/gb28181/README.md#按需点播) for one implementation.

## URLs and snapshots

With the Control API enabled, `GET /v3/paths/urls/{name}` returns candidate playback URLs based on the HTTP host and configured listener ports. Adjust for proxies and external port mappings. The endpoint does not check stream availability or issue playback credentials.

`GET /v3/paths/snapshot/{name}` requires both API permission and read access to the path. It opens a temporary reader and returns a JPEG from an H.264 or H.265 random access frame. Install FFmpeg in the server's PATH for this feature. Up to four requests run at once. A missing decoder, unavailable stream or keyframe timeout returns HTTP 503. A snapshot can trigger on-demand publishing.

## Path diagnostics

With API permission, call `GET /v3/paths/diagnostics/{name}` for an existing path. The server samples the counters twice about a second apart. It does not add a reader or trigger on-demand publishing. Bitrates are bits per second. Packet loss is a fraction from 0 to 1. Missing measurements are omitted.

- `healthy` means the sample shows traffic and no detected issues. A short sample cannot establish continuous decodability.
- `degraded` lists observations such as missing video frames, packet loss or timestamp repairs in `issues`. A very low frame rate can also produce an empty interval.
- `offline` distinguishes a receiver without packets from a receiver waiting for a random access frame.
- `sampling` asks the caller to retry after the source, tracks or counters changed.

GB28181 and JT1078 sources provide packet deltas. For GB28181, `jitterMs` estimates RTP interarrival jitter in milliseconds, `gopDuration` is the last observed keyframe interval in seconds, and `audioVideoOffsetMs` compares an audio PTS to the most recent video PTS at audio arrival. These three values describe the current session. The offset includes interleaving and does not measure playback lip sync.
