"""Exercise JT/T 808 negotiation and fragmented JT/T 1078 UDP without a JAR."""
from concurrent.futures import ThreadPoolExecutor
from functools import reduce
import json
import operator
from pathlib import Path
import socket
import struct
import subprocess
import tempfile
import time

from testlib import expect_error, platform, request, wait_for

SIM = "13800000001"
BCD = bytes.fromhex(SIM.zfill(12))
HOST = "127.0.0.1"


def send(conn, mid, seq, body, bcd=BCD):
    data = struct.pack(">HH6sH", mid, len(body), bcd, seq) + body
    data += bytes([reduce(operator.xor, data)])
    conn.sendall(b"\x7e" + data.replace(b"\x7d", b"\x7d\x01").replace(b"\x7e", b"\x7d\x02") + b"\x7e")


def receive(conn, expected, bcd=BCD):
    assert conn.recv(1) == b"\x7e"
    data = bytearray()
    while True:
        b = conn.recv(1)
        assert b and len(data) < 2100
        if b == b"\x7e":
            break
        data.extend(b)
    data = data.replace(b"\x7d\x02", b"\x7e").replace(b"\x7d\x01", b"\x7d")
    assert reduce(operator.xor, data) == 0
    mid, size, sim, seq = struct.unpack(">HH6sH", data[:12])
    assert (mid, sim, size) == (expected, bcd, len(data)-13)
    return seq, data[12:-1]


def packets(path):
    meta = subprocess.check_output(["ffprobe", "-v", "error", "-show_entries", "packet=pos,size,flags",
                                    "-of", "json", path])
    data = path.read_bytes()
    for pkt in json.loads(meta)["packets"]:
        pos = int(pkt["pos"])
        yield data[pos:pos+int(pkt["size"])], "K" in pkt["flags"]


def samples(work):
    # Generate a short closed GOP and ADTS frames. The demuxer supplies
    # access unit boundaries so a single video frame can span many datagrams.
    video, audio = work / "test.hevc", work / "test.aac"
    subprocess.run(["ffmpeg", "-nostdin", "-loglevel", "error", "-f", "lavfi", "-i",
                    "testsrc2=size=320x180:rate=10", "-f", "lavfi", "-i", "sine=sample_rate=16000",
                    "-frames:v", "10", "-c:v", "libx265", "-preset", "ultrafast", "-x265-params",
                    "pools=1:frame-threads=1:repeat-headers=1:log-level=error:aud=1:bframes=0:keyint=10:scenecut=0",
                    "-f", "hevc", video, "-frames:a", "16", "-c:a", "aac", "-f", "adts", audio],
                   timeout=20, check=True)
    v, a = list(packets(video)), list(packets(audio))
    assert len(v) == 10 and v[0][1] and len(v[0][0]) > 950 and len(a) >= 16
    return v, a


def transparent(seq):
    return struct.pack(">4sBBH6sBBHB", b"01cd", 0x81, 0x80, seq, BCD, 2, 0x40, 1, 7)


def send_frame(sock, seq, ts, kind, payload, *, scramble=False, repeat=False, first_only=False, interleave=False):
    batch = []
    for offset in range(0, len(payload), 950):
        part = payload[offset:offset+950]
        last = offset + len(part) == len(payload)
        frag = (0 if last else 1) if offset == 0 else (2 if last else 3)
        pt = 19 if kind == 3 else 99
        data = struct.pack(">4sBBH6sBBQ", b"01cd", 0x81, pt | (0x80 if last else 0), seq,
                           BCD, 2, (kind << 4) | frag, ts)
        if kind != 3:
            data += struct.pack(">HH", ts % 1000, 100)
        batch.append(data + struct.pack(">H", len(part)) + part)
        seq = (seq + 1) & 65535
        if interleave and offset == 0:
            assert not last
            batch.append(transparent(seq))
            seq = (seq+1) & 65535
        if first_only:
            assert not last
            break
    if scramble:
        # The very first datagram is a continuation after the sequence wrap.
        batch[:2] = [batch[1], batch[1], batch[0], batch[0]]
    if repeat:
        # A TCP gateway repeats a delayed first fragment while the frame
        # is still incomplete, and an adjacent copy of the last fragment.
        assert len(batch) >= 3
        batch.insert(2, batch[0])
        batch.append(batch[-1])
    for packet in batch:
        sock.sendall(packet)
    return seq


