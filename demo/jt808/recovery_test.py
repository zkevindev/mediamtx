"""A terminal can open a new TCP media socket after switching streams."""
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
import socket
import struct
import subprocess
import tempfile
import time

from testlib import platform, request, wait_for
from udp_test import HOST, SIM, packets, receive, samples, send, send_frame


def decode(url, size):
    raw = subprocess.check_output(["ffmpeg", "-nostdin", "-loglevel", "error", "-xerror", "-rtsp_transport", "tcp",
                                   "-timeout", "4000000", "-analyzeduration", "300000", "-i", url, "-map", "0:v",
                                   "-frames:v", "2", "-f", "framemd5", "-"], text=True, timeout=10)
    assert size in raw and sum(line.startswith("0,") for line in raw.splitlines()) == 2, raw


def login(conn):
    send(conn, 0x0100, 1, bytes(37))
    _, reg = receive(conn, 0x8100)
    send(conn, 0x0102, 2, reg[3:])
    assert receive(conn, 0x8001)[1][-1] == 0
    return reg[3:]


def exercise(work, ctrl, api, rtsp, port):
    sub, _ = samples(work)
    main = work / "main.h265"
    subprocess.run(["ffmpeg", "-nostdin", "-loglevel", "error", "-f", "lavfi", "-i",
                    "testsrc2=size=640x360:rate=10", "-frames:v", "10", "-c:v", "libx265", "-preset", "ultrafast",
                    "-x265-params", "pools=1:frame-threads=1:repeat-headers=1:log-level=error:aud=1:bframes=0:keyint=10",
                    "-f", "hevc", main], check=True, timeout=16)
    with socket.create_connection((HOST, port), timeout=6) as conn, ThreadPoolExecutor(1) as task:
        login(conn)
        url = f"{ctrl}/devices/{SIM}/live/2"
        opened = task.submit(request, url + "?type=video&transport=tcp&streamType=sub", {})
        serial, body = receive(conn, 0x9101)
        tcp, udp, ch, kind, stream = struct.unpack(">HHBBB", body[body[0]+1:])
        assert (udp, ch, kind, stream) == (0, 2, 1, 1) and tcp > 0
        send(conn, 1, 3, struct.pack(">HHB", serial, 0x9101, 0))
        session = opened.result()
        status = api + "/jt1078/get/" + session["stream"]
        copies = 0
        for size, video in [("320x180", sub), ("640x360", list(packets(main)))]:
            with socket.create_connection((HOST, tcp), timeout=6) as out:
                seq, reader = 65535, None
                # The first P picture must not make a new video socket online.
                seq = send_frame(out, seq, 0, 1, video[1][0])
                wait_for(lambda: request(url)["state"] == "waitingKeyFrame")
                assert not request(url)["online"]
                for i in range(180):
                    data, key = video[i % len(video)]
                    seq = send_frame(out, seq, i*100, 0 if key else 1, data, repeat=key)
                    if key:
                        copies += 2
                    time.sleep(0.05)
                    if i == 12:
                        wait_for(lambda: request(status)["data"]["online"])
                        reader = task.submit(decode, rtsp + "/" + session["stream"], size)
                    if i >= 30 and reader.done():
                        break
                reader.result()
                wait_for(lambda: request(url)["source"]["latePackets"] == copies)
                current = request(status)["data"]
                assert current["id"] == session["id"] and current["source"]["decodeErrors"] == 0
                assert current["source"]["missingPackets"] == current["source"]["reorderedPackets"] == 0
                assert current["source"]["latePackets"] == copies > 0
                print("PASS TCP duplicate fragments, cumulative copies", copies)
                if size == "640x360":
                    break
                job = task.submit(request, url + "/switch?streamType=main", {})
                serial, body = receive(conn, 0x9102)
                assert body == bytes([2, 1, 0, 0])
                send(conn, 1, 4, struct.pack(">HHB", serial, 0x9102, 0))
                assert job.result()["id"] == session["id"]
            wait_for(lambda: not request(status)["data"]["online"])
            time.sleep(1.3)  # exceed the controller's reconciliation interval
            assert request(status)["data"]["id"] == session["id"]
            assert request(url)["state"] == "reconnecting"
        job = task.submit(request, url, method="DELETE")
        serial, body = receive(conn, 0x9102)
        assert body == bytes([2, 0, 0, 0])
        send(conn, 1, 5, struct.pack(">HHB", serial, 0x9102, 0))
        assert job.result()["id"] == session["id"]
        assert request(api + "/jt1078/list")["data"] == []
        print("PASS TCP reconnect on same receiver, RTSP H.265 decoded 320x180 -> 640x360")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="mtx-recovery-") as tmp:
        directory = Path(tmp)
        with platform(directory) as (control, api_url, rtsp_url, _, signaling, _):
            exercise(directory, control, api_url, rtsp_url, signaling)
