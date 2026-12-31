"""Run a local GB28181 platform, MediaMTX and a simulated two-channel camera."""

import concurrent.futures
import contextlib
import hashlib
import json
import os
from pathlib import Path
import re
import socket
import struct
import subprocess
import tempfile
import threading
import time
import urllib.error
import urllib.request
import uuid

HERE = Path(__file__).resolve().parent
HOST = "127.0.0.1"
DEVICE = "34020000001110000001"
CHANNELS = ["34020000001320000001", "34020000001320000002"]
REALM = "3402000000"
URI = "sip:34020000002000000001@" + REALM
PASSWORD = uuid.uuid4().hex


def free_port(kind=socket.SOCK_STREAM):
    with socket.socket(type=kind) as sock:
        sock.bind((HOST, 0))
        return sock.getsockname()[1]


def http(url, method="GET", body=None):
    req = urllib.request.Request(url, method=method)
    if body is not None:
        req.add_header("Content-Type", "application/json")
        req.data = json.dumps(body).encode()
    with urllib.request.urlopen(req, timeout=12) as res:
        return json.loads(res.read() or b"null")


def ready(url):
    for _ in range(100):
        try:
            http(url)
            return
        except OSError:
            time.sleep(0.05)
    raise RuntimeError("startup timeout: " + url)


@contextlib.contextmanager
def service(args, cwd, *, password=PASSWORD):
    env = {k: v for k, v in os.environ.items() if not k.startswith(("MTX_", "RTSP_"))}
    if password is None:
        env.pop("GB28181_PASSWORD", None)
    else:
        env["GB28181_PASSWORD"] = password
    env["GB28181_WEBHOOK_SECRET"] = PASSWORD
    proc = subprocess.Popen(args, cwd=cwd, env=env)
    try:
        yield
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=12)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()
        if proc.returncode not in (0, -15):
            raise RuntimeError(f"{args[0]} exited with {proc.returncode}")


class Camera:
    def __init__(self, sock, port):
        self.sock = sock
        sock.connect((HOST, port))
        sock.settimeout(5)
        self.contact = f"<sip:{DEVICE}@{HOST}:{sock.getsockname()[1]}>"
        self.seq = 0

    def receive(self, prefix):
        msg = self.sock.recv(65535).decode()
        assert msg.startswith(prefix), msg
        return msg

    def request(self, method, headers="", body=""):
        self.seq += 1
        branch = uuid.uuid4().hex
        msg = (f"{method} {URI} SIP/2.0\r\n"
               f"Via: SIP/2.0/UDP {HOST}:{self.sock.getsockname()[1]};branch=z9hG4bK{branch};rport\r\n"
               f"From: <sip:{DEVICE}@{REALM}>;tag=device\r\nTo: <sip:{DEVICE}@{REALM}>\r\n"
               f"Contact: {self.contact}\r\nCall-ID: {branch}\r\nCSeq: {self.seq} {method}\r\n"
               f"Max-Forwards: 70\r\n{headers}Content-Length: {len(body.encode())}\r\n\r\n{body}")
        self.sock.send(msg.encode())
        return self.receive("SIP/2.0 ")

    def register(self, expires, version=None):
        headers = f"Expires: {expires}\r\n"
        if version:
            headers += f"X-GB-Ver: {version}\r\n"
        res = self.request("REGISTER", headers)
        assert "401 Unauthorized" in res and "X-GB-Ver: 3.0" in res, res
        nonce = re.search(r'nonce="([^"]+)"', res).group(1)

        def md5(value):
            return hashlib.md5(value.encode()).hexdigest()

        a1 = md5(f"{DEVICE}:{REALM}:{PASSWORD}")
        a2 = md5(f"REGISTER:{URI}")
        response = md5(f"{a1}:{nonce}:{a2}")
        auth = (f'Authorization: Digest username="{DEVICE}", realm="{REALM}", '
                f'nonce="{nonce}", uri="{URI}", response="{response}", algorithm=MD5\r\n')
        res = self.request("REGISTER", headers + auth)
        assert res.startswith("SIP/2.0 200") and "X-GB-Ver: 3.0" in res, res

    def message(self, body):
        res = self.request("MESSAGE", "Content-Type: Application/MANSCDP+xml\r\n", body)
        assert res.startswith("SIP/2.0 200"), res

    def hangup(self, invite):
        self.dialog_request(invite, "BYE")

    def dialog_request(self, invite, method, body="", status=200):
        self.seq += 1
        head = invite.split("\r\n\r\n", 1)[0]
        h = dict(line.split(": ", 1) for line in head.split("\r\n")[1:])
        content = "Content-Type: Application/MANSCDP+xml\r\n" if body else ""
        msg = (f"{method} {URI} SIP/2.0\r\n"
               f"Via: SIP/2.0/UDP {HOST}:{self.sock.getsockname()[1]};branch=z9hG4bK{uuid.uuid4().hex};rport\r\n"
               f"From: {h['To']};tag=cam\r\nTo: {h['From']}\r\nCall-ID: {h['Call-ID']}\r\n"
               f"Max-Forwards: 70\r\nCSeq: {1000 + self.seq} {method}\r\n{content}"
               f"Content-Length: {len(body.encode())}\r\n\r\n{body}")
        self.sock.send(msg.encode())
        self.receive(f"SIP/2.0 {status}")

    def answer(self, method, status="200 OK", *, request=None, negotiated=None, active_port=None):
        req = request or self.receive(method + " ")
        head, body = req.split("\r\n\r\n", 1)
        headers = dict(line.split(": ", 1) for line in head.split("\r\n")[1:])
        out = f"SIP/2.0 {status}\r\n"
        for name in ("Via", "From", "To", "Call-ID", "CSeq"):
            value = headers[name]
            if name == "To" and ";tag=" not in value:
                value += ";tag=cam"
            out += f"{name}: {value}\r\n"
        out += f"Contact: {self.contact}\r\n"
        if method == "INVITE" and status == "200 OK":
            if active_port:
                body = re.sub(r"m=video \d+ ", f"m=video {active_port} ", body)
                body = body.replace("a=setup:active", "a=setup:passive")
            if negotiated:
                body = re.sub(r"y=\d+", "y=" + negotiated, body)
            body = body.replace("recvonly", "sendonly")
            if not active_port:
                body = body.replace("setup:passive", "setup:active")
            out += "Content-Type: application/sdp\r\n"
        else:
            body = ""
        self.sock.send((out + f"Content-Length: {len(body)}\r\n\r\n" + body).encode())
        return req


