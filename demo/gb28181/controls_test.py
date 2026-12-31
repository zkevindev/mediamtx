"""Check PTZ, historical queries and independent playback dialogs over loopback."""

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
import urllib.request

from smoke_test import URI, Camera, CHANNELS, DEVICE, HERE, HOST, decode, encode, free_port, http, publish, ready, service


def controls(pool, cam, base):
    root = f"{base}/devices/{DEVICE}"
    ch = CHANNELS[0]
    move = pool.submit(http, f"{root}/ptz/{ch}", "POST", dict(action="upLeft", speed=128, durationMs=500))
    assert "A50F010A808000BF" in cam.answer("MESSAGE")
    assert "A50F0100000000B5" in cam.answer("MESSAGE")
    move.result()
    focus = pool.submit(http, f"{root}/ptz/{ch}", "POST", dict(action="focusNear", speed=64, durationMs=300))
    assert "A50F014240000037" in cam.answer("MESSAGE")
    assert "A50F0140000000F5" in cam.answer("MESSAGE")
    focus.result()
    for method, action in [("POST", "Record"), ("DELETE", "StopRecord")]:
        job = pool.submit(http, f"{root}/record/{ch}", method)
        assert f"<RecordCmd>{action}</RecordCmd>" in cam.answer("MESSAGE")
        job.result()
    span = dict(start="2026-01-05T13:00:00+08:00", end="2026-01-05T13:01:00+08:00")
    query = pool.submit(http, f"{root}/records/{ch}", "POST", span)
    request = cam.answer("MESSAGE")
    sn = re.search(r"<SN>(\d+)</SN>", request).group(1)
    assert "<StartTime>2026-01-05T13:00:00</StartTime>" in request
    for sec in [20, 20, 10]:
        cam.message(f"<Response><CmdType>RecordInfo</CmdType><SN>{sn}</SN><DeviceID>{ch}</DeviceID>"
                    f'<SumNum>2</SumNum><RecordList Num="1"><Item><DeviceID>{ch}</DeviceID>'
                    f"<StartTime>2026-01-05T13:00:{sec}</StartTime><EndTime>2026-01-05T13:00:{sec+5}</EndTime>"
                    "</Item></RecordList></Response>")
    assert [item["start"][-2:] for item in query.result()] == ["10", "20"]
    live, playback = f"{root}/play/{ch}", f"{root}/playback/{ch}"
    for url, data in [(live, None), (playback, span)]:
        job = pool.submit(http, url, "POST", data)
        invite = cam.answer("INVITE")
        cam.receive("ACK ")
        info = job.result()
        if data:
            assert f"s=Playback\r\nu={ch}:0\r\n" in invite and info["ssrc"].startswith("1")
            assert "t=1767589200 1767589260" in invite
        else:
            assert "s=Play\r\n" in invite and info["ssrc"].startswith("0")
            live_invite = invite
    dialog = re.search(r"Call-ID: (.+?)\r", invite).group(1)
    for seq, (command, expected) in enumerate([
            (dict(action="pause"), "PauseTime: now"),
            (dict(action="resume"), "Range: npt=now-"),
            (dict(action="seek", offset=12), "Range: npt=12-"),
            (dict(action="speed", scale=0.25), "Scale: 0.25")], 1):
        job = pool.submit(http, playback + "/control", "POST", command)
        request = cam.answer("INFO")
        assert f"Call-ID: {dialog}\r" in request and "Application/MANSRTSP" in request
        method = "PAUSE" if seq == 1 else "PLAY"
        assert f"{method} RTSP/1.0\r\nCSeq: {seq}\r\n{expected}\r\n" in request
        job.result()
    end = (f"<Notify><CmdType>MediaStatus</CmdType><SN>0</SN><DeviceID>{ch}</DeviceID>"
           "<NotifyType>121</NotifyType></Notify>")
    cam.dialog_request(live_invite, "MESSAGE", end, 481)
    with socket.socket(type=socket.SOCK_DGRAM) as other:
        Camera(other, cam.sock.getpeername()[1]).dialog_request(invite, "MESSAGE", end, 403)
    cam.dialog_request(invite, "MESSAGE", end.replace(ch, CHANNELS[1]), 403)
    cam.dialog_request(invite, "MESSAGE", end.replace("121", "122"))
    assert len(http(base + "/sessions")) == 2
    cam.dialog_request(invite, "MESSAGE", end)
    assert f"Call-ID: {dialog}\r" in cam.answer("BYE")
    for _ in range(40):
        if len(http(base + "/sessions")) == 1:
            break
        time.sleep(0.025)
    else:
        raise AssertionError("finished playback not released")
    assert http(base + "/sessions")[0]["path"].startswith("gb/")
    job = pool.submit(http, playback, "POST", span)
    replacement = cam.answer("INVITE")
    cam.receive("ACK ")
    assert job.result()["ssrc"] != info["ssrc"]
    cam.dialog_request(invite, "MESSAGE", end, 481)  # Delayed end of the previous call.
    assert len(http(base + "/sessions")) == 2
    for count, url in enumerate([playback, live]):
        job = pool.submit(http, url, "DELETE")
        bye = cam.answer("BYE")
        if url == playback:
            assert re.search(r"Call-ID: (.+?)\r", replacement).group(0) in bye
        job.result()
        assert len(http(base + "/sessions")) == 1 - count
    print("PASS PTZ, recording controls, fragmented RecordInfo, playback end and immediate replay")


