"""Independent OpenSSL device and detached GB 35114 media test vectors."""

import base64
import concurrent.futures
import contextlib
import datetime
import hashlib
import hmac
import json
from pathlib import Path
import re
import secrets
import socket
import struct
import subprocess
import tempfile
import threading
import time

from controls_test import talk
from smoke_test import Camera, CHANNELS, DEVICE, HERE, HOST, URI, decode, encode, free_port, http, pes, publish, ready, service

SERVER = URI.split("@")[0][4:]
ALGORITHMS = "A:SM2;H:SM3"
UID = "distid:1234567812345678"


def openssl(*args, data=None):
    return subprocess.check_output(["openssl", *args], input=data, timeout=8)


def identities(work):
    # The platform processes only its own private key and the device pin.
    pins = work / "devices"
    pins.mkdir()
    for name, identity in (("platform", SERVER), ("device", DEVICE)):
        key = work / (name + ".key")
        cert = work / "platform.pem" if name == "platform" else pins / (DEVICE + ".pem")
        openssl("genpkey", "-algorithm", "SM2", "-out", key)
        openssl("req", "-new", "-x509", "-sm3", "-key", key, "-subj", "/CN=" + identity,
                "-addext", "basicConstraints=critical,CA:FALSE", "-addext", "keyUsage=digitalSignature",
                "-days", "1", "-out", cert)
    openssl("x509", "-in", work / "platform.pem", "-pubkey", "-noout", "-out", work / "public.pem")


def fields(packet):
    head, body = packet.split(b"\r\n\r\n", 1)
    headers = {}
    for line in head.decode().split("\r\n")[1:]:
        name, value = line.split(":", 1)
        if name in ("Note", "Date"):
            assert name not in headers
        headers[name] = value.strip()
    return headers, body


def b64(data):
    return base64.b64encode(data).decode()


