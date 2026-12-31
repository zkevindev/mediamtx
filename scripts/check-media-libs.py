"""Audit the pinned media library snapshots and optionally run upstream tests."""

import argparse
import difflib
import json
import os
import shutil
from pathlib import Path
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[1]
MODULES = {
    "gohlslib": (
        "github.com/bluenviron/gohlslib/v2",
        "v2.4.10",
        "h1:b+RIf6bxV7OOgB91Svqghe483A25ESb5a3mSsh/gUsY=",
        {"pkg/storage/ram_file_reader.go", "muxer_part.go", "muxer_segment_mpegts.go", "muxer_stream.go"},
    ),
    "gosrt": (
        "github.com/datarhei/gosrt",
        "v0.14.0",
        "h1:SDj+hBtiaUf3fRsz7ZK0nQenAnfTSo5GLopKd9YyI5k=",
        {"conn_request.go", "connection.go", "packet_conn.go", "listen.go", "packet/packet.go", "congestion/live/send.go"},
    ),
    "interceptor": (
        "github.com/pion/interceptor",
        "v0.1.53",
        "h1:W00SNb3dy49iduRTFcXm5uy9nSF3nNp+QiHjWQOAEjA=",
        {"internal/rtpbuffer/packet_factory.go", "internal/rtpbuffer/retainable_packet.go", "pkg/nack/responder_interceptor.go"},
    ),
    "mediacommon": (
        "github.com/bluenviron/mediacommon/v2",
        "v2.11.0",
        "h1:X9FFKUFgKyTBAk2/huFdpbtia4x292PtKUAhMhQ9yaQ=",
        {"pkg/codecs/h264/annexb.go", "pkg/formats/mpegts/writer.go"},
    ),
    "go-mp4": (
        "github.com/abema/go-mp4",
        "v1.8.0",
        "h1:qu5nOpnzEX8J7W+it09ik9T9D5IH/ZCR/FnT2LkIWNY=",
        {"mp4.go", "marshaller.go", "string.go"},
    ),
    "gortsplib": (
        "github.com/bluenviron/gortsplib/v5",
        "v5.8.0",
        "h1:4r6jgbu6x74Pc34Oi9jS04KOs/Y4YP3ZslEQ8z3JsFE=",
        {
            "client.go",
            "server_session_format.go",
            "server_session.go",
            "server_session_media.go",
            "server_conn.go",
            "server_conn_reader.go",
            "pkg/conn/conn.go",
            "pkg/base/interleaved_frame.go",
            "pkg/base/header.go",
            "server_stream.go",
            "pkg/format/rtph265/decoder.go",
            "pkg/format/rtph265/encoder.go",
            "pkg/format/rtph264/decoder.go",
            "pkg/format/rtph264/encoder.go",
            "server_stream_format.go",
            "pkg/ringbuffer/ringbuffer.go",
            "pkg/rtpsender/sender.go",
            "internal/asyncprocessor/async_processor.go",
            "internal/bytecounter/bytecounter.go",
        },
    ),
    "gortmplib": (
        "github.com/bluenviron/gortmplib",
        "v1.0.7",
        "h1:eCX4fSxofp7+SqQbCplccTbpMwbX9EgrPOYK+64GPiw=",
        {
            "reader.go",
            "writer.go",
            "server_conn.go",
            "pkg/bytecounter/writer.go",
            "pkg/chunk/chunk0.go",
            "pkg/chunk/chunk1.go",
            "pkg/chunk/chunk2.go",
            "pkg/message/reader.go",
            "pkg/message/readwriter.go",
            "pkg/message/writer.go",
            "pkg/rawmessage/message.go",
            "pkg/rawmessage/reader.go",
            "pkg/rawmessage/writer.go",
        },
    ),
}


# Test these packages with their module's own dependencies and fixtures.
ISOLATED_PACKAGES = {
    "gohlslib": [".", "./pkg/storage"],
    "go-mp4": ["."],
    "mediacommon": ["./pkg/codecs/h264", "./pkg/formats/mpegts"],
    "gosrt": ["."],
    "interceptor": ["./internal/rtpbuffer", "./pkg/nack"],
}


def sources(directory, name):
    files = {"LICENSE", "go.mod", "go.sum"}
    if name == "interceptor":
        files.add("LICENSES/MIT.txt")
    for f in directory.rglob("*.go"):
        path = f.relative_to(directory)
        if name == "gosrt" and path.parts[0] == "contrib":
            continue
        if name == "go-mp4" and path.parts[0] == "cmd":
            continue
        if path.parts[0] not in ("examples", "scripts") and not f.name.endswith("_test.go"):
            files.add(path.as_posix())
    return files


