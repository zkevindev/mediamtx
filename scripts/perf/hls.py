import hashlib
import json
import re
import socket
import statistics as st
import subprocess as sp
import sys
import time
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack
from pathlib import Path
from urllib.parse import urljoin
from urllib.request import HTTPCookieProcessor, build_opener

import bench
import psutil
from bench import get, stop


def run(engine, n=64):
    d = Path(sys.argv[1]) / engine
    d.mkdir(parents=True)
    print(d, flush=True)
    with ExitStack() as stack:
        log = stack.enter_context((d / "server.log").open("w"))

        def spawn(cmd, **kw):
            p = sp.Popen(cmd, stderr=log, **kw)
            stack.callback(stop, p)
            return p

        cmd = bench.config(engine, True)
        server = spawn(cmd, stdout=log)
        proc = psutil.Process(server.pid)
        for i in range(150):
            assert server.poll() is None
            try:
                socket.create_connection(("127.0.0.1", 29742), 0.15).close()
                break
            except OSError:
                time.sleep(0.05)
        pub = spawn(
            [
                "ffmpeg",
                "-nostdin",
                "-loglevel",
                "error",
                "-re",
                "-stream_loop",
                "-1",
                "-i",
                "input.mp4",
                "-c",
                "copy",
                "-f",
                "rtsp",
                "-rtsp_transport",
                "tcp",
                "rtsp://127.0.0.1:29742/live/s0",
            ]
        )

        def state(tag):
            assert pub.poll() is None
            info = get(29741, "v3/paths/get/live/s0")
            (d / (tag + ".json")).write_bytes(info)
            x = json.loads(info)
            assert x["inboundFramesInError"] == 0
            return x["inboundBytes"]

        def alloc(tag):
            h = get(29749, "debug/pprof/heap?debug=1")
            (d / (tag + ".txt")).write_bytes(h)
            return [int(re.search(b"# " + k + b" = (\\d+)", h)[1]) for k in (b"TotalAlloc", b"NumGC")]

        root = bench.url("hls", 0)

        def read(opener, url):
            with opener.open(url, timeout=4) as r:
                return r.read()

        def reader(opener, url, target):
            t = time.monotonic()
            for i in range(2):
                m = read(opener, url).decode()
                refs = [v for v in m.splitlines() if v and v[0] != "#"]
                if "#EXTINF:" in m:
                    break
                url = urljoin(url, refs[0])
            first = int(re.search(r"#EXT-X-MEDIA-SEQUENCE:(\d+)", m)[1])
            index = target - first
            assert 0 <= index < len(refs), (first, target, refs)
            uri = urljoin(url, refs[index])
            b = read(opener, uri)
            assert len(b) % 188 == 0 and b[0] == 71, uri
            return url, m, uri, b, hashlib.sha256(b).hexdigest(), round((time.monotonic() - t) * 1000, 2)

        time.sleep(7.15)
        start = state("start")

        def cpu():
            return sum(proc.cpu_times()[:2])

        threads = stack.enter_context(ThreadPoolExecutor(n))
        openers = [build_opener(HTTPCookieProcessor()) for _ in range(n)]
        urls = [root] * n
        rss = []
        raw = []
        record = []
        a, g = alloc("warm")
        t = time.monotonic()
        before = cpu()
        for j in range(3):
            jobs = [threads.submit(reader, opener, url, 2 + j) for opener, url in zip(openers, urls)]
            while time.monotonic() - t < (j + 1) * 2:
                rss.append(proc.memory_info().rss / 2**20)
                time.sleep(0.05)
            batch = [q.result() for q in jobs]
            assert len({x[4] for x in batch}) == 1
            urls = [x[0] for x in batch]
            raw.append(batch[0][3])
            (d / f"{j}.m3u8").write_text(batch[0][1])
            record.append([[x[2], len(x[3]), x[4], x[5]] for x in batch])
        duration = time.monotonic() - t
        usage = (cpu() - before) * 100 / duration
        b, h = alloc("end")
        end = state("end")
        (d / "client.json").write_text(json.dumps(record))
        (d / "capture.ts").write_bytes(b"".join(raw))
        assert len({q[0][2] for q in record}) == 3
        row = {
            "group": "hls",
            "engine": engine,
            "proto": "hls",
            "n": n,
            "inbytes": end - start,
            "secs": round(duration, 2),
            "cpu": round(usage, 2),
            "rss": round(st.mean(rss), 2),
            "alloc": round((b - a) / 2**20 / duration, 2),
            "gc": h - g,
            "bytes": sum(sum(x[1] for x in b) for b in record),
        }
        print(row, flush=True)
        (d / "result.json").write_text(json.dumps(row))


for eng in sys.argv[3:]:
    run(eng, int(sys.argv[2]))
