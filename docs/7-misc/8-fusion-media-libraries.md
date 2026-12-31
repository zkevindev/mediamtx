# Fusion 底层媒体库维护

[原生文件改动](7-fusion-media-performance.md)与[性能报告](9-fusion-rtsp-performance.md)分别记录合并注意事项和压测结果。以下按模块概括补丁，完整文件清单以检查脚本为准。

## 本地模块和上游差异

根目录 [go.mod](../../go.mod) 对指定版本做本地替换。七个目录保留对应发行版的库源文件、go.mod、go.sum、MIT 许可证和新增的回归测试，排除命令行工具、示例、脚本和上游测试素材。Go 模块缓存保持原样。原模块校验值固定在[检查脚本](../../scripts/check-media-libs.py)中。

| 上游版本                                                       | 本地改动                                                                  |
| -------------------------------------------------------------- | ------------------------------------------------------------------------- |
| [gortsplib/v5 v5.8.0](../../third_party/gortsplib/go.mod)      | RTSP 读写与会话调度、32 KiB 拉流/推流读缓冲、加权队列、RTCP、RTP 分片复用 |
| [gortmplib v1.0.7](../../third_party/gortmplib/go.mod)         | 播放响应、消息前缀复用、`writev` 分块、批量刷写、接收缓冲                 |
| [go-mp4 v1.8.0](../../third_party/go-mp4/go.mod)               | 按需构建 MP4 字段                                                         |
| [mediacommon/v2 v2.11.0](../../third_party/mediacommon/go.mod) | Annex-B 与 MPEG-TS 写入                                                   |
| [interceptor v0.1.53](../../third_party/interceptor/go.mod)    | 共享载荷 NACK 缓存、延迟 RTX 封装与重复重传                               |
| [gosrt v0.14.0](../../third_party/gosrt/go.mod)                | UDP 控制信息、零二次拷贝发送、共享定时器、环形发送队列与 Linux 批写       |
| [gohlslib/v2 v2.4.10](../../third_party/gohlslib/go.mod)       | 内存分片写出、LL-HLS 分片容量预分配、媒体播放列表缓存与 TS 存储           |

### RTSP 缓冲区所有权

服务端的普通私有单包发送路径使用 sync.Pool，每个缓冲区最多 1472 字节。序列化时仍按服务端 MaxPacketSize 限制长度。入队后独占该缓冲区，直到同步网络写入或上层批量写入的拷贝完成。序列化失败、没有 writer 或队列已满立即归还。发送失败时也归还。关闭时直接丢弃的排队闭包由 GC 回收，避免提前复用仍在队列中的数据。

共享 ServerStream 的同一包可能由多个连接引用，因此不归还到私有池。SRTP 保留独立的加密缓冲区。此改动不修改 RTP 头、RTCP 统计、队列容量与原有的慢读者处理策略。池按需增长，突发时依然可能分配内存。

[明文 TCP 播放队列](../../third_party/gortsplib/server_session_format.go)通过可选的 BindPlaybackWithPacketSize 接口为一次 PLAY 保存单独的包长上限，保留 BindPlayback 的原签名和默认上限。只在单个非关键视频 NALU 的发送函数中允许扩展到 8192 字节。小于载荷上限时直接使用原 NALU 头，其余按 FU 规则写入。保留连接私有 SSRC、连续序号、时间戳、末包标志和 RTCP 计数。普通单包池、全局 MaxPacketSize 和 UDP 发送不变。升级时运行[分片边界与短写测试](../../third_party/gortsplib/video_fragments_fusion_test.go)，覆盖连续缓冲和向量写入两条路径。

