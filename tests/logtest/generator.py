"""Log generator for the log tests: writes JSON lines with a sequence number to files on the volume.

One line is one write(2) call, so a killed process leaves whole lines (the last one may be cut by the
kernel only when the machine itself stops). Files are never deleted here: the test compares what is on
the disk with what reached VictoriaLogs.

Environment:
  MODE      steady   a line every INTERVAL seconds (default)
            burst    as fast as the volume allows, until the quota says no, then slow down
            oom      steady, and after OOM_AFTER lines allocates memory until the kernel kills it
            evict    steady, and after EVICT_AFTER lines fills the ephemeral storage of the container
  INTERVAL  seconds between lines (steady, oom, evict)
  FILE_MB   size of a file before the next one is started (default 1)
"""
import errno
import json
import os
import sys
import time
import uuid
from datetime import datetime, timezone

DIR = os.environ.get("DATA_DIR", "/data")
GEN = os.environ.get("POD_NAME", "gen")
MODE = os.environ.get("MODE", "steady")
INTERVAL = float(os.environ.get("INTERVAL", "0.05"))
FILE_BYTES = int(float(os.environ.get("FILE_MB", "1")) * 1024 * 1024)
OOM_AFTER = int(os.environ.get("OOM_AFTER", "400"))
EVICT_AFTER = int(os.environ.get("EVICT_AFTER", "400"))
INST = uuid.uuid4().hex[:8]
PAD = "x" * 100


def now():
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ")


def open_next(k):
    path = os.path.join(DIR, f"app-{INST}-{k:04d}.log")
    while True:
        try:
            return os.open(path, os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o640), 0
        except OSError as e:
            # A full volume: the new file needs a block too. Wait, nothing is deleted here.
            if e.errno not in (errno.EDQUOT, errno.ENOSPC):
                raise
            print(f"quota: cannot create {path} ({errno.errorcode[e.errno]})", flush=True)
            time.sleep(1)


def eat_memory():
    chunks = []
    while True:
        chunks.append(bytearray(4 * 1024 * 1024))
        for c in chunks[-1:]:
            c[::4096] = b"\x01" * len(c[::4096])
        time.sleep(0.01)


def fill_ephemeral():
    # Fills the writable layer of the container: the kubelet evicts the pod when it passes the limit.
    with open("/tmp/fill", "wb") as f:
        while True:
            f.write(b"\0" * 1024 * 1024)
            f.flush()
            time.sleep(0.01)


def main():
    k = 0
    fd, size = open_next(k)
    seq = 0
    stalls = 0
    print(f"start gen={GEN} inst={INST} mode={MODE}", flush=True)
    while True:
        seq += 1
        line = (json.dumps({"ts": now(), "gen": GEN, "inst": INST, "seq": seq, "pad": PAD}, separators=(",", ":")) + "\n").encode()
        while True:
            try:
                os.write(fd, line)
                break
            except OSError as e:
                if e.errno not in (errno.EDQUOT, errno.ENOSPC):
                    raise
                stalls += 1
                print(f"quota: write failed ({errno.errorcode[e.errno]}), stall {stalls}, seq {seq}", flush=True)
                time.sleep(1)
        size += len(line)
        if size >= FILE_BYTES:
            os.close(fd)
            k += 1
            fd, size = open_next(k)
        if MODE == "oom" and seq == OOM_AFTER:
            print("allocating memory until killed", flush=True)
            eat_memory()
        if MODE == "evict" and seq == EVICT_AFTER:
            print("filling the ephemeral storage until evicted", flush=True)
            fill_ephemeral()
        if MODE != "burst":
            time.sleep(INTERVAL)
        elif stalls and seq % 1000 == 0:
            time.sleep(0.5)


if __name__ == "__main__":
    try:
        main()
    except KeyboardInterrupt:
        sys.exit(0)
