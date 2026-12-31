<div align="center">
  <a href="https://zkevindev.github.io/mediamtx-fusion/">
    <img src="site/media/mediamtx-fusion.jpg" alt="MediaMTX Fusion" width="760">
  </a>

  <h1>MediaMTX Fusion</h1>

  <p>
    基于 <a href="https://github.com/bluenviron/mediamtx">MediaMTX</a> 的多协议流媒体服务器与中文控制台<br>
    面向直播分发、安防国标（GB/T 28181）与车载视频（JT/T 1078）
  </p>

  <p>
    <a href="https://zkevindev.github.io/mediamtx-fusion/"><img src="https://img.shields.io/badge/website-MediaMTX%20Fusion-00786e" alt="Website"></a>
    <a href="https://github.com/zkevindev/mediamtx-fusion/actions/workflows/test.yml?query=branch%3Amain"><img src="https://github.com/zkevindev/mediamtx-fusion/actions/workflows/test.yml/badge.svg?branch=main" alt="Test"></a>
    <a href="https://github.com/zkevindev/mediamtx-fusion/actions/workflows/lint.yml?query=branch%3Amain"><img src="https://github.com/zkevindev/mediamtx-fusion/actions/workflows/lint.yml/badge.svg?branch=main" alt="Lint"></a>
    <a href="https://github.com/zkevindev/mediamtx-fusion/releases"><img src="https://img.shields.io/github/v/release/zkevindev/mediamtx-fusion" alt="Release"></a>
  </p>

  <p>
    <a href="https://zkevindev.github.io/mediamtx-fusion/">项目主页</a> ·
    <a href="#快速开始">快速开始</a> ·
    <a href="#文档导航">文档导航</a> ·
    <a href="#媒体与信令解耦及联调-demo">联调 Demo</a> ·
    <a href="docs/7-misc/6-sync-upstream.md">同步上游</a>
  </p>
</div>

---

