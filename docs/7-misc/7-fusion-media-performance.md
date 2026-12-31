# Fusion 媒体分发改动与上游同步

本记录覆盖从 Fusion `8eb9dbaf` 开始的优化。原生文件以 MediaMTX `d916c88a` 为参照。性能数据统一见[完整性能报告](9-fusion-rtsp-performance.md)。依赖版本、补丁导出和回退见[底层库维护](8-fusion-media-libraries.md)。

## 原生 MediaMTX 文件改动

| 合并位置                                                                                                                                                                                          | 必须保留的行为与回归重点                                                                                                                                                                                                        |
| ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [RTSP 服务](../../internal/servers/rtsp/server.go)、[连接](../../internal/servers/rtsp/conn.go)、[会话](../../internal/servers/rtsp/session.go)                                                   | 明文 TCP 的 PLAY 通过 SSRC 与载荷类型识别视频。按帧合并交织写入，保持控制消息、音频和 RTCP 顺序。隧道、加密和 UDP 保留独立路径。检查 PAUSE、续播、TEARDOWN、写失败和慢读者。                                                    |
| [RTSP 收流](../../internal/protocols/rtsp/to_stream.go)、[RTP 解码](../../internal/stream/rtp_decoder.go)、[分发](../../internal/stream/sub_stream_format.go)                                     | 复用满足条件的视频包与分片。只借用生命周期明确的缓冲，异步保留前取得所有权。透传末片携带完整 AU 时，不可把末片当作完整 RTP 包组。超大包和不支持的格式仍重新分包。                                                               |
| [流](../../internal/stream/stream.go)、[读者](../../internal/stream/reader.go)、[格式](../../internal/stream/stream_format.go)、[媒体单元](../../internal/unit/unit.go)                           | 注册时固定回调。前两种格式直接保存，更多格式才分配映射。按接收能力共享只读投递项，保留单读者的队列上限、丢弃计数和时间轴。支持 `Flush` 排空队列后批量刷写；存在非 RTSP 读者时在流层共享 H.264/H.265 关键帧标记与 DTS，避免各读者重复解析切片头。只在所有读者兼容时推迟视频分片，普通 RTP 读者加入后恢复分包。                                         |
| [RTMP](../../internal/protocols/rtmp/from_stream.go)、[RTP 编码](../../internal/stream/rtp_encoder.go)                                                                                            | 单视频轨 AVC 复用长度前缀帧与共享元数据；连接级复用消息结构、按 500ms 降频刷新写超时，有视频轨时音频搭便车随下一视频帧 `writev` 一并刷出（60ms 兜底）。私有 RTSP 播放保持独立 SSRC 与序列号。检查时间偏移正负值、增强 RTMP、纯音频流和 HEVC。                                                                          |
| [HLS 会话](../../internal/servers/hls/session.go)、[封装器](../../internal/servers/hls/muxer_instance.go)                                                                                         | 按共享封装器订阅的轨道登记人数，移除每会话的空回调队列与消费协程。路径媒体量按人数和 RTP 字节累计，HTTP 实发独立计数。保留鉴权、钩子、尾片请求、CDN 退出和超时，防止重复注销。                                                  |
| [WebRTC 协商](../../internal/protocols/webrtc/peer_connection.go)、[发流](../../internal/protocols/webrtc/from_stream.go)、[出向轨道](../../internal/protocols/webrtc/outbound_track.go)、[SRT](../../internal/servers/srt/conn.go)                              | H.264/H.265 读者通过 [WebRTC 共享分片](../../internal/unit/webrtc_rtp.go) 共享不可变 RTP 载荷与 SEI 过滤结果；WHEP 复用共享 DTLS 证书，跳过入向 NACK 生成器与 TWCC 接收循环，启用 256 包共享载荷 NACK 缓存（重传时延迟封装 RTX），帧内复用 `abs-capture-time`。SRT 活流默认共用 [流级 MPEG-TS 复用器](../../internal/servers/srt/shared_muxer.go)，GOP 缓存与抓包路径保留独立封装。检查主动发送、WHEP、混合读者、NACK 与 SRT 晚加入关键帧。 |
| [路径配置](../../internal/conf/path.go)、[路径管理](../../internal/core/path_manager.go)、[API](../../api/openapi.yaml)                                                                           | 新增可选的 `gopCacheMaxGroups`，默认 0，原时长和字节限制仍有效。保持配置、热更新、控制台和 API 一致。调整限制不应断开发布端。                                                                                                   |
| [抓包](../../internal/packetdumper/pcapng.go)、[计数](../../internal/counterdumper/dumper.go)、[错误汇总](../../internal/errordumper/dumper.go)                                                   | 仅编码抓包器需要的 PCAPNG 与合成帧，保留测试端独立解析和校验和检查。汇总器按需工作，检查并发关闭、重复停止和计数清理。                                                                                                          |
| [配置](../../internal/conf/conf.go)、[日志](../../internal/logger/destination_stdout.go)、[升级](../../internal/upgrade/upgrade.go)、[音频转码](../../internal/protocols/audiotranscode/audio.go) | 按需编译正则和初始化类型，固定终端颜色，直接调用音频编解码器。通过 HTTP 读取 Git 引用并比较正式 v1.x.y 标签。检查凭据字符集、时长、终端输出、版本标签和错误处理。发布构建启用 `nomsgpack`，HTTP 接口未使用 Gin 的 MessagePack。 |

