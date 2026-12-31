"""Local GB dashboard fixture. Only generated patterns and loopback sockets."""

import argparse
import contextlib
from pathlib import Path
import subprocess
import tempfile
import time

from smoke_test import HERE, HOST, free_port, http, ready, service


@contextlib.contextmanager
def pattern(url, hue):
    proc = subprocess.Popen([
        "ffmpeg", "-v", "error", "-stdin", "-re", "-f", "lavfi", "-i",
        f"testsrc2=size=640x360:rate=25,hue=h={hue}",
        "-f", "lavfi", "-i", "sine=sample_rate=16000",
        "-c:a", "aac", "-c:v", "libx264", "-threads", "2", "-pix_fmt", "yuv420p",
        "-preset", "ultrafast", "-tune", "zerolatency", "-g", "25",
        "-f", "rtsp", "-rtsp_transport", "tcp", url,
    ], stdin=subprocess.PIPE)
    try:
        yield
    finally:
        if proc.poll() is None:
            try:
                proc.communicate(input=b"q", timeout=3)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.communicate()


def run(tmp, seconds):
    subprocess.run(["go", "build", "-o", str(tmp / "mtx"), "."], cwd=HERE.parents[1], check=True)
    ports = set()
    while len(ports) < 5:
        ports.add(free_port())
    api, dash, rtsp, flv, mp4 = ports
    (tmp / "dashboard.yml").write_text(f"""api: true
apiAddress: {HOST}:{api}
dashboard: true
dashboardAddress: {HOST}:{dash}
rtspTransports: [tcp]
rtspAddress: {HOST}:{rtsp}
rtmp: false
srt: false
hls: false
webrtc: false
moq: false
httpFLV: true
httpFLVAddress: {HOST}:{flv}
httpFMP4: true
httpFMP4Address: {HOST}:{mp4}
paths:
  ~^studio/.*$: {{}}
""")
    base = f"http://{HOST}:{api}/v3"
    url = f"http://{HOST}:{dash}"
    with contextlib.ExitStack() as stack:
        stack.enter_context(service(["./mtx", "dashboard.yml"], tmp, password=None))
        ready(base + "/paths/list")
        for i in range(1, 5):
            path = f"studio/test-{i:02d}"
            stack.enter_context(pattern(f"rtsp://{HOST}:{rtsp}/{path}", 90 * (i - 1)))
            ready(base + "/paths/get/" + path)
            udp = i != 3
            receiver = http(base + "/gb28181/open", "POST", {
                "stream": f"gb/camera-{i:02d}", "ssrc": f"030000000{i}", "ip": HOST,
                "transport": "udp" if udp else "tcp-passive", "rtcpMux": udp,
            })["data"]
            http(base + "/gb28181/send/open", "POST", {
                "stream": path, "localIP": HOST, "remoteAddr": receiver["localAddr"],
                "transport": "udp" if udp else "tcp-active", "rtcpMux": udp, "ssrc": receiver["ssrc"],
            })
        http(base + "/gb28181/open", "POST", {"stream": "gb/standby", "ssrc": "0300000005", "ip": HOST})
        for _ in range(100):
            items = http(base + "/gb28181/list")["data"]
            if {r["stream"] for r in items if r["online"]} == {f"gb/camera-{i:02d}" for i in range(1, 5)}:
                break
            time.sleep(0.1)
        else:
            raise RuntimeError("expected four online receivers")
        for path, expected in (("gb/camera-01", "healthy"), ("gb/standby", "offline")):
            report = http(url + "/v3/paths/diagnostics/" + path)
            assert report["status"] == expected, report
        print(f"Dashboard ready at {url}/#gb28181 for {seconds}s", flush=True)
        time.sleep(seconds)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--seconds", type=int, default=300)
    try:
        with tempfile.TemporaryDirectory() as directory:
            run(Path(directory), parser.parse_args().seconds)
    except KeyboardInterrupt:
        pass
