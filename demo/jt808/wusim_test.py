"""Local, opt-in integration test. Supply WUSIM_JAR, JDK 21+, Go and FFmpeg."""
import contextlib
import datetime
import os
from pathlib import Path
import subprocess
import tempfile
import time
import urllib.request

from testlib import expect_error, platform, ports, request, running, wait_for


def decode(url):
    opts = ["-rtsp_transport", "tcp", "-timeout", "7000000"] if url.startswith("rtsp") else ["-rw_timeout", "7000000"]
    if "://" not in url:
        opts = []
    result = subprocess.run(["ffmpeg", "-nostdin", "-hide_banner", "-loglevel", "error", "-xerror",
                             *opts, "-analyzeduration", "1000000", "-i", url, "-map", "0:v", "-map", "0:a",
                             "-fps_mode:v", "passthrough", "-t", "6", "-f", "framemd5", "-"],
                            timeout=18, stdout=subprocess.PIPE, text=True, check=True)
    lines = result.stdout.splitlines()
    video = [x for x in lines if x.startswith("0,")]
    audio = [x for x in lines if x.startswith("1,")]
    assert len(video) >= 10 and len(audio) >= 20, (len(video), len(audio), lines[:20], lines[-6:])
    assert "480x270" in result.stdout and "8000" in result.stdout
    if url.startswith("rtsp"):
        assert any(int(x.split(",")[3]) == 320 for x in audio), audio[:4]
    print("decoded", url.split(":")[0] if "://" in url else "recording", len(video), "video frames and", len(audio), "audio blocks")


def snapshot(device):
    req = urllib.request.Request(device + "/snapshot/2", method="POST")
    with urllib.request.urlopen(req, timeout=15) as res:
        assert res.headers.get_content_type() == "image/jpeg"
        assert res.headers["Cache-Control"] == "no-store"
        assert int(res.headers["X-JT808-Fragments"]) > 1
        assert int(res.headers["X-JT808-Media-ID"]) > 0
        raw = res.read()
    frame = subprocess.check_output(["ffmpeg", "-nostdin", "-loglevel", "error", "-xerror", "-i", "pipe:0",
                                     "-frames:v", "1", "-f", "framemd5", "-"], input=raw, timeout=10)
    assert b"640x360" in frame and b"\n0," in frame


