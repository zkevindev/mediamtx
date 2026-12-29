---
name: mediamtx-stream-triage
description: 定位 MediaMTX Fusion 的黑屏、卡顿、无声、首帧慢或某种输出协议播不了的问题。用路径计数增量、目标播放连接和客户端解码区分输入、分发、封装与播放故障。
---

# 沿同一路流找到第一个异常环节

先固定实例、路径、时间窗和出问题的播放器。记录从哪个动作开始异常，以及已连接和刚接入的播放器是否都受影响。若只有日志，标出缺失的观测点，保留待验证的解释。

## 先记录现场，再接入测试播放器

新接入的播放器可能触发按需拉流、启动 HLS 封装或改变无人观看时的回收行为。先取一次故障现场的状态。核对实际端口、API 前缀和反向代理改写，以下 Bash 示例使用本机测试端口。只查询已获准访问的路径，用现有认证方式，报告里隐去设备标识和鉴权参数。

```bash
api=http://127.0.0.1:9997/v3
stream=live/cam
(
  set -eo pipefail
  for sample in 1 2 3
  do
    date -u '+%FT%TZ'
    curl -fsS --max-time 3 "$api/paths/get/$stream" |
      jq -c '{online, onlineTime, available, source: .source.type, tracks2,
              inboundVideoFrames, inboundFramesInError, inboundBytes,
              readerCount, outboundBytes}'
    if [ "$sample" -lt 3 ]; then sleep 2; fi
  done
)
```

比较相邻样本的增量。`onlineTime` 变化、计数回退、路径消失重建或轨道替换时分段计算。多视频轨的 `inboundVideoFrames` 是合计值。用实际采样间隔计算每秒入站视频帧数，另测客户端解码帧数。纯音频流直接验证音频块。

| 观察结果                           | 下一项能区分原因的检查                                                                                                                                                    |
| ---------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 路径不存在或 `online=false`        | 检查是否查错实例或路径、源是否按需启动。静态源看 `GET /v3/paths/static-sources/get/{stream}` 的状态和最近错误。启用 `alwaysAvailable` 时占位流也可能让 `available=true`。 |
| 已上线但帧停止                     | 确认是否处在主动暂停期。对比源端发送、协议收包和路径帧数。国标源另查 [PS/RTP 分流](../gb28181-rtp-cascade/SKILL.md)。                                                     |
| 路径有帧，目标播放器没有数据       | 沿代理、鉴权、播放器建连、选轨和封装查。`outboundBytes` 包含其他连接，按连接分开看。                                                                                      |
| 目标连接有字节，播放器没画面或无声 | 在相同时间窗解码目标输出和一条已知可用的输出。若只有新接入的播放器失败，排查[随机接入与轨道变化](../mediamtx-codec-change/SKILL.md)。                                     |

在故障播放器仍连接时，按路径过滤 [`/v3/stats`](../../../docs/2-features/20-control-api.md)。重复采样同一 `id`，核对 `entry`、`type` 与测试入口。该接口未列出的协议，查相应的协议会话或访问日志。

```bash
curl -fsS --max-time 3 "$api/stats" |
  jq -c --arg stream "$stream" '.connections[] |
    select(.path == $stream and .state == "read") |
    {id, type, entry, codecs, outboundBytes, outboundFramesDiscarded}'
```

## 证明播放器能解出预期的轨道

以下命令把解码后的逐帧校验输出直接汇总，不落盘。替换成目标播放地址。测 HTTP 时把 `-rtsp_transport tcp -timeout 6000000` 换成 `-rw_timeout 6000000`。示例将单次网络等待上限和媒体采样时长都设为 6 秒。按关键帧间隔调整，另给整个进程设总超时。暂停期间媒体时间可能不前进。

```bash
(
  set -o pipefail
  ffmpeg -nostdin -hide_banner -v warning -xerror \
    -rtsp_transport tcp -timeout 6000000 -i "rtsp://127.0.0.1:8554/$stream" \
    -map '0:v:0?' -map '0:a:0?' -fps_mode:v passthrough -t 6 -f framemd5 - |
    awk -F'[:, ]+' '
      /^#media_type / { kind[$2]=$3 }
      /^[0-9]+,/ { count[kind[$1]]++ }
      END { print "video_frames", count["video"]+0, "audio_blocks", count["audio"]+0 }'
)
```

- 可选映射允许单轨流。对照预期轨道检查计数、退出码和错误输出。仅有音频块的双轨样本仍需排查视频。`ffprobe` 识别出编码、HTTP 200 或读到初始化段均无法证明持续解码。
- 同一编码先换输出协议，再固定协议换播放器。代理入口失败时，用同一协议对比直连。分开测量从接入到首帧的耗时和稳定播放时的帧率，短窗口不足以覆盖一个 GOP 时延长采样。
- 说明最后一个有正常增量的环节、第一个异常环节和能推翻当前判断的对照。修复后复现原触发动作，并确认原来正常的那一路仍能播放。