def decode(url):
    result = subprocess.check_output(["ffmpeg", "-nostdin", "-loglevel", "error", "-xerror",
                                      "-rtsp_transport", "tcp", "-timeout", "5000000", "-analyzeduration",
                                      "1000000", "-i", url, "-map", "0:v", "-map", "0:a", "-t", "2",
                                      "-fps_mode:v", "passthrough", "-f", "framemd5", "-"], timeout=12, text=True)
    frames = result.splitlines()
    assert "320x180" in result and "16000" in result
    assert sum(x.startswith("0,") for x in frames) >= 10
    assert sum(x.startswith("1,") for x in frames) >= 15


def exercise(control, api, rtsp, port, v, a):
    with socket.create_connection((HOST, port), timeout=6) as conn, ThreadPoolExecutor(2) as task:
        send(conn, 0x0100, 1, bytes(37))
        _, registration = receive(conn, 0x8100)
        assert registration[:3] == b"\x00\x01\x00"
        send(conn, 0x0102, 2, registration[3:])
        assert receive(conn, 0x8001)[1] == bytes.fromhex("0002010200")
        url = f"{control}/devices/{SIM}/live/2"
        opened = task.submit(request, url + "?transport=udp&streamType=sub&sequenceMode=all", {})
        seq, body = receive(conn, 0x9101)
        assert body[1:body[0]+1].decode() == HOST
        tcp, udp, ch, kind, sub = struct.unpack(">HHBBB", body[body[0]+1:])
        assert (tcp, ch, kind, sub) == (0, 2, 0, 1) and udp != 0
        send(conn, 1, 3, struct.pack(">HHB", seq, 0x9101, 0))
        session = opened.result()
        assert session["transport"] == "udp" and session["port"] == udp
        stream = session["stream"]
        pending = request(url)
        assert pending["source"]["sequenceMode"] == "all"
        assert pending["id"] == session["id"] and pending["state"] == "waitingMedia" and not pending["online"]
        expect_error(404, url.replace("/live/", "/talk/"), None)
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sock:
            sock.connect((HOST, udp))
            start = time.monotonic()
            reader = upper_reader = None
            upper = request(api + "/gb28181/open", {"stream": "upper/jt", "ssrc": "1234", "ip": HOST})["data"]
            seq, i, j = 65535, 0, 0
            while reader is None or not reader.done() or upper_reader is None or not upper_reader.done():
                ts = min(i * 100, j * 64)
                assert ts < 15000, "reader timeout"
                time.sleep(max(0, start + ts/1000 - time.monotonic()))
                if ts == i * 100:
                    data, key = v[i % len(v)]
                    seq = send_frame(sock, seq, ts, 0 if key else 1, data, scramble=i == 0, interleave=i == 10)
                    i += 1
                else:
                    seq = send_frame(sock, seq, ts, 3, a[j % len(a)][0])
                    j += 1
                if reader is None and i >= 4:
                    path_url = api + "/paths/get/" + stream
                    wait_for(lambda: request(path_url)["inboundVideoFrames"] > 0)
                    info = request(path_url)
                    assert info["online"] and info["inboundVideoFrames"] > 0, info
                    assert [t["codec"] for t in info["tracks2"]] == ["H265", "MPEG-4 Audio"]
                    reader = task.submit(decode, rtsp + "/" + stream)
                    sender = request(api + "/gb28181/send/open", {"stream": stream, "ssrc": upper["ssrc"],
                                      "remoteAddr": upper["localAddr"]})
                if reader is not None and upper_reader is None and i >= 12:
                    if request(api + "/gb28181/get/upper/jt")["data"]["online"]:
                        upper_reader = task.submit(decode, rtsp + "/upper/jt")
            reader.result()
            upper_reader.result()
            request(api + "/gb28181/send/close", {"id": sender["id"]})
            request(api + "/gb28181/close", {"stream": "upper/jt", "id": upper["id"]})
            print("PASS JT1078 to GB28181 cascade H.265/AAC RTSP decode")
            status = request(api + "/paths/get/" + stream)
            source = status["source"]["jt1078"]
            assert status["inboundVideoFrames"] > info["inboundVideoFrames"]
            assert source["transport"] == "udp" and source["decodeErrors"] == source["queueDrops"] == 0
            assert source["reorderedPackets"] == 1 and source["latePackets"] == 2 and source["missingPackets"] == 0
            inputs = [c for c in request(api + "/stats")["connections"] if c["path"] == stream and c["state"] == "publish"]
            assert len(inputs) == 1 and inputs[0]["jt1078"]["listener"]["routes"] == 1
            assert inputs[0]["jt1078"]["inboundPackets"] >= source["inboundPackets"]
            print("PASS UDP H.265/AAC RTSP decode,", source["inboundPackets"], "packets including sequence wrap")

            # Skip one sequence number, then send only predictive pictures and audio.
            # Keep the audio track and withhold video until an actual IRAP arrives.
            ts += 100
            seq = send_frame(sock, (seq+1) & 65535, ts, 1, v[1][0])
            wait_for(lambda: request(url)["source"]["skippedVideoFrames"] == 1)
            before = request(path_url)
            seq = send_frame(sock, seq, ts, 3, a[0][0])
            seq = send_frame(sock, seq, ts+100, 1, v[2][0])
            wait_for(lambda: request(url)["source"]["skippedVideoFrames"] == 2)
            stalled = request(url)
            assert stalled["id"] == session["id"] and stalled["state"] == "waitingKeyFrame" and stalled["online"]
            assert stalled["source"]["missingPackets"] == stalled["source"]["reorderedPackets"] == 1
            assert "remoteAddr" not in stalled["source"] and "listener" not in stalled["source"]
            wait_for(lambda: request(path_url)["inboundBytes"] > before["inboundBytes"])
            assert request(path_url)["inboundVideoFrames"] == before["inboundVideoFrames"]
            seq = send_frame(sock, seq, ts+200, 0, v[0][0])
            wait_for(lambda: request(path_url)["inboundVideoFrames"] == before["inboundVideoFrames"]+1)
            assert request(url)["state"] == "online"

            # A malformed video access unit also breaks prediction without a wire gap.
            seq = send_frame(sock, seq, ts+300, 0, b"\x00\x00\x01\x26")
            seq = send_frame(sock, seq, ts+400, 1, v[1][0])
            wait_for(lambda: request(url)["source"]["skippedVideoFrames"] == 3)
            assert request(url)["source"]["decodeErrors"] == 2
            assert request(path_url)["inboundVideoFrames"] == before["inboundVideoFrames"]+1
            seq = send_frame(sock, seq, ts+500, 0, v[0][0])
            wait_for(lambda: request(url)["state"] == "online")
            assert request(url)["id"] == session["id"]
            print("PASS JT808 waitingMedia, gap, audio continuity, malformed video and keyframe recovery")

            # Abandon a fragmented frame without skipping a packet number.
            # An interrupted audio frame must not stop video prediction.
            wait_for(lambda: request(path_url)["inboundVideoFrames"] == before["inboundVideoFrames"]+2)
            frames = request(path_url)["inboundVideoFrames"]
            seq = send_frame(sock, seq, ts+600, 3, bytes(1000), first_only=True)
            seq = send_frame(sock, seq, ts+610, 3, a[0][0])
            seq = send_frame(sock, seq, ts+700, 1, v[1][0])
            wait_for(lambda: request(path_url)["inboundVideoFrames"] == frames+1)
            status = request(url)
            assert status["state"] == "online" and status["source"]["decodeErrors"] == 3, status
            assert status["source"]["skippedVideoFrames"] == 3
            seq = send_frame(sock, seq, ts+800, 0, v[0][0], first_only=True)
            seq = send_frame(sock, seq, ts+900, 1, v[2][0])
            wait_for(lambda: request(url)["source"]["skippedVideoFrames"] == 4)
            status = request(url)
            assert status["state"] == "waitingKeyFrame" and status["source"]["decodeErrors"] == 4, status
            assert status["source"]["missingPackets"] == 1 and request(path_url)["inboundVideoFrames"] == frames+1
            send_frame(sock, seq, ts+1000, 0, v[0][0])
            wait_for(lambda: request(path_url)["inboundVideoFrames"] == frames+2)
            assert request(url)["state"] == "online"
            print("PASS interrupted audio and video fragments with continuous sequence numbers")
        stopped = task.submit(request, url, method="DELETE")
        seq, body = receive(conn, 0x9102)
        assert body == bytes([2, 0, 0, 0])
        send(conn, 1, 4, struct.pack(">HHB", seq, 0x9102, 0))
        assert stopped.result()["id"] == session["id"]
        assert request(api + "/jt1078/list")["data"] == []
        expect_error(404, url, None)
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as check:
            check.bind((HOST, udp))
        print("PASS JT808 UDP negotiation, stop and port release")

        talk = f"{control}/devices/{SIM}/talk/2"
        opened = task.submit(request, talk + "?transport=udp", {})
        seq, body = receive(conn, 0x9101)
        tcp, udp, ch, kind, sub = struct.unpack(">HHBBB", body[body[0]+1:])
        assert (tcp, ch, kind, sub) == (0, 2, 2, 0)
        send(conn, 1, 5, struct.pack(">HHB", seq, 0x9101, 0))
        session = opened.result()
        target = {"stream": session["stream"], "id": session["id"]}
        expect_error(409, talk + "/audio", b"test")
        expect_error(400, api + "/jt1078/audio", dict(target, pcma="AA==", pcmu="AA=="))
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sock:
            sock.connect((HOST, udp))
            sock.settimeout(3)
            sock.send(struct.pack(">4sBBH6sBBQH", b"01cd", 0x81, 0x86, 1, BCD, 2, 0x30, 0, 160) + bytes(160))
            wait_for(lambda: request(api + "/jt1078/get/" + session["stream"])["data"]["online"])
            for i, codec in enumerate(["pcma", "pcmu"]):
                samples = bytes(range(160))
                request(talk + "/audio?codec=" + codec, samples)
                packet = sock.recv(1024)
                assert packet[:16] == struct.pack(">4sBBH6sBB", b"01cd", 0x81, 0x86+i, i, BCD, 2, 0x30)
                assert packet[24:] == bytes([0, 160]) + samples
        stopped = task.submit(request, talk, method="DELETE")
        seq, _ = receive(conn, 0x9102)
        send(conn, 1, 6, struct.pack(">HHB", seq, 0x9102, 0))
        assert stopped.result()["id"] == session["id"]
        print("PASS UDP talk PCMA/PCMU to the pinned peer")