[共享视频批次](../../third_party/gortsplib/server_stream.go)只在全部相关读者都能共享同一通道的明文 TCP 交错帧时使用。序列化前按订阅该轨道的会话数设置引用计数。每个[发送队列](../../third_party/gortsplib/server_session_format.go)在写完、短写、写失败、拒绝入队或没有 writer 时释放一次。只回收最后一个引用已释放且容量不超过 32 KiB 的缓冲区。超限批次独立分配，关闭时被直接丢弃的任务随队列交给 GC。同步序列化失败且尚未入队时可直接回收。升级时核对队列是否仍保证每个回调最多执行一次，并运行[延迟读者和写失败测试](../../third_party/gortsplib/video_batch_fusion_test.go)。

[控制连接](../../third_party/gortsplib/server_conn.go)在读循环内串行处理请求，取消时中断阻塞读。HTTP 隧道转交后避免重复关闭。会话控制与异步媒体写入分开，按需启用 UDP 检查。[加权队列](../../third_party/gortsplib/pkg/ringbuffer/ringbuffer.go)初始最多 4 格，积压时按需增长，关闭后释放槽位，重置时恢复小队列。配置的包数上限不变。

[H.264](../../third_party/gortsplib/pkg/format/rtph264/decoder.go) 和 [H.265](../../third_party/gortsplib/pkg/format/rtph265/decoder.go) 解包时复用分片起始头，将第一批 NALU 的切片描述直接交给当前帧。合并后的载荷仍有独立存储，允许读者跨帧持有。H.264 FU-A 合并时已经扫描过长短起始码，未进入 Annex-B 模式时跳过第二次扫描。回归时覆盖跨包起始码、丢包、时间戳变化和旧帧保留。

### RTMP 分块和封装

[接收缓冲](../../third_party/gortmplib/pkg/rawmessage/reader.go)从 4 KiB 改为 1 KiB，影响发布、播放与客户端。大块可由 bufio 直接读入目标。升级时复测小块推流、扩展时间戳、ACK 与混合读写。

类型 0、1、2 通过 `ReadHeader` 共用接收端的 12 字节临时区，先验证消息长度，再读载荷。类型 3 复用前一个头的信息，延续已有消息时只消费扩展时间戳，新消息才推进媒体时钟。拒绝零分块大小，按分块检查 ACK。见[分块边界、交错与取消测试](../../third_party/gortmplib/pkg/rawmessage/reader_fusion_test.go)。

单块消息和不超过 64 KiB 的分块消息从首块开始直接读入独立消息体。更大的分块消息按需从 `sync.Pool` 取得 64 KiB 的临时块。完整接收后按声明长度复制到独立消息体，最后一块只复制有效字节。合并完成或收到 Abort 后清除引用并归还临时块。保留 10 MiB 消息上限。[消息读取器](../../third_party/gortmplib/pkg/message/reader.go)用 `ReadInto` 复用消息描述符，解包后清除载荷引用。各条消息的数据仍由异步消费者独立持有。见[所有权测试](../../third_party/gortmplib/pkg/message/reader_fusion_test.go)。

[Reader](../../third_party/gortmplib/reader.go) 新增可选回调，向上层提供只读 AVCC 字节。保留原有回调和时间戳处理。配置记录、独立 SEI 刷出或与后续 AU 合并时不提供源视图。见[回调与 SEI 测试](../../third_party/gortmplib/reader_avcc_fusion_test.go)。

[Writer](../../third_party/gortmplib/writer.go) 默认在初始化后启动控制消息读取协程。服务端播放可在初始化前调用 `SetReadOnWait()`，随后必须及时调用 `Wait()`。首个调用者执行原读取循环，`sync.Once` 保证并发等待只读取一次，后续调用返回相同的退出错误。两种模式都在读取结束后关闭 `Done()`。调用方负责在发送失败和连接取消时关闭套接字，避免读取永久阻塞。见[后台读取与并发等待测试](../../third_party/gortmplib/writer_wait_fusion_test.go)。

普通 Video/Audio AU 在[消息写入器](../../third_party/gortmplib/pkg/message/writer.go)的互斥锁内复用五字节前缀缓冲，媒体数据在 Write 返回前按只读方式借用，原有消息锁覆盖整个写入。分块时支持前缀被拆开，保留消息总长、时间戳压缩、扩展时间戳和 ACK 检查。配置、命令和增强消息沿用原封装并始终立即刷写。