def check(name, temp, show_diff, overlay):
    module, version, checksum, expected = MODULES[name]
    local = ROOT / "third_party" / name
    selected = json.loads(subprocess.check_output(["go", "list", "-m", "-json", module], cwd=ROOT))
    if selected["Version"] != version or Path(selected["Dir"]).resolve() != local:
        raise SystemExit(f"{module} is not using the expected local replacement")
    # Outside the main module so that replace cannot hide the pristine source.
    info = json.loads(subprocess.check_output(
        ["go", "mod", "download", "-json", f"{module}@{version}"], cwd=temp,
        env={**os.environ, "GOWORK": "off"},
    ))
    if info["Sum"] != checksum:
        raise SystemExit(f"unexpected module checksum for {module}@{version}")
    original = Path(info["Dir"])
    files = sources(original, name)
    if files != sources(local, name):
        raise SystemExit(f"{name} snapshot file mismatch: {files ^ sources(local, name)}")
    changed = {p for p in files if (original / p).read_bytes() != (local / p).read_bytes()}
    if changed != expected:
        raise SystemExit(f"{name} unexpected diff set: {changed ^ expected}")
    for path in sorted(changed):
        rel = f"third_party/{name}/{path}"
        if show_diff:
            print("".join(difflib.unified_diff(
                (original / path).read_text().splitlines(True), (local / path).read_text().splitlines(True),
                fromfile=f"a/{rel}", tofile=f"b/{rel}",
            )), end="")
        else:
            print(f"{module}@{version}  {path}", flush=True)
    if name in ISOLATED_PACKAGES:
        return original
    for package in {Path(p).parent for p in changed}:
        for test in (original / package).glob("*_test.go"):
            overlay[str(local / package / test.name)] = str(test)
    return original


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    action = parser.add_mutually_exclusive_group()
    action.add_argument("--diff", action="store_true", help="emit only the production patches")
    action.add_argument("--test", action="store_true", help="overlay upstream tests on the local modules")
    args = parser.parse_args()
    with tempfile.TemporaryDirectory() as temp:
        overlay = {}
        for name in MODULES:
            original = check(name, temp, args.diff, overlay)
            if args.test and name in ISOLATED_PACKAGES:
                # MP4 tests open ./testdata relative to the test process.
                # Use the upstream test dependencies and leave the source tree clean.
                work = Path(temp) / name
                shutil.copytree(ROOT / "third_party" / name, work)
                packages = ISOLATED_PACKAGES[name]
                for package in packages:
                    source, target = original / package, work / package
                    if (source / "testdata").is_dir():
                        shutil.copytree(source / "testdata", target / "testdata", copy_function=shutil.copyfile)
                    for test in source.glob("*_test.go"):
                        shutil.copyfile(test, target / test.name)
                env = {**os.environ, "GOWORK": "off"}
                cmd = ["go", "test", "-race", "-count=1"]
                if name == "gohlslib":
                    cmd.extend(["-run", "^Test(Muxer|Storage|Fusion)"])
                if name == "gosrt":
                    # The upstream retransmit fixture replaces onSend after
                    # starting the ticker. Run it separately without -race.
                    cmd.append("-skip=^TestEncryptionRetransmit$")
                    subprocess.run(["go", "test", "-count=1", "-run", "^TestEncryptionRetransmit$", "."],
                                   cwd=work, env=env, check=True)
                subprocess.run(cmd + packages, cwd=work, env=env, check=True)
        if args.test:
            file = Path(temp) / "overlay.json"
            file.write_text(json.dumps({"Replace": overlay}))
            cmd = ["go", "test", "-race", "-count=1", f"-overlay={file}"]
            subprocess.run(cmd + ["github.com/bluenviron/gortsplib/v5/pkg/base",
                                  "github.com/bluenviron/gortsplib/v5/pkg/conn",
                                  "github.com/bluenviron/gortsplib/v5/pkg/ringbuffer",
                                  "github.com/bluenviron/gortsplib/v5/pkg/rtpsender",
                                  "github.com/bluenviron/gortsplib/v5/pkg/format/rtph265",
                                  "github.com/bluenviron/gortsplib/v5/pkg/format/rtph264",
                                  "github.com/bluenviron/gortsplib/v5/internal/asyncprocessor",
                                  "github.com/bluenviron/gortsplib/v5/internal/bytecounter",
                                  "github.com/bluenviron/gortmplib/pkg/chunk",
                                  "github.com/bluenviron/gortmplib/pkg/message",
                                  "github.com/bluenviron/gortmplib/pkg/rawmessage"], cwd=ROOT, check=True)
            subprocess.run(cmd + ["-run", "^Test(ServerConn|Reader|ReadTracks|FusionReader|Writer)", "github.com/bluenviron/gortmplib"], cwd=ROOT, check=True)
            server_tests = (
                "^Test(Fusion|ServerClose|ServerConnClose|ServerSession|ServerAuth|ServerCSeq|ServerErrorTCP|"
                "ServerRecord|ServerPlay$|ServerPlayPause$|ServerPlayRTCPReport$|ServerPlayTCPResponseBeforeFrames|"
                "ServerPlayPlayPausePausePlay|ServerPlayWithoutTeardown|ServerPlayUDPChangeConn|ServerTunnel)"
            )
            subprocess.run(cmd + ["-run", server_tests, "github.com/bluenviron/gortsplib/v5"], cwd=ROOT, check=True)


if __name__ == "__main__":
    main()
