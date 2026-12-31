# GB28181 联调平台

联调平台和 MediaMTX 是两个独立进程，分别使用各自的 Go 模块构建。联调平台通过 MediaMTX Control API 管理媒体会话，也可以由其他国标平台替代。MediaMTX 无需设备注册密码、设备目录或 SIP 库。

| 场景           | MediaMTX 媒体服务                                  | 独立 GB28181 平台                                      |
| -------------- | -------------------------------------------------- | ------------------------------------------------------ |
| 实时点播与级联 | PS/RTP 收发、共享端口、SSRC 分流、转封装和音频转码 | 注册、心跳、目录、INVITE、ACK、BYE 与上下级信令协商    |
| 编码变更       | 更新轨道、保持级联、报告 `waitingKeyFrame`         | 判断是否需要通过 SIP 请求设备发送关键帧                |
| 设备录像       | 接收、分发回放流，按收流会话录制媒体               | 手动录像、检索、回放和下载协商、暂停、继续、定位与倍速 |
| 对讲           | 分发点播上行音频                                   | Broadcast、反向 INVITE，联调示例自行发送下行 G.711     |
| 云台与告警     | 无设备控制职责                                     | PTZ、预置位、告警回执、去重、存储与布撤防              |

表中列出职责分工。示例目前仅实现下级设备接入，上级平台注册和目录共享需要由外部平台实现。下文设备控制接口都属于独立平台，默认监听 `127.0.0.1:18080`。MediaMTX 的 `/v3/gb28181` 只管理收发流和媒体状态。

## 无设备自测

[媒体测试清单](../MEDIA_TESTS.md)列出国标与车载场景的验证方法和范围。解复用时可结合 `waitingKeyFrame`、`skippedVideoFrames` 和 `decodeErrors` 区分等待关键帧、跳过预测帧和输入损坏。PS 透传按包校验，不判断画面是否可解码。

在仓库根目录执行以下命令。需要 Go、Python 3 和带 libx264、AAC 编码器的 FFmpeg。

```sh
python3 demo/gb28181/smoke_test.py
python3 -B demo/gb28181/resilience_test.py
```

脚本在临时目录编译并启动两个服务，使用回环地址和临时端口。模拟设备完成 Digest 注册、心跳、目录上报和两路实时点播，分别测试 UDP 和被动 TCP。每轮共用一个端口，发送不同颜色的 H.264 画面与 AAC 音频。

脚本将两路流通过共享 UDP 端口或主动 TCP 连接级联到同一实例的两个上级接收路径。FFmpeg 解码 HTTP-FLV 和 HTTP-fMP4，校验级联前后的视频帧摘要一致且音频可解码。测试还会检查停一路不影响另一路、设备主动挂断、拒接回收和注销。成功后打印 `PASS udp` 和 `PASS tcp`，退出时关闭测试进程。

`resilience_test.py` 启动独立的上下级媒体进程，分别以 UDP 和 TCP 级联。两路共享收流端口，仅对其中一路注入短时乱序、连续丢包和迟到包。用 FFmpeg 解码两个分辨率的画面与音频，确认关键帧恢复、单路关闭和剩余会话的媒体连续性。

运行 `python3 -B demo/gb28181/reorder_bench.py` 可以单独测试 4 路共用一个 UDP 端口时的乱序转推。脚本逐包核对 RTP 头和载荷，输出每批 64 包的中位延迟和 P95。详见[乱序基准、复现步骤和实测结果](REORDER.md)。

## GB 35114 实验性信令