def download(pool, cam, base, api, tmp, transport, complete=False):
    ch = CHANNELS[0]
    url = f"{base}/devices/{DEVICE}/download/{ch}"
    span = dict(start="2026-01-05T13:00:00+08:00", end="2026-01-05T13:01:00+08:00")
    if complete:
        span["end"] = "2026-01-05T13:00:01+08:00"
    tcp = transport == "tcp"
    speed = 2 if tcp else 1
    assert pool.submit(http, url + "?speed=0", "POST", span).exception().code == 400
    job = pool.submit(http, url + ("?transport=tcp&speed=2" if tcp else ""), "POST", span)
    invite = cam.answer("INVITE")
    cam.receive("ACK ")
    info = job.result()
    assert info["path"] == f"gb-download/{DEVICE}/{ch}" and info["ssrc"].startswith("1")
    folder = tmp / "recordings" / info["path"]
    existing = set(folder.glob("*.mp4"))
    assert info["downloadSpeed"] == speed and f"a=downloadspeed:{speed}\r\n" in invite
    assert f"s=Download\r\nu={ch}:0\r\n" in invite and f"t=1767589200 {1767589201 if complete else 1767589260}" in invite
    assert ("a=setup:passive" in invite) == tcp
    receiver = f"http://{HOST}:{api}/v3/gb28181/get/{info['path']}"
    assert http(receiver)["data"]["record"]
    assert pool.submit(http, url, "POST", span).exception().code == 409
    video = encode("color=blue:size=320x240", "-frames:v", "1", "-c:v", "libx264", "-f", "h264")
    audio = encode("sine=sample_rate=16000", "-frames:a", "1", "-c:a", "aac", "-f", "adts")
    with socket.socket(type=socket.SOCK_STREAM if tcp else socket.SOCK_DGRAM) as media:
        media.connect((HOST, info["port"]))
        stop = threading.Event()
        sending = pool.submit(publish, media, tcp, [(int(info["ssrc"]), video)], audio, stop)
        try:
            for _ in range(50):
                if http(receiver)["data"]["online"]:
                    break
                time.sleep(0.05)
            else:
                raise AssertionError("download receiver did not go online")
            assert http(base + "/downloads/" + info["downloadId"])["state"] == "receiving"
            time.sleep(1.6 if complete else 1.1)
        finally:
            stop.set()
            sending.result()
        if tcp:
            cam.dialog_request(invite, "MESSAGE", f"<Notify><CmdType>MediaStatus</CmdType><SN>1</SN>"
                               f"<DeviceID>{ch}</DeviceID><NotifyType>121</NotifyType></Notify>")
        else:
            job = pool.submit(http, url, "DELETE")
        assert re.search(r"Call-ID: (.+?)\r", invite).group(0) in cam.answer("BYE")
        if not tcp:
            job.result()
    assert not http(base + "/sessions")
    assert pool.submit(http, receiver).exception().code == 404
    file, = set(folder.glob("*.mp4")) - existing
    task = http(base + "/downloads/" + info["downloadId"])
    assert task["finalized"]
    if complete:
        assert task["state"] == "completed" and task["progress"] == 1, task
    else:
        assert task["state"] == "partial" and 0 < task["progress"] < 1, task
    assert task["recordedBytes"] == file.stat().st_size and task["segmentCount"] == 1
    decode(str(file))
    print("PASS Download SDP, receiver recording, file audio/video decode and release", transport, task["state"])


