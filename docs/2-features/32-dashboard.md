# Dashboard

MediaMTX Fusion ships with a built-in Chinese web dashboard for monitoring streams, inspecting protocol statistics, managing dynamic GB/T 28181 receivers, previewing live feeds and hot-editing server configuration.

The dashboard is disabled by default and runs independently of the upstream [Web UI](19-ui.md) and [Control API](20-control-api.md).

## Enable the dashboard

Build the server with embedded frontend assets (`go generate ./...` followed by `go build -o ./tmp/mediamtx .`), start it with the dashboard enabled and open [http://127.0.0.1:8088](http://127.0.0.1:8088).

```sh
MTX_DASHBOARD=true MTX_HTTPFLV=true MTX_HTTPFLVADDRESS=127.0.0.1:8080 ./tmp/mediamtx mediamtx.yml
```

For persistent settings, set `dashboard: true` in [mediamtx.yml](../../mediamtx.yml). The default `dashboardAddress` is `127.0.0.1:8088`.

## Views

- **Overview** (`概览`) shows online streams, readers, uptime, CPU (100% per core), Go heap and goroutines. The page refreshes every three seconds. Bandwidth is estimated from path byte counters. Up to 15 minutes of samples are kept in memory while the dashboard is open. Sampling starts over after 10 seconds without requests.
- **Protocol statistics** (`协议统计`) groups active inputs (publishers and online static sources), playback readers and forwards by protocol. It also shows sampled bitrates, codecs and HEVC framing. A streaming GB/T 28181 cascade counts as a forward. Expand the HTTP output and configuration sections for totals since startup. GB/T 28181 and JT/T 1078 listener counters appear once per shared socket. For JT/T 1078, check for unmatched SIM/channel pairs, filtered packets and queue drops.
- **Streams** (`直播流`) lets you search paths, inspect codecs, video frame rates and bitrates, and copy playback URLs. URLs use the browser hostname and configured listener ports. Adjust them for proxies or port mappings.
- **Preview** (`直播预览`) plays one, four, nine or sixteen available streams with HTTP-FLV, HTTP-fMP4, WebRTC or HLS. Enable the desired protocols in MediaMTX. Browser codec support varies. Previews count as readers.
- **Recordings** (`录像管理`) lists segments by path and local start date. Enable `api` for listing, and `playback` with playback permission to preview or download a time range within an fMP4 segment. Browser support depends on the codecs.
- **Senders** (`级联发送`) lists active senders, endpoints, SSRCs, transferred bytes and discarded frames. Enable `api` and use the refresh button to reload the list.
- **GB28181** ([国标收流](http://127.0.0.1:8088/#gb28181)) lists dynamic sessions and static paths, including receivers waiting for media. Inspect RTP statistics, copy the port, SSRC, SDP example and playback URLs, or preview an online stream. Administrators with both `api` and `dashboardConfig` can [open and close temporary receivers](../3-publish/23-gb28181.md#manage-receivers-in-the-dashboard) even when the Control API and configuration editing are disabled.
- **Connections** (`连接管理`) shows active media sessions, their peers, duration, traffic and available quality counters. An authenticated user with both `api` and `dashboardConfig` can disconnect a supported session after confirmation. Use **国标收流** to close a dynamic GB/T 28181 receiver. For programmatic access, see [Control API](20-control-api.md) and [metrics](21-metrics.md).
- **Configuration** (`配置管理`) shows the active YAML file and the effective running configuration. Editing is disabled by default.

## GB28181 test screenshots

These browser captures use four local FFmpeg test patterns with H.264 video and AAC audio. Three paths receive PS over UDP and one receives PS over passive TCP. All addresses are loopback addresses. No camera, SIP account or recording is required.

| [Receiver details and SDP](gb-receivers.png) | [Four live HTTP-FLV previews](gb-preview.png)        |
| -------------------------------------------- | ---------------------------------------------------- |
| ![Receiver list](gb-receivers.png)           | ![Synthetic color patterns](gb-preview.png)          |
| [Healthy media](gb-diag.png)                 | [Listening without RTP](gb-offline.png)              |
| ![One second of live traffic](gb-diag.png)   | ![Receiver with no matching packets](gb-offline.png) |

[View the cascade senders and their RTCP feedback](gb-senders.png)

![PS senders with RTCP feedback](gb-senders.png)

After building the frontend, run `python3 -B demo/gb28181/dashboard_fixture.py` from the repository root. Open the printed URL. The fixture checks the healthy and offline diagnostics, then keeps the dashboard running for five minutes. Set `--seconds` to change that interval. Select the pulse icon on a receiver or stream to [sample media health](33-media-integration.md#path-diagnostics). The Control API must be enabled.

## Authentication and TLS

Access requires the `api` permission. Preview additionally requires `read` on the selected path. [JPEG snapshots](33-media-integration.md) also require the Control API and FFmpeg. Stopping a sender and permanently deleting a segment require an authenticated account with `dashboardConfig` and confirmation.

The default configuration grants anonymous API access from loopback. Before sharing the dashboard or putting it behind a local reverse proxy, remove that anonymous grant and restrict access to trusted users. The dashboard uses the direct peer address for authentication. For HTTPS, set `dashboardEncryption: true`, `dashboardServerCert` and `dashboardServerKey`.

## Editing configuration from the dashboard

Open [Configuration](http://127.0.0.1:8088/#config) to inspect the settings. **Form** (`表单`) and **YAML** share one draft. The form covers common settings, protocol listeners including HTTP-FLV, HTTP-fMP4 and unified HTTP, paths, recording and authentication. **Running** (`运行中`) includes defaults and environment overrides. The page lists override names and warns if the file and running settings differ.

**Only grant editing to trusted server administrators.** A configuration can change credentials, expose network services and run shell hooks with the server's privileges. Keep the dashboard on loopback or use HTTPS with restricted access. The upstream Control API remains a separate privileged interface.

To enable editing, set these keys in the file passed to MediaMTX and replace the default loopback `any` administrator entry in `authInternalUsers` with a named user. Keep any required streaming users and permissions. Replace the example password before starting the server.

```yaml
dashboard: true
dashboardAddress: 127.0.0.1:8088
dashboardConfigWrite: true
dashboardConfigBackup: true

authInternalUsers:
  - user: admin
    pass: "REPLACE-WITH-A-STRONG-PASSWORD"
    ips: ["127.0.0.1", "::1"]
    permissions:
      - action: api
      - action: dashboardConfig
      - action: read
```

Both `api` and `dashboardConfig` are required for writes. Internal authentication requires a named user with a password. Remove overlapping anonymous `api` grants so the browser prompts for credentials. External authentication must explicitly allow the new action. The dashboard does not require the Control API listener.

| Action          | Effect                                                                                                                               |
| --------------- | ------------------------------------------------------------------------------------------------------------------------------------ |
| 校验            | Checks the draft with the server's configuration loader, including environment overrides. No listeners change.                       |
| 仅应用          | Reloads the complete draft in memory. Restarting or reloading from disk replaces temporary changes.                                  |
| 保存并应用      | Reloads and atomically replaces the file. The server checks for stale versions and attempts to roll back on reload or write failure. |
| 备份 → 恢复配置 | Validates the selected backup, shows a diff and applies it to both disk and memory.                                                  |

Review the diff before confirming. Applying a full file replaces temporary Control API changes. Listener and path changes can disconnect clients. Authentication changes can require a new login. Edit the dashboard's own listener and TLS settings directly on the server.

- The editor masks known credential fields, credential-bearing URLs and hook commands. Keep `<redacted>` in its original location to retain a value. New values are visible in the draft. Avoid storing secrets in comments, which administrators can read. Ordinary viewers receive a normalized file without comments.
- Saving requires a writable parent directory and a regular, unencrypted YAML file up to 2 MiB. For containers, mount the directory to allow atomic replacement. If the file is unavailable, symlinked or uses unsupported YAML such as aliases or multiline secrets, only the running configuration is shown.
- Backups are enabled by default. The last 10 file versions are kept in `<config-file>.backups/`. Replacements and backups are created with owner-only permissions on Unix. Backups contain the original secrets. Protect the directory and exclude it from source control.

## Rebuilding the frontend

To rebuild just the dashboard frontend and embed it into the binary:

```sh
go generate ./internal/dashboard
go build -o ./tmp/mediamtx .
```