## Fusion 扩展和生命周期

- [历史缓存](../../internal/stream/gop_cache.go)在下一个关键帧到达时[封存](../../internal/stream/gop_cache_seal.go)上一组，单 GOP 模式跳过。Unix 使用匿名映射，失败时及其他平台使用 Go 切片。快照与缓存分别持有引用，最后一次释放后才能回收。恢复到堆上的副本可通过弱引用复用。回退时一起检查读者退出、历史排队失败和缓存热更新。
- [批量发送](../../internal/servers/rtsp/batch_conn.go)与底层库配合，绑定会话写任务时先排入历史，再接直播。注册期间持流锁，不允许同步回调写网络。队列按包数计权，不能让一个慢客户端阻塞发布者。
- [共享 AVCC](../../internal/unit/avcc.go)用于 [HTTP-FLV](../../internal/servers/httpflv/muxer.go)、[HTTP-fMP4](../../internal/servers/httpfmp4/muxer.go) 和 RTMP。重复利用只读编码结果，分别处理参数集和连接错误。HTTP-FLV 活流合并小包与视频前音频缓冲并按批刷写；HTTP-fMP4 活流默认通过[共享分片中心](../../internal/servers/httpfmp4/shared.go)单次生成 `init` 和 `moof+mdat` 分片并在关键帧对齐边界，GOP 缓存回看保留独立封装路径。检查回看后接直播、短写、晚加入及解码连续性。
- [GB/T 28181 媒体接收](../../internal/staticsources/gb28181/session.go)与 [PS 解码](../../internal/protocols/gb28181/decoder.go)复用接收缓冲。跨包 PES 在内容完整后提交，乱序队列与异步消费者不能引用已回收数据。同步检查 [UDP 乱序恢复](../../internal/protocols/udp/reorder.go)、TCP 短读、SSRC 切换和音视频轨道变化。SIP 信令与设备控制仍由独立 Demo 负责。

## 回归命令

在仓库根目录执行，使用与编译相同的 Go 工具链。

```sh
mkdir -p ./tmp
go build -o ./tmp/fusion .
go test ./internal/unit -run '^$' -bench BenchmarkAVCCFanout -benchmem -count=3
go test -race -count=1 ./internal/unit ./internal/stream ./internal/servers/rtsp \
  ./internal/protocols/rtmp ./internal/servers/rtmp ./internal/forward/rtmp \
  ./internal/servers/httpflv ./internal/servers/httpfmp4 ./internal/servers/httplive
go test -count=1 ./internal/core -run '^Test(PathManagerGOPCacheHotReload|HTTPFLV|HTTPFMP4|HEVCLegacy|APIRTSP.*)$'
```
