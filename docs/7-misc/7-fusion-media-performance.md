# Fusion 媒体分发改动与上游同步

本记录覆盖从 Fusion `8eb9dbaf` 开始的优化。原生文件以 MediaMTX `d916c88a` 为参照。性能数据统一见[完整性能报告](9-fusion-rtsp-performance.md)。依赖版本、补丁导出和回退见[底层库维护](8-fusion-media-libraries.md)。

## 原生 MediaMTX 文件改动

| 合并位置                                                                                                                                                                                                                                                                                                  | 必须保留的行为与回归重点                                                                                                                                                                                                                                                                                                                                                                                                                    |
| --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [RTSP 服务](../../internal/servers/rtsp/server.go)、[连接](../../internal/servers/rtsp/conn.go)、[会话](../../internal/servers/rtsp/session.go)                                                                                                                                                           | 明文 TCP 的 PLAY 通过 SSRC 与载荷类型识别视频。按帧合并交织写入，保持控制消息、音频和 RTCP 顺序。隧道、加密和 UDP 保留独立路径。检查 PAUSE、续播、TEARDOWN、写失败和慢读者。                                                                                                                                                                                                                                                                |
| [RTSP 收流](../../internal/protocols/rtsp/to_stream.go)、[RTP 解码](../../internal/stream/rtp_decoder.go)、[分发](../../internal/stream/sub_stream_format.go)                                                                                                                                             | 复用满足条件的视频包与分片。只借用生命周期明确的缓冲，异步保留前取得所有权。透传末片携带完整 AU 时，不可把末片当作完整 RTP 包组。超大包和不支持的格式仍重新分包。                                                                                                                                                                                                                                                                           |
| [流](../../internal/stream/stream.go)、[读者](../../internal/stream/reader.go)、[格式](../../internal/stream/stream_format.go)、[媒体单元](../../internal/unit/unit.go)                                                                                                                                   | 注册时固定回调。前两种格式直接保存，更多格式才分配映射。按接收能力共享只读投递项，保留单读者的队列上限、丢弃计数和时间轴。支持 `Flush` 排空队列后批量刷写；存在非 RTSP 读者时在流层共享 H.264/H.265 关键帧标记与 DTS，避免各读者重复解析切片头。只在所有读者兼容时推迟视频分片，普通 RTP 读者加入后恢复分包。                                                                                                                               |
| [RTMP](../../internal/protocols/rtmp/from_stream.go)、[RTP 编码](../../internal/stream/rtp_encoder.go)                                                                                                                                                                                                    | 单视频轨 AVC 复用长度前缀帧与共享元数据；连接级复用消息结构、按 500ms 降频刷新写超时，有视频轨时音频搭便车随下一视频帧 `writev` 一并刷出（60ms 兜底）。私有 RTSP 播放保持独立 SSRC 与序列号。检查时间偏移正负值、增强 RTMP、纯音频流和 HEVC。                                                                                                                                                                                               |
| [HLS 会话](../../internal/servers/hls/session.go)、[封装器](../../internal/servers/hls/muxer_instance.go)                                                                                                                                                                                                 | 按共享封装器订阅的轨道登记人数，移除每会话的空回调队列与消费协程。路径媒体量按人数和 RTP 字节累计，HTTP 实发独立计数。保留鉴权、钩子、尾片请求、CDN 退出和超时，防止重复注销。                                                                                                                                                                                                                                                              |
| [WebRTC 协商](../../internal/protocols/webrtc/peer_connection.go)、[发流](../../internal/protocols/webrtc/from_stream.go)、[出向轨道](../../internal/protocols/webrtc/outbound_track.go)、[SRT](../../internal/servers/srt/conn.go)                                                                       | H.264/H.265 读者通过 [WebRTC 共享分片](../../internal/unit/webrtc_rtp.go) 共享不可变 RTP 载荷与 SEI 过滤结果；WHEP 复用共享 DTLS 证书，跳过入向 NACK 生成器与 TWCC 接收循环，启用 256 包共享载荷 NACK 缓存（重传时延迟封装 RTX），帧内复用 `abs-capture-time`。SRT 活流默认共用 [流级 MPEG-TS 复用器](../../internal/servers/srt/shared_muxer.go)，GOP 缓存与抓包路径保留独立封装。检查主动发送、WHEP、混合读者、NACK 与 SRT 晚加入关键帧。 |
| [路径配置](../../internal/conf/path.go)、[路径管理](../../internal/core/path_manager.go)、[API](../../api/openapi.yaml)                                                                                                                                                                                   | 新增可选的 `gopCacheMaxGroups`，默认 0，原时长和字节限制仍有效。保持配置、热更新、控制台和 API 一致。调整限制不应断开发布端。                                                                                                                                                                                                                                                                                                               |
| [抓包](../../internal/packetdumper/pcapng.go)、[计数](../../internal/counterdumper/dumper.go)、[错误汇总](../../internal/errordumper/dumper.go)                                                                                                                                                           | 仅编码抓包器需要的 PCAPNG 与合成帧，保留测试端独立解析和校验和检查。汇总器按需工作，检查并发关闭、重复停止和计数清理。                                                                                                                                                                                                                                                                                                                      |
| [配置](../../internal/conf/conf.go)、[日志](../../internal/logger/logger.go)、[HTTP 日志](../../internal/protocols/httpp/handler_logger.go)、[录制](../../internal/recorder/format_fmp4_part.go)、[升级](../../internal/upgrade/upgrade.go)、[音频转码](../../internal/protocols/audiotranscode/audio.go) | 按需编译正则和初始化类型，固定终端颜色，直接调用音频编解码器。`logger.Logger` 暴露原子级别检查，HTTP 服务端与 `LoggerTransport` 在非 Debug 级别跳过请求/响应 dump 构造并支持热重载即时恢复。fMP4 录制启用 `AVCCVideo` 复用共享 `u.AVCC(0)` 并以 `sync.Pool` 复用分片缓冲（单块上限 4 MiB）。通过 HTTP 读取 Git 引用并比较正式 v1.x.y 标签。发布构建启用 `nomsgpack`，HTTP 接口未使用 Gin 的 MessagePack。                                   |