def test_numbering(api, network, mode, v, a):
    stream = "jt/numbering"
    source = request(api + "/jt1078/open", {"stream": stream, "sim": SIM, "channel": 2,
                                           "transport": network, "sequenceMode": mode})["data"]
    url = api + "/paths/get/" + stream

    def stats():
        return request(url)["source"]["jt1078"]

    with socket.socket(type=socket.SOCK_DGRAM if network == "udp" else socket.SOCK_STREAM) as sock:
        sock.connect((HOST, source["port"]))
        # Transparent traffic cannot claim a route or start a sequence.
        sock.sendall(transparent(123))
        wait_for(lambda: stats()["listener"]["filteredPackets"] == 1)
        assert not stats()["remoteAddr"] and not stats()["inboundPackets"]
        seq = send_frame(sock, 65535, 100, 0, v[0][0], interleave=mode == "all")
        audio_seq = seq
        if mode == "separate":
            audio_seq = 5000 if network == "tcp" else 65535
        audio_seq = send_frame(sock, audio_seq, 100, 3, a[0][0])
        wait_for(lambda: request(url)["inboundVideoFrames"] == 1)
        info = stats()
        assert info["sequenceMode"] == mode and info["decodeErrors"] == info["missingPackets"] == 0, info
        if mode == "separate":
            # Loss on the audio counter must not suppress the next P picture.
            send_frame(sock, (audio_seq+1) & 65535, 200, 3, a[1][0])
            wait_for(lambda: stats()["missingPackets"] == 1)
            seq = send_frame(sock, seq, 200, 1, v[1][0])
            wait_for(lambda: request(url)["inboundVideoFrames"] == 2)
            assert not stats()["waitingKeyFrame"]
            seq = send_frame(sock, (seq+1) & 65535, 300, 1, v[2][0])
            wait_for(lambda: stats()["skippedVideoFrames"] == 1)
            assert stats()["missingPackets"] == 2 and stats()["waitingKeyFrame"]
            seq = send_frame(sock, seq, 400, 0, v[0][0])
            wait_for(lambda: request(url)["inboundVideoFrames"] == 3)
            if network == "tcp":
                # Reset only audio on the same socket. Its next gap must be
                # measured from the new baseline, without stalling video.
                audio_seq = send_frame(sock, 0, 400, 3, a[0][0])
                audio_seq = send_frame(sock, audio_seq, 500, 3, a[1][0])
                send_frame(sock, audio_seq+1, 600, 3, a[2][0])
                send_frame(sock, seq, 500, 1, v[1][0])
                wait_for(lambda: request(url)["inboundVideoFrames"] == 4)
                info = stats()
                assert info["missingPackets"] == 3 and not info["waitingKeyFrame"], info
        else:
            assert info["listener"]["filteredPackets"] == 2
            send_frame(sock, audio_seq, 200, 1, v[1][0])
            wait_for(lambda: request(url)["inboundVideoFrames"] == 2)
            assert stats()["latePackets"] == stats()["decodeErrors"] == 0
    request(api + "/jt1078/close", {"stream": stream, "id": source["id"]})
    print("PASS", network, mode, "sequence mode")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="mtx-udp-") as temp:
        work = Path(temp)
        video, audio = samples(work)
        with platform(work) as (http, api, rtsp, _, port, _):
            exercise(http, api, rtsp, port, video, audio)
            for network in ("udp", "tcp"):
                for mode in ("separate", "all"):
                    test_numbering(api, network, mode, video, audio)
