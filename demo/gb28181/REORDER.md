# UDP 乱序性能测试

GB/T 28181 和 JT/T 1078 使用 16 位序号。顺序包直接交付，相邻两个包换序时只需暂存一个包。出现更复杂的乱序时才分配 64 个槽位，按序号循环复用。首次发现缺口时就确定它的到期时间，补齐较早的缺口不会把后面的等待时间重置为 80 毫秒。收包和计时器同时就绪时，先跳过已经到期的缺包，再处理新包。JT/T 1078 选择 [`separate` 模式](../../docs/3-publish/24-jt1078.md#packet-numbering)时，音频和视频各自使用独立的窗口和计时器。

通用 `udp+rtp` 使用 [gortsplib 自带的重排窗口](../../docs/3-publish/13-rtp.md)。下面的微基准只测量 GB/T 28181 和 JT/T 1078 共用的 [Reorderer](../../internal/protocols/udp/reorder.go)。

## 在本机复测

在仓库根目录运行。第一个命令只测量重排，第二个命令在临时目录构建服务，通过本机 UDP 套接字验证国标转推。

```sh
go test ./internal/protocols/udp -run '^$' -bench '^BenchmarkReorder$' -benchmem -cpu 1 -benchtime 300ms -count 7
python3 -B demo/gb28181/reorder_bench.py
```

要单独对比当前重排器与 `e7488c90` 的实现，可用 Go 的 overlay 让两版运行同一份基准，保持收流和转推代码相同。下面的命令读取 Git 中的旧文件，不改工作区。需要本地有该提交，并已按项目说明生成构建所需的资源。

```sh
out=$(mktemp -d)
python3 - "$out" <<'PY'
import json, pathlib, subprocess, sys

out = pathlib.Path(sys.argv[1]).resolve()
files = {}
for name in ("protocols/udp/reorder.go", "protocols/udp/reorder_test.go"):
    path = "internal/" + name
    old = out / name.replace("/", "_")
    old.write_bytes(subprocess.check_output(["git", "show", "e7488c90:" + path]))
    files[str(pathlib.Path(path).resolve())] = str(old)
(out / "old.json").write_text(json.dumps({"Replace": files}))
PY
go test -overlay "$out/old.json" -c -o "$out/old.test" ./internal/protocols/udp
go test -c -o "$out/new.test" ./internal/protocols/udp
for round in 1 2 3 4 5 6 7; do
  for version in old new; do
    "$out/$version.test" -test.run '^$' -test.bench '^BenchmarkReorder$' \
      -test.cpu 1 -test.benchmem -test.benchtime 300ms >> "$out/$version.txt"
  done
done
go build -overlay "$out/old.json" -o "$out/old" .
go build -o "$out/new" .
python3 -B demo/gb28181/reorder_bench.py --rounds 7 "$out/old" "$out/new"
python3 -B demo/gb28181/reorder_bench.py --rounds 7 "$out/new" "$out/old"
```

## 超时边界修复后复测

2026-12-30 在 Apple M3、macOS arm64、Go 1.27.0 上单核运行上述微基准，使用 `-benchtime 250ms -count 3`。顺序收包耗时中位数为 4.33 ns/包。窗口复用时，顺序、相邻换序、突发乱序、稀疏缺口和丢包各组均为 0 B/op、0 allocs/op。新建窗口遇到 16 包倒序时分配一次 2,304 字节。每次操作输入 64 个测试包，结果仅包含重排与输出核验。

## 历史版本重排耗时

下表和四路转推结果记录的是 `e7488c90` 到 `f525e3c9` 的优化。后续版本增加了收包时的到期检查和发送端过滤。按上面的命令复测当前版本时，请以新输出为准。

2026-12-30 在 Apple M3（8 核）、macOS arm64、Go 1.27.0 上测量。使用默认编译优化，关闭竞态检测，`GOMAXPROCS=1`，先旧后新交替 7 轮。测试机同时运行桌面应用。每格为每包纳秒数的中位数和最小到最大值，越低越好。

| 场景                       |              原版 ns/包 |           新版 ns/包 | 中位耗时降幅 |
| -------------------------- | ----------------------: | -------------------: | -----------: |
| 顺序收包                   |       4.61（4.58–4.66） |    3.81（3.77–4.01） |        17.4% |
| 每 64 包互换一对           |       6.10（6.09–6.35） |    4.42（4.39–4.50） |        27.6% |
| 每对都换序                 |    48.06（47.94–50.28） | 19.13（18.98–19.28） |        60.2% |
| 每 16 包倒序               |    76.41（74.49–93.26） | 22.20（22.03–23.05） |        70.9% |
| 先发奇数偏移，再发偶数偏移 | 210.00（208.30–214.00） | 34.17（34.07–34.43） |        83.7% |
| 每批跳过一个序号           |   96.68（93.78–152.60） | 21.32（20.83–21.85） |        77.9% |
| 新建接收器，互换一对       |      9.33（9.23–17.09） |    4.53（4.52–4.70） |        51.5% |
| 新建接收器，每 16 包倒序   |    93.92（93.15–96.15） | 32.04（31.82–32.15） |        65.9% |

[基准代码](../../internal/protocols/udp/reorder_bench_test.go)预先构造到达顺序和输出空间。每批输入 64 包，计时包含逐包检查输出顺序、核对丢包、重排和迟到计数，以及确认没有待处理的超时。最后两行还计入重建重排器和一个起始包，仍按 64 个测试包折算。其余场景跨批次复用同一接收器，并自然经历序号回绕。

- 前六组两版的每批分配次数中位数均为 0。新建接收器互换一对时从 400 B、2 次降至 0 B、0 次。新建接收器遇到 16 包倒序时从 2,584 B、7 次降至 2,304 B、1 次。这些数字不包括网络收包、复制和编解码。
- 单独对 `Burst16` 采集 CPU profile。原版在 Map 查询、删除和读取时钟上消耗较多时间。环形窗口移除了这些 Map 操作，检查超时所需的单调时钟读取成为主要开销。采样运行不计入上表。
- 单包数字不能直接推算可同时接入的设备数。数据报复制、套接字、调度和下游消费都会影响整条链路。

## 四路本机 UDP 转推

[回环脚本](reorder_bench.py)让 4 路 SSRC 共用一个接收端口，每路用独立的 UDP 级联出口。每批每路倒序发送 16 包，每包有 1,120 字节合成载荷。计时从发出第一包到四路收齐最后一包，包含 Python 收发、内核和服务调度。生成数据、校验、批次间等待和控制请求在计时外完成。每次启动先预热 25 批，再测 125 批。

逐包比对序号、时间戳、标记位、改写后的 SSRC 和 PT 以及完整载荷。按路核对接收包数、重排数和帧数，并要求丢包、迟到、无效包和队列丢弃均为零。此脚本只测原始 PS/RTP 透传。实际音视频解码另用 `python3 -B demo/gb28181/avchange_test.py` 和 `python3 -B demo/jt808/udp_test.py` 验证。

两版交替运行 7 轮，再交换顺序运行 7 轮。每版逐包核验 134,400 个数据报（含预热），全部匹配。下表先计算每轮的 P50、P95，再分别列出 14 轮的中位数和范围。

| 每批 64 包 |              原版 ms |              新版 ms |
| ---------- | -------------------: | -------------------: |
| P50        | 1.498（1.295–1.883） | 1.477（1.302–1.814） |
| P95        | 3.987（3.412–4.519） | 4.080（3.142–4.922） |

第一组的 P95 从 3.979 毫秒升至 4.609 毫秒，交换运行顺序后从 3.995 毫秒降至 3.932 毫秒。两版的测量范围重叠，无法从这组结果确认转推延迟有稳定改善。重排耗时的降低主要体现在单独测量的处理开销上。回环测试没有覆盖真实设备或广域网抖动。
