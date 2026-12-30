"""Local process, HTTP and port helpers for the JT/T integration tests."""
import contextlib
import json
from pathlib import Path
import socket
import subprocess
import time
import urllib.error
import urllib.request

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]


def request(url, data=None, method=None):
    headers = {}
    if data is not None and not isinstance(data, bytes):
        data = json.dumps(data).encode()
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(url, data, headers, method=method)
    with urllib.request.urlopen(req, timeout=10) as res:
        return json.load(res)


def wait_for(check, timeout=12):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            if result := check():
                return result
        except (urllib.error.URLError, ConnectionError):
            pass
        time.sleep(0.1)
    raise TimeoutError(check)


def expect_error(code, url, data):
    try:
        request(url, data)
    except urllib.error.HTTPError as exc:
        assert exc.code == code, (exc, exc.read())
        return
    raise AssertionError("unexpected success: " + url)


def ports(n):
    with contextlib.ExitStack() as stack:
        sockets = [stack.enter_context(socket.socket()) for _ in range(n)]
        for s in sockets:
            s.bind(("127.0.0.1", 0))
        return [s.getsockname()[1] for s in sockets]


@contextlib.contextmanager
def running(work, name, args):
    with (work / (name + ".log")).open("w+") as log:
        proc = subprocess.Popen(args, cwd=work, stdout=log, stderr=subprocess.STDOUT)
        try:
            yield proc
            assert proc.poll() is None, (name, proc.returncode)
        except BaseException:
            log.seek(0)
            print(log.read()[-3000:])
            raise
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait()
            if name in ("mtx", "jt808"):
                log.seek(0)
                output = log.read()
                assert "WARNING: DATA RACE" not in output and proc.returncode in (0, -15), output[-3000:]


@contextlib.contextmanager
def platform(work, *controller_args, metrics_port=None, profile_port=None):
    for name, cwd in [("mtx", ROOT), ("jt808", HERE)]:
        subprocess.run(["go", "build", "-race", "-o", work / name, "."], cwd=cwd, check=True)
    a, r, f, s, c, d = ports(6)
    config = (HERE / "mediamtx.yml").read_text()
    for original, port in [(9997, a), (8554, r), (8080, f), (8088, d)]:
        config = config.replace(f":{original}", f":{port}")
    if metrics_port is not None:
        config += f"\nmetrics: true\nmetricsAddress: 127.0.0.1:{metrics_port}\n"
    if profile_port is not None:
        config += f"\npprof: true\npprofAddress: 127.0.0.1:{profile_port}\n"
    (work / "test.yml").write_text(config)
    api = f"http://127.0.0.1:{a}"
    control = f"http://127.0.0.1:{c}"
    with contextlib.ExitStack() as stack:
        stack.enter_context(running(work, "mtx", [work / "mtx", "test.yml"]))
        wait_for(lambda: request(api + "/v3/info"))
        stack.enter_context(running(work, "jt808", [work / "jt808", "-listen", f"127.0.0.1:{s}",
                                                      "-http", f"127.0.0.1:{c}", "-mtx", api, *controller_args]))
        wait_for(lambda: request(control + "/devices") == [])
        yield control, api + "/v3", f"rtsp://127.0.0.1:{r}", f"http://127.0.0.1:{f}", s, f"http://127.0.0.1:{d}"