def exercise(work, control, api, rtsp, flv, dashboard):
    devices = control + "/devices"
    sessions = api + "/jt1078"
    short = devices + "/13800000001"
    extended = devices + "/123456789012345"
    rejected = devices + "/13800000009"
    wait_for(lambda: len(request(devices)) == 5 and all(x["reports"] for x in request(devices)), 25)
    terminals = request(devices)
    assert {x["version"] for x in terminals} == {2011, 2013, 2019}
    assert all(x["plate"].startswith("粤") for x in terminals)
    assert all(x["positioned"] and x["time"] for x in terminals)
    for item in terminals:
        device = devices + "/" + item["sim"]
        assert request(device + "/attributes")["videoCodec"] == 98
        fix = request(device + "/location")
        assert fix["positioned"] and 0 < fix["latitude"] < 90 and 0 < fix["longitude"] < 180, fix
        datetime.datetime.strptime(fix["time"], "%y%m%d%H%M%S")
        if device != rejected:
            snapshot(device)
    expect_error(400, short + "/snapshot/0", {})
    expect_error(502, short + "/snapshot/99", {})
    print("PASS 5 location queries, segmented 640x360 JPEGs and unsupported channel rejection")
    day = (datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(days=2)).strftime("%y%m%d")
    times = f"?start={day}070000&end={day}111500"
    records = request(extended + "/records" + times)
    assert len(records) > 36 and len({x["channel"] for x in records}) == 4, len(records)
    channel = request(extended + "/records" + times + "&channel=3")
    assert channel == [x for x in records if x["channel"] == 3]
    expect_error(400, extended + "/records?channel=256", None)
    print("registered 5 terminals, decoded", len(records), "recordings across 4 channels")
    expect_error(400, sessions + "/open", {"stream": "bad", "sim": "bad", "channel": 1})
    expect_error(502, rejected + "/live/1", {})
    assert request(sessions + "/list")["data"] == []

    def status(item):
        return request(sessions + "/get/" + item["stream"])["data"]

    def path(item):
        return request(api + "/paths/get/" + item["stream"])

    def ready(item):
        return status(item)["online"] and path(item)["inboundVideoFrames"] >= 3

    for version, mode, codec in [(2011, "audio", "G711"), (2013, "video", "H264")]:
        sim = next(t["sim"] for t in terminals if t["version"] == version)
        url = f"{devices}/{sim}/live/2"
        single = request(url + "?type=" + mode, {})
        wait_for(lambda: status(single)["online"])
        info = path(single)
        assert [t["codec"] for t in info["tracks2"]] == [codec], info
        assert info["source"]["jt1078"]["channel"] == 2
        request(url, method="DELETE")
    print("PASS audio-only and video-only streams on 2011 and 2013 terminals")

    port = ports(1)[0]
    live = request(short + f"/live/1?record=true&port={port}&streamType=sub", {})
    assert live["record"] and live["port"] == port and live["transport"] == "tcp"
    # Match on both SIM and channel. Neither the same SIM on another channel
    # nor another SIM on the same channel should steal packets.
    other = devices + "/13800000002"
    rear = request(short + f"/live/3?port={port}&type=video", {})
    listen = request(other + f"/live/1?port={port}&type=audio", {})
    assert rear["port"] == listen["port"] == port
    wait_for(lambda: ready(live) and ready(rear) and status(listen)["online"])
    assert [t["codec"] for t in path(rear)["tracks2"]] == ["H264"]
    assert [t["codec"] for t in path(listen)["tracks2"]] == ["G711"]
    inputs = [c for c in request(dashboard + "/status")["stats"]["connections"] if c["type"] == "jt1078Source"]
    assert {c["path"] for c in inputs} == {live["stream"], rear["stream"], listen["stream"]}
    assert all(c["jt1078"]["listener"]["routes"] == 3 for c in inputs)
    expect_error(409, extended + f"/live/1?port={port}", {})  # different wire width
    expect_error(409, short + f"/playback/1{times}&port={port}", {})  # same route
    expect_error(400, short + "/live/1/switch?streamType=bad", {})
    request(short + "/live/1/switch?streamType=main", {})
    request(short + "/live/3", method="DELETE")
    request(other + "/live/1", method="DELETE")
    assert path(live)["recording"]
    assert status(live)["source"]["listener"]["routes"] == 1
    print("PASS shared TCP port, independent routes, conflicts and stream switch command")
    playback = request(extended + "/playback/1" + times, {})
    wait_for(lambda: ready(live) and ready(playback))
    assert len(status(live)["source"]["sim"]) == 12
    assert len(status(playback)["source"]["sim"]) == 20
    expect_error(409, sessions + "/close", {"stream": live["stream"], "id": "expired"})
    for item in [live, playback]:
        before = path(item)["inboundVideoFrames"]
        decode(rtsp + "/" + item["stream"])
        assert path(item)["inboundVideoFrames"] > before
        assert status(item)["source"]["decodeErrors"] == 0
    request(short + "/live/1", method="DELETE")
    assert len(request(sessions + "/list")["data"]) == 1
    files = list((work / "recordings" / live["stream"]).glob("*.mp4"))
    assert len(files) == 1, files
    decode(str(files[0]))
    request(extended + "/playback/1/pause", {})
    time.sleep(0.5)
    paused = path(playback)["inboundVideoFrames"]
    # Exceed MediaMTX readTimeout (10 s) to test the controller keepalive.
    snapshot(extended)
    time.sleep(11)
    assert path(playback)["inboundVideoFrames"] == paused
    snapshot_status = request(extended + "/playback/1")
    assert snapshot_status["id"] == playback["id"] and snapshot_status["paused"] and snapshot_status["online"]
    request(extended + "/playback/1/resume", {})
    wait_for(lambda: path(playback)["inboundVideoFrames"] > paused)
    assert not request(extended + "/playback/1")["paused"]
    request(extended + f"/playback/1/seek?time={day}071000", {})
    decode(flv + "/" + playback["stream"] + ".flv")
    request(extended + "/playback/1", method="DELETE")
    # Seek to one minute before the end. At 16x the terminal should close
    # the connection after about 3.75 s, then the controller frees the port.
    last = request(extended + "/playback/1" + times, {})
    wait_for(lambda: ready(last))
    request(extended + f"/playback/1/seek?time={day}111400", {})
    start = time.monotonic()
    request(extended + "/playback/1/speed?rate=16", {})
    wait_for(lambda: request(sessions + "/list")["data"] == [], 10)
    assert time.monotonic() - start >= 2
    print("PASS live, playback, pause/resume, seek, 16x, EOF and independent cleanup")

    expect_error(400, extended + "/broadcast/1?transport=udp", {})
    broadcast = request(extended + "/broadcast/1", {})
    wait_for(lambda: status(broadcast)["online"])
    expect_error(409, extended + "/live/1", {})
    request(extended + "/broadcast/1/audio", b"\xd5" * 320)
    assert status(broadcast)["source"]["outboundPackets"] == 1
    assert request(extended + "/broadcast/1")["source"]["outboundPackets"] == 1
    request(extended + "/broadcast/1", method="DELETE")
    print("PASS TCP broadcast, channel locking and PCMA delivery to the socket")

    talk = request(extended + "/talk/1", {})
    wait_for(lambda: status(talk)["online"])
    # WuSim halves returned PCM amplitude. A long constant block is
    # distinguishable from both its idle silence and its periodic beep.
    with subprocess.Popen(["ffmpeg", "-nostdin", "-loglevel", "error", "-rtsp_transport", "tcp",
                           "-analyzeduration", "100000", "-i", rtsp + "/" + talk["stream"],
                           "-map", "0:a", "-t", "3", "-f", "s16le", "-"], stdout=subprocess.PIPE) as proc:
        try:
            wait_for(lambda: path(talk)["readerCount"] > 0)
            for _ in range(6):
                request(extended + "/talk/1/audio", b"\x80" * 320)
                time.sleep(0.04)
            raw, _ = proc.communicate(timeout=12)
        finally:
            if proc.poll() is None:
                proc.kill()
    assert proc.returncode == 0 and len(raw) > 20000
    # A-law 0x80 decodes to 5504. After halving and A-law roundtrip the
    # expected signed 16-bit sample is 2752.
    assert raw.count((2752).to_bytes(2, "little") * 160) >= 3, "no echo"
    assert status(talk)["source"]["outboundPackets"] == 6
    request(extended + "/talk/1", method="DELETE")
    assert request(sessions + "/list")["data"] == []
    assert all(x["heartbeats"] for x in request(devices))
    print("PASS heartbeat, G.711A talk echo, negative replies and session cleanup")


def main(work):
    jar = Path(os.environ["WUSIM_JAR"]).resolve(strict=True)
    with platform(work) as (control, api, rtsp, flv, s, dashboard), contextlib.ExitStack() as stack:
        for name, sim, args in [("mixed", "13800000001", ["--version", "mixed"]),
                                ("long", "123456789012345", []),
                                ("reject", "13800000009", ["--no-video"])]:
            cmd = ["java", "-Djava.awt.headless=true", "-jar", jar, "sim", "--server", f"127.0.0.1:{s}",
                   "--start-phone", sim, "--count", "3" if name == "mixed" else "1", "--heartbeat", "2s", "--interval", "6s",
                   "--no-faults", "--no-safety", "--data-dir", name, *args]
            stack.enter_context(running(work, name, cmd))
        exercise(work, control, api, rtsp, flv, dashboard)
        for name, count in [("mixed", 3), ("long", 2)]:
            log = (work / (name + ".log")).read_text()
            assert log.count("平台已收齐照片") >= count
            assert "已经不在缓存里" not in log


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="mtx-jt-") as temp:
        main(Path(temp))