默认关闭，仅在独立 SIP Demo 中启用。当前覆盖 [GB 35114-2017](https://openstd.samr.gov.cn/bzgk/std/newGbInfo?hcno=B7F5589329EF98B32F0EB8ACEC341C81) 的部分 A 级信令流程，参考 [MiBeeNvr](https://github.com/Mi-Bee-Studio/MiBeeNvr) 和 [gb28181-go 的 security35114 包](https://github.com/mickeyzzc/gb28181-go/tree/v0.15.1/security35114)。[签名与加密控制、SVAC 离线检查](GB35114.md) 可用于研究 B/C 级媒体安全。常规联调使用明文 PS/RTP，也可选择[透传含 SVAC 的 PS/RTP](GB35114.md#透传带安全信息的-psrtp)。媒体服务尚不支持 SVAC 在线验签、解密和解码。未做真机互通和符合性测试。

### 无设备自测

在仓库根目录运行。集成测试另需支持 SM2、SM3 和 SM4-OFB 的 OpenSSL 命令行工具，已用 OpenSSL 3 和 4 验证。测试只连接本机，使用临时身份和临时端口，结束后删除测试材料。

```sh
go -C demo/gb28181 test -race -tags gb35114 ./...
python3 -B demo/gb28181/gb35114_test.py
```

- Go 测试覆盖挑战、会话到期、子通道归属、证书链、吊销列表、PS 分片、SVAC 单元头和 SM4-OFB 测试向量。
- OpenSSL 为合成样本生成签名。实验工具核对分离签名和[流内签名](GB35114.md#比对流内签名)，并检查 UDP 和 TCP 留下的原始 PS。[在线取样](GB35114.md#在线检查实验样本)复用本地级联，对连续样本验证签名及已知 SM4-OFB 测试向量。公钥错误、载荷改动、缺签或第二组损坏都会让检查失败。模拟设备另测签名和加密控制的独立回执、乱序、拒绝和超时。
- [OpenSSL 模拟设备](gb35114_test.py) 独立构造信令，分别通过 UDP 和 TCP 完成双向注册、换钥、心跳、目录和历史回放。检查接通确认、暂停、恢复、挂断和注销，另用 UDP 验证反向对讲。测试拒绝重复、过期和被修改的消息，检查未认证的回放应答不会改变暂停状态。
- 模拟设备发送 H.264 和 AAC。暂停跨过读超时与媒体空闲超时，恢复后核对原会话的 RTP 包数和视频帧数继续增长，使用 FFmpeg 在暂停前后分别连接 RTSP 解码。

### 证书准备与离线检查

在仓库外准备以下文件。使用不同的 SM2 终端实体证书，按文件名绑定设备 ID。平台私钥保存在本机并限制读取权限，无需设备私钥。

```text
certs/
  platform.pem                       # 平台证书
  platform.key                       # 与平台证书匹配的 PEM 私钥
  devices/
    34020000001320000001.pem         # 每个 20 位设备 ID 一个证书
```

默认按预置证书固定信任，同时检查有效期、签名用途和密钥匹配。若证书 CN 为 20 位数字，还必须与平台 ID 或设备证书文件名中的 ID 相同。描述性 CN 仍按预置证书识别。`-gb35114-check` 只检查本地材料，不打开监听端口，也不需要运行媒体服务。

```sh
unset GB28181_PASSWORD
certs=/absolute/path/to/certs
go -C demo/gb28181 run -tags gb35114 . -experimental-gb35114 "$certs" -gb35114-check
```

若需要额外校验 CA 链和吊销状态，在检查和正式联调时都加上 `-gb35114-trust`。该目录使用独立的本地信任根。设备仍须在 `devices/` 中预置。只支持一个自签名 SM2 根 CA 和可选的一层中间 CA，CA 证书须允许签发证书及 CRL。

```text
trust/
  root.pem                           # 根 CA
  root.crl.pem                       # 根 CA 签发的完整 X509 CRL
  issuer.pem                         # 可选中间 CA
  issuer.crl.pem                     # 使用中间 CA 时必须提供
```

```sh
trust=/absolute/path/to/trust
go -C demo/gb28181 run -tags gb35114 . -experimental-gb35114 "$certs" \
  -gb35114-trust "$trust" -gb35114-check
```

缺少必需文件、链或 CRL 签名无效、CRL 已过期、平台或设备证书被吊销、中间 CA 被吊销，都会导致检查和启动失败。只接受直接签发的完整 CRL。注册有效期受证书和 CRL 最早到期时间限制。材料只在启动时加载，更新后需重启 Demo，不自动联网获取 CRL 或查询 OCSP。

### 启动和互通范围

启动下文的媒体服务后，在仓库根目录运行。仅使用固定证书时省略 `-gb35114-trust "$trust"`。将目录、平台 ID 和 SIP 地址替换为实际测试配置。

```sh
unset GB28181_PASSWORD
go -C demo/gb28181 run -tags gb35114 . -experimental-gb35114 "$certs" \
  -gb35114-trust "$trust" -id 34020000002000000001 -ip 192.168.1.10
```

- 注册用一次性挑战和 `SecurityInfo` 做 SM2 双向认证。挑战绑定设备、来源地址及传输方式，有效期一分钟。注销或注册失效后清除对应会话。认证失败不回退到 Digest，设备上报的证书不能替代本地预置证书。
- 当前面向直接连接的设备。校验上行 MESSAGE、INVITE、ACK、BYE、OPTIONS，保护下行 MESSAGE、INVITE、成功接通后的 ACK、回放 INFO 和 BYE。对这些事务的最终应答也生成或核验 `Date` 和 `Note`。缺少认证的应答会导致相应控制失败。自动临时应答、CANCEL 和 SIP 库自动发送的非 2xx ACK 尚未覆盖。
- `Note` 使用带密钥的 SM3，按方法、From、To、Call-ID、Date、会话密钥和消息体计算。应答使用 CSeq 中的方法，另核对端点、对话标识和序列号。发送 UTC 毫秒时间，接收 `YYYY-MM-DDTHH:mm:ss` 或带三位毫秒的 UTC 时间，允许一分钟偏差。每台设备缓存窗口内最多 4096 个已接受的摘要，满时拒绝新消息，直到旧记录过期或重新注册。
- 需要同时提供构建标签和实验参数。未编入支持、设置了注册密码或证书校验失败时，显式启用实验模式会报错退出。主程序不读取证书或密钥。后续真机联调需核对型号、安全级别、时间格式、报文字段和证书链，分享报文前请脱敏。

## 协议版本与兼容性

Demo 在注册时读取 [GB/T 28181-2022 附录 I](https://ossrs.io/lts/zh-cn/assets/files/GBT28181-2022-e617420a7a79d48164835321c4ecc429.pdf#page=142) 的 `X-GB-Ver`。在 `GET /devices` 中，`gbVersion` 保留设备上报值，`gbEdition` 表示本次选择的兼容模式。1.0 和 1.1 对应 2011 及补充协议，2.0 对应 2016，3.0 对应 2022。

未上报版本时，默认 `auto` 保持 UTF-8。可用 `-gb-fallback 2016` 等参数指定缺省版本。设备明确上报的已知版本优先，未知值保持自动模式。2011 和 2016 模式使用 GB2312 声明，2022 模式使用 GB18030。主程序无需配置 SIP 版本。

模拟测试覆盖四个版本值的注册、目录和注销。大华 2016 真机未带版本头，使用 2016 回退模式，实测 UDP 和主动 TCP 主码流、被动 TCP 子码流均可通过 RTSP 和 HTTP-FLV 解码。2011 及补充协议目前仅有模拟覆盖。此处的版本兼容仅指上述测试范围。

## 接入摄像机或 NVR

终端一在仓库根目录启动 MediaMTX。

```sh
go run . demo/gb28181/mediamtx.yml
```

终端二从仓库根目录进入 demo。把示例 IP 换成设备可达的本机网卡 IPv4 地址，密码与设备配置保持一致。

```sh
cd demo/gb28181
export GB28181_PASSWORD='replace-with-test-password'
go run . -ip 192.168.1.10
```

| 设备侧配置           | 默认值或示例                                |
| -------------------- | ------------------------------------------- |
| SIP 服务器 ID        | `34020000002000000001`                      |
| SIP 域               | `3402000000`                                |
| SIP 地址和端口       | `192.168.1.10:5060`，UDP 或 TCP             |
| 设备 ID / 认证用户名 | `34020000001110000001`，20 位数字           |
| 测试通道 ID          | `34020000001320000001`，使用设备实际通道 ID |
| 媒体接收端口         | `30000`，UDP 或 TCP，TCP 由设备发起连接     |

设备需要能访问 SIP 和媒体端口。示例把 Control API、播放和 demo 控制接口绑定在本机。demo 控制接口没有鉴权，只用于可信测试环境。未设置 `GB28181_PASSWORD` 时跳过注册鉴权。请勿向公网暴露测试服务。

用以下命令查询已注册设备，并通过 SIP MESSAGE 请求通道目录。目录结果异步返回，可再次查询设备列表。按 SN 和 SumNum 收齐分包后才替换旧目录。未取得完整目录时可直接使用已知通道 ID。完整目录中的未知通道返回 404。

```sh
base=http://127.0.0.1:18080
device=34020000001110000001
channel=34020000001320000001
curl "$base/devices"
curl -X POST "$base/devices/$device/catalog"
curl "$base/devices"
```

发起点播，按需将 `tcp` 换成 `udp`。每次点播由平台生成符合本地域编码的 SSRC，调用 `POST /v3/gb28181/open` 获取监听端口和会话 ID，再用同一 SSRC 填写 INVITE 的 Subject 和 SDP 的 `y=`。请配合支持[临时收流接口](../../docs/3-publish/23-gb28181.md#temporary-receivers-through-the-control-api)的 MediaMTX Fusion 使用。同一通道、来源和参数一致的实时点播共用一次 INVITE，首次成功返回 201，复用返回 200。参数冲突返回 409。所有调用方共享同一个会话，任一手动挂断都会结束该会话。若设备在应答的 `y=` 中改写 SSRC，Demo 会尝试在首个匹配的 RTP 包到达前更新接收路由。冲突时释放本次会话。

实时点播可指定 `profile=main` 或 `profile=sub`。可选 `profileMode` 为 `stream`（默认）、`2022`、`dahua`、`tplink`，分别发送 `a=stream`、`a=streamnumber`、`a=streamprofile`、`a=streamMode`。前三种使用 0/1，最后一种使用 MAIN/SUB。未指定时不发送码流属性。设备可能忽略该属性，请核对实际画面和分辨率。

`transport=tcp-active` 由 MediaMTX 主动连接设备。实测一台大华 2022 设备对 SDP 中的端口 9 未应答，改用 30000 后可正常接收和解码。Demo 的 `-active-sdp-port` 因此默认设为 30000，需要时可指定为 9。该值只用于 INVITE 的视频端口占位，不占用监听端口。设备须应答被动 TCP、PT 96，媒体地址与注册来源 IP 一致或为 0.0.0.0。媒体服务仅连接注册来源 IP 和应答端口，点播接口返回实际本地端口。

```sh
curl -X POST "$base/devices/$device/play/$channel?transport=tcp"
curl "$base/sessions"
path=gb/$device/$channel
curl "http://127.0.0.1:9997/v3/paths/get/$path"
```

实时点播和设备回放支持 `?transport=tcp&passthrough=true`，可将完整 PS 交给支持相应编码的 RTSP 客户端或级联接收端。默认关闭。透传下 `online` 仅表示收到匹配的 RTP 包，不支持网页预览和常规录制。录像下载要求录制，不能启用透传。留样可使用独立的[原始 PS 录制和离线检查工具](GB35114.md)。

点播接口返回 201 表示 SIP 会话已建立。默认解复用模式下，看到 MediaMTX 路径的 `online` 为 `true` 后，可以任选一种方式播放。

```sh
ffplay -rtsp_transport tcp "rtsp://127.0.0.1:8554/$path"
ffplay "http://127.0.0.1:8080/$path.flv"
ffplay "http://127.0.0.1:8081/$path.mp4"
ffplay "http://127.0.0.1:8888/$path/index.m3u8"
```

PS 中的视频支持 H.264、H.265，音频支持 G.711A/U 或带 ADTS 头的 AAC。RTSP 和国标级联保留源编码。HTTP-FLV、HTTP-fMP4、HLS 和 SRT 会将 8 kHz 单声道 G.711 转为 AAC。WebRTC 优先使用原生音轨，对单声道或双声道 AAC-LC 使用 Opus 转码。转码在对应读取端执行，会增加 CPU 开销。可查看路径的 `tracks2` 确认实际输入音轨。设备未发送音频 PES 时只有视频。

首次收流或轨道变化后，如果还没有收到新轨道的关键帧，MediaMTX 在收流会话中标记 `waitingKeyFrame: true`。平台发现该标记后，通过 SIP MESSAGE 向点播通道发送一次 `DeviceControl` 请求，指令为 `<IFrameCmd>Send</IFrameCmd>`。如果设备已随切换发来关键帧，平台跳过请求。设备不支持该指令时，级联继续等待自然到达的关键帧。

也可以手动向正在点播的通道请求关键帧。自动和手动请求共用每通道 2 秒的最小间隔。返回 202 表示设备已接受信令，实际到帧还需检查媒体。通道未点播返回 404，触发限流返回 429，设备拒绝或超时返回 502。

```sh
curl -X POST "$base/devices/$device/play/$channel/keyframe"
```

停止点播会发送 BYE，并使用流名和本次的会话 ID 调用 `POST /v3/gb28181/close`。最后一路删除后释放监听端口。

```sh
curl -X DELETE "$base/devices/$device/play/$channel"
```

## 其他参数和限制

- `-id`、`-realm`、`-sip-port`、`-http` 可修改平台 ID、域、SIP 端口和 HTTP 控制地址。用 `go run . -h` 查看全部参数。
- 分机部署时用 `-mtx` 指定 MediaMTX API 地址，`-media-bind` 指定 MediaMTX 所在机器的监听地址，`-media-ip` 指定设备可达的媒体 IP。API 开启 Basic 认证时可设置 `MTX_API_USER` 和 `MTX_API_PASS`。
- 默认 `-media-bind 0.0.0.0:30000`。使用 `127.0.0.1:0` 可在本机测试动态共享端口。UDP 和 TCP 各有独立的监听套接字。
- 会话和设备列表仅保存在内存中，注册过期、注销或正常退出会尝试释放相关会话。强制终止后，可通过 `GET /v3/gb28181/list` 检查临时会话，再按流名和会话 ID 关闭残留会话。
- `-media-timeout 30` 表示连续 30 秒没有匹配的 RTP 或接收器续期请求时回收接收器。有点播时平台每 500 毫秒核对接收会话，回收后发送 BYE。设置为 0 可关闭媒体空闲超时。
- `-heartbeat-timeout 3m` 表示设备 3 分钟没有注册或有效 SIP 消息就按离线处理。设置为 0 时只检查注册有效期。
- `GET /alarms` 返回最近 100 条报警。设备可上报自身或其已知通道的报警，源地址和 SIP 传输方式必须匹配注册记录。
- 本示例支持 SIP/UDP 和 SIP/TCP 实时点播联调，上级点播由下文的独立级联示例处理。设备注册、心跳和目录应使用相同的 SIP 源地址。

## 联调统计

SIP Demo 在本机提供独立的 JSON 和 Prometheus 接口。设备数按当前有效注册计算，会话数只包含已建立的点播。注册、注销、过期、心跳、目录消息、报警、点播成功和失败计数从进程启动时累计。点播返回 201 表示信令已建立。开始播放前查询 `GET /sessions`，等待对应会话的 `online` 变为 `true`。`false` 表示媒体尚未上线，`null` 表示暂时无法取得 MediaMTX 状态。

```sh
curl http://127.0.0.1:18080/stats
curl http://127.0.0.1:18080/metrics
curl http://127.0.0.1:9997/v3/stats
```

模拟测试还会同时打开独立端口和统一端口上的四个 HTTP 客户端，核对仪表盘、Control API 和 Prometheus 的连接与共享端口统计，并断开其中一路。测试使用临时本机端口。手动联调时可在 MediaMTX 配置中开启 `dashboard: true` 和 `metrics: true`，并将 `metricsAddress` 设为 `127.0.0.1:9998`。

## 同一会话切换音视频格式

在仓库根目录执行 `python3 -B demo/gb28181/avchange_test.py`。除上述依赖外，还需要 FFmpeg 的 libx265 编码器。脚本在 UDP 和 TCP 上各保持一组收流和级联会话，依次切换 H.264、H.265、分辨率、G.711、AAC 采样率，并移除和恢复音轨。切换到 H.265 时先只发 P 帧，分别模拟设备接受关键帧请求和返回 501 后按原周期发送关键帧，验证自动请求、手动请求和限流。每一阶段都在源端和级联端重新通过 RTSP 解码，检查接收 ID、端口、发送 ID、SSRC 和丢包统计。

检测到编码类型、AAC 配置或音轨集合变化后，常规国标路径会重新发布轨道。已有播放器需要重新连接才能协商新的轨道。仍有可用轨道的国标级联保留连接和 RTP 序号，使用新的 PSM。只改变 H.265 分辨率时，参数集随视频更新。中途加入的单播 RTSP 和 WebRTC 视频从下一关键帧开始。启动等待时长取决于设备关键帧间隔。

## 云台控制

在已注册的设备上调用，无需先点播。方向为 `up`、`down`、`left`、`right` 及 `upLeft` 等四个斜向，速度 1～255。`zoomIn` 和 `zoomOut` 速度 1～15。移动及变倍必须指定 100～3000 毫秒的时长。平台到时或请求中断时尝试发送停止，同通道并发移动返回 409。网络故障时无法保证设备停转。可用 `stop` 主动停止，或用 `preset` 调用已有预置位 1～255。`presetSet` 保存当前位置，`presetDelete` 删除指定预置位，两者均使用 `preset` 参数并会更改设备配置。

`focusNear`、`focusFar`、`irisOpen`、`irisClose` 控制聚焦和光圈，速度 1～255。时长限制与移动相同，到时自动发送镜头停止指令，也可传入 `lensStop`。

```sh
curl -X POST "$base/devices/$device/ptz/$channel" -H 'Content-Type: application/json' \
  -d '{"action":"upLeft","speed":128,"durationMs":300}'
curl -X POST "$base/devices/$device/ptz/$channel" -H 'Content-Type: application/json' -d '{"action":"stop"}'
```

202 仅表示 SIP 请求得到成功响应，无法确认电机是否执行。

## 设备录像与历史回放

查询和回放都用 RFC3339 整秒时间，偏移量应与设备时区一致。检索请求保留当地墙钟时间，回放 SDP 使用对应的 Unix 秒。平台按设备、通道、SN 和注册端点关联检索分包，去重后按开始时间返回 JSON 数组。单次最多 4096 条，10 秒内未收齐返回 504。

```sh
span='{"start":"2026-01-05T13:00:00+08:00","end":"2026-01-05T13:02:40+08:00"}'
curl -H 'Content-Type: application/json' -d "$span" "$base/devices/$device/records/$channel"
curl -H 'Content-Type: application/json' -d "$span" "$base/devices/$device/playback/$channel?transport=tcp"
ffplay -rtsp_transport tcp "rtsp://127.0.0.1:8554/gb-playback/$device/$channel"
curl -X DELETE "$base/devices/$device/playback/$channel"
```

回放使用独立路径和以 1 开头的 SSRC。同一通道允许一路回放和一路实时点播，实际并发数取决于设备。回放控制在原 SIP 对话中发送 INFO，支持暂停、继续、按相对秒数定位及倍速。

录像自然播完时，设备在原回放对话中发送 `MediaStatus` 通知（`NotifyType=121`）。平台核对当前注册来源、设备或通道 ID 和对话标识，回复 200，释放对应的媒体会话并发送 BYE。旧对话的通知不会关闭新回放。设备未通知时，仍可用 DELETE 主动结束，也可以由设备发送 BYE 或等待收流超时。

暂停前，平台用流名和接收器 ID 调用 `POST /v3/gb28181/keepalive`，续期失败时返回 502 并跳过暂停指令。暂停期间每 500 毫秒续期一次，`GET /sessions` 显示 `paused: true`。继续、定位或倍速的 PLAY 指令成功后停止续期，失败则保留暂停状态。请确保 `readTimeout` 大于续期间隔并留出网络余量。续期只保留媒体服务端的接收器和现有连接，无法阻止设备主动断开或播放器自行超时。

```sh
control="$base/devices/$device/playback/$channel/control"
curl -H 'Content-Type: application/json' -d '{"action":"pause"}' "$control"
curl -H 'Content-Type: application/json' -d '{"action":"resume"}' "$control"
curl -H 'Content-Type: application/json' -d '{"action":"seek","offset":15}' "$control"
curl -H 'Content-Type: application/json' -d '{"action":"speed","scale":2}' "$control"
```

`offset` 为相对于请求开始时间的整秒数。`scale` 支持 0.25、0.5、1、2、4。返回 202 表示设备接受信令，实际播放效果取决于设备。

向 `/devices/{device}/record/{channel}` 发送 POST 或 DELETE 可请求设备开始或停止手动录像。返回 202 表示 SIP 请求成功，需另行检索确认设备是否写入。MediaMTX 本地录制配置保持不变。

### 异常断流后重建一次回放

默认保持原有的超时清理行为。要演示异常断流恢复，可在发起回放时指定 `?transport=tcp&recover=once` 或 `?transport=udp&recover=once`，并将 `-media-timeout` 设为非零值。仅回放支持这个选项。

Demo 轮询媒体状态时，如果原接收器曾上线收包、随后从一次成功的列表查询中消失，且设备仍在同一地址注册，会尝试换用新 SSRC 和新对话重建一次。暂停中、已接到结束通知或设备 BYE、用户停止、注销、接近片尾、发现同路径替代接收器时均不重试。请通过 Demo 的 DELETE 主动停止。单独删除媒体端接收器可能触发这次重建。

恢复位置按 RTP 包计数增长的采样间隔、已应答的定位和倍速估算，向下取整到秒，可能有偏差。不会把等待超时的时间加入进度。重建使用原路径，播放器可能需要重连。查看 `GET /sessions` 的 `recoveredAt` 获取新的录像起点，后续定位以它为基准，倍速恢复为设备默认值。重建失败或再次断流时释放会话。

## 下载设备已有录像

下载使用独立的 `gb-download/{device}/{channel}` 收流路径。Demo 先请求 MediaMTX 为该路启用录制，再按 [GB/T 28181-2022 附录 G](https://ossrs.io/lts/zh-cn/assets/files/GBT28181-2022-e617420a7a79d48164835321c4ecc429.pdf#page=133) 发起 `s=Download`，时间范围沿用上面的 `span`。同一通道一次只能启动一个下载。可选 `transport=tcp` 或 `udp`（默认），`speed` 接受 1（默认）、2 或 4，实际速度取决于设备。

```sh
download="$base/devices/$device/download/$channel"
curl -fsS -H 'Content-Type: application/json' -d "$span" "$download?transport=tcp&speed=1"
curl -fsS "$base/sessions"
# 如要提前结束
curl -X DELETE "$download"
```

HTTP 201 只表示会话已建立。收到匹配的 `MediaStatus 121`、设备 BYE 或超时后释放接收器，提前结束可能只留下部分媒体。默认文件位于媒体服务工作目录的 `recordings/gb-download/{device}/{channel}/`。文件由内置录制器重新封装，格式、路径和分段遵循媒体服务的 `pathDefaults`，请预留磁盘空间并自行核对存储和清理策略。用 `ffmpeg -v error -xerror -i 文件名 -f null -` 验证可解码性，另核对音视频轨和时长。下载不下发设备端手动录像指令，也不改变其他路径的录制配置。

用创建下载时返回的 `downloadId` 查询 `GET /downloads/{downloadId}`。进度 `progress` 为已写入媒体时长与请求时长之比，上限为 1。接收中为 `receiving`，结束后没有有效分片为 `empty`，有文件但未收到匹配的 121 或时长不足为 `partial`。收到匹配的 121、文件已关闭且时长达标时才返回 `completed`。此判定不能检出所有丢帧。Demo 仅在内存中保留最近 256 次下载，媒体端也只缓存最近 256 次结束的录制结果。

## 告警

`GET /alarms?device=设备ID&target=通道ID` 支持按发送设备、报警目标过滤最近 100 条事件。平台兼容根节点和 Info 中的 AlarmType。收到带有效 SN 的 Alarm Notify 后，除 SIP 200 外还会发送对应 SN 的 Alarm Response。缓存内相同 SN 且内容完全一致的通知只记一次，重发仍会应答。无 SN 的旧设备仅回复 SIP 200。默认只存内存。可选 `-alarm-file ./alarms.json` 在每次新告警后原子替换该文件，重启时恢复最近 100 条并继续去重。请使用独立文件，父目录须可写，文件中含设备 ID、位置及事件详情。写入失败时记录日志并保留内存中的事件，损坏的文件会阻止启动。未实现主动订阅续期。

`POST /devices/{device}/alarm/{channel}` 接收 JSON，`action` 可选 `arm`（布防）、`disarm`（撤防）或 `reset`（报警复位）。操作会改变设备状态，返回 202 仅确认信令成功。

## 语音对讲

依据 [GB/T 28181-2022 第 9.12 节](https://ossrs.io/lts/zh-cn/assets/files/GBT28181-2022-e617420a7a79d48164835321c4ecc429.pdf#page=59)，用实时点播监听设备，再用独立的 Broadcast 会话向扬声器通道发送声音。扬声器的通道编号可能和视频通道不同。当前实现由 SIP demo 本机发送 RTP，设备必须能访问 `-ip` 对应的 IPv4 地址。

```sh
# speaker 为具备音频输出能力的国标通道。执行时设备会播放文件内容。
ffmpeg -v error -i voice.wav -ac 1 -ar 8000 -f alaw - | \
  curl -f -T - -X POST -H 'Content-Type: audio/PCMA' "$base/devices/$device/talk/$speaker"
```

HTTP 请求体为无文件头的 G.711 数据，单声道 8000 Hz。上例使用 A 律（PCMA，PT 8）。使用 μ 律（PCMU，PT 0）时，将 `-f alaw` 和 `audio/PCMA` 分别改为 `-f mulaw` 和 `audio/PCMU`。设备的 SDP 必须包含所选编码。

每台设备同一时刻仅一路下行。平台收到匹配的 Broadcast 应答后才接受该设备的反向 INVITE。传输方向以平台为准，和 SIP 注册使用的传输协议相互独立。默认 `?transport=auto` 按设备 SDP 协商，也可用下表的值限定本轮测试。设备提供的方向不匹配时，INVITE 返回 488，HTTP 返回 502。指定参数不会修改设备配置。

| transport     | 设备的 SDP             | 平台动作                   |
| ------------- | ---------------------- | -------------------------- |
| `udp`         | `RTP/AVP`              | 发送 UDP 数据报            |
| `tcp-active`  | TCP，`a=setup:passive` | 从应答端口主动连接设备     |
| `tcp-passive` | TCP，`a=setup:active`  | 监听应答端口，等待设备连接 |

TCP 兼容 `TCP/RTP/AVP` 和 `RTP/AVP/TCP`，每包前加两字节大端长度。设备提供 `actpass` 时默认平台监听。媒体对端必须是注册源 IP，设备在 `c=` 中填 `0.0.0.0` 时也只使用该 IP。ACK 后每 20 毫秒发 160 个采样，输入停止 5 秒会超时。请求体结束后发送 BYE。成功时 HTTP 返回 204，响应头 `X-GB28181-Transport` 给出实际模式。

大华等设备联调时先核实具备扬声器的通道和编码，用默认模式发送短暂静音，检查协商方向和收包，再经允许播放测试音。HTTP 204 不能证明扬声器出声。这里只处理国标对讲，不接入厂商私有协议。请在可信网络使用，控制接口没有身份认证。

### 大华设备验收

实测一台大华 GB/T 28181-2022 设备通过反向 INVITE 提供 `RTP/AVP 8 96`，分别映射到 `PCMA/8000/1` 和 `PS/90000`。Demo 选择 PT 8 发送裸 G.711，保留十进制 SSRC，兼容 `y=` 和 `a=y:`，若同时给出不同值则拒绝。此设备协商的是 UDP，两种 TCP 方向由回环模拟器覆盖。

首次 0.36 秒低电平测试音未得到现场确认。复测同时增加了电平、时长和首尾静音，现场确认听到声音，上行点播也保持在线。无法据此区分各项改动的影响。经现场允许后可用下列命令复现第二次输入，先确认扬声器音量合适。命令不修改设备音量。

```sh
ffmpeg -v error -f lavfi -i 'sine=frequency=530:sample_rate=8000:duration=1.2' \
  -af 'volume=1.4,afade=t=in:d=0.08,afade=t=out:st=1.10:d=0.1,adelay=1200,apad=pad_dur=1' \
  -f alaw - | curl -fi -T - -X POST -H 'Content-Type: audio/PCMA' "$base/devices/$device/talk/$speaker"
```

## 控制功能回归

从仓库根目录运行 `python3 -B demo/gb28181/controls_test.py`。使用回环地址模拟设备和合成音视频，覆盖云台停止、录像控制、检索重复分包、独立回放和点播、告警回执、UDP、主动 TCP、被动 TCP 下的 PCMA 与 PCMU 对讲握手、逐包校验、设备延迟监听和连接拒绝后的释放、双向音频。无需连接摄像机或打开麦克风。

## 按需点播

在 Demo 媒体配置中将 `paths: {}` 替换为以下内容。让主程序的 `MTX_MEDIAWEBHOOKSECRET` 和 Demo 的 `GB28181_WEBHOOK_SECRET` 使用相同的随机值，分别在启动前设置。未设置密钥时 Demo 不开放回调入口。

```yaml
mediaWebhook: http://127.0.0.1:18080/media-events
mediaDemandPrefix: gb/
paths:
  ~^gb/.*$:
    runOnDemandStartTimeout: 10s
```

设备注册后，可直接打开 `rtsp://127.0.0.1:8554/gb/{device}/{channel}`。媒体端校验读权限并发送[媒体事件](../../docs/2-features/33-media-integration.md)。Demo 校验签名和时间，按事件 ID 去重，收到 `stream.notFound` 后为已注册设备发起 UDP 点播。请限制读权限，避免任意访客触发设备点播。仅由回调创建、已上线、未录制且持续无人读取的会话会被自动挂断。`-demand-idle` 默认 10 秒。级联发送也算读取，手动复用后改由调用方挂断。

## 计划录制与告警抓图

在独立进程中运行 `python3 -B demo/gb28181/automation.py /path/to/rules.json`。规则示例

```json
{
  "nodes": [
    { "controller": "http://127.0.0.1:18080", "api": "http://127.0.0.1:9997" }
  ],
  "snapshots": "./alarm-snapshots",
  "rules": [
    {
      "device": "34020000001110000001",
      "channel": "34020000001320000001",
      "start": "22:00",
      "end": "06:00",
      "alarmSeconds": 60
    }
  ]
}
```

- 每个节点绑定一个 Demo 和对应的媒体服务。每五秒轮询一次。新任务优先选择已注册该设备且动态国标接收器较少的节点。原节点不可达时保留任务，确认接收器消失后才重建。只运行一个调度进程，任务状态保存在内存中。
- 时间按本机时区计算，支持跨午夜，起止相同表示全天。省略起止时间可只响应新告警。启动时已有的告警不会触发录制。同一通道的新告警会延长录制窗口。在线后通过媒体服务抓取 JPEG，需要媒体服务具备 FFmpeg，访问账号需要 API 和读权限。
- 调度器通过 `POST /devices/{device}/play/{channel}?record=true` 独立点播到 `gb-record/{device}/{channel}`。会额外占用设备一路点播。通过 `DELETE /devices/{device}/capture/{channel}?id={recordingId}` 释放，过期 ID 返回 409。正常退出会尝试释放自己创建的任务。录像留存遵循媒体服务的录制配置。

## 多上级级联示例

在仓库根目录运行 `go -C demo/gb28181 run ./cmd/cascade -routes /path/to/routes.json -ip 127.0.0.1 -port 5062`。路由文件示例

```json
[
  {
    "peer": "127.0.0.1:5064",
    "platform": "34020000002000000003",
    "channel": "34020000001320000001",
    "stream": "gb/34020000001110000001/34020000001320000001"
  },
  {
    "peer": "127.0.0.1:5066",
    "platform": "34020000002000000004",
    "channel": "34020000001320000001",
    "stream": "jt/truck01"
  }
]
```

仅供可信测试网使用。每条路由限定上级 SIP 源地址、平台 ID、目标通道及媒体路径。可让多个上级读取同一路径，也可转发兼容的 JT1078 流。支持直接 UDP 实时 INVITE、ACK 和 BYE，媒体发往上级来源 IP 的 SDP 指定端口，使用 PS/90000 和 PT 96。上级注册、鉴权、目录同步及持久化由外部平台负责。

从仓库根目录运行 `python3 -B demo/gb28181/platform_test.py`，验证调度、告警抓图、双上级独立收流与释放、录制进度和 Dashboard 回放。测试使用本机模拟设备，依赖 Go、Python 3 及 FFmpeg。