def recover_playback(pool, cam, base, api, rtsp, transport):
    ch = CHANNELS[0]
    playback = f"{base}/devices/{DEVICE}/playback/{ch}"
    span = dict(start="2026-01-05T13:00:00+08:00", end="2026-01-05T13:01:00+08:00")
    tcp = transport == "tcp"
    video = encode("color=blue:size=320x240", "-frames:v", "1", "-c:v", "libx264", "-f", "h264")
    audio = encode("sine=sample_rate=16000", "-frames:a", "1", "-c:a", "aac", "-f", "adts")
    job = pool.submit(http, playback + "?recover=once&transport=" + transport, "POST", span)
    first = cam.answer("INVITE")
    cam.receive("ACK ")
    original = job.result()
    receiver = f"http://{HOST}:{api}/v3/gb28181/get/{original['path']}"
    initial_id = http(receiver)["data"]["id"]

    def send_until_disconnect(info, replacement):
        with socket.socket(type=socket.SOCK_STREAM if tcp else socket.SOCK_DGRAM) as media:
            media.connect((HOST, info["port"]))
            stop = threading.Event()
            sending = pool.submit(publish, media, tcp, [(int(info["ssrc"]), video)], audio, stop)
            try:
                for _ in range(40):
                    state = http(receiver)["data"]
                    if state["online"] and state["inboundRTPPackets"] > 5:
                        break
                    time.sleep(0.05)
                else:
                    raise AssertionError("no media during playback")
                if replacement:
                    assert state["id"] != initial_id
                    decode(f"rtsp://{HOST}:{rtsp}/{info['path']}")
                else:
                    job = pool.submit(http, playback + "/control", "POST", dict(action="seek", offset=12))
                    cam.answer("INFO")
                    job.result()
                    time.sleep(1.2)
            finally:
                stop.set()
                sending.result()

    send_until_disconnect(original, False)
    # The device silently closes TCP or stops sending UDP, without BYE or 121.
    assert re.search(r"Call-ID: (.+?)\r", first).group(0) in cam.answer("BYE")
    retry = cam.answer("INVITE")
    cam.receive("ACK ")
    t = int(re.search(r"t=(\d+) 1767589260", retry).group(1))
    assert 1767589212 <= t < 1767589216, t
    for _ in range(40):
        current, = http(base + "/sessions")
        if current.get("recoveredAt") and current["port"]:
            break
        time.sleep(0.025)
    assert current["ssrc"] != original["ssrc"] and current["transport"] == transport
    assert f"y={current['ssrc']}" in retry and current["path"] == original["path"]
    end = (f"<Notify><CmdType>MediaStatus</CmdType><SN>1</SN><DeviceID>{ch}</DeviceID>"
           "<NotifyType>121</NotifyType></Notify>")
    cam.dialog_request(first, "MESSAGE", end, 481)
    send_until_disconnect(current, True)
    # The retry budget must be exhausted even if the new stream was healthy.
    assert re.search(r"Call-ID: (.+?)\r", retry).group(0) in cam.answer("BYE")
    assert http(base + "/sessions") == []
    print("PASS single playback recovery, stale end, new media decode and retry limit", transport)