[底层写入器](../../third_party/gortmplib/pkg/rawmessage/writer.go)先分配 1 KiB，批量消息放不下且不超过 4 KiB 时扩到 4 KiB。保持原有刷写门槛，透传 [bytecounter.Writer.WriteBuffers](../../third_party/gortmplib/pkg/bytecounter/writer.go)。明文 TCP 上超过 4 KiB 的块直接将缓冲音频、块头、前缀与载荷通过 `net.Buffers`（`writev`）零拷贝写出；TLS 等不支持 `writev` 的连接仍借用 32 KiB 临时缓冲合并写出。服务端连接支持关闭媒体 AU 自动刷写并由上层排空队列后显式 `Flush()`，移除 replace 后自动回退为逐消息刷写。

写入器按 RTMP 分块流 ID 保存独立的头压缩状态。常见的控制、命令、音频和视频通道直接索引八个指针槽，首次写入对应 ID 时才分配状态。ID 从 8 起使用按需创建的映射。普通消息和带独立载荷的消息共用查询逻辑，仍由原写锁保护，初始化时清空两组状态。见[交错写入与通道边界测试](../../third_party/gortmplib/pkg/rawmessage/writer_stream_fusion_test.go)。升级时可用 `go test -run '^$' -bench '^BenchmarkFusionPlayback$' -benchmem -count=6 github.com/bluenviron/gortmplib/pkg/message` 对照封装开销。

单块写入在锁内复用最多四个切片描述符。已有缓冲空间足够时，将块头和消息前缀追加到待发送的音频后，与视频载荷一起交给 `writev`。空间不足时分开传递。写入可能移动 `net.Buffers` 的起始位置，必须在成功和失败后都清空原始描述符，避免持有上一帧。见[逐字节对照及写入微基准](../../third_party/gortmplib/pkg/message/vector_fusion_test.go)。基准使用预建音视频消息与计数写入器，未计入套接字、采集或读者调度。

同一帧跨越多个 RTMP 分块时，明文 TCP 可将待发音频、首块头、前缀、分块载荷和重复的类型 3 续块头放入同一组写向量。临时向量从池中借用，每批最多 34 个切片，超出后继续分批发送。保持协商块大小、扩展时间戳和帧顺序，无需等待下一帧。启用逐块 ACK 检查、块大小低于 4 KiB、前缀占满首块或底层连接不支持向量写入时沿用原路径。

升级时以单块、跨块和超过向量上限的帧对比实际字节。分别检查时间戳回退、扩展时间戳、关闭连接时的写错误和已交付帧的所有权。评估大帧收益时同时记录码率、跨块帧比例和接收帧间隔。

### MP4 字段初始化

根模块以 replace 固定 github.com/abema/go-mp4 v1.8.0。[注册表](../../third_party/go-mp4/mp4.go)保留原有的版本与上下文选择规则。每项定义通过指针共享 sync.Once，首次[读写](../../third_party/go-mp4/marshaller.go)或[字符串化](../../third_party/go-mp4/string.go)时才构建反射字段。QuickTime 元数据的通用 Item 也按需初始化。首次处理某种盒子需要承担对应解析开销。[并发测试](../../third_party/go-mp4/lazy_fusion_test.go)验证字段复用和 ftyp 的字节级往返。升级时检查新出现的字段读取路径和动态注册逻辑。

### WebRTC 与 SRT