### 多源 RTSP 分片复用

[视频分片](../../internal/stream/video_fragments.go)和[输入分发](../../internal/stream/sub_stream_format.go)在 H.264 非 IDR 单切片、H.265 非 IRAP 单切片达到分片阈值时，先确认全部订阅者都能消费完整帧或延迟分片。共享 RTSP 仍需发送时，同步调用编码器的 `EncodeBorrowed`，在本次写入完成前序列化。异步读者和 GOP 缓存只接收原始 NALU 与分片描述。需要原始 RTP 的读者加入后，恢复普通编码。共享 RTSP 的关键帧、多 NALU 和未提供借用接口的编码器沿用普通发送路径。

合并上游时检查两件事。编码器实际分片和空闲时预留序号只能执行其一，后续帧的序号和字节统计必须连续。共享发送和逐包回退都必须在返回前复制所需数据，不能将临时包头或载荷交给异步队列。见[分片对照测试](../../internal/stream/video_borrow_test.go)和[共享发送缓冲区约定](8-fusion-media-libraries.md#rtsp-缓冲区所有权)。

### RTMP 输入保留 AVCC

[RTMP 输入映射](../../internal/protocols/rtmp/to_stream.go)通过可选接口取得 H.264 和 H.265 原始 AVCC，通过 [Unit 的 AVCC 视图](../../internal/unit/avcc.go)提供给 RTMP、HTTP-FLV 和 HTTP-fMP4 读者。即使帧内同时含有 SEI 和视频切片，也只需逐项检查四字节长度前缀、载荷起始地址及总长度。过滤、重排、合并独立 SEI 或补充参数集后无法完整匹配时，回退到重新封装。见[源数据匹配测试](../../internal/unit/avcc_test.go)。使用上游 gortmplib 时，旧回调只提供 NALU，保持普通封装路径。

[流分发](../../internal/stream/sub_stream_format.go)处理多 NALU 帧时，若没有共享 RTSP、RTSPS、GOP 缓存，且所有订阅者都只要 AVCC，可跳过 RTP 实体包。只对非 RTP、非 PS 输入生效。[分片计算](../../internal/stream/video_fragments.go)按编码器的聚合与分片规则计算包数和字节数，预留序号。WebRTC 仍从 RTP 读取时间戳，单独标记 `FrameVideo` 不能进入此路径。升级编码器时对照[边界、序号回绕测试](../../internal/stream/video_borrow_test.go)及[读者切换测试](../../internal/stream/frame_video_test.go)。

[RTMP 输出](../../internal/protocols/rtmp/from_stream.go)为普通服务端的单 AAC 轨道复用一条消息。每次同步写入返回后清空 AU 引用。增强模式、多轨及自定义连接继续调用库的轨道映射逻辑。音频时间戳和网络写超时保持不变。

升级时检查发布端提供的字节在异步读者完成前是否保持不变。分别用 H.264、H.265 推 RTMP，再从 RTMP、RTSP、HTTP-FLV 和 HTTP-fMP4 拉取，从首个关键帧开始比对连续解码帧。默认未开启 GOP 缓存时，RTSP 中途加入可能先收到依赖早先参考帧的视频。验证从第一个输出帧开始的完整性时，另用开启 GOP 缓存的配置复测。

### RTMP 直播音频与视频合并入队

[RTMP 输出](../../internal/protocols/rtmp/from_stream.go)在连接支持手动刷写时请求合并一条视频轨和一条 AAC 轨。[流分发](../../internal/stream/sub_stream_format.go)为选择同一对轨道的读者共享[待发送批次](../../internal/stream/audio_video_batch.go)。首个音频单元启动 60 毫秒定时器，遇到完整视频帧、累计四个单元或定时器到期时入队，以最先发生者为准。视频不等待音频，视频暂停后也无需新包触发剩余音频。定时器只负责入队，网络写入仍在各自的读者协程里执行。60 毫秒为等待合并的时间预算，调度、排队和网络发送所用时间另计。

[读者](../../internal/stream/reader.go)通过本地 gortsplib 已有的 `PushWeighted` 按单元数占用队列，逐项执行原回调并统计出站字节。空间不足时按原顺序逐项尝试，单独统计丢帧。中途加入的读者跳过本批次已收到的音频，保持 GOP 快照与直播的边界。最后一个读者[退出](../../internal/stream/stream.go)时停止定时器并释放未发批次。

纯音频、非 AAC、额外轨道、转码、队列不足八个单元或缺少加权队列接口时保留原路径。未选择合并的输出继续独立收到每个单元。升级后运行[定时、晚加入和背压测试](../../internal/stream/audio_video_batch_test.go)，并用普通播放和 GOP 回看校验 AAC 顺序和视频连续性。

### RTSP/TCP 多人播放的音视频合并

[RTSP 播放](../../internal/servers/rtsp/keyframe.go)仅在启用 GOP 缓存、绑定明文 TCP 的 PLAY 写队列时申请合并。[分发层](../../internal/stream/audio_video_batch.go)按轨道和输出格式分别维护待发批次。RTSP 使用 RTP 包和分片描述，RTMP 使用 AVCC，二者的队列、定时器和读者列表互相独立。纯音频、转码和多余轨道沿用原路径。

同一对轨道有多个符合条件的 RTSP 读者时，首个 AAC 单元最多等待 25 毫秒。收到完整视频、累计四个单元或定时器到期即入队。视频和单人播放不主动等待，已有批次会按顺序发完。定时预算不包括线程调度、排队和套接字写入。

[读者队列](../../internal/stream/reader.go)按实际 RTP 包数计权，包括还没生成包头的分片。批次超过队列容量、剩余空间不足或读者刚加入时，按顺序逐项尝试，保留原丢帧计数和快照边界。升级后运行 [TestPlaybackAudioBatch](../../internal/stream/audio_video_batch_test.go)，再检查混合订阅的首个关键帧、AAC 顺序和慢连接退出。

### RTSP/TCP 按播放连接调整 RTP 包长

[播放逻辑](../../internal/servers/rtsp/keyframe.go)读取单个 [rtpPacketSize 参数](../2-features/30-gop-cache.md)。路径需启用 GOP 缓存，传输需支持明文 TCP 私有播放队列。缺省、重复、超出 1500 至 8192 字节范围、解析失败或底层库没有对应接口时，沿用原分包方式。包长包含 12 字节 RTP 头，不含 4 字节交错帧头。

仅当关键帧已经发出，且视频为完整的单个 H.264 非 IDR 切片或 H.265 非 IRAP 切片时，播放连接可以使用更大的包。缓存回放和直播共用同一条私有序号序列，按实际发出的包数递增。共享队列仍按原始分片数保守计权。其他播放连接、音频、参数集、关键帧和多 NALU 帧保持原行为。

升级时运行[回放与暂停恢复测试](../../internal/servers/rtsp/gop_cache_test.go)，并用带参数与不带参数的播放器同时拉同一个源。在相同并发下检查服务端和拉流端的 CPU、逐路帧数与首帧时间。部分客户端或代理对交错帧有固定长度限制，仅为确认兼容的客户端启用。

### RTMP 连接退出与写入缓冲

[RTMP 连接](../../internal/servers/rtmp/conn.go)在连接协程里完成握手和推拉流。用 `context.AfterFunc` 在取消时关闭套接字，中断握手和推流读取。鉴权到期由定时器触发并保留退出原因。连接结束时停止定时器，以 `sync.Once` 协调主动关闭和取消回调。

RTMP 拉流时，[连接协程](../../internal/servers/rtmp/conn.go)调用 `Wait()` 直接读取控制消息。每个播放器仍有独立的媒体发送协程，慢连接不会阻塞其他读者。与单独启动控制消息读取协程的版本相比，每个播放连接减少一个协程。对外转推和未实现 [SetReadOnWait](../../third_party/gortmplib/writer.go) 的上游库沿用后台读取。

[读者](../../internal/stream/reader.go)在历史回放、直播回调或刷写失败时先调用 `OnWorkerError` 取消连接，再向错误通道发送原始错误。回调不可同步移除读者，否则会等待自身退出。连接取消或鉴权到期时，关闭套接字会中断控制读取。对端先断开时，也要在移除读者前关闭套接字，以解除可能阻塞的媒体写入。正常移除时关闭队列无需再次取消连接。

[RTMP 输出](../../internal/protocols/rtmp/from_stream.go)在每次写入和刷写前用单调时钟检查是否需要更新写截止时间。更新间隔取 500 毫秒与 `writeTimeout` 一半中的较小值。旧实现固定使用 500 毫秒，当超时配置更短时，即便连接健康也可能沿用过期时间。默认 10 秒配置保留原有更新频率。只有依赖写端音频合并计时的输出才记录上次刷写时刻。升级时运行[短超时及默认超时测试](../../internal/protocols/rtmp/write_deadline_test.go)，并验证暂停读取的播放器能超时退出，其他播放器仍持续收流。

合并上游后运行[读者错误通知测试](../../internal/stream/reader_worker_test.go)、[握手中断测试](../../internal/servers/rtmp/conn_lifecycle_test.go)及[服务端到期和播放测试](../../internal/servers/rtmp/server_test.go)。移除本地替换时确认上游 `Wait()` 能在套接字关闭后返回。

复测时将服务端和推拉流端绑定到不同物理核。分别记录协程数、RSS、CPU、每秒写入次数、首帧延迟和实际解码结果。另在播放器集体断开后检查订阅数和协程数是否回到基线。

## Fusion 扩展和生命周期

- [历史缓存](../../internal/stream/gop_cache.go)在下一个关键帧到达时[封存](../../internal/stream/gop_cache_seal.go)上一组。启用单 GOP 时，累计到 128 KiB 后在完整视频帧处封存当前片段，避免一直保留逐帧分配的堆内存。该阈值按缓存字节计数触发，单帧可以超过阈值。封存块和未封存的尾部仍属于同一个 GOP，时长、容量、回放节流和淘汰按原逻辑处理。Unix 使用匿名映射，失败时及其他平台使用 Go 切片。快照与缓存分别持有引用，最后一次释放后才能回收。[分发层](../../internal/stream/sub_stream_format.go)先计算视频 DTS 和随机访问标记，封存时一并保存。恢复到堆上的副本可通过弱引用复用。运行 [TestSingleGOPBlocks](../../internal/stream/gop_storage_test.go) 检查从单组切换到多组后，已持有的快照仍能完整回放。回退时一起检查读者退出、历史排队失败和缓存热更新。
- [批量发送](../../internal/servers/rtsp/batch_conn.go)与底层库配合，绑定会话写任务时先排入历史，再接直播。注册期间持流锁，不允许同步回调写网络。队列按包数计权，不能让一个慢客户端阻塞发布者。
- [共享 AVCC](../../internal/unit/avcc.go)用于 [HTTP-FLV](../../internal/servers/httpflv/muxer.go)、[HTTP-fMP4](../../internal/servers/httpfmp4/muxer.go)、[fMP4 录制](../../internal/recorder/format_fmp4.go)和 RTMP。重复利用只读编码结果，分别处理参数集和连接错误。HTTP-FLV 活流合并小包与视频前音频缓冲并按批刷写；HTTP-fMP4 活流默认通过[共享分片中心](../../internal/servers/httpfmp4/shared.go)单次生成 `init` 和 `moof+mdat` 分片并在关键帧对齐边界，慢观众丢包后自动等待新关键帧并补发最新 `init`，异常退出时立即摘除死实例；GOP 缓存回看保留独立封装路径。检查回看后接直播、短写、晚加入及解码连续性。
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