def encode(*args):
    return subprocess.check_output(["ffmpeg", "-v", "error", "-f", "lavfi", "-i", *args, "pipe:1"])


def chunk(stream_id, body):
    return b"\x00\x00\x01" + struct.pack("!BH", stream_id, len(body)) + body


def pes(stream_id, pts, data):
    stamp = bytes([0x21 | ((pts >> 29) & 14), (pts >> 22) & 255, (pts >> 14 & 254) | 1,
                   (pts >> 7) & 255, (pts << 1 & 254) | 1])
    return chunk(stream_id, b"\x80\x80\x05" + stamp + data)


def publish(sock, tcp, streams, audio, stop, paused=None):
    # A single RTP socket interleaves both SSRCs with independent sequence numbers.
    header = bytes.fromhex("000001ba440004000401000003f8000001bb000c8004e404e17fe0e080c0c020"
                           "000001bc0012e0ff000000081be000000fc0000000000000")
    seq = [0, 0]
    pts = 90000
    while not stop.is_set():
        if paused is not None and paused.is_set():
            stop.wait(0.02)
            continue
        for i, (ssrc, video) in enumerate(streams):
            data = header + pes(224, pts, video) + pes(192, pts, audio)
            for k in range(0, len(data), 1200):
                pt = 224 if k + 1200 >= len(data) else 96
                pkt = struct.pack("!BBHII", 128, pt, seq[i] % 65536, pts, ssrc) + data[k:k+1200]
                seq[i] += 1
                sock.sendall(struct.pack("!H", len(pkt)) + pkt if tcp else pkt)
        pts += 5760  # one 1024-sample AAC frame at 16 kHz
        stop.wait(0.064)


def decode(url):
    transport = ["-rtsp_transport", "tcp"] if url.startswith("rtsp://") else []
    data = subprocess.check_output(["ffmpeg", "-v", "error", "-nostdin", "-xerror", *transport,
                                    "-analyzeduration", "300000", "-i", url, "-t", "0.3",
                                    "-map", "0:v", "-map", "0:a", "-f", "framemd5", "-"], timeout=10)
    assert b"\n0," in data and b"\n1," in data
    return next(line.split(b",")[-1] for line in data.splitlines() if line.startswith(b"0,"))


