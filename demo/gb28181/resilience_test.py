"""Inject loss and jitter on one SSRC and decode two paths across independent media processes."""
from concurrent.futures import ThreadPoolExecutor
import contextlib
from pathlib import Path
import re
import socket
import struct
import subprocess
import tempfile
import time

from avchange_test import decode
from smoke_test import HERE, HOST, chunk, encode, free_port, http, pes, ready, service


def server(stack, directory, name):
    api, rtsp = free_port(), free_port()
    while rtsp == api:
        rtsp = free_port()
    config = directory / (name + ".yml")
    config.write_text(f"""logLevel: error
api: true
apiAddress: {HOST}:{api}
rtspAddress: {HOST}:{rtsp}
rtspTransports: [tcp]
rtmp: false
webrtc: false
hls: false
srt: false
moq: false
paths: {{}}
""")
    stack.enter_context(service(["./mtx", config], directory, password=None))
    base = f"http://{HOST}:{api}/v3"
    ready(base + "/info")
    return base, f"rtsp://{HOST}:{rtsp}"


def wait_for(fn):
    deadline = time.monotonic() + 5
    while time.monotonic() < deadline:
        if fn():
            return
        time.sleep(0.02)
    raise TimeoutError("media counters did not converge")


class Camera:
    def __init__(self, sock, sid, size, color):
        self.sock, self.sid, self.size = sock, sid, size
        self.seq, self.pts = 65531, 90000
        data = encode(f"color={color}:size={size}:rate=25", "-frames:v", "2", "-c:v", "libx264",
                      "-x264-params", "aud=1:bframes=0", "-f", "h264")
        _, second = re.finditer(rb"\x00\x00\x00?\x01\x09", data)
        self.key, self.predicted = data[:second.start()], data[second.start():]
        self.audio = bytes([0xd5])*320
        tracks = bytes([0x1b, 224, 0, 0, 0x90, 192, 0, 0])
        self.header = bytes.fromhex("000001ba440004000401000003f8") + chunk(188, bytes(
            [224, 255, 0, 0, 0, len(tracks)]) + tracks + bytes(4))

    def picture(self, key=True):
        data = self.header + pes(224, self.pts, self.key if key else self.predicted) + pes(192, self.pts, self.audio)
        pkt = struct.pack(">BBHII", 128, 224, self.seq, self.pts, self.sid) + data
        self.pts += 3600
        self.seq = (self.seq+1) & 65535
        return pkt

    def send(self):
        self.sock.sendall(self.picture())


def exercise(lower, upper, rtsp, mode):
    def open_receiver(api, i, network, ssrc):
        return http(api + "/gb28181/open", "POST", dict(
            stream=f"cam{i}", ip=HOST, ssrc=str(ssrc), transport=network, multiplex=True))["data"]

    def path(api, i):
        return http(api + f"/paths/get/cam{i}")

    def close(api, item):
        http(api + "/gb28181/close", "POST", {"id": item["id"], "stream": item["stream"]})

    inputs = [open_receiver(lower, i, "udp", i+1) for i in range(2)]
    outputs = [open_receiver(upper, i, mode, i+101) for i in range(2)]
    assert inputs[0]["port"] == inputs[1]["port"] and outputs[0]["port"] == outputs[1]["port"]
    with socket.socket(type=socket.SOCK_DGRAM) as sock, ThreadPoolExecutor(2) as pool:
        sock.connect((HOST, inputs[0]["port"]))
        a, b = Camera(sock, 1, "320x240", "blue"), Camera(sock, 2, "480x270", "red")
        a.send()
        b.send()
        wait_for(lambda: all(path(lower, i)["online"] for i in range(2)))
        senders = [http(lower + "/gb28181/send/open", "POST", dict(
            stream=f"cam{i}", localIP=HOST, ssrc=str(i+101), remoteAddr=out["localAddr"],
            multiplex=mode == "udp", transport="udp" if mode == "udp" else "tcp-active"))
            for i, out in enumerate(outputs)]

        def play(cams):
            jobs = [pool.submit(decode, f"{rtsp}/cam{cam.sid-1}", (0x1b, None, 0x90, None, 8000), cam.size)
                    for cam in cams]
            while not all(job.done() for job in jobs):
                for cam in cams:
                    cam.send()
                time.sleep(0.04)
            for job in jobs:
                job.result()

        for _ in range(4):
            a.send()
            b.send()
            time.sleep(0.04)
        wait_for(lambda: all(path(upper, i)["online"] for i in range(2)))
        play([a, b])
        # A short inversion must recover. Then lose one out of every two
        # packets for ten frames. Deliver one old packet after expiry.
        early, late = a.picture(), a.picture()
        sock.sendall(late)
        time.sleep(0.01)
        sock.sendall(early)
        wait_for(lambda: path(lower, 0)["source"]["gb28181"]["inboundRTPPacketsReordered"] == 1)
        before = path(lower, 0)
        healthy = path(upper, 1)["inboundVideoFrames"]
        for _ in range(10):
            dropped = a.picture(False)
            sock.sendall(a.picture(False))
            b.send()
            time.sleep(0.04)
        wait_for(lambda: path(lower, 0)["source"]["gb28181"]["skippedVideoFrames"] == 10)
        sock.sendall(dropped)
        wait_for(lambda: path(lower, 0)["source"]["gb28181"]["inboundRTPPacketsLate"] == 1)
        stalled = path(lower, 0)
        info = stalled["source"]["gb28181"]
        assert info["waitingKeyFrame"] and info["inboundRTPPacketsLost"] == 10 and not info["queueDrops"], info
        assert stalled["inboundVideoFrames"] == before["inboundVideoFrames"]
        assert stalled["inboundBytes"] > before["inboundBytes"]
        assert path(upper, 1)["inboundVideoFrames"] > healthy
        a.send()
        wait_for(lambda: path(lower, 0)["inboundVideoFrames"] == before["inboundVideoFrames"]+1)
        assert not path(lower, 0)["source"]["gb28181"]["waitingKeyFrame"]
        play([a, b])
        close(lower, inputs[0])
        close(upper, outputs[0])
        play([b])
        remaining = http(lower + "/gb28181/send/list")["items"]
        assert [item["id"] for item in remaining] == [senders[1]["id"]]
        assert http(upper + "/gb28181/get/cam1")["data"]["id"] == outputs[1]["id"]
        close(lower, inputs[1])
        close(upper, outputs[1])
        wait_for(lambda: not http(lower + "/gb28181/send/list")["items"])
        assert all(not http(api + "/paths/list")["items"] for api in (lower, upper))
        print("PASS", mode, "two-process cascade, jitter, sustained loss, audio, recovery and SSRC isolation")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="mtx-resilience-") as tmp, contextlib.ExitStack() as processes:
        work = Path(tmp)
        subprocess.run(["go", "build", "-race", "-o", work / "mtx", "."], cwd=HERE.parents[1], check=True)
        source, _ = server(processes, work, "lower")
        sink, target = server(processes, work, "upper")
        for transport in ("udp", "tcp-passive"):
            exercise(source, sink, target, transport)