def security_vector():
    # NanGBD-compatible non-spatial layout, using placeholders for all opaque
    # fields. Exercise a key descriptor and IV at non-byte-aligned offsets.
    def bits(data):
        return "".join(f"{v:08b}" for v in data)

    def field(data):
        return f"{len(data)-1:08b}" + bits(data)

    params = ("11" + "0001" + "11" + "0001" + field(b"V"*16) + field(b"rev1") + field(b"I"*16)
              + "00000" + "00000000" + bits(b"C"*19 + b"D"*20) + "1")
    params += "0" * (-len(params) % 8)
    return int(params, 2).to_bytes(len(params)//8, "big")


def inspect_security(probe, sample, fmt="ps", *args):
    output = subprocess.check_output([probe, "-security-layout", "nangbd", "-format", fmt, *args],
                                     input=sample, timeout=8)
    report = json.loads(output)
    assert not report["mediaVerified"] and b"rev1" not in output and b"DDDD" not in output
    p, = report["security"]["parameters"]
    a, = report["security"]["authentication"]
    assert p["encryption"] and p["authentication"] and p["encryptionType"] == p["vekEncryptionType"] == 1
    assert p["encryptedVEKBytes"] == p["ivBytes"] == 16 and p["vkekVersionBytes"] == 4
    assert p["hashPictures"] == 1 and not p["discardP"] and a["frameNum"] == 42 and a["authDataBytes"] > 64
    return report


def media_vectors(work):
    # Synthetic payloads exercise headers and byte ordering, not SVAC decoding.
    probe = work / "svacprobe"
    subprocess.run(["go", "build", "-tags", "gb35114", "-o", probe, "./cmd/svacprobe"], cwd=HERE, check=True)
    public = work / "device.pub"
    openssl("pkey", "-in", work / "device.key", "-pubout", "-out", public)
    # Extend the public TestSM4OFBVector plaintext so the signed sample spans multiple UDP packets.
    plaintext = b"offline SVAC 2.0 sample for GB 35114" + bytes(range(256)) * 16
    vector = work / "synthetic.ofb"
    vector.write_bytes(bytes(range(32)) + openssl("dgst", "-sm3", "-binary", data=plaintext))
    ciphertext = openssl("enc", "-sm4-ofb", "-nosalt", "-nopad", "-K", bytes(range(16)).hex(),
                         "-iv", bytes(range(16, 32)).hex(), data=plaintext)
    extension = b"\x95\x04\x00\x00\x01\x80"
    video = b"\xcb" + ciphertext + b"\x80"
    digest = openssl("dgst", "-sm3", "-binary", data=extension + video)
    signature = work / "vector.b64"
    signature.write_text(b64(openssl("dgst", "-sm3", "-sign", work / "device.key", "-sigopt", UID, data=digest)))
    prefix = b"\x00\x00\x01"
    auth = bytes([42, signature.stat().st_size-1]) + signature.read_bytes()
    es = (prefix + b"\xe4" + security_vector() + prefix + extension.replace(prefix, b"\x00\x00\x03\x01")
          + b"\x00" + prefix + video + prefix + b"\xa8" + auth + b"\x80")
    header = bytes.fromhex("000001ba440004000401000003f8000001bc000ee0ff0000000480e0000000000000")
    ps = header + pes(224, 90000, es[:7]) + pes(224, 90000, es[7:])
    args = ["-pubkey", public, "-signature", signature]
    for fmt, sample in (("es", es), ("ps", ps)):
        report = inspect_security(probe, sample, fmt, *args)
        assert report["detachedSignatureMatched"] and not report["mediaVerified"]
        assert report["nalUnits"] == 4 and report["authenticationMarkedSlices"] == 1
        assert report["securityParameterSets"] == report["encryptionMarkedSlices"] == 1
        embedded = inspect_security(probe, sample, fmt, "-pubkey", public, "-embedded", "-lab-ofb-vector", vector)
        assert embedded["labPlaintextMatched"]
        assert embedded["embeddedSignaturesMatched"] == 1 and "detachedSignatureMatched" not in embedded
    wrong = work / "wrong.ofb"
    wrong.write_bytes(bytes(range(32)) + bytes(32))
    failed = subprocess.run([probe, "-pubkey", public, "-embedded", "-security-layout", "nangbd",
                             "-lab-ofb-vector", wrong], input=ps, capture_output=True, timeout=8)
    assert failed.returncode != 0 and not failed.stdout and b"test plaintext digest mismatch" in failed.stderr
    for sample, key in ((es.replace(ciphertext, b"\xff" + ciphertext[1:]), public),
                        (es, work / "public.pem"), (es.replace(b"\xcb", b"\xca", 1), public)):
        for flags in (["-signature", signature], ["-security-layout", "nangbd", "-embedded"]):
            result = subprocess.run([probe, "-format", "es", "-pubkey", key, *flags],
                                    input=sample, capture_output=True, timeout=8)
            assert result.returncode == 1 and not result.stdout
    # A modified second group must not return a partial success report.
    altered = es.replace(signature.read_bytes(), b"!" + signature.read_bytes()[1:])
    result = subprocess.run([probe, "-format", "es", "-security-layout", "nangbd", "-pubkey", public, "-embedded"],
                            input=es + altered, capture_output=True, timeout=8)
    assert result.returncode == 1 and not result.stdout and b"NAL 8:" in result.stderr
    print("PASS synthetic SVAC ES/PS, OpenSSL SM4-OFB, detached and embedded SM2/SM3 signatures, negative controls")
    return ps


def digest(packet, date, key):
    h, body = fields(packet)
    method = h["CSeq"].split()[1]
    payload = (method + h["From"] + h["To"] + h["Call-ID"] + date).encode() + key + body
    try:
        return b64(hashlib.new("sm3", payload).digest())
    except ValueError:
        return b64(openssl("dgst", "-sm3", "-binary", data=payload))


def stamp(packet, key, age=0):
    now = datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(seconds=age)
    date = now.replace(tzinfo=None).isoformat(timespec="milliseconds")
    note = digest(packet, date, key)
    auth = f'Date: {date}\r\nNote: Digest nonce="{note}",algorithm=SM3\r\n'.encode()
    return packet.replace(b"Content-Length:", auth + b"Content-Length:", 1)


class DeviceSocket:
    """Sign camera requests and responses, and verify the platform's raw SIP bytes."""

    def __init__(self, sock, tcp):
        self.sock = sock
        self.tcp = tcp
        self.pending = b""
        self.key = None
        self.fault = ""
        self.last = None

    def __getattr__(self, name):
        return getattr(self.sock, name)

    def send(self, packet):
        if self.tcp:
            packet = packet.replace(b"Via: SIP/2.0/UDP ", b"Via: SIP/2.0/TCP ", 1)
        if not packet.startswith(b"REGISTER "):
            if self.fault != "unsigned":
                packet = stamp(packet, self.key, 120 if self.fault == "stale" else 0)
            if self.fault == "modified":
                packet = packet.replace(b"Keepalive", b"KeepalivX", 1).replace(b"a=sendonly", b"a=recvonly", 1)
            self.fault = ""
            self.last = packet
        self.sock.sendall(packet)

    def read(self):
        if not self.tcp:
            return self.sock.recv(65535)
        while True:
            if b"\r\n\r\n" in self.pending:
                head = self.pending.split(b"\r\n\r\n", 1)[0]
                n = len(head) + 4 + int(re.search(rb"Content-Length: (\d+)", head).group(1))
                if len(self.pending) >= n:
                    packet, self.pending = self.pending[:n], self.pending[n:]
                    return packet
            chunk = self.sock.recv(65535)
            assert chunk and len(self.pending) < 65535
            self.pending += chunk

    def recv(self, _):
        packet = self.read()
        while packet.startswith(b"SIP/2.0 100 "):
            packet = self.read()
        h, _ = fields(packet)
        if h["CSeq"].endswith(" REGISTER") or packet.startswith(b"SIP/2.0 403 Invalid signaling authentication"):
            return packet
        nonce = re.fullmatch(r'Digest nonce="([^"]+)",algorithm=SM3', h["Note"]).group(1)
        assert hmac.compare_digest(nonce, digest(packet, h["Date"], self.key)), "invalid platform Note"
        return packet


def register(cam, work, expires):
    headers = f"Expires: {expires}\r\n"
    res = cam.request("REGISTER", headers + f'Authorization: Capability algorithm="{ALGORITHMS}"\r\n')
    assert res.startswith("SIP/2.0 401")
    challenge = fields(res.encode())[0]["WWW-Authenticate"]
    assert challenge.startswith("Bidirection ")
    r1 = re.search(r'random1="([^"]+)"', challenge).group(1)
    r2 = b64(secrets.token_bytes(16))
    key = work / "device.key"
    sign1 = openssl("dgst", "-sm3", "-sign", key, "-sigopt", UID, data=(r2 + r1 + SERVER).encode())
    auth = (f'Authorization: Bidirection random1="{r1}",random2="{r2}",serverid="{SERVER}",'
            f'deviceid="{DEVICE}",sign1="{b64(sign1)}",algorithm="{ALGORITHMS}"\r\n')
    res = cam.request("REGISTER", headers + auth)
    assert res.startswith("SIP/2.0 200")
    info = fields(res.encode())[0]["SecurityInfo"]
    assert info.startswith("Bidirection ")
    params = dict(re.findall(r'(\w+)="([^"]*)"', info))
    assert (params["deviceid"], params["serverid"], params["random1"], params["random2"]) == (DEVICE, SERVER, r1, r2)
    sig = work / "sign2.der"
    sig.write_bytes(base64.b64decode(params["sign2"], validate=True))
    openssl("dgst", "-sm3", "-verify", work / "public.pem", "-signature", sig, "-sigopt", UID,
            data=(r1 + r2 + DEVICE + params["cryptkey"]).encode())
    cam.sock.key = openssl("pkeyutl", "-decrypt", "-inkey", key,
                           data=base64.b64decode(params["cryptkey"], validate=True))
    assert len(cam.sock.key) == 16


def authentication(cam, work, base):
    body = f"<Notify><CmdType>Keepalive</CmdType><DeviceID>{DEVICE}</DeviceID></Notify>"
    register(cam, work, 3600)
    count = http(base + "/stats")["heartbeats"]
    assert cam.request("OPTIONS").startswith("SIP/2.0 200")
    cam.message(body)
    original = cam.sock.last
    # An identical transaction is retried by SIP. A different transaction
    # must not be able to apply the same authenticated notification again.
    if not cam.sock.tcp:
        cam.sock.sock.sendall(original)
        cam.receive("SIP/2.0 200")
    replay = original.replace(b"branch=z9hG4bK", b"branch=z9hG4bKnew", 1)
    cam.sock.sock.sendall(replay)
    cam.receive("SIP/2.0 403")
    for fault in ("unsigned", "modified", "stale"):
        cam.sock.fault = fault
        assert cam.request("MESSAGE", body=body).startswith("SIP/2.0 403")
    assert http(base + "/stats")["heartbeats"] == count + 1
    old = cam.sock.key
    register(cam, work, 3600)
    new = cam.sock.key
    assert old != new
    cam.sock.key = old
    assert cam.request("MESSAGE", body=body).startswith("SIP/2.0 403")
    cam.sock.key = new
    cam.message(body)
    assert http(base + "/stats")["heartbeats"] == count + 2
    print("PASS OpenSSL SM2 mutual registration, signed heartbeats, replay filtering and key rotation")


def media_controls(cam, work, pool, base):
    ch = CHANNELS[0]
    url = f"{base}/devices/{DEVICE}/security/{ch}"
    content = "Content-Type: Application/MANSCDP+xml\r\n"

    def start(feature, action):
        return pool.submit(http, url, "POST", dict(feature=feature, action=action))

    def begin(feature, action):
        job = start(feature, action)
        req = cam.receive("MESSAGE ")
        assert req.startswith(f"MESSAGE sip:{ch}@") and content in req
        _, xml = req.split("\r\n\r\n")
        sn = re.search(r"<SN>([1-9][0-9]*)</SN>", xml).group(1)
        command = feature.title() + "Control"
        fields = f"<CmdType>{command}</CmdType><SN>{sn}</SN><DeviceID>{ch}</DeviceID>"
        assert xml.split("\r\n")[1] == f"<Control>{fields}<ControlCmd>{action.title()}</ControlCmd></Control>"
        return job, req, sn, f"<Response>{fields}<Result>OK</Result></Response>"

    assert start("other", "start").exception().code == 400
    assert start("encryption", "toggle").exception().code == 400
    job, req, sn, xml = begin("signature", "start")
    cam.answer("MESSAGE", request=req)
    assert start("encryption", "start").exception().code == 409
    for bad, status in ((xml.replace("<SN>", "<SN>9"), 403), (xml.replace(ch, CHANNELS[1]), 403),
                        (xml.replace("SignatureControl", "EncryptionControl"), 403),
                        (xml.replace("Response", "Notify"), 400), (xml.replace("OK", "BAD"), 400),
                        (xml.replace("<Result>", "<Result>ERROR</Result><Result>"), 400), (xml + xml, 400)):
        assert cam.request("MESSAGE", content, bad).startswith(f"SIP/2.0 {status}")
    assert cam.request("MESSAGE", "Content-Type: text/plain\r\n", xml).startswith("SIP/2.0 400")
    cam.sock.fault = "unsigned"
    assert cam.request("MESSAGE", content, xml).startswith("SIP/2.0 403")
    assert not job.done()
    cam.message(xml)
    assert job.result() == dict(command="SignatureControl", action="Start", sn=sn, result="OK", mediaVerified=False)
    assert cam.request("MESSAGE", content, xml).startswith("SIP/2.0 403")

    # A report can overtake the transaction response, especially over UDP.
    job, req, sn, xml = begin("encryption", "start")
    cam.message(xml)
    assert not job.done()
    cam.answer("MESSAGE", request=req)
    assert job.result() == dict(command="EncryptionControl", action="Start", sn=sn, result="OK", mediaVerified=False)

    job, req, sn, xml = begin("encryption", "stop")
    cam.answer("MESSAGE", request=req)
    cam.message(xml.replace("OK", "ERROR"))
    err = job.exception()
    assert err.code == 502 and json.load(err)["result"] == "ERROR"

    job, req, _, xml = begin("signature", "stop")
    cam.message(xml)
    cam.sock.fault = "unsigned"
    cam.answer("MESSAGE", request=req)
    assert job.exception().code == 502

    job, req, _, xml = begin("signature", "stop")
    cam.answer("MESSAGE", "202 Accepted", request=req)
    assert job.exception().code == 502

    job, req, _, xml = begin("signature", "stop")
    cam.answer("MESSAGE", request=req)
    register(cam, work, 3600)
    assert job.exception(timeout=2).code == 502
    assert cam.request("MESSAGE", content, xml).startswith("SIP/2.0 403")
    if cam.sock.tcp:
        job, req, _, xml = begin("signature", "stop")
        cam.answer("MESSAGE", request=req)
        assert job.exception().code == 504
        assert cam.request("MESSAGE", content, xml).startswith("SIP/2.0 403")
    print("PASS signed SignatureControl/EncryptionControl, separate reports, rejection and registration change")


def playback(cam, pool, base, mtx, rtsp, tcp):
    root = f"{base}/devices/{DEVICE}"
    ch = CHANNELS[0]
    query = pool.submit(http, root + "/catalog", "POST")
    cam.answer("MESSAGE")
    query.result()
    cam.message(f"<Response><CmdType>Catalog</CmdType><DeviceID>{DEVICE}</DeviceID><SumNum>1</SumNum>"
                f"<DeviceList><Item><DeviceID>{ch}</DeviceID></Item></DeviceList></Response>")
    assert http(base + "/devices")[DEVICE]["catalogComplete"]
    url = f"{root}/playback/{ch}"
    span = dict(start="2026-01-05T13:00:00+08:00", end="2026-01-05T13:01:00+08:00")
    for fault in ("unsigned", "modified"):
        job = pool.submit(http, url, "POST", span)
        cam.sock.fault = fault
        cam.answer("INVITE")
        assert job.exception().code == 502
        assert not http(base + "/sessions") and not http(mtx + "/v3/gb28181/list")["data"]
    video = encode("color=blue:size=320x240", "-frames:v", "1", "-c:v", "libx264", "-f", "h264")
    audio = encode("sine=sample_rate=16000", "-frames:a", "1", "-c:a", "aac", "-f", "adts")
    job = pool.submit(http, url + ("?transport=tcp" if tcp else "?transport=udp"), "POST", span)
    invite = cam.answer("INVITE")
    cam.receive("ACK ")
    info = job.result()
    if not tcp:
        # sipgo re-sends the ACK for the exact same authenticated answer.
        cam.sock.sock.sendall(cam.sock.last)
        cam.receive("ACK ")
    receiver = mtx + "/v3/gb28181/get/" + info["path"]
    original = http(receiver)["data"]["id"]

    def counters():
        status = http(mtx + "/v3/paths/get/" + info["path"])
        return status["source"]["gb28181"]["inboundRTPPackets"], status["inboundVideoFrames"]

    def control(action, unsigned=False):
        result = pool.submit(http, url + "/control", "POST", dict(action=action))
        if unsigned:
            cam.sock.fault = "unsigned"
        request = cam.answer("INFO")
        assert "Application/MANSRTSP" in request
        if unsigned:
            assert result.exception().code == 502
        else:
            result.result()

    with socket.socket(type=socket.SOCK_STREAM if tcp else socket.SOCK_DGRAM) as stream:
        stream.connect((HOST, info["port"]))
        stop, paused = threading.Event(), threading.Event()
        worker = pool.submit(publish, stream, tcp, [(int(info["ssrc"]), video)], audio, stop, paused)
        try:
            for _ in range(60):
                if http(receiver)["data"]["online"] and counters()[1]:
                    break
                time.sleep(0.05)
            else:
                raise AssertionError("no media on the authenticated dialog")
            player = f"rtsp://{HOST}:{rtsp}/" + info["path"]
            frame = decode(player)
            control("pause", unsigned=True)
            assert not http(base + "/sessions")[0].get("paused")
            control("pause")
            paused.set()
            time.sleep(0.25)
            before = counters()
            control("resume", unsigned=True)
            time.sleep(3.5)
            state, = http(base + "/sessions")
            assert state["paused"] and state["online"] and counters() == before
            control("resume")
            paused.clear()
            assert decode(player) == frame
            after = counters()
            assert after[0] > before[0] and after[1] > before[1]
            assert http(receiver)["data"]["id"] == original
            print("PASS signed INVITE/ACK/INFO, unsigned response rejection, RTSP video/audio, packets and frames",
                  before, "->", after)
        finally:
            stop.set()
            worker.result()
    if tcp:
        cam.hangup(invite)
    else:
        job = pool.submit(http, url, "DELETE")
        cam.answer("BYE")
        job.result()
    for _ in range(50):
        if not http(base + "/sessions") and not http(mtx + "/v3/gb28181/list")["data"]:
            return
        time.sleep(0.05)
    raise AssertionError("dialog did not release its receiver")


def passthrough(cam, pool, base, mtx, tcp, ps, work):
    mode = "tcp" if tcp else "udp"
    url = f"{base}/devices/{DEVICE}/play/{CHANNELS[0]}"
    job = pool.submit(http, f"{url}?transport={mode}&passthrough=true", "POST")
    invite = cam.answer("INVITE")
    cam.receive("ACK ")
    info = job.result()
    assert info["passthrough"] and "a=rtpmap:96 PS/90000" in invite
    api = mtx + "/v3/gb28181"
    receiver = api + "/get/" + info["path"]
    assert http(receiver)["data"]["passthrough"]
    with socket.socket(type=socket.SOCK_STREAM if tcp else socket.SOCK_DGRAM) as stream, \
            socket.socket(type=socket.SOCK_DGRAM) as peer:
        stream.connect((HOST, info["port"]))
        peer.bind((HOST, 0))
        peer.settimeout(0.1)

        def send(seq, marker, data):
            packet = struct.pack("!BBHII", 128, 96 | marker, seq, 90000, int(info["ssrc"])) + data
            stream.sendall((struct.pack("!H", len(packet)) if tcp else b"") + packet)
            return struct.pack("!BBHII", 128, 108 | marker, seq, 90000, 300000001) + data

        send(1, 128, ps)
        for _ in range(40):
            if http(receiver)["data"]["online"]:
                break
            time.sleep(0.02)
        else:
            raise AssertionError("PS receiver did not come online")
        sender = http(api + "/send/open", "POST", dict(
            stream=info["path"], ssrc="0300000001", payloadType=108, remoteAddr=f"{HOST}:{peer.getsockname()[1]}"))
        assert sender["passthrough"]
        # Sender attachment is asynchronous. Wait for its first packet before testing fragments.
        for seq in range(2, 12):
            expected = send(seq, 128, ps[:96])
            try:
                raw = peer.recv(2048)
            except socket.timeout:
                continue
            assert raw == expected
            break
        else:
            raise AssertionError("PS cascade did not deliver a packet")
        peer.settimeout(2)
        parts = [ps[:3], ps[3:49]] + [ps[k:k + 1200] for k in range(49, len(ps), 1200)]
        for i, data in enumerate(parts, 1):
            expected = send(seq + i, 128 if i == len(parts) else 0, data)
            assert peer.recv(65535) == expected

        # Send the same authenticated sample in one large packet. Check the
        # UDP output header on every fragment and reassemble the entire PS.
        seq += len(parts) + 1
        send(seq, 128, ps)
        data = bytearray()
        count = 0
        while len(data) < len(ps):
            raw = peer.recv(65535)
            assert 12 < len(raw) <= 1452
            data.extend(raw[12:])
            marker = 128 if len(data) == len(ps) else 0
            assert raw[:12] == struct.pack("!BBHII", 128, 108 | marker, seq + count, 90000, 300000001)
            count += 1
        assert count > 1 and data == ps
        send(seq + 1, 128, ps[:96])
        assert peer.recv(65535) == struct.pack("!BBHII", 128, 236, seq + count, 90000, 300000001) + ps[:96]
        stats = http(api + "/send/get/" + sender["id"])
        assert stats["extraRTPPackets"] == count - 1 and stats["oversizedRTPPacketsDropped"] == 0
        assert http(mtx + "/v3/paths/get/" + info["path"])["inboundFramesInError"] == 0
        http(api + "/send/close", "POST", {"id": sender["id"]})

        saved = work / (mode + ".ps")
        args = [work / "psrecord", "-mtx", mtx, "-stream", info["path"], "-out", saved, "-timeout", "5s"]
        with subprocess.Popen(args) as recorder:
            for _ in range(60):
                active = http(api + "/send/list")["items"]
                if any(s["transport"] == "tcp-passive" and s["state"] == "streaming" for s in active):
                    break
                assert recorder.poll() is None
                time.sleep(0.01)
            else:
                raise AssertionError("recorder did not attach")
            # Match the actual network behavior. Deliver the next pack in
            # order on TCP and swap and duplicate two UDP fragments.
            order = list(range(len(parts)))
            if not tcp:
                order[1:3] = [2, 2, 1, 1]
            for i in order:
                send(seq + 2 + i, 128 if i == len(parts)-1 else 0, parts[i])
            assert recorder.wait(timeout=9) == 0
        assert saved.read_bytes() == ps and saved.stat().st_mode & 0o077 == 0
        assert subprocess.run(args, capture_output=True, timeout=3).returncode != 0
        assert saved.read_bytes() == ps and not http(api + "/send/list")["items"]
        report = inspect_security(work / "svacprobe", saved.read_bytes(), "ps", "-pubkey", work / "device.pub", "-embedded")
        assert report["authenticationDataUnits"] == report["embeddedSignaturesMatched"] == 1
        if not tcp:
            stats = http(mtx + "/v3/paths/get/" + info["path"])["source"]["gb28181"]
            assert stats["inboundRTPPacketsReordered"] == 1 and stats["inboundRTPPacketsLate"] == 2
            assert stats["inboundRTPPacketsLost"] == 0
        print("PASS raw encrypted PS recording and offline embedded signature check over", mode)

        # Read two independent, marker-delimited samples on the same live connection.
        # A damaged second sample must not erase or repeat the first result.
        next_seq = seq + 2 + len(parts)
        probe = [work / "svacprobe", "-mtx", mtx, "-stream", info["path"], "-samples", "2",
                 "-timeout", "5s", "-security-layout", "nangbd", "-pubkey", work / "device.pub", "-embedded",
                 "-lab-ofb-vector", work / "synthetic.ofb"]
        for damaged in (False, True):
            with subprocess.Popen(probe, stdout=subprocess.PIPE, stderr=subprocess.PIPE) as proc:
                for _ in range(150):
                    active = http(api + "/send/list")["items"]
                    if any(s["transport"] == "tcp-passive" and s["state"] == "streaming" for s in active):
                        break
                    assert proc.poll() is None, proc.stderr.read()
                    time.sleep(0.02)
                else:
                    raise AssertionError("probe did not attach")
                for sample in range(2):
                    for i, part in enumerate(parts):
                        if damaged and sample == 1 and i == 2:
                            part = part[:300] + bytes([part[300] ^ 1]) + part[301:]
                        send(next_seq, 128 if i == len(parts)-1 else 0, part)
                        next_seq += 1
                output, errors = proc.communicate(timeout=9)
            reports = [json.loads(line) for line in output.splitlines()]
            assert [r["sample"] for r in reports] == ([1] if damaged else [1, 2]), (output, errors)
            assert all(r["embeddedSignaturesMatched"] == 1 and r["labPlaintextMatched"]
                       and not r["mediaVerified"] for r in reports)
            if damaged:
                assert proc.returncode != 0 and b"sample 2:" in errors and b"embedded SM2 signature mismatch" in errors, errors
            else:
                assert proc.returncode == 0, errors
            assert not http(api + "/send/list")["items"] and http(receiver)["data"]["online"]
        print("PASS live embedded signature checks, second-sample failure and cleanup over", mode)
    job = pool.submit(http, url, "DELETE")
    cam.answer("BYE")
    job.result()
    assert not http(base + "/sessions") and not http(api + "/list")["data"]
    print("PASS signed live INVITE over", mode, "and byte-identical synthetic encrypted SVAC PS,",
          len(ps), "bytes in", count, "UDP packets")


def main(work):
    identities(work)
    ps = media_vectors(work)
    subprocess.run(["go", "build", "-tags", "gb35114", "-o", work / "psrecord", "./cmd/psrecord"], cwd=HERE, check=True)
    subprocess.run(["go", "build", "-race", "-o", work / "mtx", "."], cwd=HERE.parents[1], check=True)
    subprocess.run(["go", "build", "-race", "-tags", "gb35114", "-o", work / "platform", "."], cwd=HERE, check=True)
    api, ctrl, sip, rtsp = free_port(), free_port(), free_port(socket.SOCK_DGRAM), free_port()
    (work / "test.yml").write_text(f"""api: true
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
    mtx, base = f"http://{HOST}:{api}", f"http://{HOST}:{ctrl}"
    with contextlib.ExitStack() as stack:
        stack.enter_context(service(["./mtx", "test.yml"], work))
        ready(mtx + "/v3/paths/list")
        stack.enter_context(service(["./platform", "-sip-port", str(sip), "-http", f"{HOST}:{ctrl}",
                                     "-mtx", mtx, "-media-bind", HOST + ":0", "-media-timeout", "3",
                                     "-experimental-gb35114", str(work), "-gb35114-media-controls"], work, password=None))
        ready(base + "/devices")
        pool = stack.enter_context(concurrent.futures.ThreadPoolExecutor())
        for tcp in (False, True):
            with socket.socket(type=socket.SOCK_STREAM if tcp else socket.SOCK_DGRAM) as sock:
                cam = Camera(DeviceSocket(sock, tcp), sip)
                authentication(cam, work, base)
                media_controls(cam, work, pool, base)
                playback(cam, pool, base, mtx, rtsp, tcp)
                passthrough(cam, pool, base, mtx, tcp, ps, work)
                if not tcp:
                    talk(pool, cam, base, "udp", "PCMA", 8)
                register(cam, work, 0)
                assert http(base + "/devices") == {}
                assert cam.request("OPTIONS").startswith("SIP/2.0 403")
                print("PASS GB 35114 experimental signaling over", "TCP" if tcp else "UDP")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as directory:
        main(Path(directory))