def long_pause(pool, cam, base, api, transport):
    playback = f"{base}/devices/{DEVICE}/playback/{CHANNELS[0]}"
    span = dict(start="2026-01-05T13:00:00+08:00", end="2026-01-05T13:01:00+08:00")
    video = encode("color=blue:size=320x240", "-frames:v", "1", "-c:v", "libx264", "-f", "h264")
    audio = encode("sine=sample_rate=16000", "-frames:a", "1", "-c:a", "aac", "-f", "adts")
    job = pool.submit(http, playback + "?transport=" + transport, "POST", span)
    cam.answer("INVITE")
    cam.receive("ACK ")
    info = job.result()
    path = info["path"]
    receiver = f"http://{HOST}:{api}/v3/gb28181/get/{path}"
    original = http(receiver)["data"]["id"]

    def packets():
        return http(f"http://{HOST}:{api}/v3/paths/get/{path}")["source"]["gb28181"]["inboundRTPPackets"]

    def control(action, reject=False):
        job = pool.submit(http, playback + "/control", "POST", dict(action=action))
        cam.answer("INFO", "488 Not Acceptable Here" if reject else "200 OK")
        if reject:
            assert job.exception().code == 502
        else:
            job.result()

    tcp = transport == "tcp"
    with socket.socket(type=socket.SOCK_STREAM if tcp else socket.SOCK_DGRAM) as media:
        media.connect((HOST, info["port"]))
        stop, paused = threading.Event(), threading.Event()
        sending = pool.submit(publish, media, tcp, [(int(info["ssrc"]), video)], audio, stop, paused)
        try:
            for _ in range(50):
                if http(receiver)["data"]["online"]:
                    break
                time.sleep(0.05)
            else:
                raise AssertionError("playback did not start")
            control("pause", reject=True)
            assert not http(base + "/sessions")[0].get("paused")
            control("pause")
            paused.set()
            time.sleep(0.2)
            before = packets()
            control("resume", reject=True)
            time.sleep(3.5)  # Exceed both readTimeout and -media-timeout.
            state, = http(base + "/sessions")
            assert state["paused"] and state["online"] and packets() == before
            control("resume")
            paused.clear()
            for _ in range(50):
                if packets() > before:
                    break
                time.sleep(0.05)
            else:
                raise AssertionError("no RTP after resume")
            assert http(receiver)["data"]["id"] == original
            assert not http(base + "/sessions")[0].get("paused")
        finally:
            stop.set()
            sending.result()
    # Once PLAY succeeds, normal idle expiry must take over again.
    cam.answer("BYE")
    assert http(base + "/sessions") == []
    print("PASS long pause, rejected controls, RTP resume and idle expiry", transport)


