---
name: mediamtx-codec-change
description: 排查 H.264/H.265 切换（AVChanged）、中途加入时缺参考帧、分辨率或 AAC 参数改变、G.711 无声、音轨增减和跨协议兼容性。适合对比原播放器、新播放器与级联端的实际解码结果。
---

# 区分中途加入、源切码和输出兼容性

看到 HEVC 缺参考帧、首屏花屏或音轨消失时，先找出故障发生在源变更、接收器重建、播放器接入还是切换播放入口的时刻。让一个已稳定解码的播放器保持连接，作为对照。

## 三组对照实验

| 试验           | 固定什么                                 | 什么现象支持这个方向                                                                                       |
| -------------- | ---------------------------------------- | ---------------------------------------------------------------------------------------------------------- |
| 只新增播放器   | 同一发布会话、编码、分辨率和音轨         | 原播放器持续正常，新播放器在下一个随机接入点恢复。检查新播放器拿到的参数集、首个视频单元和关键帧等待时间。 |
| 同一会话内切码 | 原端口、SSRC、级联发送器，播放器提前接入 | 切换时 PSM、实际视频参数集或音频配置发生变化。分别检查旧播放器的退出和重新协商后新播放器的解码。           |
| 只换输出       | 同一源、同一时间窗，使用同一解码器       | 一个入口稳定解码而另一个失败。检查选轨、封装头、时间戳、转码和客户端支持。再只换客户端复核。               |

在受控模拟流上分别改变编码、分辨率、音频编码、采样率、声道数或音轨有无。真实设备若切换时主动重连，单独记录新旧会话，避免把重新推流当作同会话切换。

## 按时间对齐信号

1. **比较输入轨道**。记录变化前后的接收器 ID、远端、SSRC、RTP 序号缺口及错误计数。同一时间抓取 `GET /v3/paths/get/{stream}` 的 `tracks2[].codec` 和 `codecProps`。即使编码名相同，也比较宽高、采样率和声道数。轨道描述有可能晚于输入变化。
2. **核对实际载荷**。国标源对照 [PS 解包器](../../../internal/protocols/gb28181/decoder.go) 的 PSM 与实际 PES。H.264 查 SPS/PPS，H.265 查 VPS/SPS/PPS 和随机接入单元。没有 PSM 时本项目可从有效 SPS 辨别视频，音频还需要 PSM 和实际音频 PES。AAC 检查 ADTS，区分音轨迟到、只有声明和真正移除。
3. **区分接收端和播放端的首帧**。临时国标接收器的 `GET /v3/gb28181/get/{stream}` 返回 `data.waitingKeyFrame`。该状态描述[接收端当前视频轨](../../../internal/staticsources/gb28181/session.go)，无法说明每个新播放器都收到了起播帧。记录状态变为真、请求关键帧、实际随机接入帧到达和目标播放器首个解码帧四个时刻。字段省略时再看真实帧与轨道。
4. **核实关键帧请求的效果**。只有外部平台或 [SIP Demo](../../../demo/gb28181/media.go) 向对应实时点播通道发 `IFrameCmd`。Demo 自动与手动请求共用限频。分别验证设备接受却延迟出帧、拒绝后等自然关键帧两个分支。切换编码后旧参数集或缓存的旧关键帧不能用于新编码起播。
5. **验证输出**。在源路径和级联路径分别用 ffprobe 核对输出轨道，再用[实际解码采样](../mediamtx-stream-triage/SKILL.md)确认预期音视频帧。若普通路径替换了轨道描述，原播放器可能需要重新协商。兼容的级联发送器要继续使用原会话、传输端口和 SSRC，检查 RTP 序号连续性及新 PSM。应用层即使重新建流，也要检查底层是否错误重绑了套接字。

以下示例查看 RTSP 播放端实际协商到的轨道。分别在切换前后执行，替换为测试实例的地址和流名。每次调用都会新建连接，不能证明原有连接在切换后仍能解码。

```bash
stream=live/cam
ffprobe -v error -rtsp_transport tcp -timeout 6000000 \
  -show_entries stream=index,codec_type,codec_name,width,height,sample_rate,channels,time_base \
  -of json "rtsp://127.0.0.1:8554/$stream"
```

## 只在特定输出失败时

- **HEVC**。检查 [RTMP 与 HTTP-FLV 输出模式](../../../README.md#hevc-over-rtmp-and-http-flv) 和播放端是否都支持 CodecID 12 或 Enhanced FLV 的 `hvc1`。用兼容客户端再测一次。对 fMP4，确认新播放器拿到匹配当前编码的初始化段与可解码视频分片。
- **音频**。以[国标输入的输出规则](../../../docs/3-publish/23-gb28181.md#media-requirements)为准。RTSP 和国标级联保留原音频。国标源的单声道 8 kHz G.711 在 HTTP-FLV、HTTP-fMP4、HLS 和 SRT 上可转 AAC。WebRTC 在缺少原生可用音轨时可将单声道或双声道 AAC-LC 转 Opus。分别核对输入轨道、输出轨道、采样率、声道数和实际解码音频块。
- **切换后音画漂移**。按各自时基把 PTS 换算成秒，比较切换点前后音视频时间差及后续增长趋势。区分时间戳跳变和持续漂移。不同采样率下不能直接相减原始 PTS。

## 本地回归

```bash
go test -race ./internal/staticsources/gb28181 ./internal/protocols/audiotranscode
go test ./internal/servers/httpflv ./internal/servers/httpfmp4
python3 -B demo/gb28181/avchange_test.py
```

[切换模拟器](../../../demo/gb28181/avchange_test.py)使用 FFmpeg 的 libx264 和 libx265，在 UDP 和 TCP 上检查源与级联的 RTSP 解码，覆盖缺首个 HEVC 关键帧、音轨变化和请求限频。若故障发生在 HTTP 或浏览器，还需在原故障入口验证。
