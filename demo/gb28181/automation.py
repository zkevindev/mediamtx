"""Standalone example for scheduled recording and alarm capture on trusted test nodes."""

import base64
import datetime
import json
import logging
import os
from pathlib import Path
import re
import signal
import sys
import threading
import time
import urllib.error
import urllib.request


def request(url, method="GET", media=False, jpeg=False):
    req = urllib.request.Request(url, method=method)
    if media and os.getenv("MTX_API_USER"):
        auth = os.environ["MTX_API_USER"] + ":" + os.getenv("MTX_API_PASS", "")
        req.add_header("Authorization", "Basic " + base64.b64encode(auth.encode()).decode())
    with urllib.request.urlopen(req, timeout=12) as res:
        if jpeg:
            if res.headers.get_content_type() != "image/jpeg":
                raise ValueError("unexpected snapshot format")
            return res.read()
        return json.load(res) if res.status != 204 else None


def scheduled(rule, now):
    if "start" not in rule:
        return False
    start, end = rule["start"], rule["end"]
    return start <= now < end if start < end else now >= start or now < end


class Scheduler:
    def __init__(self, config):
        self.nodes = config["nodes"]
        self.rules = {}
        self.jobs = {}
        self.recent = {}
        self.until = {}
        self.pending = set()
        self.output = Path(config.get("snapshots", "alarm-snapshots"))
        for rule in config["rules"]:
            key = rule["device"], rule["channel"]
            if not all(re.fullmatch(r"[0-9]{20}", k) for k in key) or key in self.rules:
                raise ValueError("expected unique device/channel pairs")
            if "start" in rule or "end" in rule:
                for k in ("start", "end"):
                    if not re.fullmatch(r"(?:[01][0-9]|2[0-3]):[0-5][0-9]", rule[k]):
                        raise ValueError("expected HH:MM")
            self.rules[key] = rule

    def poll(self, index):
        node = self.nodes[index]
        base = node["controller"]
        devices = request(base + "/devices")
        streams = request(node["api"] + "/v3/gb28181/list", media=True)["data"]
        alarms = request(base + "/alarms")
        current = {json.dumps(a, sort_keys=True) for a in alarms}
        # Establish a baseline on startup, including alarms restored from disk.
        for raw in current - self.recent.get(index, current):
            a = json.loads(raw)
            key = a["device"], a["target"]
            seconds = self.rules.get(key, {}).get("alarmSeconds", 0)
            if seconds > 0:
                self.until[key] = time.monotonic() + seconds
                self.pending.add(key)
        self.recent[index] = current
        return devices, {s["id"]: s for s in streams}

    def stop(self, key):
        index, item = self.jobs[key]
        url = self.nodes[index]["controller"] + "/devices/%s/capture/%s?id=" % key + item["recordingId"]
        try:
            request(url, "DELETE")
        except urllib.error.HTTPError as e:
            if e.code not in (404, 409):
                raise
        del self.jobs[key]

    def tick(self):
        online = {}
        for i in range(len(self.nodes)):
            try:
                online[i] = self.poll(i)
            except (OSError, ValueError, KeyError):
                logging.exception("node %d unavailable", i)
        now = datetime.datetime.now().strftime("%H:%M")
        for key, rule in self.rules.items():
            try:
                if self.until.get(key, 0) <= time.monotonic():
                    self.pending.discard(key)
                wanted = scheduled(rule, now) or self.until.get(key, 0) > time.monotonic()
                if key in self.jobs:
                    i, item = self.jobs[key]
                    if i not in online:
                        continue  # Unknown is not offline. Avoid duplicate INVITEs.
                    state = online[i][1].get(item["recordingId"])
                    if not wanted or state is None:
                        self.stop(key)
                    elif key in self.pending and state["online"]:
                        data = request(self.nodes[i]["api"] + "/v3/paths/snapshot/" + item["path"],
                                       media=True, jpeg=True)
                        self.output.mkdir(mode=0o700, parents=True, exist_ok=True)
                        with (self.output / ("%s-%s-" % key + str(time.time_ns()) + ".jpg")).open("xb") as file:
                            file.write(data)
                        self.pending.remove(key)
                if wanted and key not in self.jobs:
                    eligible = [i for i, (devices, _) in online.items() if key[0] in devices]
                    if not eligible:
                        continue
                    i = min(eligible, key=lambda n: len(online[n][1]))
                    url = self.nodes[i]["controller"] + "/devices/%s/play/%s?record=true" % key
                    item = request(url, "POST")
                    self.jobs[key] = i, item
                    online[i][1][item["recordingId"]] = item
            except (OSError, ValueError, KeyError):
                logging.exception("capture failed for %s", key)


if __name__ == "__main__":
    scheduler = Scheduler(json.loads(Path(sys.argv[1]).read_text()))
    stop = threading.Event()
    for sig in (signal.SIGINT, signal.SIGTERM):
        signal.signal(sig, lambda *_: stop.set())
    try:
        while not stop.is_set():
            scheduler.tick()
            stop.wait(5)
    finally:
        for channel in list(scheduler.jobs):
            try:
                scheduler.stop(channel)
            except OSError:
                logging.exception("failed to close %s", channel)