def talk(pool, cam, base, mode, codec, payload, *, want="auto", delayed=False, refuse=False):
    tcp = mode != "udp"
    ch = CHANNELS[0]
    url = f"{base}/devices/{DEVICE}/talk/{ch}?transport={want}"
    samples = bytes(range(160)) * 5

    def acknowledge(response):
        h = dict(line.split(": ", 1) for line in response.split("\r\n\r\n", 1)[0].split("\r\n")[1:])
        # A non-2xx response needs an ACK with the original transaction branch.
        via = h["Via"] if not response.startswith("SIP/2.0 200") else (
            f"SIP/2.0/UDP {HOST}:{cam.sock.getsockname()[1]};branch=z9hG4bKack{cam.seq}")
        ack = (f"ACK {URI} SIP/2.0\r\nVia: {via}\r\nFrom: {h['From']}\r\nTo: {h['To']}\r\n"
               f"Call-ID: {h['Call-ID']}\r\nCSeq: {cam.seq} ACK\r\nMax-Forwards: 70\r\nContent-Length: 0\r\n\r\n")
        cam.sock.send(ack.encode())

    def upload():
        req = urllib.request.Request(url, data=samples, headers={"Content-Type": "audio/" + codec})
        with urllib.request.urlopen(req, timeout=15) as response:
            assert response.headers["X-GB28181-Transport"] == mode
            return response.status

    with contextlib.ExitStack() as stack:
        media = stack.enter_context(socket.socket(type=socket.SOCK_STREAM if tcp else socket.SOCK_DGRAM))
        media.bind((HOST, 0))
        proto = "TCP/RTP/AVP" if tcp else "RTP/AVP"
        setup = "passive" if mode == "tcp-active" else "active"
        extra = f"a=setup:{setup}\r\na=connection:new\r\n" if tcp else ""
        if mode == "tcp-active" and not (delayed or refuse):
            media.listen(1)
        sdp = (f"v=0\r\no={DEVICE} 0 0 IN IP4 {HOST}\r\ns=Play\r\nc=IN IP4 {HOST}\r\nt=0 0\r\n"
               f"m=audio {media.getsockname()[1]} {proto} {payload}\r\na=recvonly\r\n"
               f"a=rtpmap:{payload} {codec}/8000\r\n{extra}y=0100000001\r\n")
        if mode == "udp" and codec == "PCMA":
            # Dahua offers both raw G.711 and PS and can put the SSRC in a=y.
            sdp = sdp.replace("RTP/AVP 8\r", "RTP/AVP 8 96\r").replace(
                "PCMA/8000\r\ny=", "PCMA/8000/1\r\na=rtpmap:96 PS/90000\r\na=y:")
            sdp += "a=f:v/0/0/0/0/0a/1/8/1\r\nf=v/0/0/0/0/0a/1/8/1\r\n"
        denied = cam.request("INVITE", "Content-Type: application/sdp\r\n", sdp)
        assert denied.startswith("SIP/2.0 403")
        acknowledge(denied)
        job = pool.submit(upload)
        notice = cam.answer("MESSAGE")
        assert "<CmdType>Broadcast</CmdType>" in notice and f"<TargetID>{ch}</TargetID>" in notice
        sn = re.search(r"<SN>(\d+)</SN>", notice).group(1)
        cam.message(f"<Response><CmdType>Broadcast</CmdType><SN>{sn}</SN><DeviceID>{ch}</DeviceID>"
                    "<Result>OK</Result></Response>")
        answer = cam.request("INVITE", "Content-Type: application/sdp\r\n", sdp)
        if want not in ("auto", mode):
            assert "488 " in answer, answer
            acknowledge(answer)
            assert job.exception().code == 502
            print("PASS rejected mismatched transport", mode, want)
            return
        assert "200 OK" in answer and "a=sendonly" in answer and "y=0100000001\r\n" in answer, answer
        if codec == "PCMA":
            assert "f=v/////a/1/8/1" in answer
        port = int(re.search(rf"m=audio (\d+) {proto} {payload}", answer).group(1))
        if tcp:
            assert "a=setup:" + mode.removeprefix("tcp-") + "\r\na=connection:new" in answer
        if mode == "tcp-passive":
            media.settimeout(3)
            media.connect((HOST, port))
        if not (delayed or refuse):
            media.settimeout(0.08)
            try:
                if mode == "tcp-active":
                    media.accept()[0].close()
                else:
                    media.recv(512)
                raise AssertionError("media started before ACK")
            except TimeoutError:
                pass
        acknowledge(answer)
        if refuse:
            cam.answer("BYE")
            assert job.exception().code == 502
            print("PASS failed active dial released the dialog")
            return
        if mode == "tcp-active":
            if delayed:
                time.sleep(0.1)
                media.listen(1)
            media.settimeout(3)
            conn, peer = media.accept()
            assert peer == (HOST, port)
            media = stack.enter_context(conn)
        media.settimeout(3)
        if tcp:
            reader = stack.enter_context(media.makefile("rb"))
        received = bytearray()
        for i in range(5):
            if tcp:
                size, = struct.unpack("!H", reader.read(2))
                pkt = reader.read(size)
            else:
                pkt, peer = media.recvfrom(512)
                assert peer == (HOST, port)
            assert len(pkt) == 172
            version, pt, seq, stamp, ssrc = struct.unpack("!BBHII", pkt[:12])
            assert version == 128 and pt == (payload + (128 if not i else 0)) and ssrc == 100000001
            if i:
                assert seq == (prev + 1) % 65536 and stamp == (last + 160) % 2**32
            prev, last = seq, stamp
            received.extend(pkt[12:])
        assert received == samples
        cam.answer("BYE")
        assert job.result() == 204
    print("PASS Broadcast, reverse INVITE, ACK, 5 RTP packets and BYE", mode, codec)


def duplex(pool, cam, base, rtsp):
    live = f"{base}/devices/{DEVICE}/play/{CHANNELS[0]}"
    video = encode("color=blue:size=320x240", "-frames:v", "1", "-c:v", "libx264", "-f", "h264")
    audio = encode("sine=sample_rate=16000", "-frames:a", "1", "-c:a", "aac", "-f", "adts")
    audio = audio[:((audio[3] & 3) << 11) | (audio[4] << 3) | (audio[5] >> 5)]
    job = pool.submit(http, live, "POST")
    cam.answer("INVITE")
    cam.receive("ACK ")
    info = job.result()
    with socket.socket(type=socket.SOCK_DGRAM) as media:
        media.connect((HOST, info["port"]))
        stop = threading.Event()
        sending = pool.submit(publish, media, False, [(int(info["ssrc"]), video)], audio, stop)
        try:
            for _ in range(100):
                if http(base + "/sessions")[0]["online"]:
                    break
                time.sleep(0.05)
            else:
                raise AssertionError("live uplink unavailable")
            reader = pool.submit(subprocess.run, ["ffmpeg", "-nostdin", "-xerror", "-v", "error",
                                 "-rtsp_transport", "tcp", "-analyzeduration", "200000", "-i",
                                 f"rtsp://{HOST}:{rtsp}/{info['path']}", "-t", "1", "-map", "0:a",
                                 "-f", "framemd5", "-"], capture_output=True, timeout=10, check=True)
            time.sleep(0.2)
            talk(pool, cam, base, "udp", "PCMA", 8)
            assert http(base + "/sessions")[0]["online"]
            assert reader.result().stdout.count(b"\n0,") >= 10
        finally:
            stop.set()
            sending.result()
    job = pool.submit(http, live, "DELETE")
    cam.answer("BYE")
    job.result()
    print("PASS simultaneous live AAC uplink and PCMA downlink")