def check_stats(mtx, dash, metrics, live, flv, mp4, path):
    with contextlib.ExitStack() as readers:
        for port, prefix, ext in [(flv, "", "flv"), (mp4, "", "mp4"),
                                  (live, "flv/", "flv"), (live, "fmp4/", "mp4")]:
            url = f"http://{HOST}:{port}/{prefix}{path}.{ext}?private=test"
            reader = readers.enter_context(urllib.request.urlopen(url, timeout=5))
            assert reader.read(16)
        for _ in range(50):
            stats = http(mtx + "/v3/stats")
            if len(stats["connections"]) == 6:
                break
            time.sleep(0.04)
        assert "private=test" not in json.dumps(stats)
        sources = [c for c in stats["connections"] if c["state"] == "publish"]
        assert len(sources) == 2 and all(c["gb28181"]["inboundRTPPackets"] > 0 for c in sources)
        assert all(not c["kickable"] and c["remoteAddr"] for c in sources)
        outputs = [c for c in stats["connections"] if c["state"] == "read"]
        assert len(outputs) == 4 and all(c["outboundBytes"] > 0 for c in outputs)
        assert {(c["entry"], c["type"]) for c in outputs} == {
            (entry, typ) for entry in ("direct", "unified") for typ in ("httpFlvConn", "httpFmp4Conn")}
        snapshot = http(f"http://{HOST}:{dash}/status")
        assert snapshot["history"][-1]["readers"] == 4 and snapshot["history"][-1]["online"] == 2
        assert len(snapshot["stats"]["connections"]) == 6
        with urllib.request.urlopen(f"http://{HOST}:{metrics}/metrics", timeout=5) as res:
            text = res.read().decode()
        assert text.count("gb28181_listener_routes{") == 1
        for name in ("inbound_bytes", "rtp_packets_reordered", "rtp_packets_late",
                     "waiting_key_frame", "skipped_video_frames"):
            assert text.count("gb28181_" + name + "{") == 2, name
        assert text.count("http_live_connections{") == 4
        victim = outputs[0]
        http(mtx + "/v3/stats/kick/" + victim["type"] + "/" + victim["id"], "POST")
        for _ in range(50):
            after = http(mtx + "/v3/stats")
            if len(after["connections"]) == 5:
                break
            time.sleep(0.04)
        assert len(after["connections"]) == 5
        assert sum(o["active"] for o in after["outputs"]) == 3
        assert sum(o["outboundBytes"] for o in after["outputs"]) >= sum(o["outboundBytes"] for o in stats["outputs"])


def check_reports(mtx, path):
    base = mtx + "/v3/gb28181"
    receiver = http(base + "/open", "POST", {
        "stream": "upper/rtcp", "ip": HOST, "rtcpMux": True, "reorderDelayMs": 200,
    })["data"]
    assert receiver["reorderDelayMs"] == 200 and receiver["rtcpMux"]
    sender = http(base + "/send/open", "POST", {
        "stream": path, "localIP": HOST, "ssrc": receiver["ssrc"],
        "remoteAddr": receiver["localAddr"], "rtcpMux": True, "rtcpTimeout": 3,
    })
    try:
        for _ in range(80):
            s = http(base + "/send/get/" + sender["id"])
            if s.get("rtcpReceiverReports", 0) >= 2:
                assert s["rtcpSenderReports"] >= 2 and s["rtcpRoundTripMs"] >= 0
                assert s["rtcpFractionLost"] == 0 and s["rtcpJitterMs"] >= 0
                return
            time.sleep(0.05)
        raise AssertionError("missing RTCP feedback")
    finally:
        http(base + "/send/close", "POST", {"id": sender["id"]})
        http(base + "/close", "POST", {"stream": receiver["stream"], "id": receiver["id"]})


def cascade(mtx, sessions, tcp):
    base = mtx + "/v3/gb28181"
    senders = []
    for i, session in enumerate(sessions):
        ssrc = str(300000001 + i)
        receiver = http(base + "/open", "POST", {
            "stream": f"upper/{i}", "ip": HOST, "ssrc": ssrc,
            "transport": "tcp-passive" if tcp else "udp", "multiplex": True,
        })["data"]
        senders.append(http(base + "/send/open", "POST", {
            "stream": session["path"], "localIP": HOST, "ssrc": ssrc,
            "remoteAddr": receiver["localAddr"], "multiplex": not tcp,
            "transport": "tcp-active" if tcp else "udp",
        }))
    if not tcp:
        assert senders[0]["localPort"] == senders[1]["localPort"]
    for _ in range(100):
        if all(http(base + f"/get/upper/{i}")["data"]["online"] for i in range(2)):
            return senders
        time.sleep(0.05)
    raise RuntimeError("cascade receivers did not come online")


