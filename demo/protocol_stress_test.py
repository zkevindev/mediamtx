"""Exercise the two controllers against a single race-enabled media server."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import contextlib
from pathlib import Path
import socket
import struct
import subprocess
import sys
import tempfile
import time
import urllib.request

HERE = Path(__file__).resolve().parent
sys.path[:0] = [str(HERE / "gb28181"), str(HERE / "jt808")]

import gb35114_test as gb
from testlib import expect_error, platform, ports, request, wait_for
from udp_test import HOST, receive, send


class Terminal:
    def __init__(self, index):
        self.sim = str(13800000000 + index)
        self.bcd = bytes.fromhex(self.sim.zfill(12))
        self.transport = "tcp" if index % 2 else "udp"
        self.code = self.target = None
        self.index = index

    def open(self, stack, pool, ctrl, api, port, shared):
        self.conn = stack.enter_context(socket.create_connection((HOST, port), timeout=8))
        if not self.code:
            send(self.conn, 0x0100, 1, bytes(37), self.bcd)
            self.code = receive(self.conn, 0x8100, self.bcd)[1][3:]
        send(self.conn, 0x0102, 2, self.code, self.bcd)
        assert receive(self.conn, 0x8001, self.bcd)[1][-1] == 0
        self.url = f"{ctrl}/devices/{self.sim}/live/1"
        job = pool.submit(request, self.url + f"?type=audio&transport={self.transport}&port={shared}", {})
        serial, body = receive(self.conn, 0x9101, self.bcd)
        ports = struct.unpack(">HHBBB", body[body[0]+1:])
        assert ports == ((shared, 0, 1, 3, 0) if self.transport == "tcp" else (0, shared, 1, 3, 0))
        send(self.conn, 1, 3, struct.pack(">HHB", serial, 0x9101, 0), self.bcd)
        session = job.result()
        if self.target:
            assert session["id"] != self.target["id"]
            expect_error(409, api + "/jt1078/close", self.target)
        self.target = {k: session[k] for k in ("id", "stream")}
        kind = socket.SOCK_STREAM if self.transport == "tcp" else socket.SOCK_DGRAM
        self.media = stack.enter_context(socket.socket(type=kind))
        self.media.settimeout(5)
        self.media.connect((HOST, shared))

    def push(self, n):
        if n % 1000 == 16:
            send(self.conn, 2, (4+n//1000) & 65535, b"", self.bcd)
            assert receive(self.conn, 0x8001, self.bcd)[1][-1] == 0
        order = [n]
        if self.transport == "udp":
            if n == 5:
                order = [6, 6, 5]
            elif n == 6:
                return
        elif n == 6:
            # Same sequence numbers across routes, on opposite sides of wrap.
            order = [6, 4, 6]
        for index in order:
            header = struct.pack(">4sBBH6sBBQH", b"01cd", 0x81, 0x86, (65530+index) % 65536,
                                 self.bcd, 1, 0x30, 20*index, 160)
            self.media.sendall(header + bytes([self.index & 255])*160)

    def stop(self, pool):
        if self.transport == "tcp":
            # Abrupt signaling loss must also close the media receiver.
            self.conn.close()
            return
        job = pool.submit(request, self.url, method="DELETE")
        serial, _ = receive(self.conn, 0x9102, self.bcd)
        send(self.conn, 1, 5, struct.pack(">HHB", serial, 0x9102, 0), self.bcd)
        assert job.result()["id"] == self.target["id"]


def route_metrics(port):
    with urllib.request.urlopen(f"http://{HOST}:{port}/metrics?type=protocols", timeout=5) as res:
        return [line for line in res.read().decode().splitlines() if line.startswith("jt1078_")]


def resources(port, stage):
    base = f"http://{HOST}:{port}/debug/pprof/"
    with urllib.request.urlopen(base + "heap?gc=1&debug=1", timeout=10) as res:
        lines = res.read().decode().splitlines()
    heap = int(next(line.split()[-1] for line in lines if line.startswith("# HeapAlloc = ")))
    with urllib.request.urlopen(base + "goroutine?debug=2", timeout=10) as res:
        stacks = res.read().decode()
    workers = [line for line in stacks.splitlines() if "/staticsources/jt1078." in line
               or "/staticsources/gb28181." in line]
    assert not workers, workers[:10]
    total = sum(line.startswith("goroutine ") for line in stacks.splitlines())
    print(f"{stage} after GC: heap={heap} bytes, goroutines={total}")


def cycle(devices, api, ctrl, port, cam, base, ps, tcp, duration, metrics_port):
    shared = {"tcp": gb.free_port(), "udp": gb.free_port(socket.SOCK_DGRAM)}
    with contextlib.ExitStack() as stack:
        # Bound simultaneous logins without limiting the number of live routes.
        parallel = min(24, len(devices))
        pool = stack.enter_context(ThreadPoolExecutor(parallel+1))
        workers = stack.enter_context(ThreadPoolExecutor(parallel))
        # Keep resource registration on the main thread. Parallel workers own the I/O.
        stacks = [stack.enter_context(contextlib.ExitStack()) for _ in devices]
        jobs = [workers.submit(d.open, resources, pool, ctrl, api, port, shared[d.transport])
                for d, resources in zip(devices, stacks)]
        url = f"{base}/devices/{gb.DEVICE}/play/{gb.CHANNELS[0]}"
        mode = "tcp" if tcp else "udp"
        start = pool.submit(gb.http, url + f"?transport={mode}&passthrough=true", "POST")
        cam.answer("INVITE")
        cam.receive("ACK ")
        stream = start.result()
        source = stack.enter_context(socket.socket(type=socket.SOCK_STREAM if tcp else socket.SOCK_DGRAM))
        source.settimeout(5)
        source.connect((HOST, stream["port"]))
        for job in jobs:
            job.result()

        def publish(n):
            parts = [ps[i:i+1120] for i in range(0, len(ps), 1120)]
            order = list(range(len(parts)))
            if not tcp and n == 0:
                order[1:3] = [2, 2, 1]
            for i in order:
                seq = (65534 + n*len(parts) + i) % 65536
                marker = 128 if i == len(parts)-1 else 0
                pkt = struct.pack(">BBHII", 128, 96 | marker, seq, 90000 + 1800*n, int(stream["ssrc"])) + parts[i]
                source.sendall((struct.pack(">H", len(pkt)) if tcp else b"") + pkt)

        frames = max(40, int(duration*50))
        due = time.monotonic()
        heartbeat = f"<Notify><CmdType>Keepalive</CmdType><DeviceID>{gb.DEVICE}</DeviceID></Notify>"
        previous = gb.http(base + "/stats")["heartbeats"]
        renewal = due
        for n in range(frames):
            if time.monotonic() >= renewal:
                cam.message(heartbeat)
                previous += 1
                assert gb.http(base + "/stats")["heartbeats"] == previous
                renewal = time.monotonic()+30
            jobs = [workers.submit(d.push, n) for d in devices]
            publish(n)
            for job in jobs:
                job.result()
            due = max(due+0.02, time.monotonic())
            time.sleep(max(0, due-time.monotonic()))

        wait_for(lambda: request(api + "/paths/get/" + stream["path"])["inboundVideoFrames"] == frames)
        g = request(api + "/paths/get/" + stream["path"])["source"]["gb28181"]
        assert g["inboundRTPPacketsLost"] == g["queueDrops"] == 0
        assert g["inboundRTPPacketsReordered"] == g["inboundRTPPacketsLate"] == int(not tcp)
        assert len(request(ctrl + "/devices")) == len(devices)
        sessions = request(api + "/jt1078/list")["data"]
        assert len(sessions) == len(devices)
        by_id = {s["id"]: s for s in sessions}
        metrics = route_metrics(metrics_port)
        listeners = [line for line in metrics if line.startswith("jt1078_listener_routes{")]
        assert len(listeners) == len(shared), listeners
        for d in devices:
            session = by_id[d.target["id"]]
            j = session["source"]
            assert session["online"] and session["stream"] == d.target["stream"]
            assert j["sim"] == d.sim.zfill(12) and j["transport"] == d.transport
            assert j["listener"]["routes"] == sum(peer.transport == d.transport for peer in devices)
            copies = 1 if d.transport == "udp" else 2
            assert j["inboundPackets"] == frames + copies
            assert j["latePackets"] == copies and j["reorderedPackets"] == int(d.transport == "udp")
            assert j["missingPackets"] == j["decodeErrors"] == j["queueDrops"] == 0
            assert f'jt1078_late_packets{{name="{session["stream"]}",transport="{d.transport}"}} {copies}' in metrics
            assert (f'jt1078_listener_routes{{localAddr="{j["localAddr"]}",transport="{d.transport}"}} '
                    f'{j["listener"]["routes"]}') in listeners
        stops = [workers.submit(d.stop, pool) for d in devices]
        hangup = pool.submit(gb.http, url, "DELETE")
        cam.answer("BYE")
        hangup.result()
        for job in stops:
            job.result()
    wait_for(lambda: not request(ctrl + "/devices") and not request(api + "/jt1078/list")["data"])
    assert not gb.http(base + "/sessions") and not request(api + "/gb28181/list")["data"]
    assert not request(api + "/gb28181/send/list")["items"]
    assert not request(api + "/paths/list")["items"]
    assert not route_metrics(metrics_port)
    print(f"PASS {mode} PS, {len(devices)} JT routes, {frames} frames per source, no remaining sessions")


def main(work, args):
    gb.identities(work)
    ps = gb.media_vectors(work)
    subprocess.run(["go", "build", "-race", "-tags", "gb35114", "-o", work / "sip", "."], cwd=gb.HERE, check=True)
    devices = [Terminal(i+1) for i in range(args.terminals)]
    metrics_port, profile_port = ports(2)
    with platform(work, metrics_port=metrics_port, profile_port=profile_port if args.profile else None) as (
            ctrl, api, _, _, port, _):
        sip, web = gb.free_port(socket.SOCK_DGRAM), gb.free_port()
        base = f"http://{HOST}:{web}"
        with gb.service(["./sip", "-sip-port", str(sip), "-http", f"{HOST}:{web}", "-mtx", api[:-3],
                         "-media-bind", HOST + ":0", "-experimental-gb35114", str(work)], work, password=None):
            gb.ready(base + "/devices")
            with socket.socket(type=socket.SOCK_DGRAM) as sock:
                camera = gb.Camera(gb.DeviceSocket(sock, False), sip)
                gb.register(camera, work, 3600)
                if args.profile:
                    resources(profile_port, "baseline")
                for i in range(args.rounds):
                    cycle(devices, api, ctrl, port, camera, base, ps, bool(i % 2), args.seconds, metrics_port)
                    if args.profile:
                        resources(profile_port, f"round {i+1}")
                gb.register(camera, work, 0)
                assert not gb.http(base + "/devices")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--terminals", type=int, default=6)
    parser.add_argument("--rounds", type=int, default=3)
    parser.add_argument("--seconds", type=int, default=1)
    parser.add_argument("--profile", action="store_true", help="check live receiver workers and sample heap after GC")
    options = parser.parse_args()
    if not 2 <= options.terminals <= 256 or min(options.rounds, options.seconds) < 1:
        parser.error("use 2..256 terminals and positive rounds and seconds")
    with tempfile.TemporaryDirectory(prefix="mtx-protocols-") as directory:
        main(Path(directory), options)
