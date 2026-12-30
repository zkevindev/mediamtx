# MediaMTX Fusion 与原生 MediaMTX 压测报告

对照版本为原生 [MediaMTX d916c88a](https://github.com/bluenviron/mediamtx/tree/d916c88a4711d06865e32439b202afe61d69e25f) 和本次优化的 Fusion（实现提交 `8ec3d4f0`）。完整矩阵在最后的静态检查整理前采集，整理后重新构建并复查了受影响的包、HLS 和 SRT 播放。数据反映两个完整构建的差异，不能用来单独归因某一项补丁。

## 同负载分发结果

| 输入 → 输出             | 并发 | 合格配对 | 原生 CPU | Fusion CPU | CPU 降幅 | 原生 RSS (MiB) | Fusion RSS (MiB) | RSS 降幅 |
| ----------------------- | ---: | -------: | -------: | ---------: | -------: | -------------: | ---------------: | -------: |
| RTSP → RTSP             |  128 |        2 |   21.42% |      5.30% |    75.3% |          48.34 |            28.14 |    41.8% |
| RTMP → RTMP             |  128 |        2 |   21.81% |     11.48% |    47.4% |          53.07 |            32.22 |    39.3% |
| RTSP → RTMP             |  128 |        2 |   26.06% |     11.18% |    57.1% |          57.82 |            31.99 |    44.7% |
| 4 路 RTSP → RTSP + RTMP |  128 |        2 |   21.98% |      8.86% |    59.7% |          53.14 |            32.75 |    38.4% |
| RTSP → HLS（TS）        |   64 |        2 |    6.81% |      5.07% |    25.5% |          41.79 |            27.23 |    34.8% |
| RTSP → WebRTC（WHEP）   |   16 |        2 |   12.95% |     11.86% |     8.4% |          88.98 |            60.47 |    32.0% |
| RTSP → SRT              |   16 |        2 |   35.34% |     17.50% |    50.5% |          57.46 |            30.06 |    47.7% |

128 路 RTSP 的 CPU 降幅最大。SRT 在两次配对中的绝对值波动较大，应结合分轮数据解读。WebRTC 的 CPU 对接入时序较敏感，不能据此认定每次测试都更快。

## 未达标样本与复测

同机负载存在波动。首次倒序运行时，Fusion 的 RTSP 和 RTMP 分别有 41/128、19/128 路未达到稳态门槛，RTSP 出现慢读者丢帧。原生版四源混合场景有 8/128 路未达标。首次正序运行时，原生 WebRTC 的 16 路均收到媒体，但只有 4 路通过连续帧校验，接入期间有慢读者告警。上述配对不参与均值，按原顺序重跑双方。重跑时三个 128 路场景两版均通过全部客户端检查，WebRTC 两版均有 16/16 路逐帧匹配。现有证据不能区分同机资源竞争和服务本身的影响，不应把成功复测解读为零丢帧保证。

HLS 四场的分片校验全部通过。每场每个客户端解出 150 个视频帧、280 个音频帧。倒序运行中原生版从源视频第 100 帧开始，其他三场从第 150 帧开始（从零编号），总传输量分别为 152,457,472 和 154,021,632 字节，约差 1%。分片以同场各会话的一致性和对应片源内容为准。

## 分轮数据

每格按原生 / Fusion 排列。第一组先运行原生，第二组先运行 Fusion。仅列出双方均达到媒体校验门槛的配对。

| 场景                    | 顺序        |       CPU (%) |     RSS (MiB) |
| ----------------------- | ----------- | ------------: | ------------: |
| RTSP → RTSP             | 原生先跑    |  23.27 / 6.01 | 48.56 / 28.90 |
| RTSP → RTSP             | Fusion 先跑 |  19.56 / 4.58 | 48.11 / 27.38 |
| RTMP → RTMP             | 原生先跑    | 21.46 / 11.43 | 53.11 / 31.80 |
| RTMP → RTMP             | Fusion 先跑 | 22.16 / 11.52 | 53.02 / 32.64 |
| RTSP → RTMP             | 原生先跑    |  22.77 / 9.87 | 55.81 / 32.56 |
| RTSP → RTMP             | Fusion 先跑 | 29.35 / 12.49 | 59.83 / 31.42 |
| 4 路 RTSP → RTSP + RTMP | 原生先跑    |  22.63 / 9.53 | 53.60 / 32.70 |
| 4 路 RTSP → RTSP + RTMP | Fusion 先跑 |  21.32 / 8.18 | 52.67 / 32.80 |
| RTSP → HLS（TS）        | 原生先跑    |   6.60 / 4.86 | 41.94 / 29.17 |
| RTSP → HLS（TS）        | Fusion 先跑 |   7.01 / 5.28 | 41.63 / 25.29 |
| RTSP → WebRTC（WHEP）   | 原生先跑    | 13.51 / 12.93 | 89.06 / 61.85 |
| RTSP → WebRTC（WHEP）   | Fusion 先跑 | 12.38 / 10.78 | 88.90 / 59.08 |
| RTSP → SRT              | 原生先跑    | 46.60 / 20.06 | 72.27 / 28.43 |
| RTSP → SRT              | Fusion 先跑 | 24.08 / 14.93 | 42.64 / 31.68 |

## 测试条件

- 2026-12-30，Apple M3，macOS 15.5 arm64，Go 1.27.0，FFmpeg 7.0.2。在一台机器上通过回环地址推拉流。服务端均使用 `-tags nomsgpack`、`GOMAXPROCS=4`，逐场重启，开启本地 API 与 pprof。原生构建复用相同的播放器、内嵌 UI 和版本占位资源，测试不访问 UI。
- 单一 30 秒片源，720p25 H.264，平均 3.03 Mbit/s，GOP 2 秒，无 B 帧，AAC 双声道 48 kHz、96 kbit/s。FFmpeg 按实时速率复制推流。RTSP 使用 TCP。WHEP 仅发送视频，其他场景有音频。Fusion 使用默认关闭的 GOP 缓存，未开启历史快发。
- 每组按原生先跑、Fusion 先跑各一次。表中是合格配对的算术平均值。CPU 为服务进程用户态和内核态时间增量除以实测墙钟时间，单核为 100%。RSS 是服务进程采样均值，包含程序常驻开销。HLS 每 50 ms 采样，其他每 100 ms。采样窗口约 6 秒，推流、客户端和解码不计入服务端 CPU，但会争用同机资源。
- 数据反映短时稳态分发开销。不同协议的并发、流量和封装不同，不宜跨行排名或据此推算单机容量。只比较双方共同支持的路径，HTTP-FLV、独立 HTTP-fMP4 和 GB/T 28181 不列入对比。

## 客户端校验

- RTSP、RTMP 使用独立的 libavformat 连接。推流预热 3.35 秒，客户端在约 2 秒内依次连接，从开始接入算起 5 秒后采样。每个客户端必须解出首帧，采样期间至少收到 140 个视频包、250 个音频包且零读取错误。每源每协议至少一路持续解码 140 帧。混合场景每源有 16 个 RTSP、16 个 RTMP 读者。
- HLS 使用 MPEG-TS，常驻封装，保留 3 片，目标片长 2 秒。预热 7.15 秒后，64 个独立 Cookie 会话每 2 秒读取一次播放列表及目标分片。每场共 192 个分片请求，按序号检查同场各会话 SHA-256 一致，拼接三个连续分片后解码视频与音频。
- WebRTC 通过 WHEP 和本地 ICE 接入，SRT 使用读取模式。推流 2.6 秒后每 50 ms 接入一名读者，全员收到媒体再预热 2 秒。记录每个客户端的实际内容。WHEP 从首个 SPS 开始校验，SRT 去掉停止时可能不完整的最后一个视频 PES。视频逐帧对照源文件的连续帧哈希，至少匹配 145 帧，有音频时还需解出至少 260 个音频帧。接入等待与首个可解码关键帧的等待时间均不作为端到端延迟。

## 复测方法

在仓库根目录准备 Go、Node.js、npm、FFmpeg（含 libx264 及开发头文件）、pkg-config、C 编译器和 Python 3。需要本地已有上游提交，可从只读的上游远端获取。先生成项目内嵌资源，随后在临时目录编译两版。WHEP 和 SRT 的客户端使用原生模块图，两个服务端使用同一套客户端。

```sh
set -eu
go generate ./...
work=$(mktemp -d)
mkdir "$work/native"
git archive d916c88a4711d06865e32439b202afe61d69e25f | tar -xf - -C "$work/native"
cp internal/servers/hls/hls.min.js "$work/native/internal/servers/hls/"
cp internal/core/VERSION "$work/native/internal/core/"
cp -R internal/ui/build "$work/native/internal/ui/"
cp scripts/perf/* "$work/"
go build -tags nomsgpack -o "$work/fusion" .
(
  cd "$work/native"
  go build -tags nomsgpack -o ../stock .
  go build -o ../clients ../clients.go
)
cd "$work"
cc -O2 -pthread readers.c -o readers $(pkg-config --cflags --libs libavformat libavcodec libavutil)
python3 -m venv venv
. venv/bin/activate
python3 -m pip install psutil
ulimit -n 4096
sh compare.sh
```

[测试脚本](../../scripts/perf/compare.sh)占用回环端口 29741–29743、29746–29749。请串行运行，使用新的临时目录。每个场景保存服务端日志、客户端记录、采样结果和必要的媒体文件。[校验程序](../../scripts/perf/verify.py)需要 FFmpeg 可用。若某一方未达到门槛，保留失败记录，按相同顺序重跑该场景的两版，或仅报告完整的一轮。

[原生代码改动与回归](7-fusion-media-performance.md) · [本地依赖与回退](8-fusion-media-libraries.md)
