# 国标与车载媒体测试清单

联调时分别检查控制应答、媒体到达和实际播放。收到 SIP 200 或 JT/T 808 通用应答，只能说明设备回复了指令。`online` 为真时也可能只有音频在传输。判断视频是否恢复，应在同一会话 ID 下检查 `waitingKeyFrame`、`skippedVideoFrames` 和路径的 `inboundVideoFrames`，再用播放器解码。

## 本机可以复现的场景

下表使用回环套接字、合成数据和模拟终端。各项依赖见[国标联调说明](gb28181/README.md)与[车载联调说明](jt808/README.md)。WuSim 需要另行提供 JAR。

| 场景              | 验证内容                                                                                                                                                 | 用例                                                                                                                                                          |
| ----------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 国标 Dashboard    | 本机四路合成图案与一路空闲收流，检查在线及离线诊断、级联 RTCP 回报和 HTTP-FLV 四画面                                                                     | [截图与复测方法](../docs/2-features/32-dashboard.md#gb28181-test-screenshots)                                                                                 |
| GB/T 28181 解复用 | UDP、被动 TCP 分别测试独占与共享端口，另测主动 TCP。连续序号内插入损坏视频或截断 PS。验证同一 RTP 包内关键帧和损坏位置的先后关系、丢包计数及恢复后的帧数 | [核心收流测试](../internal/core/gb28181_reorder_test.go)、[音频连续性与参数集](../internal/staticsources/gb28181/session_test.go)                             |
| 弱网与换端口      | 两个进程、两路 SSRC，注入乱序、连续 50% 丢包、迟到包。独立测试旧发送端超时前拒绝新端口，超时后复用原 ID 和端口，JT 对讲跟随新端口                        | [跨进程级联](gb28181/resilience_test.py)、[国标换端口](../internal/core/gb28181_peer_test.go)、[车载换端口](../internal/core/jt1078_test.go)                  |
| 国标级联与切流    | 同端口不同 SSRC、源端和级联端实际解码，切换编码、分辨率和音频轨道，核对关键帧请求和媒体恢复                                                              | [级联](gb28181/smoke_test.py)、[切流](gb28181/avchange_test.py)                                                                                               |
| 国标回放与对讲    | 录像检索、暂停保活、恢复、结束与清理，模拟设备接收下行 G.711                                                                                             | [控制测试](gb28181/controls_test.py)                                                                                                                          |
| GB 35114 实验     | 模拟信令、在线和离线签名组检查、已知 SM4-OFB 合成向量解密比对、加密 PS 逐字节透传和留样。实际解码使用明文 H.264/AAC                                      | [实验说明](gb28181/GB35114.md)、[合成用例](gb28181/gb35114_test.py)                                                                                           |
| JT/T 1078 UDP     | 序号回绕、首片乱序、重复、丢包、音视频分片各自中断、损坏视频、下一关键帧恢复、H.265/AAC 解码和对讲                                                       | [补充终端](jt808/udp_test.py)                                                                                                                                 |
| JT/T 1078 TCP     | 回绕时重复首片和尾片、序号缺口、时间戳高位不同、断线重用原序号和会话，切流前后分别通过 RTSP 解码                                                         | [核心收流测试](../internal/core/jt1078_test.go)、[补充终端](jt808/recovery_test.py)                                                                           |
| JT/T 808          | WuSim 模拟 2011、2013、2019 版终端，检查注册、定位、分包抓拍、多通道、直播与回放并行、定位播放、倍速、广播及对讲。文件上传由补充终端验证                 | [WuSim](jt808/wusim_test.py)、[回环 FTP](jt808/upload_test.py)                                                                                                |
| 车载序号与过载    | TCP、UDP 分别检查独立音视频编号和混合透明数据。验证 TCP 连接内序号回退、两路独立 UDP 超时、队列溢出后恢复                                                | [模拟终端](jt808/udp_test.py)、[TCP 序号](../internal/protocols/tcp/sequence_test.go)、[队列和定时器](../internal/staticsources/jt1078/packet_stream_test.go) |
| 混合并发          | 同一媒体进程同时接收国标 PS 和多路车载流，核对每路包数和 Prometheus 指标、共享端口计数、重连及关流后的资源与指标回收                                     | [并发测试](protocol_stress_test.py)                                                                                                                           |

## 复测收流和性能

从仓库根目录运行。首次编译前先执行 `go generate ./...`。

```sh
go test -race ./internal/protocols/{tcp,udp,gb28181,jt1078} ./internal/staticsources/{gb28181,jt1078} ./internal/metrics
go test -race ./internal/core -run '^Test(GB28181|DashboardGB28181|JT1078)' -count=1
go test ./internal/protocols/tcp -run '^$' -bench '^BenchmarkSequence$' -benchmem -cpu 1 -benchtime 250ms -count 3
python3 -Bu demo/gb28181/reorder_bench.py
python3 -Bu demo/gb28181/resilience_test.py
python3 -Bu demo/protocol_stress_test.py --terminals 128 --rounds 2 --seconds 110 --profile
```

TCP 微基准每次处理一个包，使用 32 位 RTP 时间戳。`DelayedCopy` 在每三个顺序包后重复第一个包。基准核对重复和丢包判定，不包含套接字、解复用或解码。UDP 微基准与四路转推的计时方法见[乱序性能测试](gb28181/REORDER.md)。

## 如何解释结果

混合压测使用 128 路 G.711 车载音频和 1 路合成国标 PS。可用 `--profile` 在关流后检查接收协程，结合堆、路径、会话和监控指标判断清理是否完成。多轮回环测试不能证明没有长期内存泄漏，也不能给出高清视频的容量上限。

## 尚需验证的边界

- **网络与负载**。UDP 等待上限为 80 毫秒或 64 个序号间隔。跨机抖动、蜂窝网络切换、真实 NAT 地址变化和多小时满载运行仍需实测。换端口用例使用不同的本地 UDP 套接字。
- **设备差异**。JT/T 1078 序号策略由平台显式指定，详见[收流设置](../docs/3-publish/24-jt1078.md#packet-numbering)。TCP 用连续回退的包确认窗口外的重启。真实设备的复位、透明数据编号和时间戳行为还需与厂商样本核对。
- **画面质量**。语法合法但图像内容受损的帧需要实际解码才能判断。还需真机验证请求关键帧的响应时间、跨厂商切流和播放器重连。
- **平台与安全互通**。跨进程测试运行两个 MediaMTX 实例。多厂商平台互通、上级平台注册和目录共享仍需外部平台。GB 35114 实验工具只核对符合实验布局的签名组和已知测试向量，尚未验证真实设备的逐帧验签、密钥协商、解密或 SVAC 图像解码。