def check_senders(mtx, expected):
    for _ in range(100):
        active = http(mtx + "/v3/gb28181/send/list")["items"]
        if {s["id"] for s in active} == {s["id"] for s in expected}:
            return
        time.sleep(0.02)
    raise RuntimeError(f"unexpected cascade sessions: {active}")


def exercise(cam, pool, ctrl, flv, mp4, tcp, videos, audio, mtx, dash, metrics, live):
    mode = "tcp" if tcp else "udp"
    sessions = []
    urls = [f"{ctrl}/devices/{DEVICE}/play/{ch}" for ch in CHANNELS]
    for url in urls:
        target = url + "?transport=" + mode + "&profile=sub&profileMode=dahua"
        play = pool.submit(http, target, "POST")
        duplicate = pool.submit(http, target, "POST")
        negotiated = "0200008888" if not sessions else None
        invite = cam.answer("INVITE", negotiated=negotiated)
        cam.receive("ACK ")
        session = play.result()
        assert duplicate.result() == session
        assert "a=streamprofile:1\r\n" in invite
        if negotiated:
            assert session["ssrc"] == negotiated
        else:
            assert f"y={session['ssrc']}\r\n" in invite
        assert f"m=video {session['port']} " in invite
        assert ("a=setup:passive" in invite) == tcp
        sessions.append(session)
    assert sessions[0]["port"] == sessions[1]["port"]
    assert sessions[0]["ssrc"] != sessions[1]["ssrc"]
    receivers = http(mtx + "/v3/gb28181/list")["data"]
    assert [s["online"] for s in http(ctrl + "/sessions")] == [False, False]
    assert len(receivers) == 2 and all(r["listening"] and not r["online"] for r in receivers)
    assert {r["ssrc"] for r in receivers} == {s["ssrc"] for s in sessions}
    assert http(mtx + "/v3/config/paths/list")["itemCount"] == 1
    streams = [(int(s["ssrc"]), v) for s, v in zip(sessions, videos)]
    with socket.socket(type=socket.SOCK_STREAM if tcp else socket.SOCK_DGRAM) as media:
        media.connect((HOST, sessions[0]["port"]))
        stop = threading.Event()
        sending = pool.submit(publish, media, tcp, streams, audio, stop)
        try:
            for _ in range(100):
                if [s["online"] for s in http(ctrl + "/sessions")] == [True, True]:
                    break
                time.sleep(0.05)
            else:
                raise AssertionError("both sessions must receive media")
            assert http(ctrl + "/stats")["sessions"] == 2
            check_stats(mtx, dash, metrics, live, flv, mp4, sessions[0]["path"])
            for session in sessions:
                item = http(mtx + "/v3/gb28181/get/" + session["path"])["data"]
                assert item["online"] and item["port"] == session["port"]
            path = sessions[0]["path"]
            assert http(mtx + "/v3/paths/urls/" + path)["HTTP-FLV"].endswith("/flv/" + path + ".flv")
            with urllib.request.urlopen(mtx + "/v3/paths/snapshot/" + path, timeout=10) as image:
                assert image.read().startswith(b"\xff\xd8")
            report = http(f"http://{HOST}:{dash}/v3/paths/diagnostics/" + path)
            assert report["status"] == "healthy" and report["packets"] > 0, report
            assert report["fps"] > 0 and report["bitrate"] > 0 and report["jitterMs"] >= 0, report
            assert report["gopDuration"] > 0 and "audioVideoOffsetMs" in report, report
            if not tcp:
                check_reports(mtx, path)
            first = decode(f"http://{HOST}:{flv}/{sessions[0]['path']}.flv")
            senders = cascade(mtx, sessions, tcp)
            assert decode(f"http://{HOST}:{flv}/upper/0.flv") == first
            bye = pool.submit(http, urls[0], "DELETE")
            cam.answer("BYE")
            bye.result()
            check_senders(mtx, senders[1:])
            http(mtx + "/v3/gb28181/close", "POST", {"stream": "upper/0"})
            remaining = http(mtx + "/v3/gb28181/list")["data"]
            assert {r["stream"] for r in remaining} == {sessions[1]["path"], "upper/1"}
            second = decode(f"http://{HOST}:{mp4}/{sessions[1]['path']}.mp4")
            assert first != second, "expected different pictures on the two paths"
            assert decode(f"http://{HOST}:{mp4}/upper/1.mp4") == second
        finally:
            stop.set()
            sending.result()
    cam.hangup(invite)
    for _ in range(100):
        if http(ctrl + "/sessions") == []:
            break
        time.sleep(0.02)
    else:
        raise RuntimeError("device BYE did not release the session")
    check_senders(mtx, [])
    http(mtx + "/v3/gb28181/close", "POST", {"stream": "upper/1"})
    assert http(mtx + "/v3/gb28181/list")["data"] == []
    print(f"PASS {mode}: two SSRCs on port {sessions[0]['port']}, cascade to FLV and fragmented MP4")


