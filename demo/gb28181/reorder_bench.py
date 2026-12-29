"""Measure four multiplexed GB28181 UDP routes from first send to last forwarded packet."""

import argparse
import contextlib
from pathlib import Path
import socket
import statistics
import struct
import subprocess
import tempfile
import time

from smoke_test import HOST, HERE, free_port, http, ready, service

ROUTES = 4
WARMUP = 25
SAMPLES = 125
FIRST = 65000
PREFIX = b"\x00\x00\x01\xba"


def packet(route, seq, pts, marker, payload, output=False):
    pt, ssrc = (108, 300000001) if output else (96, 100000001)
    return struct.pack("!BBHII", 128, pt | (128 if marker else 0), seq & 65535, pts, ssrc + route) + payload


def attach(api, route, tx, peer):
    path = f"bench{route}"
    receiver = http(api + "/open", "POST", dict(
        stream=path, transport="udp", ip=HOST, port=0, multiplex=True, passthrough=True,
        ssrc=f"{100000001 + route:010d}"))["data"]
    tx.connect((HOST, receiver["port"]))
    tx.send(packet(route, FIRST, 90000, True, PREFIX))
    for _ in range(100):
        if http(api + "/get/" + path)["data"]["online"]:
            break
        time.sleep(0.02)
    else:
        raise TimeoutError(path)

    peer.bind((HOST, 0))
    peer.settimeout(0.1)
    sender = http(api + "/send/open", "POST", dict(
        stream=path, ssrc=f"{300000001 + route:010d}", payloadType=108,
        remoteAddr=f"{HOST}:{peer.getsockname()[1]}"))
    assert sender["passthrough"]
    # Establish a sequence anchor after the asynchronous reader attaches.
    for seq in range(FIRST+1, FIRST+12):
        tx.send(packet(route, seq, 90000, True, PREFIX))
        try:
            raw = peer.recv(2048)
        except socket.timeout:
            continue
        assert raw == packet(route, seq, 90000, True, PREFIX, True)
        peer.settimeout(2)
        return seq+1
    raise TimeoutError("no cascade packets on " + path)


def exercise(api, tx, peers, bases):
    samples = []
    for frame in range(WARMUP + SAMPLES):
        def fragment(route, index, output):
            # Opaque PS passthrough. Make every 1120-byte payload distinguishable.
            prefix = PREFIX if index == 0 else b"frag"
            payload = prefix + struct.pack("!III", route, frame, index) + bytes(1104)
            return packet(route, bases[route] + frame*16 + index, 91800 + frame*1800,
                          index == 15, payload, output)

        incoming = [fragment(i, j, False) for j in reversed(range(16)) for i in range(ROUTES)]
        expected = [[fragment(i, j, True) for j in range(16)] for i in range(ROUTES)]
        start = time.perf_counter_ns()
        for raw in incoming:
            tx.send(raw)
        received = [[peer.recv(2048) for _ in range(16)] for peer in peers]
        elapsed = time.perf_counter_ns() - start
        assert received == expected, f"unexpected RTP header, payload or order at frame {frame}"
        if frame >= WARMUP:
            samples.append(elapsed / 1000)
        time.sleep(max(0, 0.02 - elapsed / 1e9))

    for route, base in enumerate(bases):
        path = http(api + f"/paths/get/bench{route}")
        info = path["source"]["gb28181"]
        assert path["inboundVideoFrames"] == base - FIRST + WARMUP + SAMPLES, path
        assert info["inboundRTPPackets"] == base - FIRST + 16*(WARMUP + SAMPLES), info
        assert info["inboundRTPPacketsReordered"] == 15*(WARMUP + SAMPLES), info
        assert info["inboundRTPPacketsLate"] == info["inboundRTPPacketsLost"] == 0, info
        assert info["queueDrops"] == info["inboundRTPPacketsInError"] == 0, info
    return statistics.median(samples), sorted(samples)[int(0.95 * len(samples))]


def measure(work, binary):
    port = free_port()
    api = f"http://{HOST}:{port}/v3"
    (work / "test.yml").write_text(f"""logLevel: warn
api: true
apiAddress: {HOST}:{port}
rtsp: false
rtmp: false
webrtc: false
hls: false
srt: false
moq: false
httpFLV: false
dashboard: false
paths: {{}}
""")
    with service([binary, "test.yml"], work, password=None), contextlib.ExitStack() as stack:
        ready(api + "/info")
        sockets = [stack.enter_context(socket.socket(type=socket.SOCK_DGRAM)) for _ in range(ROUTES+1)]
        tx, peers = sockets[0], sockets[1:]
        bases = []
        ports = set()
        for route, peer in enumerate(peers):
            bases.append(attach(api + "/gb28181", route, tx, peer))
            ports.add(tx.getpeername()[1])
        assert len(ports) == 1, ports
        median, p95 = exercise(api, tx, peers, bases)
        print(f"{binary.name}  {SAMPLES} batches x 64 packets  p50 {median:.1f} us  p95 {p95:.1f} us", flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binaries", type=Path, nargs="*", help="server binaries in comparison order")
    parser.add_argument("--rounds", type=int, default=1)
    args = parser.parse_args()
    if args.rounds < 1 or not __debug__:
        parser.error("use a positive round count and enable Python assertions")
    with tempfile.TemporaryDirectory(prefix="mtx-reorder-") as tmp:
        root = Path(tmp)
        if not args.binaries:
            args.binaries = [root / "mediamtx"]
            subprocess.run(["go", "build", "-o", args.binaries[0], "."], cwd=HERE.parents[1], check=True)
        for _ in range(args.rounds):
            for server in args.binaries:
                measure(root, server.resolve())
