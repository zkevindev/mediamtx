"""Verify 0x9206/0x9207, a real loopback FTP transfer, and completion separately."""
from concurrent.futures import ThreadPoolExecutor
import ftplib
import os
from pathlib import Path
import socket
import struct
import tempfile
from unittest.mock import patch

from recovery_test import login
from testlib import expect_error, platform, request
from udp_test import HOST, SIM, receive, samples, send


def ftp_receive(listener, dest):
    """One passive-mode upload, no filesystem paths accepted from the client."""
    with listener.accept()[0] as client, client.makefile("rb") as commands, socket.socket() as data:
        client.settimeout(5)
        data.settimeout(5)
        data.bind((HOST, 0))
        data.listen(1)
        hi, lo = divmod(data.getsockname()[1], 256)
        client.sendall(b"220 Loopback test\r\n")
        for command, reply in [
            ("USER test", "331 Password"), ("PASS temporary", "230 OK"), ("TYPE I", "200 OK"),
            ("PASV", f"227 Passive (127,0,0,1,{hi},{lo})"), ("STOR /test/clip.h265", "150 Ready"),
        ]:
            assert commands.readline(512).decode().rstrip() == command
            client.sendall(reply.encode() + b"\r\n")
        with data.accept()[0] as incoming, dest.open("xb") as f:
            incoming.settimeout(5)
            while block := incoming.recv(16384):
                f.write(block)
        client.sendall(b"226 Done\r\n")
        assert commands.readline(512) == b"QUIT\r\n"
        client.sendall(b"221 Bye\r\n")


def upload(conn, ctrl, task, work, ftp):
    login(conn)
    base = f"{ctrl}/devices/{SIM}/uploads"
    url = base + "/2?start=260101120000&end=260101120010&streamType=sub"
    expect_error(400, base + "/2", {})
    command = task.submit(request, url, {})
    serial, body = receive(conn, 0x9206)
    assert body.startswith(b"\x09127.0.0.1")
    port = int.from_bytes(body[10:12], "big")
    assert port == ftp.getsockname()[1]
    fields, body = [], body[12:]
    for _ in range(3):
        fields.append(body[1:1+body[0]].decode())
        body = body[1+body[0]:]
    assert fields == ["test", "temporary", "/test"]
    assert body == bytes.fromhex("02 260101120000 260101120010 0000000000000000 00 02 00 03")
    send(conn, 1, 3, struct.pack(">HHB", serial, 0x9206, 0))
    assert command.result() == {"serial": serial, "state": "accepted"}
    expect_error(409, url, {})
    expect_error(409, f"{base}/{serial+1}/cancel", {})
    for i, (action, state) in enumerate([("pause", "paused"), ("resume", "accepted")]):
        command = task.submit(request, f"{base}/{serial}/{action}", {})
        seq, body = receive(conn, 0x9207)
        assert body == struct.pack(">HB", serial, i)
        send(conn, 1, 4+i, struct.pack(">HHB", seq, 0x9207, 0))
        assert command.result()["state"] == state
    send(conn, 0x1206, 6, struct.pack(">HB", serial+1, 0))
    assert receive(conn, 0x8001)[1][-1] == 1
    assert request(base)["state"] == "accepted"
    dest, source = work / "saved.h265", work / "test.hevc"
    transfer = task.submit(ftp_receive, ftp, dest)
    with ftplib.FTP(timeout=5) as client, source.open("rb") as f:
        client.connect(HOST, port)
        client.login(*fields[:2])
        client.storbinary("STOR " + fields[2] + "/clip.h265", f)
    transfer.result()
    assert dest.read_bytes() == source.read_bytes() and dest.stat().st_size > 0
    assert request(base)["state"] == "accepted"
    send(conn, 0x1206, 7, struct.pack(">HB", serial, 0))
    assert receive(conn, 0x8001)[1][-1] == 0
    assert request(base) == {"serial": serial, "state": "reportedSuccess"}

    # A completion may race the terminal's general response.
    command = task.submit(request, url, {})
    seq, _ = receive(conn, 0x9206)
    send(conn, 0x1206, 8, struct.pack(">HB", seq, 1))
    assert receive(conn, 0x8001)[1][-1] == 0
    assert command.result()["state"] == "reportedFailure"
    command = task.submit(request, url, {})
    seq, _ = receive(conn, 0x9206)
    send(conn, 1, 9, struct.pack(">HHB", seq, 0x9206, 0))
    assert command.result()["state"] == "accepted"
    command = task.submit(request, f"{base}/{seq}/cancel", {})
    cancel, body = receive(conn, 0x9207)
    assert body == struct.pack(">HB", seq, 2)
    send(conn, 1, 10, struct.pack(">HHB", cancel, 0x9207, 0))
    assert command.result()["state"] == "cancelled"
    print("PASS recording upload, FTP bytes, pause/resume/cancel and correlated 0x1206")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="mtx-upload-") as temp, socket.socket() as listener:
        directory = Path(temp)
        samples(directory)
        listener.settimeout(10)
        listener.bind((HOST, 0))
        listener.listen(1)
        destination = f"ftp://test:temporary@{HOST}:{listener.getsockname()[1]}/test"
        with patch.dict(os.environ, JT808_UPLOAD_FTP=destination):
            with platform(directory, "-upload-sim", SIM) as (control, _, _, _, signaling, _):
                with socket.create_connection((HOST, signaling), timeout=6) as device, ThreadPoolExecutor(1) as pool:
                    upload(device, control, pool, directory, listener)
