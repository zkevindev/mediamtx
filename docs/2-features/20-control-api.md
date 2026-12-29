# Control API

MediaMTX Fusion follows the upstream MediaMTX Control API version. Use the same `/v3` prefix for upstream endpoints, GB28181 and JT1078 receivers and live statistics. The standalone signaling demos and the Prometheus metrics endpoint have their own routes.

The server can be queried and controlled with an API, that can be enabled by toggling the `api` parameter in the configuration:

```yml
api: yes
```

To obtain a list of active paths, run:

```
curl http://127.0.0.1:9997/v3/paths/list
```

The control API is documented in the [Control API Reference page](../6-references/2-control-api.md) and in the [OpenAPI / Swagger file](https://github.com/bluenviron/mediamtx/blob/{version_tag}/api/openapi.yaml).

Be aware that by default the Control API is accessible by localhost only; to increase visibility or enforce authentication, check [Authentication](04-authentication.md).

## GB28181 receivers and cascade senders

A signaling controller can call `POST /v3/gb28181/open` and receive a bound port, SSRC and session ID in one response. Use `GET /v3/gb28181/list` and `GET /v3/gb28181/get/{stream}` to inspect temporary receivers. During an intentional pause, periodically send the stream name and session ID to `POST /v3/gb28181/keepalive` to refresh the read and idle deadlines. Use `POST /v3/gb28181/close` to release the receiver.

To cascade an existing live path to an upstream GB/T 28181 platform as PS/RTP, call `POST /v3/gb28181/send/open` (supporting `udp`, `tcp-active` and `tcp-passive`), `GET /v3/gb28181/send/list`, `GET /v3/gb28181/send/get/{id}` and `POST /v3/gb28181/send/close`. See [GB/T 28181](../3-publish/23-gb28181.md) for examples.

## JT/T 1078 receivers

An external JT/T 808 controller can allocate a TCP or UDP listener with `POST /v3/jt1078/open`. Query `GET /v3/jt1078/get/{stream}` or `GET /v3/jt1078/list` for media status. Use the returned stream name and session ID for `POST /v3/jt1078/keepalive`, `POST /v3/jt1078/audio` and `POST /v3/jt1078/close`. See [JT/T 1078](../3-publish/24-jt1078.md) for examples.

## Live statistics

`GET /v3/stats` returns active media `connections`, HTTP playback `outputs` and configuration `operations`. Each connection reports its type, path, creation time, traffic and available peer, codec and framing details. The response excludes URL queries and credentials.

- `publish` covers incoming publishers and online static sources. Static sources use the path name as their ID and the start of the current online period as `created`. They report transport counters when available. HLS, RTP, MPEG-TS and Raspberry Pi camera sources use the path's inbound media bytes. Static sources have `kickable: false`.
- `read` covers playback sessions. HTTP-FLV and HTTP-fMP4 report the selected output codecs, including AAC (`MPEG-4 Audio`) after G.711 conversion.
- `forward` covers active forwarding destinations and streaming GB28181 senders. GB28181 senders report their selected tracks. SRT, WebRTC and GB28181 forwards report reader queue drops in `outboundFramesDiscarded`.

Connections without a separate output track selection in the statistics report the path codecs.

```sh
curl http://127.0.0.1:9997/v3/stats
```

To disconnect a session with `kickable: true`, send `POST /v3/stats/kick/{type}/{id}` using its current type and UUID. This requires Control API access. GB28181 and JT/T 1078 inputs use their path as the logical ID and remain under the control of the signaling service. Stop them through that service to release the corresponding route.

`GET /v3/paths/get/{path}` exposes `inboundVideoFrames` and receiver details in `source.gb28181` or `source.jt1078`. Online JT/T 1078 inputs also expose [route and listener counters](../3-publish/24-jt1078.md#monitoring-shared-ports) in `connections[].jt1078` of `GET /v3/stats`. The same receiver fields appear under `typeSpecific` in `GET /v3/paths/static-sources/get/{path}`. See [protocol statistics](21-metrics.md#protocol-statistics) for units and counter lifetimes.
