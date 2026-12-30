import json
import re
import statistics as st
import subprocess as sp
import sys
import time
from contextlib import ExitStack
from pathlib import Path

import bench
import psutil
from bench import get, stop


def run(name, engine, proto, n, secs):
    d = Path(name) / (proto + "-" + engine)
    d.mkdir(parents=True)
    print(d, flush=True)
    with ExitStack() as stack:
        log = stack.enter_context((d / "server.log").open("w"))

        def spawn(cmd, **kw):
            p = sp.Popen(cmd, stderr=log, **kw)
            stack.callback(stop, p)
            return p

        cmd = bench.config(engine)
        assert proto in ("rtc", "srt")
        p = Path("bench.yml")
        p.write_text(
            p.read_text().replace(
                "webrtc: false\nsrt: false",
                """webrtc: true
webrtcAddress: 127.0.0.1:29747
webrtcLocalUDPAddress: 127.0.0.1:29746
webrtcIPsFromInterfaces: false
webrtcAdditionalHosts: [127.0.0.1]
srt: true
srtAddress: 127.0.0.1:29748""",
            )
        )
        server = spawn(cmd, stdout=log)
        proc = psutil.Process(server.pid)
        import socket

        for i in range(150):
            assert server.poll() is None
            try:
                socket.create_connection(("127.0.0.1", 29742), 0.15).close()
                break
            except OSError:
                time.sleep(0.05)
        pub = spawn(
            ["ffmpeg", "-nostdin", "-loglevel", "error", "-re", "-stream_loop", "-1", "-i", "input.mp4"]
            + (["-an"] if proto != "srt" else [])
            + ["-c", "copy", "-f", "rtsp", "-rtsp_transport", "tcp", "rtsp://127.0.0.1:29742/live/s0"]
        )

        def state(tag):
            assert pub.poll() is None
            info = get(29741, "v3/paths/get/live/s0")
            (d / (tag + ".json")).write_bytes(info)
            x = json.loads(info)
            assert x["inboundFramesInError"] == 0
            return x["readerCount"], x["inboundBytes"]

        time.sleep(2.6)
        state("pre")
        c = spawn(["./clients", proto, str(n), str(d)], stdin=sp.PIPE, stdout=sp.PIPE, text=True)
        result = ""
        while True:
            line = c.stdout.readline()
            assert line
            result += line
            if line.strip() == "READY":
                break
        time.sleep(2.0)
        readers, start = state("start")

        def alloc(tag):
            h = get(29749, "debug/pprof/heap?debug=1")
            (d / (tag + ".txt")).write_bytes(h)
            return [int(re.search(b"# " + k + b" = (\\d+)", h)[1]) for k in (b"TotalAlloc", b"NumGC")]

        a, g = alloc("warm")

        def cpu():
            return sum(proc.cpu_times()[:2])

        rss = []
        t = time.monotonic()
        before = cpu()
        while time.monotonic() - t < secs:
            rss.append(proc.memory_info().rss / 2**20)
            time.sleep(0.1)
        duration = time.monotonic() - t
        usage = (cpu() - before) * 100 / duration
        b, h = alloc("end")
        endread, end = state("end")
        result += c.communicate("\n", timeout=8)[0]
        assert c.returncode == 0
        (d / "client.log").write_text(result)
        assert n == readers == endread and end > start
        row = {
            "group": name,
            "engine": engine,
            "proto": proto,
            "n": n,
            "readers": readers,
            "endread": endread,
            "inbytes": end - start,
            "secs": round(duration, 2),
            "cpu": round(usage, 2),
            "rss": round(st.mean(rss), 2),
            "alloc": round((b - a) / 2**20 / duration, 2),
            "gc": h - g,
        }
        print(row, flush=True)
        (d / "result.json").write_text(json.dumps(row))


if __name__ == "__main__":
    for arg in sys.argv[1:]:
        name, eng, proto, n, secs = arg.split(":")
        run(name, eng, proto, int(n), int(secs))
