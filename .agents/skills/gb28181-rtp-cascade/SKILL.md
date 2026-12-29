---
name: gb28181-rtp-cascade
description: 排查 GB/T 28181 注册或点播成功却无流、PS/RTP 解包异常、共享端口 SSRC 串流、级联上级收不到和关一路误断另一路。适用于 UDP、主动与被动 TCP 以及多实例复现。
---

# 分清信令、端口、单路收流和级联

先画出实际方向。对每一跳分别记下发送实例、接收实例、流名、收发会话 ID、传输方式、端口、SSRC 和 PT。级联可以改写 SSRC。用同一跳的发送与接收做匹配，保留 SDP 中的前导零，比较 RTP 时按十进制数值核对。

## 从最后一个可见事件往下查

1. **核对注册与点播目标**。未注册时核对设备配置的目标地址、端口、传输协议与本机实际监听网卡，检查注册是否到达。注册成功后核对有效期、目录中的通道 ID 和点播目标。SIP 走 UDP 时，媒体仍可走 TCP。
2. **核对媒体协商**。比对本次 `open` 的实际端口、SSRC 与 INVITE 和应答中的 `c=`、`m=video`、`a=rtpmap`、`a=setup`、`y=`。`0.0.0.0` 是绑定地址，SDP 需填对端可达的媒体地址。收流的 `tcp` 别名指被动监听，发送的 `tcp` 别名指主动连接。主动收流检查对端连接，不要求 `listening=true`。
3. **比较包数与帧数**。在接收实例连续取样。动态收流器看 `gb28181/get`，固定配置的路径直接看 `paths/get`。区分端口总量、本路 RTP、解包和路径视频帧。静态源信息还可从 `paths/static-sources/get/{stream}` 的 `typeSpecific` 获取。

```bash
api=http://127.0.0.1:9997/v3
stream=live/cam
curl -fsS --max-time 3 "$api/gb28181/get/$stream" |
  jq -c '.data | {id, port, transport, ssrc, multiplex, listening, online, waitingKeyFrame}'
curl -fsS --max-time 3 "$api/paths/get/$stream" |
  jq -c '{online, inboundVideoFrames, inboundFramesInError,
          rtp: (.source.gb28181 | {ssrc, inboundRTPPackets, inboundRTPPacketsLost,
          inboundRTPPacketsInError, decodeErrors, queueDrops, listener})}'
```

| 最早异常的计数                            | 优先验证                                                                                                                                                  |
| ----------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 复用端口的 `listener.packets` 不增长      | 发送目标、路由与监听地址是否一致。TCP 已连接时还要看是否收到完整的两字节大端长度前缀和 RTP 帧。专用端口没有 `listener` 字段。                             |
| 端口在收包，本路 `inboundRTPPackets` 不变 | `unknownSSRC` 指向没有对应路由，`filteredPackets` 提示 PT、源 IP 或 TCP 连接归属不符。对照本路发送时刻，其他流也能增加这些共享计数。                      |
| 本路包数增长但有缺口                      | 同时对照序列号、`inboundRTPPacketsLost`、`inboundRTPPacketsInError` 和路由 `queueDrops`。先排除源端跳号、重连和本机排队丢弃。                             |
| 收包正常却没有可用的帧                    | 查 PS 包边界、PSM、PES、参数集及 `decodeErrors`。确认送来的是 PS/RTP。若已识别视频且等待随机接入，转到[编码切换排查](../mediamtx-codec-change/SKILL.md)。 |

共享 `listener` 会出现在多条路径，按监听器统计一次。[路由与连接归属](../../../internal/staticsources/gb28181/pool.go)、[单路收包](../../../internal/staticsources/gb28181/source.go)和 [PS 解包](../../../internal/protocols/gb28181/decoder.go)分别负责不同阶段。

## 级联逐跳验证

在转发实例查询发送器。接收列表在 `.data`，发送列表在 `.items`，多页时按 `pageCount` 查完。上级要在自己的 API 地址和接收路径上取样。

```bash
curl -fsS --max-time 3 -G "$api/gb28181/send/list" --data-urlencode "stream=$stream" |
  jq -c '.items[] | {id, state, transport, localPort, ssrc, payloadType,
          onlyVideo, onlyAudio, outboundRTPPackets, outboundFramesDiscarded}'
```

- `waiting` 时核实谁发起连接。`streaming` 时仍要验证发包增量。下级源有帧而发送计数不动，查选轨、关键帧、丢弃计数和 [发送器](../../../internal/core/gb28181_send.go)。下级持续发包时，依次验证上级端口、本路 RTP、路径帧与[实际解码](../mediamtx-stream-triage/SKILL.md)。
- 复现误断用两路可辨识的模拟画面 A、B，共用端口但使用不同 SSRC。保留 B 的播放器，只关闭测试创建的 A，验证 B 的原会话、连接、发包和画面都连续。重开 A 后模拟旧关闭请求，核对新会话存活。分别测 UDP、两条 TCP 连接共端口、同一条 TCP 连接交织两个 SSRC。
- 区分源退出、删除接收路由、关闭单个发送器三种动作。按 [API 约定](../../../docs/3-publish/23-gb28181.md)用 `stream + id` 关闭本次接收器，用发送器 `id` 关闭单个转发。若只有同端口的另一路中断，重点检查释放路由时是否提前关闭了共享套接字或承载多个 SSRC 的 TCP 连接。原故障涉及多实例时，在独立进程中复测相同拓扑。

## 本地回归

```bash
go test -race ./internal/core -run '^TestGB28181(Multiplex|Send|SessionAPI)' -count=1
go test -race ./internal/staticsources/gb28181 ./internal/protocols/gb28181
python3 -B demo/gb28181/smoke_test.py
```

[模拟用例](../../../demo/gb28181/smoke_test.py)在本机验证双 SSRC、级联、关闭一路和 FLV/fMP4 解码。它使用同一媒体实例内的不同路径。记录额外验证过的跨进程、跨主机或真机场景。SIP 解析和设备控制遵守[仓库边界](../../../AGENT.md)，只在独立 Demo 或外部平台处理。