**MediaMTX Fusion** 保留了上游 [MediaMTX](https://mediamtx.org) 零依赖、单可执行文件、多协议自动互转的核心架构，并针对国内直播、视频监控与车联网场景补齐了开箱即用的收发协议、低延迟起播能力和中文运维控制台。

## 核心增强一览

在完整兼容上游 MediaMTX 能力（Media-over-QUIC、SRT、WebRTC、RTSP、RTMP、HLS、MPEG-TS、RTP、录制回放、鉴权、转推、Hook、Prometheus 指标与 Control API）的基础上，Fusion 重点增强了以下能力：

| 模块                | 核心能力                                                                                                            | 详细文档                                                      |
| ------------------- | ------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------- |
| **GB/T 28181**      | UDP / 被动 TCP / 主动 TCP 收流、单端口多路 SSRC 复用、Control API 动态开流、UDP 乱序恢复、PS/RTP 原始透传级联       | [GB/T 28181 接入文档](docs/3-publish/23-gb28181.md)           |
| **JT/T 1078**       | 车载音视频 TCP/UDP 接入与端口复用、H.264/H.265 + G.711/AAC、共享/独立序号与乱序恢复、双向语音对讲                   | [JT/T 1078 接入文档](docs/3-publish/24-jt1078.md)             |
| **GOP 缓存秒开**    | 按路径缓存完整 GOP 与 `gopCacheFastSend` 快速下发，支持播放端 `?fastsend=` 覆盖，覆盖 FLV/fMP4/RTMP/RTSP/WebRTC/SRT | [GOP 缓存文档](docs/2-features/30-gop-cache.md)               |
| **HTTP-FLV / HEVC** | 独立 HTTP-FLV 直播输出；RTMP/FLV 同时支持传统 **CodecID 12** 与 Enhanced RTMP (`hvc1`)，无转码重封装                | [HTTP-FLV 文档](docs/4-read/15-http-flv.md)                   |
| **HTTP-fMP4**       | 连续分片 MP4 直播流，无需录制或 HLS 切片，适配浏览器 MSE 低延迟播放                                                 | [HTTP-fMP4 文档](docs/4-read/16-http-fmp4.md)                 |
| **统一 HTTP 入口**  | 可选 `httpLive` 单端口聚合 HTTP-FLV、HTTP-fMP4、HLS 与 WebRTC/WHEP 播放地址                                         | [统一 HTTP 播放文档](docs/2-features/31-unified-http-live.md) |
| **中文控制台**      | 实时概览、国标收发、1/4/9/16 分屏、快照、录像选段与下载、连接管理、配置热重载                                       | [控制台与配置编辑文档](docs/2-features/32-dashboard.md)       |

## 与原生 MediaMTX 的压测对比

同机回环，720p25 H.264，服务端 `GOMAXPROCS=4`，Fusion 保持默认关闭的 GOP 缓存。CPU 按单核 100% 计，内存为服务进程平均 RSS。以下为短时稳态结果，不能直接推算生产容量。

| 输入 → 输出             | 并发 | 原生 CPU | Fusion CPU | 原生 RSS (MiB) | Fusion RSS (MiB) |
| ----------------------- | ---: | -------: | ---------: | -------------: | ---------------: |
| RTSP → RTSP             |  128 |   21.42% |      5.30% |          48.34 |            28.14 |
| RTMP → RTMP             |  128 |   21.81% |     11.48% |          53.07 |            32.22 |
| RTSP → RTMP             |  128 |   26.06% |     11.18% |          57.82 |            31.99 |
| 4 路 RTSP → RTSP + RTMP |  128 |   21.98% |      8.86% |          53.14 |            32.75 |
| RTSP → HLS（TS）        |   64 |    6.81% |      5.07% |          41.79 |            27.23 |
| RTSP → WebRTC（WHEP）   |   16 |   12.95% |     11.86% |          88.98 |            60.47 |
| RTSP → SRT              |   16 |   35.34% |     17.50% |          57.46 |            30.06 |

[完整性能报告](docs/7-misc/9-fusion-rtsp-performance.md)包含原生版本、分轮数据、未达标样本及复测步骤。

## 快速开始

### 1. 从源码构建

构建需要 [go.mod](go.mod) 中指定的 Go 版本，以及 Node.js 22.12+ 和 npm（前端资源在 `go generate` 阶段编译并内嵌进二进制，运行时无需 Node.js）。

```sh
go generate ./...
go build -o ./tmp/mediamtx .
```

### 2. 启动服务（开启控制台、HTTP-FLV 与 HTTP-fMP4）

```sh
MTX_DASHBOARD=true \
MTX_HTTPFLV=true MTX_HTTPFLVADDRESS=127.0.0.1:8080 \
MTX_HTTPFMP4=true MTX_HTTPFMP4ADDRESS=127.0.0.1:8081 \
./tmp/mediamtx mediamtx.yml
```

### 3. 推流与播放

在第二个终端用 FFmpeg 推一路测试流：

```sh
ffmpeg -re -stream_loop -1 -i input.mp4 -c:v libx264 -g 50 -c:a aac -f flv rtmp://127.0.0.1/live/cam
```

随后可通过任意协议拉流，或直接打开中文控制台 [http://127.0.0.1:8088](http://127.0.0.1:8088) 查看状态与画面预览：

```sh
ffplay http://127.0.0.1:8080/live/cam.flv
ffplay http://127.0.0.1:8081/live/cam.mp4
```

### 常用持久化配置示例

如需持久化启用上述能力，可在 [mediamtx.yml](mediamtx.yml) 中配置：

```yaml
dashboard: true
dashboardAddress: 127.0.0.1:8088

httpFLV: true
httpFLVAddress: 127.0.0.1:8080
httpFLVHEVCMode: legacy

httpFMP4: true
httpFMP4Address: 127.0.0.1:8081

paths:
  live/cam:
    gopCache: true
    gopCacheMaxDuration: 10s
    gopCacheMaxSize: 16M
    gopCacheFastSend: 3s
```

> 生产环境对外开放控制台或启用配置热编辑前，请务必移除默认本地匿名 `api` 权限并配置具名管理员账号及 HTTPS，详见 [控制台与配置编辑文档](docs/2-features/32-dashboard.md)。

## 媒体与信令解耦及联调 Demo

MediaMTX Fusion 主程序**只负责媒体面**（PS/RTP 与 JT/T 1078 收发、端口复用、乱序恢复、转封装、音频转码与媒体统计），不内置设备注册目录、SIP 协议栈或车辆业务状态，生产环境由外部国标 / 车载平台通过 Control API 编排会话。

仓库同时提供独立进程的联调 Demo 与自动化压测脚本，方便本地无真机验证：

- **GB/T 28181 SIP 联调平台**（[demo/gb28181/](demo/gb28181/)）：通过 Control API 动态分配端口与 SSRC，内置设备模拟、级联容错回归、UDP 乱序基准以及默认关闭的实验性 GB 35114 签名/SVAC 离线探测测试。
- **JT/T 808 车载联调平台**（[demo/jt808/](demo/jt808/)）：配合 [WuSim](https://github.com/xiaowu-iot/wusim) 与内置测试终端，覆盖定位查询、抓拍、单端口多路复播、录制回放、断线重连鉴权、FTP 上传与 UDP 对讲。
- **双协议并发压测**：在仓库根目录运行 `python3 -B demo/protocol_stress_test.py`，同时驱动国标与车载两个独立控制器压测单个媒体服务实例。

## 文档导航

### Fusion 专项文档

- [媒体事件与按需拉流](docs/2-features/33-media-integration.md)支持签名回调、并发等流、播放地址查询和 H.264/H.265 快照。快照需要 FFmpeg。
- **接入协议**：[GB/T 28181 收流与透传级联](docs/3-publish/23-gb28181.md) · [JT/T 1078 车载音视频接入](docs/3-publish/24-jt1078.md)
- **低延迟与播放**：[GOP 缓存快速起播](docs/2-features/30-gop-cache.md) · [HTTP-FLV 与 RTMP/FLV HEVC 双模式](docs/4-read/15-http-flv.md) · [HTTP-fMP4 直播](docs/4-read/16-http-fmp4.md) · [统一 HTTP 播放入口](docs/2-features/31-unified-http-live.md)
- **运维与控制台**：[中文控制台与配置热编辑](docs/2-features/32-dashboard.md) · [Control API](docs/2-features/20-control-api.md) · [Prometheus 监控指标](docs/2-features/21-metrics.md) · [同步上游 MediaMTX](docs/7-misc/6-sync-upstream.md)

### MediaMTX 通用文档

- [全部推流与拉流协议](docs/2-features/02-publish-and-read.md) · [配置说明](docs/2-features/03-configuration.md) · [身份鉴权](docs/2-features/04-authentication.md) · [本地录制](docs/2-features/07-record.md) · [录像回放](docs/2-features/08-playback.md) · [流转发](docs/2-features/09-forward.md) · [事件 Hooks](docs/2-features/18-hooks.md)

## 致谢与上游同步

MediaMTX Fusion 基于 [bluenviron/mediamtx](https://github.com/bluenviron/mediamtx) 构建，遵循原项目 [LICENSE](LICENSE)。

- 本仓库内置的 `--upgrade` 命令指向官方上游二进制，不包含 Fusion 扩展，升级请从源码重新构建。
- 维护者同步上游更新的完整步骤与回归检查清单见 [同步上游 MediaMTX](docs/7-misc/6-sync-upstream.md)。
