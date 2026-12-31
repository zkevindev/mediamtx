"""Loopback exercise of independent recording, alert snapshots and two SIP peers."""
import concurrent.futures
import contextlib
import json
from pathlib import Path
import socket
import struct
import subprocess
import tempfile
import threading
import time
import urllib.error
from unittest.mock import patch
import uuid

from automation import Scheduler, scheduled
from smoke_test import Camera, CHANNELS, DEVICE, HERE, HOST, REALM, decode, encode, free_port, http, publish, ready, service


class Upper:
    def __init__(self, stack, number):
        self.sip, self.media = [stack.enter_context(socket.socket(type=socket.SOCK_DGRAM)) for _ in range(2)]
        for sock in (self.sip, self.media):
            sock.bind((HOST, 0))
            sock.settimeout(3)
        self.peer = f"{HOST}:{self.sip.getsockname()[1]}"
        self.platform = str(34020000002000000003 + number)
        self.to = f"<sip:{CHANNELS[0]}@{REALM}>"
        self.call = uuid.uuid4().hex
        self.ssrc = 150000010 + number

    def send(self, method, content=""):
        via = f"Via: SIP/2.0/UDP {self.peer};branch=z9hG4bK{uuid.uuid4().hex};rport\r\n"
        msg = (f"{method} sip:{CHANNELS[0]}@{REALM} SIP/2.0\r\n{via}"
               f"From: <sip:{self.platform}@{REALM}>;tag=upper\r\nTo: {self.to}\r\n"
               f"Contact: <sip:{self.platform}@{self.peer}>\r\nCall-ID: {self.call}\r\n"
               f"CSeq: {2 if method == 'BYE' else 1} {method}\r\nMax-Forwards: 70\r\n"
               f"Content-Type: application/sdp\r\nContent-Length: {len(content)}\r\n\r\n{content}")
        self.sip.send(msg.encode())
        if method != "ACK":
            answer = self.sip.recv(65535).decode()
            assert answer.startswith("SIP/2.0 200"), answer
            self.to = next(line[4:] for line in answer.splitlines() if line.startswith("To: "))
            if method == "INVITE":
                assert f"y={self.ssrc:010d}" in answer

    def start(self, port):
        self.sip.connect((HOST, port))
        self.send("INVITE", f"v=0\r\no={self.platform} 0 0 IN IP4 {HOST}\r\ns=Play\r\nc=IN IP4 {HOST}\r\nt=0 0\r\n"
                  f"m=video {self.media.getsockname()[1]} RTP/AVP 96\r\na=recvonly\r\na=rtpmap:96 PS/90000\r\ny={self.ssrc:010d}\r\n")
        self.send("ACK")
        self.check()

    def check(self):
        data = self.media.recv(65535)
        assert struct.unpack_from("!I", data, 8)[0] == self.ssrc and data[1] & 127 == 96


def check_scheduler():
    nodes = [dict(api=f"http://media{i}", controller=f"http://sip{i}") for i in range(3)]
    rule = dict(device=DEVICE, channel=CHANNELS[0], start="00:00", end="00:00")
    scheduler = Scheduler(dict(nodes=nodes, rules=[rule]))
    assert scheduled(dict(start="23:00", end="06:00"), "00:05")
    assert not scheduled(dict(start="23:00", end="06:00"), "06:00")
    def poll(i):
        return ({DEVICE: {}} if i != 0 else {}), ({"busy": {}} if i == 1 else {})
    with patch.object(scheduler, "poll", side_effect=poll) as probe, patch("automation.request") as dispatch:
        dispatch.return_value = {"recordingId": "test"}
        scheduler.tick()
        assert scheduler.jobs[DEVICE, CHANNELS[0]][0] == 2
        def disconnected(i):
            if i == 2:
                raise OSError("offline")
            return poll(i)
        probe.side_effect = disconnected
        with patch("automation.logging.exception") as warning:
            scheduler.tick()
            warning.assert_called_once()
        dispatch.assert_called_once()
        probe.side_effect = poll
        scheduler.tick()
        assert [c.args[1] for c in dispatch.call_args_list] == ["POST", "DELETE", "POST"]
    print("PASS scheduling, registered-node selection and failure handling")