- gortsplib v5.8.0 的 [H.264](../../third_party/gortsplib/pkg/format/rtph264/encoder.go) 和 [H.265](../../third_party/gortsplib/pkg/format/rtph265/encoder.go) 增加 `EncodeBorrowed`。仅供同步消费者使用。大于等于载荷上限的单 NALU 可以复用分片存储，最多保留 32 个包和 32 KiB 载荷。下一次借用会覆盖旧内容。异步发送继续调用 Encode。WebRTC 通过可选接口调用，移除 replace 后自动使用普通编码器。升级 Pion 时须验证其同步写入结束后的数据所有权，特别是 NACK 应答器继续复制包头与载荷。
- 根模块新增 github.com/bluenviron/mediacommon/v2 v2.11.0 的本地替换。[Annex-B 编码](../../third_party/mediacommon/pkg/codecs/h264/annexb.go)支持写入调用者提供的非重叠缓冲区。[MPEG-TS Writer](../../third_party/mediacommon/pkg/formats/mpegts/writer.go)在同步复用器返回后复用缓冲，每个 Writer 最多保留 32 KiB。超限帧临时分配，不替换已有小缓冲。H.264、H.265 共用该路径，其他直接使用这套 Writer 的输出也会受益。升级 go-astits 时复核 WriteData 返回后是否仍引用 PES 数据。
- 第二十轮检查脚本核验四份快照。新增测试核对 RTP 序号回绕、分片边界、扩展头清理、普通编码器与借用编码器的完整线格式、缓冲容量上限及两种视频的 MPEG-TS 字节一致性。

### SRT 与 WebRTC 重传

- github.com/datarhei/gosrt v0.14.0 的 [Write](../../third_party/gosrt/connection.go) 按协商后的有效载荷大小切片，保留 v4 的 188 字节对齐与 FEC 预留。`newSRTConn` 创建的连接直接推入发送队列，省去每连接 `writeQueueReader` 协程切换；[listener](../../third_party/gosrt/listen.go) 使用单一 10 ms 共享定时器驱动所有服务端连接（客户端拨号仍保持独立定时器），收包对端地址直接比对 `UDPAddr` 避免每包 `ResolveUDPAddr`，关闭日志主题时跳过 dump 闭包分配。
- [包存储](../../third_party/gosrt/packet/packet.go)在池化切片前预留 16 字节 SRT 包头，发送时通过 `MarshalBytes` 原地写头，省去 `listener.send` 的二次拷贝；[发送拥塞控制](../../third_party/gosrt/congestion/live/send.go)用环形队列替换 `container/list` 和每次 `Tick`/`ACK` 的临时切片分配。
- [UDP 收发](../../third_party/gosrt/packet_conn.go)在绑定单一单播 IP 时由内核选择已绑定的源地址。通配监听仍从每个数据报读取目的地址。Linux 和 macOS 的标准 UDP 套接字复用最近一个源 IP 的控制信息，通过 WriteMsgUDP 指定回包地址，失败后仍尝试普通写入；Linux 下在单次共享 tick 内额外通过 `WriteBatch`（`sendmmsg`）批量发送最多 64 个数据包。该缓存只用于发送，依赖 listener.send 的 sndMutex 串行保护。升级时检查所有写入调用方是否持锁。其他套接字保留 x/net 的路径。[回归用例](../../third_party/gosrt/fusion_test.go)覆盖分片、队列拒绝、地址切换及回包。
- github.com/pion/interceptor v0.1.53 的默认 [NACK 缓存](../../third_party/interceptor/internal/rtpbuffer/packet_factory.go)仍复制包头和媒体载荷，保留上游 1024 包历史与 `DisableCopy` 语义；按包含 RTX 原序号的长度选用 512、1200 或 1462 字节的池。新增 `ResponderInterceptorFactory.UseSharedPayloads()` 可选路径：克隆池化 `rtp.Header`（复用 `Extensions`/`CSRC` 切片）并直接引用上层不可变载荷切片，仅在真正触发重传时于 [responder_interceptor.go](../../third_party/interceptor/pkg/nack/responder_interceptor.go) 延迟封装 2 字节 RTX 原序号。移除 replace 后通过可选接口回退为标准拷贝工厂。[回归用例](../../third_party/interceptor/internal/rtpbuffer/packet_fusion_test.go)覆盖分档边界、原始数据被改写、序号回绕和窗口淘汰。

