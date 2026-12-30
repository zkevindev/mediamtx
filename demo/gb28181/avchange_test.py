"""Switch the GB28181 stream map in place and decode both sides of a cascade."""

import concurrent.futures
import contextlib
from pathlib import Path
import re
import socket
import struct
import subprocess
import tempfile
import threading
import time
import urllib.error

from smoke_test import CHANNELS, DEVICE, HERE, HOST, Camera, chunk, encode, free_port, http, pes, ready, service


def samples():
    avc = encode("color=blue:size=320x240", "-frames:v", "1", "-c:v", "libx264", "-f", "h264")
    gop = encode("color=red:size=480x270", "-frames:v", "2", "-c:v", "libx265",
                 "-x265-params", "log-level=error:aud=1:bframes=0", "-f", "hevc")
    # Split at the second HEVC access unit delimiter.
    _, second = re.finditer(rb"\x00\x00\x00?\x01\x46\x01", gop)
    hevc, predicted = gop[:second.start()], gop[second.start():]

    resized = encode("color=red:size=640x360", "-frames:v", "1", "-c:v", "libx265",
                     "-x265-params", "log-level=error", "-f", "hevc")

    def aac(rate):
        data = encode(f"sine=sample_rate={rate}", "-frames:a", "1", "-c:a", "aac", "-f", "adts")
        return data[:((data[3] & 3) << 11) | (data[4] << 3) | (data[5] >> 5)]

    return predicted, [
        (0x1b, avc, 0x90, bytes([0xd5]) * 512, 8000),
        (0x24, hevc, 0x90, bytes([0xd5]) * 512, 8000),
        (0x24, resized, 0x90, bytes([0xd5]) * 512, 8000),
        (0x24, resized, 0x0f, aac(16000), 16000),
        (0x24, resized, 0x0f, aac(8000), 8000),
        (0x1b, avc, 0, b"", 0),
        (0x1b, avc, 0x91, bytes([0xff]) * 512, 8000),
    ]


def decode(url, expected, size):
    result = subprocess.run(["ffmpeg", "-nostdin", "-hide_banner", "-xerror", "-analyzeduration", "300000",
                             "-rtsp_transport", "tcp", "-i", url, "-t", "0.4", "-map", "0:v", "-map", "0:a?",
                             "-f", "framemd5", "-"], capture_output=True, timeout=9)
    log = result.stderr.decode(errors="replace").split("Stream mapping:")[0]
    v, _, a, _, rate = expected
    assert result.returncode == 0 and b"\n0," in result.stdout, result.stderr
    assert ("Video: h264" if v == 0x1b else "Video: hevc") in log, log
    assert size in log, log
    if a:
        codec = {0x90: "pcm_alaw", 0x91: "pcm_mulaw", 0x0f: "aac"}[a]
        assert "Audio: " + codec in log and f"{rate} Hz" in log and b"\n1," in result.stdout, log
    else:
        assert "Audio:" not in log, log