def main(tmp):
    for name, cwd in [("mtx", HERE.parents[1]), ("platform", HERE)]:
        subprocess.run(["go", "build", "-race", "-o", str(tmp / name), "."], cwd=cwd, check=True)
    api, ctrl, sip, rtsp = free_port(), free_port(), free_port(socket.SOCK_DGRAM), free_port()
    (tmp / "test.yml").write_text(f"""api: true
apiAddress: {HOST}:{api}
readTimeout: 1500ms
rtspAddress: {HOST}:{rtsp}
rtspTransports: [tcp]
rtmp: false
srt: false
webrtc: false
hls: false
moq: false
paths: {{}}
""")
    with contextlib.ExitStack() as stack:
        stack.enter_context(service(["./mtx", "test.yml"], tmp))
        ready(f"http://{HOST}:{api}/v3/paths/list")
        stack.enter_context(service(["./platform", "-sip-port", str(sip), "-http", f"{HOST}:{ctrl}",
                                     "-mtx", f"http://{HOST}:{api}", "-media-bind", HOST + ":0",
                                     "-media-timeout", "3"], tmp))
        base = f"http://{HOST}:{ctrl}"
        ready(base + "/devices")
        pool = stack.enter_context(concurrent.futures.ThreadPoolExecutor())
        cam = Camera(stack.enter_context(socket.socket(type=socket.SOCK_DGRAM)), sip)
        cam.register(3600)
        controls(pool, cam, base)
        for transport in ("tcp", "udp"):
            long_pause(pool, cam, base, api, transport)
            download(pool, cam, base, api, tmp, transport)
            if transport == "tcp":
                download(pool, cam, base, api, tmp, transport, complete=True)
            recover_playback(pool, cam, base, api, rtsp, transport)
        alarm_url = f"{base}/devices/{DEVICE}/alarm/{CHANNELS[0]}"
        for action, cmd in [("arm", "SetGuard"), ("disarm", "ResetGuard"), ("reset", "ResetAlarm")]:
            job = pool.submit(http, alarm_url, "POST", {"action": action})
            assert f">{cmd}<" in cam.answer("MESSAGE")
            job.result()
        body = (f"<Notify><CmdType>Alarm</CmdType><SN>42</SN><DeviceID>{DEVICE}</DeviceID>"
                "<AlarmMethod>2</AlarmMethod><AlarmType>1</AlarmType></Notify>")
        for _ in range(2):
            cam.message(body)
            ack = cam.answer("MESSAGE")
            assert "<Response><CmdType>Alarm</CmdType><SN>42</SN>" in ack and "<Result>OK</Result>" in ack
        events = http(base + "/alarms?device=" + DEVICE)
        assert len(events) == 1 and events[0]["type"] == "1"
        assert http(base + "/alarms?target=" + CHANNELS[0]) == []
        assert http(base + "/stats")["alarms"] == 1
        print("PASS alarm acknowledgement, deduplication and filtering")
        duplex(pool, cam, base, rtsp)
        talk(pool, cam, base, "udp", "PCMA", 8, want="tcp-active")
        talk(pool, cam, base, "tcp-active", "PCMA", 8, refuse=True)
        talk(pool, cam, base, "tcp-active", "PCMA", 8, delayed=True)
        talk(pool, cam, base, "tcp-passive", "PCMA", 8)
        for mode in ("udp", "tcp-passive", "tcp-active"):
            talk(pool, cam, base, mode, "PCMU", 0, want=mode)
        cam.register(0)


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as directory:
        main(Path(directory))
