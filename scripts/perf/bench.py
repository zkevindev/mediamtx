import json
import os
import socket
import statistics
import subprocess as sp
import sys
import time
import urllib.request
from contextlib import ExitStack
from pathlib import Path

import psutil

os.environ["GOMAXPROCS"] = "4"
host = "127.0.0.1"


def get(port, path, timeout=3):
    with urllib.request.urlopen(f"http://{host}:{port}/{path}", timeout=timeout) as r:
        return r.read()


def config(engine, hls=False):
    assert engine in ("fusion", "stock")
    Path("bench.yml").write_text(f"""logLevel: warn
api: true
apiAddress: 127.0.0.1:29741
pprof: true
pprofAddress: 127.0.0.1:29749
rtspAddress: 127.0.0.1:29742
rtspTransports: [tcp]
rtmpAddress: 127.0.0.1:29743
hls: {str(hls).lower()}
hlsAddress: 127.0.0.1:29746
hlsVariant: mpegts
hlsAlwaysRemux: true
hlsSegmentCount: 3
hlsSegmentDuration: 2s
webrtc: false
srt: false
moq: false
paths:
  all_others:
""")
    return ["./" + engine, "bench.yml"]


def stop(p):
    if p.poll() is None:
        if p.args[0] == "ffmpeg":
            p.kill()
        else:
            p.terminate()
        try:
            p.wait(timeout=2)
        except sp.TimeoutExpired:
            p.kill()
            p.wait()


def url(proto, i):
    return (
        {
            "rtsp": "rtsp://127.0.0.1:29742",
            "rtmp": "rtmp://127.0.0.1:29743",
            "hls": "http://127.0.0.1:29746",
        }[proto]
        + f"/live/s{i}"
        + ("/index.m3u8" if proto == "hls" else "")
    )


def run(group, engine, src, outputs, ns, n, secs=6):
    case = src + "-" + "-".join(outputs)
    d = Path(group) / (case + "-" + engine)
    d.mkdir(parents=True)
    print(d, flush=True)
    with ExitStack() as stack:
        log = stack.enter_context((d / "server.log").open("w"))

        def spawn(cmd, **kw):
            p = sp.Popen(cmd, stderr=log, **kw)
            stack.callback(stop, p)
            return p

        server = spawn(config(engine), stdout=log)
        proc = psutil.Process(server.pid)
        for i in range(150):
            assert server.poll() is None
            try:
                socket.create_connection((host, 29742), 0.15).close()
                break
            except OSError:
                time.sleep(0.05)
        pubs = []
        for i in range(ns):
            cmd = [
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
            ]
            cmd += ["-f", "rtsp", "-rtsp_transport", "tcp"] if src == "rtsp" else ["-f", "flv"]
            pubs.append(spawn(cmd + [url(src, i)], stdout=log))
        time.sleep(3.35)

        def state(tag):
            assert all(p.poll() is None for p in pubs)
            data = get(29741, "v3/paths/list")
            (d / (tag + ".json")).write_bytes(data)
            paths = json.loads(data)["items"]
            assert len(paths) == ns and all(
                x["readerCount"] == n // ns and x["inboundFramesInError"] == 0 for x in paths
            )
            return sum(x["inboundBytes"] for x in paths)

        r = spawn(["./readers"], stdin=sp.PIPE, stdout=sp.PIPE, text=True)
        r.stdin.write(str(n) + "\n")
        for i in range(n):
            proto = outputs[i % len(outputs)]
            idx = (i // len(outputs)) % ns
            r.stdin.write(f"{url(proto, idx)} {i * 2000000 // n} {int(i < ns * len(outputs))}\n")
        r.stdin.flush()
        assert r.stdout.readline().strip() == "ready"
        time.sleep(5)
        start = state("warm")

        def cpu():
            return sum(proc.cpu_times()[:2])

        rss = []
        r.stdin.write("1\n")
        r.stdin.flush()
        t = time.monotonic()
        before = cpu()
        while time.monotonic() - t < secs:
            rss.append(proc.memory_info().rss / 2**20)
            time.sleep(0.1)
        duration = time.monotonic() - t
        usage = (cpu() - before) * 100 / duration
        r.stdin.write("3\n")
        r.stdin.flush()
        end = state("end")
        lines = r.communicate("2\n", timeout=5)[0]
        (d / "readers.csv").write_text(lines)
        rows = [list(map(int, line.split(","))) for line in lines.splitlines()]
        assert len(rows) == n and end > start
        bad = [
            x
            for i, x in enumerate(rows)
            if not (
                x[2] > 0
                and x[3] >= 140
                and x[4] >= 250
                and x[7] == 0
                and (i >= ns * len(outputs) or x[6] >= 140)
            )
        ]
        row = {
            "engine": engine,
            "proto": case,
            "n": n,
            "secs": round(duration, 2),
            "cpu": round(usage, 2),
            "rss": round(statistics.mean(rss), 2),
            "bad": len(bad),
            "vmin": min(x[3] for x in rows),
            "amin": min(x[4] for x in rows),
            "first95": round(sorted(x[2] for x in rows)[(n * 95 - 1) // 100] / 1000, 1),
        }
        print(row, bad[:1], flush=True)
        (d / "result.json").write_text(json.dumps(row))
        assert not bad


if __name__ == "__main__":
    for engine in sys.argv[3:]:
        src, outputs, ns, n = sys.argv[2].split(":")
        run(sys.argv[1], engine, src, outputs.split(","), int(ns), int(n))