def exercise(api, rtsp, mode, stages, predicted, cam, ctrl):
    def receiver(name, ssrc):
        return http(api + "gb28181/open", "POST", dict(
            stream=name, ip=HOST, ssrc=str(ssrc), transport=mode, multiplex=True))["data"]

    play = f"{ctrl}/devices/{DEVICE}/play/{CHANNELS[0]}"
    with concurrent.futures.ThreadPoolExecutor() as pool:
        task = pool.submit(http, play + "?transport=" + mode, "POST")
        cam.answer("INVITE")
        cam.receive("ACK ")
        call = task.result()
    path = call["path"]
    source = http(api + "gb28181/get/" + path)["data"]
    relay = receiver("relay", 102)
    assert source["port"] == relay["port"]
    seq, pts = 0, 90000

    def publish(stop, index, stage):
        nonlocal seq, pts
        v, video, a, audio, rate = stage
        tracks = bytes([v, 224, 0, 0]) + (bytes([a, 192, 0, 0]) if a else b"")
        psm = chunk(188, bytes([224 + index, 255, 0, 0, 0, len(tracks)]) + tracks + bytes(4))
        step = 11520 if a == 15 and rate == 8000 else 5760
        while not stop.is_set():
            # Simulate losing the first HEVC IDR. Keep publishing non-IRAP
            # slices until the platform asks this channel for a keyframe.
            frame = predicted if index == 1 and not requested.is_set() else video
            pack = bytes.fromhex("000001ba440004000401000003f8") + psm + pes(224, pts, frame)
            if a:
                pack += pes(192, pts, audio)
            mtu = min(1200, len(pack)//4) if mode == "udp" else 1200
            packets = []
            for pos in range(0, len(pack), mtu):
                pt = 224 if pos + mtu >= len(pack) else 96
                packets.append(struct.pack("!BBHII", 128, pt, seq % 65536, pts, int(call["ssrc"])) + pack[pos:pos+mtu])
                seq += 1
            if mode == "udp":
                # Check source and relay decoding while every PS pack arrives out of order.
                packets[:2] = [packets[1], packets[1], packets[0], packets[0]]
            for pkt in packets:
                sock.sendall(struct.pack("!H", len(pkt)) + pkt if mode == "tcp" else pkt)
            pts += step
            stop.wait(step / 90000)

    with socket.socket(type=socket.SOCK_STREAM if mode == "tcp" else socket.SOCK_DGRAM) as sock, \
            concurrent.futures.ThreadPoolExecutor() as pool, contextlib.ExitStack() as cleanup:
        sock.connect((HOST, source["port"]))
        for index, stage in enumerate(stages):
            stop = threading.Event()
            requested = threading.Event()
            task = pool.submit(publish, stop, index, stage)
            try:
                if index == 1:
                    # Also cover a device without IFrameCmd support. Its next
                    # periodic IDR must still be forwarded on the same sender.
                    msg = cam.answer("MESSAGE", "200 OK" if mode == "udp" else "501 Not Implemented")
                    assert "<CmdType>DeviceControl</CmdType>" in msg and "<IFrameCmd>Send</IFrameCmd>" in msg
                    assert f"<DeviceID>{CHANNELS[0]}</DeviceID>" in msg
                    waiting = http(api + "gb28181/get/" + path)["data"]
                    assert waiting["waitingKeyFrame"] and waiting["skippedVideoFrames"] > 0, waiting
                    try:
                        http(play + "/keyframe", "POST")
                    except urllib.error.HTTPError as exc:
                        assert exc.code == 429
                    else:
                        raise AssertionError("manual requests must share the automatic cooldown")
                    if mode == "tcp":
                        time.sleep(0.6)
                        waiting = http(api + "gb28181/get/" + path)["data"]
                    assert waiting["waitingKeyFrame"] and waiting["skippedVideoFrames"] > 0, waiting
                    requested.set()
                time.sleep(0.35)
                if not index:
                    sender = http(api + "gb28181/send/open", "POST", dict(
                        stream=path, localIP=HOST, remoteAddr=relay["localAddr"], ssrc="102",
                        transport="udp" if mode == "udp" else "tcp-active"))
                    time.sleep(0.35)
                if index == 1:
                    # A player negotiated for H.264 must reconnect for H.265.
                    player.wait(timeout=4)
                for item in (source, relay):
                    current = http(api + "gb28181/get/" + item["stream"])["data"]
                    assert not current.get("waitingKeyFrame"), current
                    assert current["online"] and current["id"] == item["id"] and current["port"] == item["port"], current
                size = "320x240" if stage[0] == 0x1b else ("480x270" if index == 1 else "640x360")
                readers = [pool.submit(decode, f"rtsp://{HOST}:{rtsp}/{name}", stage, size)
                           for name in (path, "relay")]
                for reader in readers:
                    reader.result()
                current = http(api + "gb28181/send/get/" + sender["id"])
                assert current["localPort"] == sender["localPort"] and int(current["ssrc"]) == 102, current
                for name in (path, "relay"):
                    info = http(api + "paths/get/" + name)["source"]["gb28181"]
                    assert info["decodeErrors"] == info["inboundRTPPacketsLost"] == 0, info
                    assert not info["waitingKeyFrame"], info
                    if name == path and index >= 1:
                        assert info["skippedVideoFrames"] > 0, info
                    if name == path and mode == "udp":
                        assert info["inboundRTPPacketsReordered"] > 0 and info["inboundRTPPacketsLate"] > 0, info
                if not index:
                    player = subprocess.Popen(["ffmpeg", "-nostdin", "-v", "error", "-rtsp_transport", "tcp",
                                               "-analyzeduration", "300000", "-i", f"rtsp://{HOST}:{rtsp}/relay",
                                               "-c", "copy", "-f", "null", "-"])
                    cleanup.callback(player.wait)
                    cleanup.callback(player.terminate)
                    for _ in range(50):
                        if http(api + "paths/get/relay")["readerCount"]:
                            break
                        time.sleep(0.05)
                    else:
                        raise AssertionError("player did not join before codec change")
                    assert player.poll() is None
                print("PASS", mode, index, size, stage[2], stage[4], flush=True)
            finally:
                stop.set()
                task.result()
        manual = pool.submit(http, play + "/keyframe", "POST")
        assert "<IFrameCmd>Send</IFrameCmd>" in cam.answer("MESSAGE")
        manual.result()
        bye = pool.submit(http, play, "DELETE")
        cam.answer("BYE")
        bye.result()
        http(api + "gb28181/close", "POST", dict(stream="relay", id=relay["id"]))


def main(tmp):
    subprocess.run(["go", "build", "-race", "-o", str(tmp / "mtx"), "."], cwd=HERE.parents[1], check=True)
    subprocess.run(["go", "build", "-race", "-o", str(tmp / "platform"), "."], cwd=HERE, check=True)
    api, rtsp, control, sip = free_port(), free_port(), free_port(), free_port(socket.SOCK_DGRAM)
    (tmp / "test.yml").write_text(f"""api: true
apiAddress: {HOST}:{api}
rtspAddress: {HOST}:{rtsp}
rtspTransports: [tcp]
rtmp: false
srt: false
webrtc: false
hls: false
moq: false
paths: {{}}
""")
    predicted, stages = samples()
    with service(["./mtx", "test.yml"], tmp):
        base = f"http://{HOST}:{api}/v3/"
        ready(base + "paths/list")
        ctrl = f"http://{HOST}:{control}"
        with service(["./platform", "-sip-port", str(sip), "-http", f"{HOST}:{control}",
                      "-mtx", f"http://{HOST}:{api}", "-media-bind", HOST + ":0"], tmp), socket.socket(
                type=socket.SOCK_DGRAM) as sock:
            ready(ctrl + "/devices")
            cam = Camera(sock, sip)
            cam.register(3600)
            for mode in ("udp", "tcp"):
                exercise(base, rtsp, mode, stages, predicted, cam, ctrl)


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as directory:
        main(Path(directory))