def main(tmp):
    for name, cwd in [("mtx", HERE.parents[1]), ("platform", HERE)]:
        subprocess.run(["go", "build", "-race", "-o", str(tmp / name), "."], cwd=cwd, check=True)
    ports = set()
    while len(ports) < 7:
        ports.add(free_port())
    api, ctrl, flv, mp4, dash, metrics, live = ports
    sip = free_port(socket.SOCK_DGRAM)
    (tmp / "test.yml").write_text(f"""api: true
apiAddress: {HOST}:{api}
dashboard: true
dashboardAddress: {HOST}:{dash}
metrics: true
metricsAddress: {HOST}:{metrics}
httpLive: true
httpLiveAddress: {HOST}:{live}
rtsp: false
rtmp: false
srt: false
webrtc: false
hls: false
moq: false
httpFLV: true
httpFLVAddress: {HOST}:{flv}
httpFMP4: true
httpFMP4Address: {HOST}:{mp4}
mediaWebhook: http://{HOST}:{ctrl}/media-events
mediaWebhookSecret: {PASSWORD}
mediaDemandPrefix: gb/
paths:
  ~^gb/.*$: {{}}
""")
    videos = [encode(f"color={color}:size=320x240", "-frames:v", "1", "-c:v", "libx264",
                     "-preset", "ultrafast", "-f", "h264") for color in ("blue", "red")]
    audio = encode("sine=sample_rate=16000", "-frames:a", "1", "-c:a", "aac", "-f", "adts")
    # Some encoders flush an extra ADTS packet. Send exactly one per 64 ms.
    first_size = ((audio[3] & 3) << 11) | (audio[4] << 3) | (audio[5] >> 5)
    audio = audio[:first_size]
    mtx = f"http://{HOST}:{api}"
    base = f"http://{HOST}:{ctrl}"
    with contextlib.ExitStack() as stack:
        stack.enter_context(service(["./mtx", "test.yml"], tmp))
        ready(mtx + "/v3/paths/list")
        stack.enter_context(service(["./platform", "-sip-port", str(sip), "-http", f"{HOST}:{ctrl}",
                                     "-demand-idle", "2s", "-mtx", mtx, "-media-bind", HOST + ":0"], tmp))
        ready(base + "/devices")
        pool = stack.enter_context(concurrent.futures.ThreadPoolExecutor())
        cam = Camera(stack.enter_context(socket.socket(type=socket.SOCK_DGRAM)), sip)
        for ver, edition, encoding in [("1.0", "2011", "GB2312"), ("1.1", "2011", "GB2312"),
                                       ("2.0", "2016", "GB2312"), ("3.0", "2022", "GB18030")]:
            cam.register(3600, ver)
            dev = http(base + "/devices")[DEVICE]
            assert dev["gbVersion"] == ver and dev["gbEdition"] == edition
            result = pool.submit(http, f"{base}/devices/{DEVICE}/catalog", "POST")
            request = cam.answer("MESSAGE")
            assert f'encoding="{encoding}"' in request
            result.result()
            cam.message(f"<Response><CmdType>Catalog</CmdType><DeviceID>{DEVICE}</DeviceID>"
                        f"<DeviceList><Item><DeviceID>{CHANNELS[0]}</DeviceID></Item></DeviceList></Response>")
            assert CHANNELS[0] in http(base + "/devices")[DEVICE]["channels"]
            cam.register(0, ver)
        print("PASS 2011, 2011 supplement, 2016 and 2022 registration, catalog and logout")
        cam.register(3600)
        assert http(base + "/devices")[DEVICE]["gbEdition"] == "auto"
        cam.message(f"<Notify><CmdType>Keepalive</CmdType><DeviceID>{DEVICE}</DeviceID></Notify>")
        result = pool.submit(http, f"{base}/devices/{DEVICE}/catalog", "POST")
        cam.answer("MESSAGE")
        result.result()
        items = "".join(f"<Item><DeviceID>{ch}</DeviceID></Item>" for ch in CHANNELS)
        cam.message(f"<Response><CmdType>Catalog</CmdType><DeviceID>{DEVICE}</DeviceID>"
                    f"<DeviceList>{items}</DeviceList></Response>")
        assert len(http(base + "/devices")[DEVICE]["channels"]) == 2
        cam.message(f"<Notify><CmdType>Alarm</CmdType><DeviceID>{CHANNELS[0]}</DeviceID>"
                    "<AlarmMethod>5</AlarmMethod><Info><AlarmType>2</AlarmType></Info></Notify>")
        events = http(base + "/alarms")
        assert len(events) == 1 and events[0]["device"] == DEVICE and events[0]["target"] == CHANNELS[0]
        assert events[0]["method"] == "5" and events[0]["type"] == "2"
        for tcp in (False, True):
            exercise(cam, pool, base, flv, mp4, tcp, videos, audio, mtx, dash, metrics, live)
        play = pool.submit(http, f"{base}/devices/{DEVICE}/play/{CHANNELS[0]}", "POST")
        cam.answer("INVITE", "486 Busy Here")
        cam.receive("ACK ")
        try:
            play.result()
        except urllib.error.HTTPError as exc:
            assert exc.code == 502 and b"486" in exc.read()
        else:
            raise AssertionError("a rejected call must fail")
        assert not http(base + "/sessions")
        assert http(mtx + "/v3/gb28181/list")["data"] == []
        path = f"gb/{DEVICE}/{CHANNELS[0]}"
        result = pool.submit(decode, f"http://{HOST}:{flv}/{path}.flv")
        invite = cam.answer("INVITE")
        cam.receive("ACK ")
        port = int(re.search(r"m=video (\d+)", invite)[1])
        ssrc = int(re.search(r"y=(\d+)", invite)[1])
        with socket.socket(type=socket.SOCK_DGRAM) as media:
            media.connect((HOST, port))
            stop = threading.Event()
            sending = pool.submit(publish, media, False, [(ssrc, videos[0])], audio, stop)
            try:
                result.result()
                cam.answer("BYE")
            finally:
                stop.set()
                sending.result()
        assert not http(base + "/sessions")
        print("PASS signed webhook demand, playback and idle BYE")
        with socket.socket() as listener:
            listener.bind((HOST, 0))
            listener.listen()
            listener.settimeout(5)
            url = f"{base}/devices/{DEVICE}/play/{CHANNELS[0]}"
            job = pool.submit(http, url+"?transport=tcp-active", "POST")
            invite = cam.answer("INVITE", active_port=listener.getsockname()[1], negotiated="0200009999")
            cam.receive("ACK ")
            assert "m=video 30000 TCP/RTP/AVP 96\r\n" in invite
            assert "a=setup:active" in invite
            with listener.accept()[0] as media:
                info = job.result()
                stop = threading.Event()
                sending = pool.submit(publish, media, True, [(int(info["ssrc"]), videos[0])], audio, stop)
                try:
                    for _ in range(50):
                        if http(mtx + "/v3/gb28181/get/" + path)["data"]["online"]:
                            break
                        time.sleep(0.05)
                    decode(f"http://{HOST}:{flv}/{path}.flv")
                finally:
                    stop.set()
                    sending.result()
                job = pool.submit(http, url, "DELETE")
                cam.answer("BYE")
                job.result()
        print("PASS active TCP negotiated peer, revised SSRC and FLV decode")
        cam.register(0)
        assert http(base + "/devices") == {}
        stats = http(base + "/stats")
        assert stats["devices"] == stats["sessions"] == 0
        assert stats["heartbeats"] == 1 and stats["catalogs"] == 5
        assert stats["playSuccess"] == 6 and stats["playFailure"] == 1
        with urllib.request.urlopen(base + "/metrics", timeout=3) as res:
            assert b'gb28181_sip_play_total{result="failure"} 1' in res.read()
        assert http(mtx + "/v3/config/paths/list")["itemCount"] == 1


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as directory:
        main(Path(directory))