[重传间隔](../../third_party/interceptor/internal/rtpbuffer/retainable_packet.go)按包记录。首次重传和第一次重试沿用原规则。成功发送两次后，后续间隔下限依次为 50、100、200 ms，始终取与原 RTT 规则中较大的值。写入失败不增加次数。该策略适用于 NACK 应答器，持续丢包时可能推迟后续补发。

### HLS 内存切片

根模块固定 github.com/bluenviron/gohlslib/v2 v2.4.10，修改四个文件。回退替换后仍可使用原生 HLS 会话计数优化。

- [内存读者](../../third_party/gohlslib/pkg/storage/ram_file_reader.go)实现 io.WriterTo。io.NopCloser 保留该接口，io.Copy 可将已完成切片的各部分直接写入同步 HTTP writer。每个读者独立推进游标，短写返回 io.ErrShortWrite，写入部分数据后出错时保留实际进度。仅使用已 Finalize 的不可变数据，存储和读者都不回收在途缓冲。适用于内存中的完整 TS 或 MP4 分片。升级时核对存储删除、切片不可变性、HTTP 写入器的引用周期及计数。
- [LL-HLS 分片封装](../../third_party/gohlslib/muxer_part.go)在 `finalize` 写入内存缓冲前按样本长度精确预估容量并调用 `Grow`，消除 `seekablebuffer.Buffer` 倍增扩容带来的尾部常驻内存空洞。
- [媒体播放列表](../../third_party/gohlslib/muxer_stream.go)在持有 muxer 锁期间按分段/分片状态快照与过滤后查询参数缓存序列化后的 M3U8 字节（上限 16 项），同时为纯 `_HLS_*` 查询提供零分配过滤快速路径；任何分片轮换、分段轮换或目标时长变化均自动失效缓存。
- [切片轮换](../../third_party/gohlslib/muxer_stream.go)把上一片实际长度传给 [MPEG-TS 初始化](../../third_party/gohlslib/muxer_segment_mpegts.go)。首块参考上一片大小，最低 64 KiB，最高 1 MiB，并受配置上限约束。写满后追加独立的 64 KiB 块，避免整片扩容复制。所有块在 Finalize 后一起只读，移除切片不回收在途读取的数据。磁盘双写器仍使用原写入路径。切片时长、保留数量及超限判定均不变。
- [短写与续读测试](../../third_party/gohlslib/pkg/storage/ram_file_reader_fusion_test.go)、[播放列表缓存测试](../../third_party/gohlslib/muxer_stream_fusion_test.go)和[容量测试](../../third_party/gohlslib/muxer_segment_mpegts_fusion_test.go)随 make test-internal 执行。检查脚本另在临时副本运行上游 TestMuxer、TestStorage 系列。

## 构建与验证

直接从仓库根目录构建即可。Docker 的 [binaries.mk](../../scripts/binaries.mk)、[test.mk](../../scripts/test.mk) 和 [test-e2e.mk](../../scripts/test-e2e.mk) 在 go mod download 前复制 third_party。新增的嵌套模块不在根目录 ./... 的测试范围内，make test-internal 已显式加入相关包。

```sh
go mod tidy -diff
go build -tags nomsgpack -o /tmp/mediamtx-fusion .
go test -race github.com/bluenviron/gohlslib/v2 github.com/bluenviron/gohlslib/v2/pkg/storage
go test -race github.com/datarhei/gosrt github.com/pion/interceptor/internal/rtpbuffer
go test -race github.com/bluenviron/mediacommon/v2/pkg/codecs/h264 github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts
go test -race github.com/abema/go-mp4 github.com/bluenviron/gortsplib/v5 github.com/bluenviron/gortsplib/v5/pkg/ringbuffer github.com/bluenviron/gortsplib/v5/pkg/rtpsender github.com/bluenviron/gortmplib/pkg/message
go test -race ./internal/stream ./internal/servers/rtsp ./internal/servers/rtmp ./internal/protocols/rtmp
python3 scripts/check-media-libs.py
python3 scripts/check-media-libs.py --diff > /tmp/fusion-media.patch
python3 scripts/check-media-libs.py --test
```

