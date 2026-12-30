# JT/T 808 与 JT/T 1078 本地联调

这个独立 Go 模块提供 JT/T 808 TCP 信令和调试用 HTTP 接口。它通过 [MediaMTX 的 JT/T 1078 媒体 API](../../docs/3-publish/24-jt1078.md) 分配端口、查询媒体、保活和释放会话。可用 [WuSim](https://github.com/xiaowu-iot/wusim) 模拟终端，无需车载设备。

Demo 仅供可信测试环境使用。HTTP 接口没有鉴权，终端允许自动注册，断线后仅在内存中保留 10 分钟的鉴权校验值和注册信息，最多 1024 条。位置、鉴权码和车辆信息不写入磁盘。默认仅监听本机。请勿对公网开放。

意外断线后，终端可沿用相同宽度的 SIM 和原鉴权码发送 `0x0102`。重新注册并通过鉴权、显式注销、超时或 Demo 重启后，旧鉴权码失效。同一 SIM 不能重复上线。初始鉴权限时 15 秒，连续三次失败会断开。登录后有效消息的读超时为 90 秒。断开信令会释放旧媒体，重新上线后需重新开流。

录像列表 `0x1205` 和批量定位 `0x0704` 分别重组，每类每连接最多一组 256 个分包。可乱序到达，支持相同或连续流水号。缺包 500 毫秒后用 `0x8003` 请求补传，未取得进展时再尝试一次。2019 版使用两字节重传包数，旧版使用一字节。照片仍使用 `0x8800`。

首次从源码检出时，先在仓库根目录执行 `go generate ./...`，生成主程序编译所需的版本信息和前端资源。

## 自动联调

[媒体测试清单](../MEDIA_TESTS.md)列出 WuSim、补充终端和国标模拟器各自验证的场景，以及仍需真机确认的边界。

在仓库根目录运行。需要 Go 1.27、支持 Go 竞态检测的 C 工具链、Python 3.9 以上、带 libx265 和 AAC 编码器的 FFmpeg 及 ffprobe。脚本使用本机回环地址和临时端口，自动构建两个 Go 进程，结束后关闭进程并清理临时目录。

### UDP 收流与单元测试

```sh
go -C demo/jt808 test -race ./...
python3 -Bu demo/jt808/udp_test.py
python3 -Bu demo/jt808/recovery_test.py
python3 -Bu demo/jt808/upload_test.py
```

UDP 测试内置一个最小 808 终端，完成注册鉴权后从 `0x9101` 读取目标地址和 UDP 端口。它发送分片 H.265 和 ADTS AAC，在 16 位序号回绕处交换并重复首帧的前两片，随后通过 RTSP 实际解码。另行模拟丢包和视频数据损坏，核对音频继续传输、预测帧被跳过、下一个关键帧恢复视频和关流后端口释放。序号连续时还会分别中断音频和视频分片，确认只有后者需要重新等待关键帧。此测试无需 Java，已加入 CI。Go 单元测试还覆盖盲区定位补传、慢抓拍、缺包重传和错误回复流水号。

`recovery_test.py` 在切流后断开 TCP 媒体 1.3 秒。两次连接都从序号 65535 开始，复用时间戳，在关键帧中插入延迟到达的重复首片和紧邻的重复尾片，核对去重计数、原端口、原会话 ID 和分别新建的 RTSP 播放器实际解码出的 320×180 与 640×360 图像。`upload_test.py` 用临时回环 FTP 接收合成 H.265 文件，逐字节比较，并验证迟到回执、失败和取消。

### 并发与反复重连

```sh
python3 -Bu demo/protocol_stress_test.py --terminals 16 --rounds 12 --seconds 3
python3 -Bu demo/protocol_stress_test.py --terminals 128 --rounds 2 --seconds 110 --profile
```

该脚本还需支持 SM2、SM3 和 SM4 的 OpenSSL。两个独立控制器共用一个启用竞态检测的媒体进程。每轮交替使用 UDP、TCP 接收签名点播后的合成加密 PS，多台 JT808 终端同时共用 JT1078 端口。检查心跳、UDP 乱序恢复、TCP 重复包计数、断线重鉴权、旧会话拒绝和所有路径回收。参数分别控制终端数（2 到 256）、轮数和每轮的目标发送秒数。模拟终端每 1,000 帧发送一次 JT808 心跳，国标模拟器每 30 秒发送签名心跳。`--profile` 在本机临时端口启用 pprof，逐轮检查收流协程是否退出，并报告垃圾回收后的堆大小和协程总数。每路车载媒体为 8 kHz G.711 单声道，结果不能外推为相同路数的高清视频容量。

JT1078 与 GB28181 共用 UDP 乱序处理代码，每路独立维护序号和超时。可用[乱序基准](../gb28181/REORDER.md)单独测量每包处理耗时和分配量。JT808 信令分包重组由独立控制器处理。

### WuSim TCP 联调

这部分另外需要 JDK 21 以上及 WuSim 命令行 JAR。

```sh
export WUSIM_JAR=/absolute/path/to/wusim/core/wusim-core/target/wusim-core.jar
python3 -Bu demo/jt808/wusim_test.py
```

脚本检查以下结果。

- 5 台模拟终端完成注册、鉴权、心跳、位置上报、即时定位和音视频属性查询，覆盖 2011、2013、2019 版报文和两种媒体 SIM 宽度。三个版本都抓拍并分包上传 640×360 JPEG，验证照片解码、终端收到上传回执和无效通道拒绝。
- 在一个 TCP 端口同时接收三路，覆盖同车不同通道、不同车相同通道。核对控制台的路由数，关闭其中两路后继续接收并录制另一路，最后从 MP4 文件解码音视频。
- 用 2011 版终端验证纯音频，用 2013 版终端验证纯视频。用 2019 版终端合并跨分包的 4 路录像列表，同时接收实时流和回放流。FFmpeg 通过 RTSP 解码 480×270 的 H.264 和 8 kHz 的 G.711A，通过 HTTP-FLV 解码 H.264 和转换后的 AAC。
- 关闭实时流后回放仍可用。暂停回放期间触发抓拍，再等 11 秒跨过默认读超时，核对帧数停止增长，继续后重新增长。定位到结束前一分钟，以 16 倍速播放，验证终端结束推流和自动回收。
- 发起中心广播，检查下行发包计数。下发 G.711A 对讲数据，解码返回音频并识别衰减后的回声。模拟终端拒绝开流时检查无残留会话，同时验证过期会话 ID 无法关闭新流。

本次使用的 WuSim 版本只向 TCP 端口推流，单个摄像头仅有一种视频规格。可验证切换码流指令的应答，分辨率变化由上述补充终端覆盖，实际设备切换耗时和码率仍需真机验证。

### 从源码构建 WuSim

有可用的命令行 JAR 时跳过此步。下面使用本次联调的两个提交和独立 Maven 缓存，避免依赖本机的 SNAPSHOT 版本。需要 Git、Maven 3.9 及 JDK 21 以上。首次构建会下载依赖。

```sh
work=$(mktemp -d)
git clone https://github.com/xiaowu-iot/iot-protocols.git "$work/iot-protocols"
git -C "$work/iot-protocols" checkout --detach 835b4fc825d654c2d8d5462700412a449ee91b2e
git clone https://github.com/xiaowu-iot/wusim.git "$work/wusim"
git -C "$work/wusim" checkout --detach f75e7634804598cc4933579b441c8ad1d0d343b2
mvn -B -ntp -f "$work/iot-protocols/pom.xml" -Dmaven.repo.local="$work/m2" -DskipTests install
mvn -B -ntp -f "$work/wusim/core/pom.xml" -Dmaven.repo.local="$work/m2" \
  -Diot-protocols.version=0.2.5 -DskipTests package
export WUSIM_JAR="$work/wusim/core/wusim-core/target/wusim-core.jar"
python3 -Bu demo/jt808/wusim_test.py
```

## 手动联调

在仓库根目录打开三个终端，分别启动媒体服务、信令 Demo 和模拟器。使用上面设置的 `WUSIM_JAR`。

```sh
go run . demo/jt808/mediamtx.yml
```

```sh
go -C demo/jt808 run .
```

```sh
java -Djava.awt.headless=true -jar "$WUSIM_JAR" sim --server 127.0.0.1:7808 \
  --start-phone 13800000001 --count 1 --heartbeat 2s --interval 6s \
  --no-faults --no-safety --data-dir "$(mktemp -d)"
```

在另一终端查看车辆信息、请求通道 1 的实时音视频，然后查看媒体状态。

```sh
base=http://127.0.0.1:18081/devices
dev=$base/13800000001
curl -fsS "$base"
curl -fsS "$dev/attributes"
curl -fsS -X POST "$dev/live/1"
curl -fsS "$dev/live/1"
curl -fsS http://127.0.0.1:9997/v3/jt1078/get/jt/13800000001/live/1
```

控制器开流时可传 `sequenceMode`，例如 `POST /devices/13800000001/live/1?transport=udp&sequenceMode=separate`。默认 `shared` 使用同一套音视频序号，`separate` 适配音视频分别编号的设备，`all` 适配透明数据也参与统一编号的设备。三种方式均不转发透明数据。控制器只将此参数交给收流端，不修改终端指令。可从开流后的查询接口读取 `source.sequenceMode`。

开流成功返回 `id`、`stream`、`port`、`transport` 和 `record`，表示已分配端口且收到终端成功应答。等 `data.online` 为真且对应路径的收包数和视频帧数增长后再播放。播放器退出后发停止指令。

```sh
ffplay -rtsp_transport tcp rtsp://127.0.0.1:8554/jt/13800000001/live/1
# HTTP-FLV 地址为 http://127.0.0.1:8080/jt/13800000001/live/1.flv
curl -fsS -X DELETE "$dev/live/1"
```

本例在 [本机控制台](http://127.0.0.1:8088/) 开启媒体监控。进入「直播流」查看传输方式、监听地址、SIM 尾号和通道，在「连接管理」查看收发包和错误计数。「协议统计」将相同监听端口合并为一行，便于检查 SIM 或通道不匹配的报文。Demo 的流名称本身包含终端号，对外分享日志或截图前请脱敏。

### 查询通道媒体状态

在 Demo 端口调用 `GET /devices/{sim}/{mode}/{channel}`，`mode` 可选 `live`、`playback`、`talk` 或 `broadcast`。查询只读当前会话，不下发终端命令。核对返回的 `id` 和开流时一致。未开流、会话已回收或模式不匹配返回 404。如果查询时同名收流已换成另一会话，返回 409。

| `state`           | 观察结果                             | 建议检查                                                          |
| ----------------- | ------------------------------------ | ----------------------------------------------------------------- |
| `waitingMedia`    | 终端已应答，接收器尚未收包           | 指令中的地址和端口、传输方式、SIM 和通道                          |
| `probing`         | 接收器正在收包，轨道尚未上线         | `source.decodeErrors` 和分片是否完整                              |
| `waitingKeyFrame` | 视频在等待随机访问帧，音频可能已上线 | `source.missingPackets`、`source.skippedVideoFrames` 和关键帧间隔 |
| `online`          | 至少一条轨道已上线                   | 预期轨道、视频帧数和实际播放                                      |
| `reconnecting`    | 曾收到包，当前没有媒体对端           | 直播终端是否在超时前重连原端口                                    |

`online` 和 `paused` 独立返回。前者表示媒体轨道是否上线，后者记录终端是否应答了暂停指令。确认暂停生效还要检查帧数是否停止增长。`source` 只列出本通道的计数和等待状态。要检查整个监听端口的未知路由和无效包，请查询媒体服务的 `GET /v3/jt1078/get/{stream}`。

### 即时定位和抓拍

```sh
curl -fsS "$dev/location"
curl -fsS -X POST "$dev/snapshot/2" -o /tmp/jt808-snapshot.jpg
```

`GET /devices/{sim}/location` 通过 `0x8201` 查询终端当前位置。`positioned` 表示是否已定位，`time` 为终端的北京时间，速度单位为 km/h。`GET /devices` 展示已上报的位置，`reports` 包含普通和批量上报的位置条数，`backfilled` 统计其中的盲区补传条数。较旧的补传记录不会覆盖当前定位。

`POST /devices/{sim}/snapshot/{channel}` 请求单张照片。平台匹配拍摄指令的应答流水号、多媒体 ID 和通道，支持最多 256 个分包。上传开始后若有缺包，最多发两次 `0x8800` 补传请求。通过 JPEG 解码校验后返回 `image/jpeg`，响应头 `X-JT808-Media-ID` 和 `X-JT808-Fragments` 分别给出多媒体 ID 和分包数。Demo 不保存照片。终端拒绝或照片无效时返回 HTTP 502，等待 12 秒仍未完成时返回 HTTP 504。

### 固定端口、主子码流和本地录制

```sh
curl -fsS -X POST "$dev/live/1?port=31078&streamType=sub&record=true"
curl -fsS -X POST "$dev/live/2?port=31078&type=video"
curl -fsS -X POST "$dev/live/1/switch?streamType=main"
curl -fsS -X DELETE "$dev/live/2"
curl -fsS -X DELETE "$dev/live/1"
```

- 实时和回放支持 `transport=tcp` 或 `transport=udp`，默认 TCP。`port=0` 或省略时分配独立端口。复用固定端口需要相同的媒体 SIM 字段宽度，每个 SIM 和通道组合只能占用一次。同一通道同时直播和回放时请使用不同端口。端口或路由冲突返回 HTTP 409。
- 实时流可选 `type=av`、`video` 或 `audio`，以及 `streamType=main` 或 `sub`。主子码流切换保持当前收流会话。直播 TCP 媒体断开时，信令仍在线即可重连原端口，媒体空闲 30 秒后释放。结束直播请主动关闭。已开始的录像回放保留断流即回收的行为。
- `record=true` 让 MediaMTX 录制收到的音视频，文件写入媒体服务器 `recordPath` 指定的目录。示例使用默认的 `./recordings/%path/` 目录和 fMP4 格式。等媒体到达并录制一段时间后再停流，检查生成的文件。`record=false` 保留媒体服务器的路径默认配置。

### 设备录像与回放

时间使用北京时间的 `YYMMDDhhmmss`，先查询可用录像，再选择通道和时间范围。以下示例用前天的模拟录像。

```sh
day=$(python3 -c 'import datetime as d; print((d.date.today()-d.timedelta(days=2)).strftime("%y%m%d"))')
range="start=${day}070000&end=${day}111500"
curl -fsS "$dev/records?$range&channel=1"
curl -fsS -X POST "$dev/playback/1?$range"
curl -fsS -X POST "$dev/playback/1/pause"
curl -fsS -X POST "$dev/playback/1/resume"
curl -fsS -X POST "$dev/playback/1/seek?time=${day}071000"
curl -fsS -X POST "$dev/playback/1/speed?rate=2"
curl -fsS -X DELETE "$dev/playback/1"
```

录像查询省略 `channel` 时查询所有通道。回放可与实时流独立运行，倍速支持 1、2、4、8、16。

### 终端录像上传到 FTP

默认关闭。仅在隔离测试网中使用一次性低权限 FTP 账户。`0x9206` 携带明文凭据，SIM 限制不能替代设备身份校验。启动 Demo 时通过 `JT808_UPLOAD_FTP` 环境变量设置 `ftp://用户:密码@IPv4:端口/目录`，字段使用可打印 ASCII，用 `-upload-sim` 指定唯一允许的测试终端。端口默认 21。HTTP 请求无法改变目标。以下命令沿用上文的 `dev` 和 `range`。

```sh
# 启动 Demo 时加上 -upload-sim，预先在环境中设置 JT808_UPLOAD_FTP
go -C demo/jt808 run . -upload-sim 13800000001
```

```sh
curl -fsS -X POST "$dev/uploads/1?$range&streamType=sub"
curl -fsS "$dev/uploads"
# serial 取自本次上传指令的返回值
curl -fsS -X POST "$dev/uploads/$serial/pause"
curl -fsS -X POST "$dev/uploads/$serial/resume"
curl -fsS -X POST "$dev/uploads/$serial/cancel"
```

每台终端只保留最近一项任务。默认查找音视频、主或子码流、任一存储器，允许 Wi-Fi 或有线网络。`streamType` 可选 `main` 或 `sub`。`0x9207` 控制操作绑定首次下发的流水号。`accepted` 表示终端已应答，`unknown` 表示未确定是否执行，可按流水号取消。`reportedSuccess` 和 `reportedFailure` 来自 `0x1206`，仍应在 FTP 服务端核对文件。信令断开后 Demo 不保留任务状态，不能据此推断终端已停止上传。

### 对讲与中心广播

- 实时、对讲和广播共用同一个终端通道位置。对讲可用 TCP 或 `?transport=udp`，中心广播使用 TCP。终端要先发送上行包，平台才能沿当前连接或已确认的 UDP 地址发送音频。
- 用 `POST /devices/{sim}/talk/1` 发起对讲，待终端接入后向 `POST /devices/{sim}/talk/1/audio` 写入原始 8 kHz 单声道 A-law 音频，每次 1–950 字节。使用 `/audio?codec=pcmu` 可发送 μ-law，默认 `pcma`。可每 40 毫秒发送 320 字节。通过 `rtsp://127.0.0.1:8554/jt/{sim}/talk/1` 收听，结束时使用 `DELETE /devices/{sim}/talk/1`。
- 中心广播使用 `POST /devices/{sim}/broadcast/1`、`POST /devices/{sim}/broadcast/1/audio` 和 `DELETE /devices/{sim}/broadcast/1`。音频参数与对讲相同。发包计数只能证明已写入连接，扬声器播放效果需要真机验证。

### 网络参数

- `-listen` 指定 JT/T 808 地址，`-http` 指定调试接口，`-mtx` 指定 MediaMTX API 地址。通过 `MTX_API_USER`、`MTX_API_PASS` 为 API 配置 Basic 认证。
- 跨机器测试时，将 `-media-bind` 设置为媒体服务器本地可绑定的地址，`-media-ip` 设置为终端可连接的媒体服务器 IPv4 地址。终端需能访问 TCP 信令端口和所选的 TCP 或 UDP 媒体端口。