def main(tmp):
    check_scheduler()
    for name, cwd in [("mtx", HERE.parents[1]), ("platform", HERE), ("cascade", HERE / "cmd/cascade")]:
        subprocess.run(["go", "build", "-race", "-o", str(tmp / name), "."], cwd=cwd, check=True)
    sip, upper = free_port(socket.SOCK_DGRAM), free_port(socket.SOCK_DGRAM)
    api, ctrl, dash, playback, flv = [free_port() for _ in range(5)]
    base, mtx, board = [f"http://{HOST}:{p}" for p in (ctrl, api, dash)]
    config = {"api": True, "apiAddress": f"{HOST}:{api}", "rtsp": False, "rtmp": False,
              "srt": False, "webrtc": False, "hls": False, "moq": False,
              "dashboard": True, "dashboardAddress": f"{HOST}:{dash}",
              "httpFLV": True, "httpFLVAddress": f"{HOST}:{flv}",
              "playback": True, "playbackAddress": f"{HOST}:{playback}",
              "pathDefaults": {"recordPartDuration": "250ms"}, "paths": {"all_others": {}}}
    (tmp / "test.yml").write_text(json.dumps(config))
    video = encode("color=blue:size=320x240", "-frames:v", "1", "-c:v", "libx264", "-f", "h264")
    audio = encode("sine=sample_rate=16000", "-frames:a", "1", "-c:a", "aac", "-f", "adts")
    with contextlib.ExitStack() as stack:
        stack.enter_context(service(["./mtx", "test.yml"], tmp))
        ready(mtx + "/v3/info")
        stack.enter_context(service(["./platform", "-sip-port", str(sip), "-http", f"{HOST}:{ctrl}",
                                     "-mtx", mtx, "-media-bind", HOST + ":0"], tmp))
        ready(base + "/devices")
        cam = Camera(stack.enter_context(socket.socket(type=socket.SOCK_DGRAM)), sip)
        cam.register(3600)
        pool = stack.enter_context(concurrent.futures.ThreadPoolExecutor())
        catalog = pool.submit(http, f"{base}/devices/{DEVICE}/catalog", "POST")
        cam.answer("MESSAGE")
        catalog.result()
        cam.message(f"<Response><CmdType>Catalog</CmdType><DeviceID>{DEVICE}</DeviceID>"
                    f"<DeviceList><Item><DeviceID>{CHANNELS[0]}</DeviceID></Item></DeviceList></Response>")
        rule = dict(device=DEVICE, channel=CHANNELS[0], alarmSeconds=60)
        sched = Scheduler(dict(nodes=[dict(api=mtx, controller=base)], rules=[rule], snapshots=str(tmp)))
        sched.tick()
        cam.message(f"<Notify><CmdType>Alarm</CmdType><DeviceID>{CHANNELS[0]}</DeviceID>"
                    "<AlarmMethod>5</AlarmMethod></Notify>")
        job = pool.submit(sched.tick)
        cam.answer("INVITE")
        cam.receive("ACK ")
        job.result()
        for url, method, code in [
            (board + "/v3/config/global/get", "GET", 404),
            (board + "/v3/gb28181/send/close", "POST", 404),
            (board + "/v3/recordings/segments/delete", "DELETE", 404),
            (base + f"/devices/{DEVICE}/capture/{CHANNELS[0]}?id=stale", "DELETE", 409),
            (base + "/media-events", "POST", 403),
        ]:
            try:
                http(url, method)
                raise AssertionError("unexpected access to " + url)
            except urllib.error.HTTPError as error:
                assert error.code == code, error
        key = DEVICE, CHANNELS[0]
        _, item = sched.jobs[key]
        media = stack.enter_context(socket.socket(type=socket.SOCK_DGRAM))
        media.connect((HOST, item["port"]))
        stop = threading.Event()
        sending = pool.submit(publish, media, False, [(int(item["ssrc"]), video)], audio, stop)
        try:
            for _ in range(50):
                if http(mtx + "/v3/gb28181/get/" + item["path"])["data"]["online"]:
                    break
                time.sleep(0.05)
            sched.tick()
            assert next(tmp.glob("*.jpg")).read_bytes()[:2] == b"\xff\xd8"
            peers = [Upper(stack, n) for n in range(2)]
            routes = [dict(peer=p.peer, platform=p.platform, channel=CHANNELS[0], stream=item["path"]) for p in peers]
            (tmp / "routes.json").write_text(json.dumps(routes))
            stack.enter_context(service(["./cascade", "-routes", "routes.json", "-port", str(upper), "-mtx", mtx], tmp))
            time.sleep(0.5)
            for p in peers:
                p.start(upper)
            for i, p in enumerate(peers):
                rows = http(board + "/v3/gb28181/send/list")
                assert rows["itemCount"] == 2 - i, rows
                if i:
                    # Discard packets that arrived before the first dialog closed.
                    p.media.setblocking(False)
                    with contextlib.suppress(BlockingIOError):
                        while p.media.recv(65535):
                            pass
                    p.media.settimeout(3)
                p.check()
                p.send("BYE")
                for _ in range(50):
                    if http(board + "/v3/gb28181/send/list")["itemCount"] == 1 - i:
                        break
                    time.sleep(0.02)
            assert http(board + "/v3/gb28181/send/list")["itemCount"] == 0
            state = http(mtx + "/v3/gb28181/recording/" + item["recordingId"])
            assert not state["finalized"] and state["recordedDuration"] > 0
            print("PASS two SIP platform dialogs, independent RTP and cleanup")
        finally:
            stop.set()
            sending.result()
        sched.until.clear()
        job = pool.submit(sched.tick)
        cam.answer("BYE")
        job.result()
        assert not sched.jobs
        state = http(mtx + "/v3/gb28181/recording/" + item["recordingId"])
        assert state["finalized"] and state["segmentCount"] == 1 and state["recordedBytes"] > 0
        result = http(board + "/v3/recordings/list")
        segment = result["items"][0]["segments"][0]
        query = urllib.parse.urlencode(dict(path=item["path"], start=segment["start"], duration=segment["duration"]))
        clip = board + "/playback/get?" + query
        decode(clip)
        with urllib.request.urlopen(clip + "&format=mp4", timeout=5) as response:
            download = tmp / "clip.mp4"
            download.write_bytes(response.read())
        decode(str(download))
        print("PASS alarm snapshot, media progress, finalization and dashboard playback")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as directory:
        main(Path(directory))
