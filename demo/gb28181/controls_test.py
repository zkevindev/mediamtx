"""Check PTZ, historical queries and independent playback dialogs over loopback."""

import concurrent.futures
import contextlib
from pathlib import Path
import re
import socket
import subprocess
import tempfile

from smoke_test import Camera, CHANNELS, DEVICE, HERE, HOST, free_port, http, ready, service


def controls(pool, cam, base):
    root = f"{base}/devices/{DEVICE}"
    ch = CHANNELS[0]
    move = pool.submit(http, f"{root}/ptz/{ch}", "POST", dict(action="upLeft", speed=128, durationMs=500))
    assert "A50F010A808000BF" in cam.answer("MESSAGE")
    assert "A50F0100000000B5" in cam.answer("MESSAGE")
    move.result()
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
    for count, url in enumerate([playback, live]):
        job = pool.submit(http, url, "DELETE")
        cam.answer("BYE")
        job.result()
        assert len(http(base + "/sessions")) == 1 - count
    print("PASS PTZ, recording controls, fragmented RecordInfo and independent playback")


def main(tmp):
    for name, cwd in [("mtx", HERE.parents[1]), ("platform", HERE)]:
        subprocess.run(["go", "build", "-race", "-o", str(tmp / name), "."], cwd=cwd, check=True)
    api, ctrl, sip = free_port(), free_port(), free_port(socket.SOCK_DGRAM)
    (tmp / "test.yml").write_text(f"""api: true
apiAddress: {HOST}:{api}
rtsp: false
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
                                     "-mtx", f"http://{HOST}:{api}", "-media-bind", HOST + ":0"], tmp))
        base = f"http://{HOST}:{ctrl}"
        ready(base + "/devices")
        pool = stack.enter_context(concurrent.futures.ThreadPoolExecutor())
        cam = Camera(stack.enter_context(socket.socket(type=socket.SOCK_DGRAM)), sip)
        cam.register(3600)
        controls(pool, cam, base)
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
        cam.register(0)


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as directory:
        main(Path(directory))