检查脚本在根模块外取得指定上游版本，校验 Go 模块内容哈希、实际替换路径、生产文件集合及差异清单。首次运行可能需要下载依赖。--diff 仅输出生产代码差异。--test 通过临时 Go overlay 引入上游测试，运行 RTMP 消息与分块测试、RTSP 播放、暂停、RTCP 发送器、环形队列、H.264 与 H.265 RTP 编解码和隧道用例。MP4 和 mediacommon 的 H.264、MPEG-TS 上游包测试会在临时目录加载配套的 testdata。gosrt 根包、Pion 的 rtpbuffer 与 nack 同样使用临时副本运行上游测试。gosrt 的 TestEncryptionRetransmit 会在启动后并发改写测试钩子，原版也触发竞态检测，因此仅此用例另跑普通测试。没有覆盖所有客户端和服务端功能。

[私有队列测试](../../third_party/gortsplib/session_packet_fusion_test.go) 覆盖源包复用、包长上限、无 writer、队列满和异步写失败。[分块测试](../../third_party/gortmplib/pkg/message/fusion_test.go) 覆盖 1 到 65536 字节的七种块大小、负合成时间偏移、扩展时间戳、同一 AU 的并发读取与写失败。另用独立程序分别对原版和本地库序列化相同消息，七组字节长度与 SHA-256 全部一致。

本机 macOS 上游测试遍历全部网卡加入组播组时，明文、加密和 RTCP 三个子用例报 `setsockopt: can't assign requested address`。未修改的 v5.8.0 在同一环境复现相同错误。其余所选用例在 macOS 通过竞态检查，完整的所选 RTSP 用例在 Linux arm64 容器中通过，含三个组播用例。容器运行交叉编译的测试程序，未启用竞态检查。

## 升级与回退

1. 升级前导出差异，确认上游是否已有等效实现。由于 replace 绑定精确版本，改动 require 版本可能绕过本地补丁。运行检查脚本核实实际选中的模块。
2. 若仍需维护分支，从新模块同步生产文件和许可证，保留本地测试。审查差异并按新版本重新应用，更新 go.mod 与检查脚本的版本、哈希和文件清单。特别检查异步写入完成点、最大包长、加密、分块头和 ACK 语义。
3. 单项回退可在临时 modfile 中执行下列命令，保留主仓库的兼容路径。永久移除时同步清理对应快照、检查脚本和测试入口。七项都移除后再移除 Docker 对 third_party 的复制。

```sh
mkdir -p tmp
cp go.mod tmp/upstream.mod
cp go.sum tmp/upstream.sum
go mod edit -modfile=tmp/upstream.mod -dropreplace=github.com/bluenviron/gortsplib/v5@v5.8.0
go mod edit -modfile=tmp/upstream.mod -dropreplace=github.com/bluenviron/gortmplib@v1.0.7
go mod edit -modfile=tmp/upstream.mod -dropreplace=github.com/bluenviron/gohlslib/v2@v2.4.10
go mod edit -modfile=tmp/upstream.mod -dropreplace=github.com/datarhei/gosrt@v0.14.0
go mod edit -modfile=tmp/upstream.mod -dropreplace=github.com/pion/interceptor@v0.1.53
go mod edit -modfile=tmp/upstream.mod -dropreplace=github.com/abema/go-mp4@v1.8.0
go mod edit -modfile=tmp/upstream.mod -dropreplace=github.com/bluenviron/mediacommon/v2@v2.11.0
go mod tidy -modfile=tmp/upstream.mod
go build -modfile=tmp/upstream.mod -o tmp/fusion-with-upstream-libs .
```
