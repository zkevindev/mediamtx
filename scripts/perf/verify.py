"""Compare decoded frames with the exact contiguous GOPs in the source."""

import csv
import hashlib
import json
import subprocess as sp
from pathlib import Path

ff = ["ffmpeg", "-hide_banner", "-nostdin", "-loglevel", "error", "-xerror", "-threads", "1"]


def decode(data, audio, kind):
    fmt = ["-f", {"srt": "mpegts", "rtc": "h264"}[kind]] if kind else []
    cmd = (
        ff
        + fmt
        + ["-i", "pipe:0" if kind else "input.mp4", "-map", "0:v:0"]
        + (["-map", "0:a:0"] if audio else [])
        + ["-threads", "1", "-fps_mode:v", "passthrough", "-f", "framemd5", "-"]
    )
    r = sp.run(cmd, input=data, capture_output=True, check=False)
    if r.returncode:
        raise RuntimeError(r.stderr.decode()[:500])
    v = []
    a = []
    for line in r.stdout.decode().splitlines():
        if line and line[0] != "#":
            (v if line[0] == "0" else a).append(line.split(",")[-1].strip())
    return v, a


def checksum(b):
    return hashlib.sha256(b).hexdigest()


def trim(b):
    # The stop is asynchronous at SRT packet granularity. Drop exactly the final video PES.
    assert len(b) % 188 == 0
    for i in range(len(b) - 188, -1, -188):
        if b[i] == 0x47 and (b[i + 1] & 0x5F) == 0x41 and b[i + 2] == 0:
            return b[:i]
    raise RuntimeError("Missing MPEG-TS video PID")


src, _ = decode(None, False, None)
assert len(src) == 750
starts = {h: i for i, h in enumerate(src)}
known = {}
dirs = sorted(Path(".").glob("round*/???-*/result.json"))
with open("decode.csv", "w") as f:
    w = csv.writer(f)
    w.writerow(["test", "client", "sha256", "used", "firstIndex", "video", "audio", "valid"])
    for result in dirs:
        d = result.parent
        meta = json.loads(result.read_text())
        items = sorted(list(d.glob("*.rtc")) + list(d.glob("*.srt")))
        assert len(items) == meta["n"]
        passed = 0
        for p in items:
            kind = p.suffix[1:]
            raw = p.read_bytes()
            data = raw[raw.index(bytes.fromhex("0000000167")) :] if kind == "rtc" else trim(raw)
            k = checksum(data)
            audio = meta["proto"] == "srt"
            if k not in known:
                try:
                    v, a = decode(data, audio, kind)
                    i = starts.get(v[0], -1)
                    good = i >= 0 and src[i : i + len(v)] == v and (not audio or len(a) > 260)
                    known[k] = [i, len(v), len(a), good]
                except (RuntimeError, IndexError) as e:
                    print("DECODE ERROR", p, str(e)[:250])
                    known[k] = [-1, 0, 0, False]
            i, n, a, ok = known[k]
            ok = ok and n >= 145
            w.writerow([str(d), p.name, checksum(raw), k, i, n, a, int(ok)])
            passed += ok
        print(d, passed, "of", len(items), flush=True)

        assert passed == len(items)

proof = {}
for path in sorted(Path(".").glob("hls*/*/capture.ts")):
    d = path.parent
    m = json.loads((d / "result.json").read_text())
    raw = path.read_bytes()
    record = json.loads((d / "client.json").read_text())
    pos = 0
    assert len(record) == 3
    for group in record:
        size = group[0][1]
        sha = checksum(raw[pos : pos + size])
        assert len(group) == m["n"] and all(v[1] == size and v[2] == sha for v in group)
        pos += size
    assert pos == len(raw) and pos * m["n"] == m["bytes"]
    key = checksum(raw)
    if key not in proof:
        v, a = decode(raw, True, "srt")
        start = src.index(v[0])
        proof[key] = {
            "first": start,
            "video": len(v),
            "audio": len(a),
            "valid": src[start : start + len(v)] == v,
            "sha": key,
        }
    row = proof[key]
    print(d, row["first"], row["video"], row["audio"], row["valid"], flush=True)
    (d / "proof.json").write_text(json.dumps(row))
    assert row["valid"] and row["video"] >= 145 and row["audio"] >= 260, d
